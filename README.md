# Orbit

**Ship code. Stay in orbit.**

Orbit is a self-hosted, cloud-native Platform-as-a-Service: connect a Git repository, deploy an application to an isolated environment, and watch the real build → push → Kubernetes rollout pipeline from a dark-first web console or the `orbit` CLI.

It is built as a modular Go control plane plus purpose-built runtime components, with PostgreSQL, Redis, NATS JetStream, a Kubernetes agent over authenticated gRPC, and a React + TypeScript console.

## What is in this repository

| Path | Description |
| --- | --- |
| `cmd/orbit-api` | HTTP API (chi), auth, RBAC, rate limiting, SSE streams, outbox publisher, admin server |
| `cmd/orbit-worker` | JetStream durable consumer running the deployment pipeline (fetch, build, push, apply, readiness) |
| `cmd/orbit-reconciler` | Advisory-locked reconciler: stale deployments, runtime drift, metrics samples, housekeeping |
| `cmd/orbit-agent` | gRPC agent that applies environment-scoped workloads to Kubernetes (server-side apply) |
| `cmd/orbit-migrate` | Runs embedded schema migrations |
| `cmd/orbit` | Cobra-free, dependency-light `orbit` CLI for auth, deploy, logs, env, scale and restart |
| `internal/` | Domain packages: identity, authz, organizations, projects, applications, secrets, deployments, events, outbox, worker, agent, runtime, reconciler, cleaner, presence |
| `migrations/` | Single embedded PostgreSQL schema (up/down) |
| `api/proto/agent/v1/agent.proto`, `gen/` | gRPC contract and generated stubs for the agent |
| `api/openapi/openapi.yaml` | OpenAPI 3.1 description of the public HTTP API |
| `web/` | Orbit Console: React 18, TypeScript, Vite, Tailwind CSS 4, TanStack Query, React Router, React Hook Form + Zod, Recharts, shadcn/ui-style primitives |
| `deploy/` | Dockerfiles, docker-compose stack, Prometheus config, and raw Kubernetes manifests |
| `examples/` | Sample applications showing the deployment contract |
| `docs/` | Architecture, security, operations, development, decision records, `IMPLEMENTATION_STATUS.md`, `SMOKE_TEST.md` and `UI_VERIFICATION.md` |

## Architecture at a glance

```
            Browser (Orbit Console)                  orbit CLI
                     │                                   │
                     └───────────────┬───────────────────┘
                                     ▼
                              orbit-api (HTTP/JSON + SSE)
                     auth · RBAC · repos · apps · secrets · deployments · runtime API
                          │              │             │
                    PostgreSQL ◄────── Redis       NATS JetStream
                    (state, outbox)   (limits)     (durable work + DLQ)
                          │                             │
                          │ outbox publisher            ▼
                          │                     orbit-worker (durable consumer)
                          │                     git fetch → docker build → push → apply → readiness
                          ▼                             │
                    orbit-reconciler                    │ gRPC + bearer token + TLS (prod)
                    (stale work, drift, metrics)        ▼
                                                   orbit-agent ◄── Kubernetes API
                                                   namespaces orbit-<org8>-<env8>
```

Key guarantees:

- **Explicit deployment state machine**: `QUEUED → FETCHING_SOURCE → BUILDING → PUSHING_IMAGE → DEPLOYING → WAITING_FOR_READINESS → RUNNING` (rollback: `QUEUED → ROLLING_BACK → WAITING_FOR_READINESS → RUNNING`), with terminal `FAILED`, `CANCELLED`, `ROLLED_BACK` and cancellation `CANCELLING`. Illegal transitions are rejected in the database-backed store; statuses are never fabricated.
- **At-least-once delivery with idempotent effects**: a transactional outbox commits domain events with the state change; the publisher forwards them to JetStream; the worker resumes from persisted deployment state so redelivery continues instead of duplicating completed work.
- **One in-flight deployment per application + environment**, enforced with database constraints/locking, not in-process mutexes.
- **Multi-tenant isolation by construction**: every organization-scoped endpoint authorizes membership and role; runtime namespaces are per environment (`orbit-<org8>-<env8>`) and resource names derive from immutable IDs.
- **Secrets are write-only**: environment secrets and repository credentials are encrypted at rest with AES-256-GCM and context-bound AAD; no API response returns secret values.
- **Real runtime observation**: live status, pods, logs and metrics come from the agent; when the agent or metrics API is unavailable the API reports that explicitly instead of inventing data.

## Quick start

### With Docker Compose (requires Docker + Compose)

```bash
cp .env.example .env
# For local compose, set ORBIT_DATABASE_URL/REDIS/NATS to the compose service names.
docker compose -f deploy/docker-compose.yml up --build
```

- Console: http://localhost:5173 (proxied to the API container as configured)
- API: http://localhost:8080 (health endpoints `/healthz` and `/readyz`, API under `/api/v1/...`)
- Create the first account through the Register screen or `orbit register`.

> **Verification note:** Docker, kubectl and kind were not available in the environment where this snapshot was assembled, so the compose stack and Kubernetes manifests/agent have **not** been exercised end-to-end here. See `docs/IMPLEMENTATION_STATUS.md` for exactly what was and was not verified.

### Local development (no Docker required)

Prerequisites: Go 1.27+, Node 24+, PostgreSQL 16+, Redis, NATS with JetStream, and (for real deploys) Docker, a registry and a Kubernetes cluster with the agent deployed.

```bash
cp .env.example .env
# Apply the embedded schema
go run ./cmd/orbit-migrate
# Terminal 1: API + outbox publisher
go run ./cmd/orbit-api
# Terminal 2: worker
go run ./cmd/orbit-worker
# Terminal 3: reconciler (optional for basic deploys)
go run ./cmd/orbit-reconciler
# Terminal 4: Kubernetes agent (needs a kubeconfig)
go run ./cmd/orbit-agent
# Terminal 5: console
cd web && npm install && npm run dev
```

Without an agent configured, the control plane still runs; deploy attempts fail honestly with `AGENT_UNAVAILABLE`.

## Using the CLI

```bash
go build -o bin/orbit ./cmd/orbit

./bin/orbit register --email you@example.com --password 'correct horse battery staple' --name 'Ada Lovelace'
./bin/orbit login --email you@example.com --password 'correct horse battery staple'
./bin/orbit whoami
./bin/orbit projects
./bin/orbit init --organization <org-id> --project <project-id> --environment <env-id> --application <app-id>
./bin/orbit deploy --branch main
./bin/orbit deployments
./bin/orbit status --deployment <deployment-id>
./bin/orbit logs --deployment <deployment-id> --follow
./bin/orbit env list
printf 'DATABASE_URL=postgres://…' | ./bin/orbit env set DATABASE_URL=postgres://…
./bin/orbit env set-secret SESSION_KEY=…
./bin/orbit scale --replicas 3
./bin/orbit restart
./bin/orbit rollback
```

Every command accepts `--json` for machine-readable output, and `--api-url` (or `ORBIT_API_URL`) to target a different control plane. Credentials are stored in the OS user config directory under `orbit/credentials.json` (override with `ORBIT_CONFIG_DIR`); they are never written to the repository.

## Configuration

All configuration is environment-driven and validated at startup (`internal/config`). Development provides safe-ish defaults with warnings; `ORBIT_ENV=production` requires explicit secrets, key rings, agent token/TLS and cookie security. See `.env.example` for the full list with sane defaults.

Notable variables:

| Variable | Purpose |
| --- | --- |
| `ORBIT_DATABASE_URL` | PostgreSQL DSN |
| `ORBIT_REDIS_URL` | Redis URL for distributed rate limits |
| `ORBIT_NATS_URL` / `ORBIT_NATS_STREAM` | JetStream server and stream name |
| `ORBIT_JWT_KEYS` / `ORBIT_JWT_ACTIVE_KID` | HS256 signing key ring and active key id |
| `ORBIT_SECRET_KEYS` / `ORBIT_SECRET_ACTIVE_KEY` | AES-256-GCM key ring (`version:base64-32-bytes`) and active version |
| `ORBIT_AGENT_ADDR` / `ORBIT_AGENT_TOKEN` | Agent gRPC endpoint and shared bearer token |
| `ORBIT_AGENT_TLS_CERT/KEY/CA` | Agent TLS (required in production) |
| `ORBIT_BASE_DOMAIN` / `ORBIT_INGRESS_CLASS` | Ingress host suffix and class |
| `ORBIT_REGISTRY_URL` / `ORBIT_IMAGE_PREFIX` | Container registry for pushed images |
| `ORBIT_KUBECONFIG` | Kubeconfig used by `orbit-agent` |

## API overview

- **Auth**: `POST /api/v1/auth/register|login|refresh|logout`, `GET /auth/me`, `POST /auth/password`. Browsers use an HttpOnly refresh cookie; CLI clients send `X-Orbit-Client: cli` and receive refresh tokens in JSON.
- **Organizations / projects / environments / repositories / applications / variables**: standard REST resources with RBAC checks.
- **Deployments**: create (`Idempotency-Key` supported), list, get, cancel, rollback, events, logs, paginated lists; long-lived SSE at `/deployments/{id}/stream`.
- **Runtime**: overview, status, metrics samples, scale, restart and SSE container logs under `/applications/{id}/runtime...`.

The full contract lives in `api/openapi/openapi.yaml`.

## Testing and verification

Verified locally while building this snapshot:

- `gofmt`, `go vet ./...`, `go build ./...` and `go build ./cmd/...`
- `go test ./...` (unit tests for the deployment state machine, crypto/JWT/password/token primitives, naming, slugs, resilience and pagination/validation)
- `npm run build` and `npm run typecheck` for `web/` (Vite 6, React 18, TypeScript, Tailwind 4)
- **Live local smoke run** against PostgreSQL 16, Redis and NATS JetStream: migration applied, auth register/login/me, project + default environments, repository/application creation, variables/secrets (secret values never returned), deployment create + idempotent replay + in-flight conflict + cancel, events/list/runtime endpoints, cross-tenant 404 and unauthenticated 401; a real `orbit-worker` consumed outbox events via JetStream and settled a cancelled deployment to `CANCELLED` and a bad-repository deployment to `FAILED` with the actual git error. Details and the three bugs this surfaced (since fixed) are in `docs/SMOKE_TEST.md`.

**Not verified in that environment** (and therefore not claimed): Docker image builds, compose bring-up, real Kubernetes applies/status/metrics/log streaming through `orbit-agent`, kind-based rollouts, real container builds/pushes through the worker (Docker/kubectl/kind were unavailable). See `docs/IMPLEMENTATION_STATUS.md`.

## Documentation

- `docs/ARCHITECTURE.md`: components, data flow, state machine, consistency model
- `docs/SECURITY.md`: threat model, crypto, auth/session model, RBAC, secret handling, operations
- `docs/OPERATIONS.md`: deployment topologies, observability, alerting, backups, runbooks
- `docs/DEVELOPMENT.md`: local setup, repository layout, migrations, codegen, testing
- `docs/DECISIONS.md`: architecture decision records
- `docs/IMPLEMENTATION_STATUS.md`: honest implemented / verified / unverified / blocked matrix
- `docs/SMOKE_TEST.md`: record of the live local API/worker smoke test

## License

MIT. See `LICENSE`.
