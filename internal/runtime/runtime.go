// Package runtime exposes application runtime status, metrics, scaling,
// restart and SSE log streaming backed by the orbit-agent gRPC runtime. It
// never fabricates data when the agent or metrics API is unavailable.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/agent"
	"github.com/orbit-platform/orbit/internal/audit"
	"github.com/orbit-platform/orbit/internal/authz"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/deployments"
	"github.com/orbit-platform/orbit/internal/identity"
	"github.com/orbit-platform/orbit/internal/organizations"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/httpx"
	"github.com/orbit-platform/orbit/internal/worker"
)

// Agent is the runtime agent surface used by the runtime API.
type Agent interface {
	ApplyDeployment(ctx context.Context, req agent.ApplyRequest) (agent.ApplyResponse, error)
	GetDeploymentStatus(ctx context.Context, app agent.ApplicationRef) (agent.DeploymentStatus, error)
	ScaleDeployment(ctx context.Context, app agent.ApplicationRef, replicas int) error
	GetApplicationLogs(ctx context.Context, req agent.LogRequest) (agent.LogStream, error)
}

// Handler exposes runtime endpoints on a protected /api/v1 router.
type Handler struct {
	cfg    *config.Config
	pool   *pgxpool.Pool
	orgs   *organizations.Service
	deps   *deployments.Service
	agent  Agent
	logger *slog.Logger
}

func NewHandler(cfg *config.Config, pool *pgxpool.Pool, orgs *organizations.Service, deps *deployments.Service, ag Agent, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{cfg: cfg, pool: pool, orgs: orgs, deps: deps, agent: ag, logger: logger}
}

func (h *Handler) Mount(r chi.Router) {
	r.Get("/applications/{applicationID}/runtime", h.get)
	r.Get("/applications/{applicationID}/runtime/status", h.status)
	r.Get("/applications/{applicationID}/status", h.status)
	r.Get("/applications/{applicationID}/runtime/metrics", h.metrics)
	r.Get("/applications/{applicationID}/metrics", h.metrics)
	r.Post("/applications/{applicationID}/scale", h.scale)
	r.Post("/applications/{applicationID}/restart", h.restart)
	r.Get("/applications/{applicationID}/runtime/logs", h.logs)
	r.Get("/applications/{applicationID}/logs", h.logs)
}

func (h *Handler) authorize(ctx context.Context, appID, actorID uuid.UUID, action authz.Action) (uuid.UUID, error) {
	orgID, err := h.orgs.ProjectOrganizationByApplication(ctx, appID)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := h.orgs.Authorize(ctx, orgID, actorID, action); err != nil {
		return uuid.Nil, err
	}
	return orgID, nil
}

func envQuery(r *http.Request) (uuid.UUID, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("environment_id"))
	if raw == "" {
		return uuid.Nil, apperr.Invalid("environment_id", "is required")
	}
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, apperr.Invalid("environment_id", "must be a UUID")
	}
	return id, nil
}

func (h *Handler) ensureEnvironmentBelongsToApp(ctx context.Context, appID, envID uuid.UUID) error {
	var ok bool
	if err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM environments e JOIN applications a ON a.project_id = e.project_id WHERE e.id = $1 AND a.id = $2)`, envID, appID).Scan(&ok); err != nil {
		return apperr.Internal(err)
	}
	if !ok {
		return apperr.NotFound("environment")
	}
	return nil
}

func appRef(dc deployments.DeploymentContext) agent.ApplicationRef {
	return agent.ApplicationRef{
		OrganizationID: dc.OrganizationID, ProjectID: dc.ProjectID, EnvironmentID: dc.EnvironmentID,
		ApplicationID: dc.ApplicationID, ApplicationSlug: dc.ApplicationSlug, EnvironmentSlug: dc.EnvironmentSlug,
	}
}

func liveStatus(st agent.DeploymentStatus) map[string]any {
	pods := make([]map[string]any, 0, len(st.Pods))
	for _, p := range st.Pods {
		pods = append(pods, map[string]any{"name": p.Name, "phase": p.Phase, "ready": p.Ready, "restarts": p.Restarts,
			"metrics_available": p.MetricsAvailable, "cpu_millicores": p.CPUMillicores, "memory_bytes": p.MemoryBytes})
	}
	return map[string]any{
		"exists": st.Exists, "ready": st.Ready, "failed": st.Failed,
		"desired_replicas": st.DesiredReplicas, "spec_replicas": st.SpecReplicas, "observed_replicas": st.ObservedReplicas,
		"ready_replicas": st.ReadyReplicas, "available_replicas": st.AvailableReplicas, "updated_replicas": st.UpdatedReplicas,
		"message": st.Message, "conditions": st.Conditions, "ingress_url": st.IngressURL, "namespace": st.Namespace,
		"workload_name": st.WorkloadName, "metrics_available": st.MetricsAvailable, "metrics_message": st.MetricsMessage,
		"cpu_millicores": st.CPUMillicores, "memory_bytes": st.MemoryBytes, "pods": pods,
		"observed_at": st.ObservedAt.UTC().Format(time.RFC3339),
	}
}

type runtimeView struct {
	ApplicationID     uuid.UUID               `json:"application_id"`
	EnvironmentID     uuid.UUID               `json:"environment_id"`
	CurrentDeployment *deployments.Deployment `json:"current_deployment"`
	DesiredReplicas   int                     `json:"desired_replicas"`
	RuntimeStatus     json.RawMessage         `json:"runtime_status"`
	RuntimeUpdatedAt  *time.Time              `json:"runtime_updated_at,omitempty"`
	LiveStatus        map[string]any          `json:"live_status,omitempty"`
	LiveError         string                  `json:"live_error,omitempty"`
}

func (h *Handler) buildView(ctx context.Context, appID, envID uuid.UUID) (runtimeView, error) {
	v := runtimeView{ApplicationID: appID, EnvironmentID: envID, RuntimeStatus: json.RawMessage("{}")}
	snap, err := h.deps.GetRuntimeSnapshot(ctx, appID, envID)
	if err != nil {
		return v, err
	}
	if snap != nil {
		v.DesiredReplicas = snap.DesiredReplicas
		if len(snap.RuntimeStatus) > 0 {
			v.RuntimeStatus = snap.RuntimeStatus
		}
		v.RuntimeUpdatedAt = snap.RuntimeUpdatedAt
	}
	dep, err := h.deps.CurrentRunningDeployment(ctx, appID, envID)
	if err != nil {
		return v, err
	}
	v.CurrentDeployment = dep
	if dep != nil && v.DesiredReplicas == 0 {
		v.DesiredReplicas = 1
	}
	if dep != nil {
		if h.agent == nil {
			v.LiveError = "runtime agent is not configured"
		} else {
			dc, derr := h.deps.DeploymentContext(ctx, dep.ID)
			if derr != nil {
				return v, derr
			}
			qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			st, serr := h.agent.GetDeploymentStatus(qctx, appRef(dc))
			cancel()
			if serr != nil {
				v.LiveError = "runtime agent is unavailable"
				h.logger.Warn("runtime status query failed", "application_id", appID, "error", serr.Error())
			} else {
				v.LiveStatus = liveStatus(st)
			}
		}
	}
	return v, nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if _, err := h.authorize(r.Context(), appID, identity.MustUser(r.Context()).ID, authz.ApplicationsRead); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.ensureEnvironmentBelongsToApp(r.Context(), appID, envID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	v, err := h.buildView(r.Context(), appID, envID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, v)
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if _, err := h.authorize(r.Context(), appID, identity.MustUser(r.Context()).ID, authz.ApplicationsRead); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.ensureEnvironmentBelongsToApp(r.Context(), appID, envID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	dep, err := h.deps.CurrentRunningDeployment(r.Context(), appID, envID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if dep == nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"application_id": appID, "environment_id": envID, "available": false, "message": "no running deployment in this environment"})
		return
	}
	if h.agent == nil {
		httpx.Error(w, r, apperr.Unavailable("AGENT_UNAVAILABLE", "runtime agent is not configured"))
		return
	}
	dc, err := h.deps.DeploymentContext(r.Context(), dep.ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	qctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	st, serr := h.agent.GetDeploymentStatus(qctx, appRef(dc))
	cancel()
	if serr != nil {
		h.logger.Warn("runtime status query failed", "application_id", appID, "error", serr.Error())
		httpx.Error(w, r, apperr.Unavailable("AGENT_UNAVAILABLE", "runtime agent could not report status"))
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"application_id": appID, "environment_id": envID, "deployment_id": dep.ID, "available": true, "observed": liveStatus(st)})
}

type metricSample struct {
	SampledAt       time.Time `json:"sampled_at"`
	CPUMillicores   int64     `json:"cpu_millicores"`
	MemoryBytes     int64     `json:"memory_bytes"`
	ReadyReplicas   int       `json:"ready_replicas"`
	DesiredReplicas int       `json:"desired_replicas"`
}

func (h *Handler) metrics(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if _, err := h.authorize(r.Context(), appID, identity.MustUser(r.Context()).ID, authz.ApplicationsRead); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.ensureEnvironmentBelongsToApp(r.Context(), appID, envID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	hours := 24
	if raw := r.URL.Query().Get("hours"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 168 {
			httpx.Error(w, r, apperr.Invalid("hours", "must be an integer between 1 and 168"))
			return
		}
		hours = n
	}
	rows, err := h.pool.Query(r.Context(), `SELECT rs.sampled_at, rs.cpu_millicores, rs.memory_bytes, rs.ready_replicas, rs.desired_replicas
		FROM runtime_samples rs JOIN deployments d ON d.id = rs.deployment_id
		WHERE rs.application_id = $1 AND d.environment_id = $2 AND rs.sampled_at >= now() - ($3 * interval '1 hour')
		ORDER BY rs.sampled_at ASC LIMIT 2000`, appID, envID, hours)
	if err != nil {
		httpx.Error(w, r, apperr.Internal(err))
		return
	}
	defer rows.Close()
	samples := []metricSample{}
	for rows.Next() {
		var m metricSample
		if err := rows.Scan(&m.SampledAt, &m.CPUMillicores, &m.MemoryBytes, &m.ReadyReplicas, &m.DesiredReplicas); err != nil {
			httpx.Error(w, r, apperr.Internal(err))
			return
		}
		samples = append(samples, m)
	}
	if err := rows.Err(); err != nil {
		httpx.Error(w, r, apperr.Internal(err))
		return
	}
	available := len(samples) > 0
	msg := "runtime usage samples are collected from the Kubernetes metrics API"
	if !available {
		msg = "no runtime usage samples are available yet (requires a running workload and metrics-server)"
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"application_id": appID, "environment_id": envID, "hours": hours, "metrics_available": available, "message": msg, "samples": samples})
}

type envRequest struct {
	EnvironmentID string `json:"environment_id" validate:"required,uuid"`
}

func (h *Handler) scale(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req struct {
		EnvironmentID string `json:"environment_id" validate:"required,uuid"`
		Replicas      *int   `json:"replicas" validate:"required,min=0,max=50"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	envID, _ := uuid.Parse(req.EnvironmentID)
	actorID := identity.MustUser(r.Context()).ID
	orgID, err := h.authorize(r.Context(), appID, actorID, authz.RuntimeOperate)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.ensureEnvironmentBelongsToApp(r.Context(), appID, envID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if h.agent == nil {
		httpx.Error(w, r, apperr.Unavailable("AGENT_UNAVAILABLE", "runtime agent is not configured"))
		return
	}
	dep, err := h.deps.CurrentRunningDeployment(r.Context(), appID, envID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if dep == nil {
		httpx.Error(w, r, apperr.Conflict("NO_RUNNING_DEPLOYMENT", "application has no running deployment in this environment"))
		return
	}
	dc, err := h.deps.DeploymentContext(r.Context(), dep.ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	qctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	err = h.agent.ScaleDeployment(qctx, appRef(dc), *req.Replicas)
	cancel()
	if err != nil {
		httpx.Error(w, r, apperr.Unavailable("AGENT_UNAVAILABLE", "runtime agent could not scale the workload"))
		return
	}
	if err := h.deps.SetDesiredReplicas(r.Context(), appID, envID, *req.Replicas); err != nil {
		httpx.Error(w, r, err)
		return
	}
	_ = h.deps.AppendEvent(r.Context(), dep.ID, "runtime.scaled", "desired replicas set to "+strconv.Itoa(*req.Replicas), map[string]any{"desired_replicas": *req.Replicas})
	_ = audit.Record(r.Context(), h.pool, audit.Entry{OrganizationID: orgID, ActorID: &actorID, Action: "runtime.scaled", ResourceType: "application", ResourceID: &appID, Metadata: map[string]any{"environment_id": envID, "replicas": *req.Replicas}})
	httpx.JSON(w, http.StatusAccepted, map[string]any{"scaled": true, "application_id": appID, "environment_id": envID, "desired_replicas": *req.Replicas})
}

func (h *Handler) restart(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req envRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	envID, _ := uuid.Parse(req.EnvironmentID)
	actorID := identity.MustUser(r.Context()).ID
	orgID, err := h.authorize(r.Context(), appID, actorID, authz.RuntimeOperate)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if h.agent == nil {
		httpx.Error(w, r, apperr.Unavailable("AGENT_UNAVAILABLE", "runtime agent is not configured"))
		return
	}
	dep, err := h.deps.CurrentRunningDeployment(r.Context(), appID, envID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if dep == nil {
		httpx.Error(w, r, apperr.Conflict("NO_RUNNING_DEPLOYMENT", "application has no running deployment in this environment"))
		return
	}
	ref, spec, host, err := worker.BuildApplyRequest(r.Context(), h.cfg, h.deps, *dep)
	if err != nil {
		httpx.Error(w, r, apperr.Internal(err))
		return
	}
	spec.ReleaseID = uuid.NewString()
	qctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	resp, aerr := h.agent.ApplyDeployment(qctx, agent.ApplyRequest{OperationID: "restart-" + uuid.NewString(), App: ref, Spec: spec, IngressHost: host, IngressClass: h.cfg.IngressClass})
	cancel()
	if aerr != nil {
		httpx.Error(w, r, apperr.Unavailable("AGENT_UNAVAILABLE", "runtime agent could not restart the workload"))
		return
	}
	_ = h.deps.AppendEvent(r.Context(), dep.ID, "runtime.restarted", "rolling restart requested", map[string]any{"namespace": resp.Namespace})
	_ = audit.Record(r.Context(), h.pool, audit.Entry{OrganizationID: orgID, ActorID: &actorID, Action: "runtime.restarted", ResourceType: "application", ResourceID: &appID, Metadata: map[string]any{"environment_id": envID}})
	httpx.JSON(w, http.StatusAccepted, map[string]any{"restarted": true, "application_id": appID, "environment_id": envID, "namespace": resp.Namespace, "workload_name": resp.WorkloadName})
}

// logs streams application container logs as Server-Sent Events. Clients must
// authenticate with the Authorization header (use fetch streaming).
func (h *Handler) logs(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	envID, err := envQuery(r)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if _, err := h.authorize(r.Context(), appID, identity.MustUser(r.Context()).ID, authz.ApplicationsRead); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.ensureEnvironmentBelongsToApp(r.Context(), appID, envID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if h.agent == nil {
		httpx.Error(w, r, apperr.Unavailable("AGENT_UNAVAILABLE", "runtime agent is not configured"))
		return
	}
	dep, err := h.deps.CurrentRunningDeployment(r.Context(), appID, envID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if dep == nil {
		httpx.Error(w, r, apperr.Conflict("NO_RUNNING_DEPLOYMENT", "application has no running deployment in this environment"))
		return
	}
	dc, err := h.deps.DeploymentContext(r.Context(), dep.ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 || tail > 2000 {
		tail = 200
	}
	pod := strings.TrimSpace(r.URL.Query().Get("pod"))
	if len(pod) > 253 {
		httpx.Error(w, r, apperr.Invalid("pod", "must be at most 253 characters"))
		return
	}
	follow := r.URL.Query().Get("follow") == "1" || r.URL.Query().Get("follow") == "true"
	stream, err := h.agent.GetApplicationLogs(r.Context(), agent.LogRequest{App: appRef(dc), TailLines: tail, PodName: pod, Follow: follow && pod != ""})
	if err != nil {
		httpx.Error(w, r, apperr.Unavailable("AGENT_UNAVAILABLE", "runtime agent could not open logs"))
		return
	}
	defer stream.Close()
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.Error(w, r, apperr.Unavailable("STREAMING_UNSUPPORTED", "streaming is not supported by this connection"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	for {
		chunk, rerr := stream.Recv()
		if rerr != nil {
			if errors.Is(rerr, context.Canceled) || r.Context().Err() != nil {
				return
			}
			raw, _ := json.Marshal(map[string]any{"message": "log stream unavailable", "reason": "agent log stream ended"})
			_, _ = w.Write([]byte("event: unavailable\ndata: " + string(raw) + "\n\n"))
			flusher.Flush()
			return
		}
		raw, _ := json.Marshal(map[string]any{"pod_name": chunk.PodName, "message": chunk.Message, "timestamp_nanos": chunk.TimestampNanos})
		if _, werr := w.Write([]byte("event: log\ndata: " + string(raw) + "\n\n")); werr != nil {
			return
		}
		flusher.Flush()
	}
}

var _ = pgx.ErrNoRows
