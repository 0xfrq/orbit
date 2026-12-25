# Orbit Architecture

## Goals

1. **Production-oriented self-hosted PaaS**: one control plane to take a Git repository to a running Kubernetes workload with observable stages.
2. **No fake state**: every status, log line, metric and runtime field is produced by real work or reports unavailability explicitly.
3. **Consistency under failure**: at-least-once delivery with idempotent, database-serialized state transitions; resumable pipeline; graceful shutdown everywhere.
4. **Least privilege & tenant isolation**: organization membership and role on every resource; per-environment Kubernetes namespaces with restricted defaults.

## Components

### orbit-api

- HTTP server (chi) mounted under `/api/v1` plus `/healthz` and `/readyz`.
- Global middleware chain: request ID, CORS (configured console origin), security headers, structured request logging (slog), panic recovery, Prometheus metrics, body size limit (2 MiB), and Redis-backed rate limiting. Auth routes, general API and deployment-creating routes have separate per-minute limits; with Redis unavailable the limiter follows `ORBIT_RATE_LIMIT_FAIL_CLOSED` (default true).
- JWT bearer authentication middleware verifies HS256 tokens from the key ring (kid lookup), issuer/audience/expiry, then loads the acting user.
- Domain handlers: identity, organizations, projects/environments, applications/repositories, secrets/variables, deployments (JSON + SSE), runtime (JSON + SSE).
- **Outbox publisher** runs inside the API process: it polls committed `outbox_events` rows in order, publishes to NATS JetStream with a stable `Nats-Msg-Id` equal to the event id (idempotent publish/dedup), and marks them published. In production the API exits if NATS is unreachable; in development it logs and continues so reads remain usable.
- **Presence**: periodic worker heartbeats are written to `worker_heartbeats` for API, outbox, worker, reconciler and agent processes.
- Separate admin listener (`ORBIT_METRICS_ADDR`, loopback by default) exposes `/metrics`, `/healthz`, `/readyz` optionally protected by `ORBIT_METRICS_TOKEN`.

### orbit-worker

- Connects to NATS JetStream and creates a durable pull/push consumer (`orbit-worker`) on deployment requested + cancelled subjects; bounded concurrency and max deliveries; failures beyond business errors go to JetStream redelivery and eventually the configured DLQ subject.
- On each message it loads the persisted deployment row and drives the pipeline from its current status:
  1. `QUEUED` → next state (`FETCHING_SOURCE`, or `ROLLING_BACK` for rollbacks, `DEPLOYING` for restarts).
  2. **Fetch source**: validates repository identifier/branch/commit (no shell interpolation; token passed via git environment/credential config, never argv), resolves commit SHA, clones/fetches into a per-attempt workspace.
  3. **Build**: runs the Docker build using the application's build configuration (bounded time via context).
  4. **Push image**: pushes the immutable tag `<app12hex>-<commit12>`, then records the registry-returned digest (`sha256:…`) via `RecordImage`.
  5. **Apply runtime**: builds an `agent.ApplyRequest` (reference IDs, runtime spec, environment variables, decrypted secrets snapshot only in memory, release id) and calls the agent over gRPC; records sanitized desired state (no secret values).
  6. **Readiness**: polls `GetDeploymentStatus` until ready/failed/timeout; honors cancellation at every stage boundary and during waits; settles `RUNNING`/`FAILED`/`CANCELLED` with events and logs.
- Splits **business failures** (invalid source, build error, agent rejected spec → terminal `FAILED` with reason) from **infrastructure failures** (context/transport → return error for redelivery/resume). State is persisted between stages so a redelivered message resumes rather than repeating completed side effects; side effects such as push are idempotent by immutable tag/digest.

### orbit-reconciler

- Single-active via PostgreSQL advisory lock (`pg_try_advisory_lock`), released on shutdown.
- **Stale deployments**: non-settled deployments with an expired heartbeat become `CANCELLED` (if cancellation was requested or status `CANCELLING`) or `FAILED` with `STALE_DEPLOYMENT`, with events.
- **Runtime drift**: for running workloads, compares desired state with the agent's report; if the workload is missing it re-applies the spec via the agent (event `runtime.drift_repaired`); replica mismatch is scaled back to desired replicas.
- Records runtime status snapshots and `runtime_samples` (CPU millicores, memory bytes, ready/desired replicas) **only when the agent reports metrics available** (Kubernetes metrics API). Prunes old samples, published outbox rows and processed message markers.

### orbit-agent

- gRPC service `orbit.agent.v1.DeploymentAgent` implementing: `ApplyDeployment`, `RollbackDeployment`, `GetDeploymentStatus`, `ScaleDeployment`, `DeleteApplication`, `StreamDeploymentEvents`, `GetApplicationLogs`.
- Auth: bearer token compared in constant time; production refuses plaintext (TLS cert/key required from `ORBIT_AGENT_TLS_CERT/KEY`, optional client CA).
- Kubernetes adapter uses dynamic client + server-side apply (field manager `orbit-agent`, force) with deterministic names:
  - Namespace `orbit-<org8>-<env8>`, labels: `app.kubernetes.io/managed-by=orbit`, org/project/environment/application IDs, Pod Security labels restricted.
  - ResourceQuota per namespace, ConfigMap (<workload>-config), Secret (<workload>-env) built from the request spec (secrets are sent over the authenticated channel and never logged).
  - Deployment/Service/Ingress/NetworkPolicy for `app-<app12hex>`; ingress host `<app20>-<env14>-<app8>.<baseDomain>`; service account with no automounted token.
  - Status: reads Deployment conditions (Available/Progressing), observed generation, pod list, and metrics-server usage; reports explicit `metrics_available=false` and message when metrics are missing.
  - Logs: pod log streaming with timestamps/follow for runtime log SSE.
- Cleanup: `DeleteApplication` checks ownership labels before deleting resources; used when deleting applications/projects.

### orbit CLI

- Talks only to the public API. Stores credentials in the OS user config dir with 0600; access token refreshed on 401 via `/api/v1/auth/refresh` with `X-Orbit-Client: cli`.
- Maintains a per-directory `.orbit.json` context (project, environment, application, org, API URL) written by `orbit init`.
- Commands: `login`, `register`, `logout`, `whoami`, `projects`, `init`, `deploy`, `deployments`, `rollback`, `status`, `logs` (deployment logs or SSE follow; runtime logs when app/env context is given), `env list|set|set-secret|unset`, `scale`, `restart`, `version`. All support `--json`.

### Orbit Console (web)

- React 18 + TypeScript + Vite + Tailwind CSS 4 + TanStack Query + React Router + React Hook Form + Zod + Recharts, dark-first Orbit branding, local shadcn/ui-style primitives.
- Auth flow: access token kept in memory only; on load it calls `/auth/refresh` (cookie + CSRF header) and `/auth/me`; on 401 it refreshes once and retries. SSE is consumed with `fetch` streaming so the bearer header can be sent.
- Screens: login/register; projects list + create; project detail (environments, applications, repositories + connect repository with optional write-only token); environment variables/secrets management; application detail with live runtime status, scale/restart, metrics charts from recorded samples, deployment history, deploy dialog, rollback, cancel, live deployment logs/events modal and live runtime container logs modal.

## Data model (PostgreSQL)

Single embedded migration `migrations/0001_initial_schema.up.sql`. Core tables: `users`, `organizations`, `organization_members`, `refresh_tokens`/`sessions`, `projects`, `environments`, `repositories`, `applications`, `environment_variables`, `environment_secrets`, `deployments`, `deployment_events`, `deployment_logs`, `deployment_attempts`, `outbox_events`, `processed_messages`, `application_runtimes`, `runtime_samples`, `worker_heartbeats`, `audit_log`. Constraints enforce one in-flight deployment per (application, environment) and idempotency records.

## Deployment state machine

```
QUEUED ──► FETCHING_SOURCE ──► BUILDING ──► PUSHING_IMAGE ──► DEPLOYING ──► WAITING_FOR_READINESS ──► RUNNING
  │             │                 │              │               │                    │
  │             └─────────────────┴──────────────┴───────────────┴────────────────────┴──► FAILED
  ├──► ROLLING_BACK ──► WAITING_FOR_READINESS
  ├──► DEPLOYING (restart)
  ├──► CANCELLING ──► CANCELLED | FAILED
  └──► FAILED
RUNNING ──► ROLLED_BACK (when a later rollback supersedes it)
```

- `FAILED`, `CANCELLED`, `ROLLED_BACK` are terminal.
- `Settled()` = RUNNING, FAILED, CANCELLED, ROLLED_BACK.
- The allow-list is in `internal/deployments/state.go` and every durable transition uses conditional updates (`expected from status`) inside transactions.
- Rollbacks create a new deployment of kind `rollback` targeting a prior RUNNING release (default: previous running release), preserving immutable image digest and configuration.

## Consistency & delivery

- Domain change + outbox row are committed in one PostgreSQL transaction.
- Outbox publisher publishes in batches with bounded retry/backoff; JetStream dedup id uses event id.
- Worker processes a message, persists each stage and side effect; duplicates are safe because the state machine settles idempotently and image tags are commit-addressed but deploy by digest.
- Per-application/environment concurrency is serialized by database constraints and reservation records, avoiding duplicate in-flight pipelines even across workers.
- Graceful shutdown: API/http server, NATS consumer, worker, reconciler lock and agent gRPC all stop on SIGINT/SIGTERM with a bounded timeout (`ORBIT_SHUTDOWN_TIMEOUT`).

## Failure semantics

- Business failures inside the pipeline produce terminal `FAILED` with a machine code and human message plus events/logs; they are acknowledged (not infinitely redelivered).
- Transport/context/infrastructure errors are returned for JetStream redelivery; after `ORBIT_WORKER_MAX_DELIVER` the message is routed to the DLQ subject.
- Stuck workers are recovered by the reconciler based on heartbeats and age.
- Missing agent/metrics produce explicit unavailable errors or `live_error` / `metrics_available=false`; nothing is synthesized.
