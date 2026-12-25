# Orbit Operations Guide

## Topology

Run the following components with the same configuration reference:

| Component | Replicas | Notes |
| --- | --- | --- |
| `orbit-api` | 1..N behind a load balancer | Stateless HTTP + SSE; each instance runs the outbox publisher. Rows are claimed atomically with `SELECT ... FOR UPDATE SKIP LOCKED`, and each instance records a presence heartbeat. |
| `orbit-worker` | 1..N | JetStream durable consumers distribute messages; database constraints prevent concurrent pipelines for the same app+environment. Requires Docker daemon, git and registry access; workspace disk. |
| `orbit-reconciler` | 1 active (+standby) | Elected with PostgreSQL advisory lock; standby idle. |
| `orbit-agent` | 1 per Kubernetes cluster | Needs kubeconfig with permissions to manage namespaces, deployments, services, ingresses, configmaps, secrets, networkpolicies, resourcequotas, serviceaccounts, and read pods/logs/metrics. |
| `orbit-console` | 1..N static | Build output of `web/` served by any static host/CDN/proxy. |
| PostgreSQL 16+ | HA as needed | Source of truth. |
| Redis | 1..N | Rate limiting; degradation configurable. |
| NATS JetStream | cluster for HA | Stream `ORBIT_DEPLOYMENTS` with subjects `orbit.deployments.requested`, `orbit.deployments.cancelled`; DLQ subject configurable. |

### Required external capabilities for full functionality

1. **Container registry** reachable from worker and cluster (and the agent's kubelet nodes), credentials configured for Docker login on worker hosts. `ORBIT_REGISTRY_URL`, `ORBIT_IMAGE_PREFIX`.
2. **Ingress controller** matching `ORBIT_INGRESS_CLASS` and DNS wildcard `*.<ORBIT_BASE_DOMAIN>` pointing to it.
3. **metrics-server** (or compatible metrics API) in the cluster for live CPU/memory; otherwise status reports `metrics_available=false` and no samples are stored.
4. **Docker daemon** on worker hosts with permission to build/push; base images pulled.

## Startup order

1. PostgreSQL reachable, run `orbit-migrate` (applies embedded migration; idempotent tracking).
2. Redis (recommended; fail-closed limiter otherwise).
3. NATS JetStream.
4. `orbit-api` (exits in production if NATS unavailable).
5. `orbit-worker`, `orbit-reconciler`.
6. `orbit-agent` with TLS + token.
7. Console.

## Health checks

- API: `GET /healthz` (liveness), `GET /readyz` (DB ping).
- Admin listener `ORBIT_METRICS_ADDR` (default `127.0.0.1:9090`): `/healthz`, `/readyz`, `/metrics` (Prometheus). Protect with `ORBIT_METRICS_TOKEN` if exposed.
- Process presence: `worker_heartbeats` table updated periodically by API/outbox/worker/reconciler/agent.
- Agent gRPC liveness: TCP/TLS readiness on `ORBIT_AGENT_LISTEN_ADDR`; call `GetDeploymentStatus` for a known app as a synthetic check.

## Metrics & alert ideas

Prometheus metrics include HTTP request counts/latencies, deployment state transitions and pipeline outcomes, worker processing, outbox publish, reconciler sweeps, agent RPC metrics, rate limiter decisions. Suggested alerts:

- API 5xx rate or p99 latency high.
- Outbox oldest unpublished age > 60s or backlog growing.
- Deployments stuck in non-settled state > `ORBIT_STALE_DEPLOYMENT_AFTER` (reconciler handles but alert on counts).
- Worker redelivery/DLQ messages > 0.
- Agent RPC failures or reconciliation drift repairs repeating.
- `worker_heartbeats` missing for any component.

## Logging

Structured JSON logs via `log/slog`. Secrets, tokens, passwords and decrypted snapshots are never logged; authorization headers are not logged. Request logs include request ID for correlation. Ship stdout/stderr to your log system.

## Backups & DR

- Back up PostgreSQL regularly (all durable state, outbox and deployment history live there). PITR recommended.
- NATS JetStream stores only transient work; if lost while deployments are QUEUED, re-publish pending outbox rows or requeue from DB (unsupported manual step; reconciler will fail stale work after threshold). Backing up JetStream stream state also works.
- Registry images are immutable by digest; preserve them for rollback.
- Restoring DB to a point-in-time may require reconciling runtime against records (reconciler repairs drift/scales; running deployments remain in cluster).

## Runbooks

### A deployment is stuck (non-settled)

1. Inspect `GET /api/v1/deployments/{id}` events/logs and worker logs.
2. Check NATS consumer pending/redeliveries and `outbox_events` publish state.
3. Check worker presence/heartbeat; after `ORBIT_STALE_DEPLOYMENT_AFTER` the reconciler marks it FAILED/CANCELLED. For immediate resolution qualify legitimate failure reason.
4. Cancel via UI/CLI/API; worker checks cancellation at stage boundaries and during readiness; reconciler finalizes stale cancellations.

### Agent unavailable

API returns `AGENT_UNAVAILABLE`; runtime `live_error` explains. Verify agent TLS cert/key/CA, `ORBIT_AGENT_TOKEN` match, service DNS/firewall.

### Worker build cannot pull private repo

Ensure the application repository belongs to the organization, credential token stored (encrypted) and valid; check worker can reach Git provider and has `git` installed (or `ORBIT_GIT_BIN`).

### Registry push fails

Check `ORBIT_REGISTRY_URL`, `ORBIT_REGISTRY_INSECURE`, worker docker login state, image prefix permissions, disk space.

### Database migration control

`orbit-migrate` applies up migration by default. `-down` is intended for development only (drops objects). Per migration tracking is stored in the schema migrations table; do not edit applied migrations.

## Scaling notes

- Worker concurrency: `ORBIT_WORKER_CONCURRENCY` and replica count; builds are CPU/disk heavy.
- API replicas share Redis rate-limits and DB; outbox publisher uses row claiming. SSE connections are long-lived: set proxy read timeouts/timeouts accordingly.
- Reconciler runs single-active; adding replicas is safe for failover.

## Graceful shutdown

All processes handle SIGINT/SIGTERM, stop accepting work, drain HTTP, flush/metrics and close connections up to `ORBIT_SHUTDOWN_TIMEOUT` (default 15s). Agent stops gRPC with a timeout.
