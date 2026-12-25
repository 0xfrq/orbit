package observability

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics holds every Orbit Prometheus collector. Label values are restricted
// to bounded sets (routes, methods, status classes, result enums); never
// user IDs, deployment IDs, request IDs or raw URLs.
type Metrics struct {
	Registry *prometheus.Registry

	HTTPRequests      *prometheus.CounterVec
	HTTPDuration      *prometheus.HistogramVec
	HTTPInflight      prometheus.Gauge
	RateLimitRejected *prometheus.CounterVec
	RateLimitErrors   prometheus.Counter

	Deployments        *prometheus.CounterVec // result: requested|completed|failed|cancelled|rolled_back
	DeploymentDuration prometheus.Histogram
	ActiveDeployments  prometheus.Gauge

	Builds        *prometheus.CounterVec // result: succeeded|failed
	BuildDuration prometheus.Histogram

	WorkerJobs        *prometheus.CounterVec // job, result
	WorkerJobDuration *prometheus.HistogramVec
	WorkerErrors      *prometheus.CounterVec // job, error_code

	NATSRedeliveries prometheus.Counter
	OutboxPending    prometheus.Gauge
	OutboxPublish    *prometheus.CounterVec // result

	GRPCRequests *prometheus.CounterVec // method, code
	GRPCDuration *prometheus.HistogramVec

	Reconciliation       *prometheus.CounterVec // action, result
	ReconciliationErrors prometheus.Counter
}

// NewMetrics creates an isolated registry with all Orbit collectors registered.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	m := &Metrics{Registry: reg}

	m.HTTPRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_http_requests_total", Help: "Total HTTP requests by route, method and status code.",
	}, []string{"method", "route", "code"})
	m.HTTPDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "orbit_http_request_duration_seconds", Help: "HTTP request latency in seconds.", Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
	}, []string{"method", "route"})
	m.HTTPInflight = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "orbit_http_inflight_requests", Help: "HTTP requests currently being served.",
	})
	m.RateLimitRejected = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_rate_limit_rejected_total", Help: "Requests rejected by the distributed rate limiter.",
	}, []string{"category"})
	m.RateLimitErrors = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "orbit_rate_limit_backend_errors_total", Help: "Rate limiter backend failures.",
	})

	m.Deployments = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_deployments_total", Help: "Deployment lifecycle outcomes.",
	}, []string{"result"})
	m.DeploymentDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "orbit_deployment_duration_seconds", Help: "Time from deployment creation to a terminal successful state.",
		Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 1200},
	})
	m.ActiveDeployments = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "orbit_active_deployments", Help: "Deployments currently in a non-terminal pipeline state.",
	})

	m.Builds = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_builds_total", Help: "Image builds by result.",
	}, []string{"result"})
	m.BuildDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "orbit_build_duration_seconds", Help: "Container image build duration in seconds.",
		Buckets: []float64{2, 5, 10, 30, 60, 120, 300, 600},
	})

	m.WorkerJobs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_worker_jobs_processed_total", Help: "Worker jobs processed by job type and result.",
	}, []string{"job", "result"})
	m.WorkerJobDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "orbit_worker_job_duration_seconds", Help: "Worker job duration in seconds.",
		Buckets: []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 15, 60, 300},
	}, []string{"job"})
	m.WorkerErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_worker_processing_errors_total", Help: "Worker errors by job type and classified error code.",
	}, []string{"job", "error_code"})

	m.NATSRedeliveries = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "orbit_nats_redeliveries_total", Help: "JetStream messages delivered more than once (NumDelivered > 1).",
	})
	m.OutboxPending = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "orbit_outbox_pending_events", Help: "Outbox events not yet published.",
	})
	m.OutboxPublish = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_outbox_publish_total", Help: "Outbox publish attempts by result.",
	}, []string{"result"})

	m.GRPCRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_grpc_requests_total", Help: "gRPC requests by full method and status code.",
	}, []string{"method", "code"})
	m.GRPCDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "orbit_grpc_request_duration_seconds", Help: "gRPC request latency in seconds.",
		Buckets: []float64{0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 30},
	}, []string{"method"})

	m.Reconciliation = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "orbit_reconciliation_total", Help: "Reconciler actions by action and result.",
	}, []string{"action", "result"})
	m.ReconciliationErrors = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "orbit_reconciliation_errors_total", Help: "Reconciler loop errors.",
	})

	reg.MustRegister(
		m.HTTPRequests, m.HTTPDuration, m.HTTPInflight, m.RateLimitRejected, m.RateLimitErrors,
		m.Deployments, m.DeploymentDuration, m.ActiveDeployments,
		m.Builds, m.BuildDuration,
		m.WorkerJobs, m.WorkerJobDuration, m.WorkerErrors,
		m.NATSRedeliveries, m.OutboxPending, m.OutboxPublish,
		m.GRPCRequests, m.GRPCDuration,
		m.Reconciliation, m.ReconciliationErrors,
	)
	return m
}

// Handler returns the Prometheus scrape handler for this registry.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{Registry: m.Registry})
}

// statusClass reduces a status code to a bounded label (exact code for standard
// codes, "Other" otherwise) so metrics cardinality cannot grow unbounded.
func statusCode(code int) string {
	switch code {
	case 200, 201, 202, 204, 301, 304, 400, 401, 403, 404, 405, 408, 409, 410, 413, 415, 422, 429, 500, 502, 503, 504:
		return strconv.Itoa(code)
	default:
		if code >= 500 {
			return "5xx"
		}
		if code >= 400 {
			return "4xx"
		}
		return "other"
	}
}

// ObserveHTTP records one completed HTTP request.
func (m *Metrics) ObserveHTTP(method, route string, status int, d time.Duration) {
	if route == "" {
		route = "unmatched"
	}
	m.HTTPRequests.WithLabelValues(method, route, statusCode(status)).Inc()
	m.HTTPDuration.WithLabelValues(method, route).Observe(d.Seconds())
}
