// Package reconciler repairs drift that the event-driven pipeline cannot see:
// dead workers (stale heartbeats), orphaned CANCELLING deployments, runtime
// drift (missing workloads or replica mismatches), and telemetry retention.
package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/agent"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/deployments"
	"github.com/orbit-platform/orbit/internal/platform/observability"
	"github.com/orbit-platform/orbit/internal/worker"
)

// Agent is the subset of the runtime gRPC client used for drift checks.
type Agent interface {
	ApplyDeployment(ctx context.Context, req agent.ApplyRequest) (agent.ApplyResponse, error)
	GetDeploymentStatus(ctx context.Context, app agent.ApplicationRef) (agent.DeploymentStatus, error)
	ScaleDeployment(ctx context.Context, app agent.ApplicationRef, replicas int) error
}

// Reconciler periodically converges deployment/runtime state.
type Reconciler struct {
	cfg     *config.Config
	pool    *pgxpool.Pool
	svc     *deployments.Service
	agent   Agent
	logger  *slog.Logger
	metrics *observability.Metrics
}

func New(cfg *config.Config, pool *pgxpool.Pool, svc *deployments.Service, ag Agent, logger *slog.Logger, metrics *observability.Metrics) *Reconciler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Reconciler{cfg: cfg, pool: pool, svc: svc, agent: ag, logger: logger, metrics: metrics}
}

const advisoryLockKey int64 = 0x4f524249 // "ORBI"

// Run loops until ctx is cancelled.
func (r *Reconciler) Run(ctx context.Context) error {
	every := r.cfg.ReconcilerEvery
	if every <= 0 {
		every = 10 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := r.Once(ctx); err != nil && ctx.Err() == nil {
			r.logger.Warn("reconciliation cycle failed", "error", err.Error())
			if r.metrics != nil {
				r.metrics.ReconciliationErrors.Inc()
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Once runs one reconciliation cycle under a PostgreSQL advisory lock so
// multiple reconciler replicas never duplicate repairs.
func (r *Reconciler) Once(ctx context.Context) error {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", advisoryLockKey).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return nil
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = conn.Exec(uctx, "SELECT pg_advisory_unlock($1)", advisoryLockKey)
	}()
	r.repairStale(ctx)
	r.repairRuntimes(ctx)
	r.cleanup(ctx)
	return nil
}

func (r *Reconciler) repairStale(ctx context.Context) {
	rows, err := r.svc.ListStaleDeployments(ctx, r.cfg.StaleAfter)
	if err != nil {
		r.logger.Warn("listing stale deployments failed", "error", err.Error())
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		if row.CancelRequested || row.Status == deployments.StatusCancelling {
			ok, err := r.svc.FinalizeCancel(ctx, row.ID, "reconciler")
			r.record("stale_cancel", err, ok)
			continue
		}
		ok, err := r.svc.CompleteFailure(ctx, row.ID, "reconciler", "STALE_DEPLOYMENT", "worker heartbeat expired before the deployment settled")
		r.record("stale_failure", err, ok)
	}
}

func (r *Reconciler) record(action string, err error, changed bool) {
	if r.metrics == nil {
		return
	}
	result := "unchanged"
	if err != nil {
		result = "error"
	} else if changed {
		result = "repaired"
	}
	r.metrics.Reconciliation.WithLabelValues(action, result).Inc()
}

func (r *Reconciler) repairRuntimes(ctx context.Context) {
	if r.agent == nil {
		return
	}
	running, err := r.svc.ListRunningRuntimes(ctx, 200)
	if err != nil {
		r.logger.Warn("listing running runtimes failed", "error", err.Error())
		return
	}
	for _, rt := range running {
		if ctx.Err() != nil {
			return
		}
		dep, err := r.svc.GetRecord(ctx, rt.DeploymentID)
		if err != nil || dep.Status != deployments.StatusRunning {
			continue
		}
		ref := agent.ApplicationRef{
			OrganizationID: rt.OrganizationID, ProjectID: rt.ProjectID, EnvironmentID: rt.EnvironmentID,
			ApplicationID: rt.ApplicationID, ApplicationSlug: rt.ApplicationSlug, EnvironmentSlug: rt.EnvironmentSlug,
		}
		qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		st, err := r.agent.GetDeploymentStatus(qctx, ref)
		cancel()
		if err != nil {
			r.logger.Debug("runtime status probe failed", "deployment_id", dep.ID, "error", err.Error())
			continue
		}
		if st.Exists && st.SpecReplicas != rt.DesiredReplicas {
			sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
			serr := r.agent.ScaleDeployment(sctx, ref, rt.DesiredReplicas)
			scancel()
			if serr == nil {
				_ = r.svc.AppendEvent(ctx, dep.ID, "runtime.scaled", "reconciler corrected replica drift", map[string]any{"desired_replicas": rt.DesiredReplicas, "spec_replicas": st.SpecReplicas})
				r.record("replica_drift", nil, true)
			} else {
				r.record("replica_drift", serr, false)
			}
		}
		if !st.Exists {
			// The live workload disappeared: re-apply the immutable deployment
			// revision (idempotent server-side apply) and record the repair.
			aref, spec, host, berr := worker.BuildApplyRequest(ctx, r.cfg, r.svc, dep)
			if berr == nil {
				actx, acancel := context.WithTimeout(ctx, 20*time.Second)
				_, aerr := r.agent.ApplyDeployment(actx, agent.ApplyRequest{OperationID: "reconcile-" + dep.ID.String(), App: aref, Spec: spec, IngressHost: host, IngressClass: r.cfg.IngressClass})
				acancel()
				if aerr == nil {
					_ = r.svc.AppendEvent(ctx, dep.ID, "runtime.drift_repaired", "reconciler re-applied missing workload", map[string]any{"ingress_host": host})
					r.record("missing_workload", nil, true)
				} else {
					r.record("missing_workload", aerr, false)
				}
			}
			continue
		}
		observed, _ := json.Marshal(map[string]any{
			"exists": st.Exists, "ready": st.Ready, "failed": st.Failed, "desired_replicas": st.DesiredReplicas,
			"spec_replicas": st.SpecReplicas, "observed_replicas": st.ObservedReplicas, "ready_replicas": st.ReadyReplicas,
			"available_replicas": st.AvailableReplicas, "updated_replicas": st.UpdatedReplicas, "message": st.Message,
			"ingress_url": st.IngressURL, "metrics_available": st.MetricsAvailable, "metrics_message": st.MetricsMessage,
			"cpu_millicores": st.CPUMillicores, "memory_bytes": st.MemoryBytes, "observed_at_unix": st.ObservedAt.Unix(),
		})
		if err := r.svc.SetRuntimeObserved(ctx, rt.ApplicationID, rt.EnvironmentID, observed, &dep.ID); err != nil {
			r.logger.Debug("persist runtime observation failed", "error", err.Error())
		}
		if st.MetricsAvailable {
			if err := r.svc.RecordRuntimeSample(ctx, rt.ApplicationID, dep.ID, st.CPUMillicores, st.MemoryBytes, st.ReadyReplicas, rt.DesiredReplicas); err != nil {
				r.logger.Debug("record runtime sample failed", "error", err.Error())
			}
		}
		if st.Failed {
			r.record("runtime_failed_observed", nil, false)
		}
	}
}

func (r *Reconciler) cleanup(ctx context.Context) {
	stmts := []string{
		"DELETE FROM runtime_samples WHERE sampled_at < now() - interval '14 days'",
		"DELETE FROM outbox_events WHERE published_at IS NOT NULL AND published_at < now() - interval '7 days'",
		"DELETE FROM processed_messages WHERE processed_at < now() - interval '7 days'",
	}
	for _, q := range stmts {
		if _, err := r.pool.Exec(ctx, q); err != nil && !errors.Is(err, context.Canceled) {
			r.logger.Debug("retention cleanup failed", "error", err.Error())
			return
		}
	}
}

var _ = uuid.Nil
