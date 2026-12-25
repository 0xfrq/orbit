# Development Guide

## Prerequisites

- Go 1.27+ (module uses Go 1.27.5 toolchain directives)
- Node.js 24+ and npm (only for `web/`)
- PostgreSQL 16+, Redis, NATS server with JetStream (`-js`)
- For real pipeline execution: git, Docker, a registry, and a Kubernetes cluster (`kubectl` + kubeconfig) for the agent
- protoc + protoc-gen-go + protoc-gen-go-grpc only if you change `api/proto`

## Layout

```
api/proto/agent/v1/agent.proto   gRPC contract
api/openapi/openapi.yaml         HTTP API spec (OpenAPI 3.1)
cmd/                             binaries (orbit, orbit-api, orbit-worker, orbit-reconciler, orbit-agent, orbit-migrate)
gen/                             generated protobuf stubs (committed)
internal/platform/               shared infrastructure: apperr, httpx, observability, security, database, redis, nats, resilience, slug, naming, admin
internal/config/                 environment configuration + validation
internal/identity/               users, Argon2id, JWT, refresh sessions, auth HTTP
internal/authz/                  role/action permission matrix
internal/organizations|projects|applications|secrets|deployments/  domain services + HTTP
internal/events|outbox/          transactional outbox + publisher
internal/worker/                 deployment pipeline + JetStream consumer
internal/agent/                  runtime interface, K8s implementation, gRPC client/server
internal/runtime/                runtime status/metrics/scale/restart/logs API
internal/reconciler/             stale work, drift repair, samples cleanup
internal/cleaner/                runtime cleanup on delete
internal/server|bootstrap|presence/  wiring, middleware, dependency construction, heartbeats
migrations/                      embedded SQL migration(s)
web/                             React/TS console
deploy/                          Dockerfiles, compose, Prometheus, K8s manifests
```

## Local setup

1. `cp .env.example .env` and adjust credentials.
2. Start PostgreSQL, Redis, NATS JetStream (`nats-server -js`). Example: `docker run -d -p 4222:4222 nats:2-alpine -js`.
3. `go run ./cmd/orbit-migrate`.
4. Run components in separate shells: `go run ./cmd/orbit-api`, `go run ./cmd/orbit-worker`, optionally `go run ./cmd/orbit-reconciler` and `go run ./cmd/orbit-agent`.
5. `cd web && npm install && npm run dev` (Vite proxies `/api` to `http://localhost:8080`).

Health: `curl localhost:8080/healthz` and `/readyz`.

## Configuration

See `.env.example` and `internal/config/config.go`. Validation fails fast for malformed DSNs, key rings, limits, intervals and invalid production settings. In production the following must be set explicitly: JWT key ring + active kid, secret key ring + active version, agent token and TLS, cookie secure.

## Codegen

```bash
make proto
# Equivalent:
protoc --go_out=gen --go_opt=paths=source_relative \
       --go-grpc_out=gen --go-grpc_opt=paths=source_relative \
       api/proto/agent/v1/agent.proto
```

## Migrations

The single migration is embedded from `migrations/` and applied by `cmd/orbit-migrate` (`-down` available for dev only). For schema changes, prefer additive migrations (new files) rather than editing the initial migration once released; keep the embedded FS in sync.

## Testing

- `go test ./...` runs unit tests (state machine, crypto, JWT, password hashing, opaque tokens, naming, slug, resilience breaker/retry, HTTP pagination/validation/response helpers).
- `go test -race ./...` recommended before merging concurrency-touching code.
- `go vet ./...` and `gofmt -l cmd internal migrations`.
- Frontend: `cd web && npm run typecheck && npm run build`.
- Browser audit: with the API, PostgreSQL, Redis, NATS and worker running and the Vite dev server up, run `cd web` then `$env:ORBIT_WEB_URL='http://127.0.0.1:5173'; npm run ui:audit` (PowerShell). The script uses `playwright-core` with a local Edge or Chrome; set `ORBIT_BROWSER_PATH` if it is not in a standard location and `ORBIT_UI_SHOTS`/`ORBIT_UI_RESULTS` to choose output paths. See `docs/UI_VERIFICATION.md` for scope and known runtime-dependent gaps.

For end-to-end verification you need the full dependency set (Postgres, Redis, NATS, Docker, registry, Kubernetes). Point components at test instances; create a user, organization/project/application, connect a repository with a valid token, deploy and watch events/logs. Do not claim those paths verified unless actually run.

## Adding a domain feature checklist

1. Schema change + queries with tenant/org scoping.
2. Authorization action in `internal/authz` and checks in service methods.
3. HTTP handler with strict decoding, validation tags, pagination envelope, error mapping.
4. Audit entry for privileged mutations where appropriate.
5. Unit tests for pure logic; database-backed tests for isolation/idempotency where feasible.
6. OpenAPI update and docs/status update.

## Style & conventions

- Only structured logging via `log/slog` (no fmt logging in services).
- Context propagation and bounded timeouts for every external call.
- Errors: domain packages return typed `apperr` errors; never leak internals in API responses.
- No global mutable state; dependencies injected; configuration is immutable after load.
