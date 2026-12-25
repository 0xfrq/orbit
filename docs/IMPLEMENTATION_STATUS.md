# Implementation Status

_Last updated: 2026-12-25 (build, local smoke, and browser UI audit snapshot)._

Companion records: `docs/SMOKE_TEST.md` (API, outbox, worker) and `docs/UI_VERIFICATION.md` (browser click-through).

This file is the honest record of what exists, what was verified in the build environment, and what remains unverified or blocked. Nothing here should be read as “tested” unless listed under **Verified**.

## Environment facts during this build

- OS: Windows, workspace `D:\orbit`.
- Go 1.27.5, Node.js v24.22.0, npm 12.2.2, git 2.56.0 available.
- Microsoft Edge and `playwright-core` (web devDependency) were used locally for the console browser audit on the Vite dev server (port 5174, proxying to the API on 8080).
- PostgreSQL 16.16, Redis 8.12.2 and NATS 2.15.4 binaries under `D:\tools` **were started locally** for a live API + worker smoke test (ports 55433/56379/54222): see `docs/SMOKE_TEST.md`.
- **Docker, kubectl, kind and Helm are not installed** on PATH → container builds/compose, Kubernetes agent behavior and cluster rollouts could not be executed here.

## Verified (commands run successfully)

| Area | Verification |
| --- | --- |
| Go formatting | `gofmt -l cmd internal migrations` → clean |
| Go build (all packages/binaries) | `go build ./...`, `go build ./cmd/...` → success; includes `orbit`, `orbit-api`, `orbit-worker`, `orbit-reconciler`, `orbit-agent`, `orbit-migrate` |
| Go static analysis | `go vet ./...` → clean |
| Go unit tests | `go test ./...` → passes (8 packages contain tests; the remaining packages have no test files, see below) |
| Console build | `cd web && npm install` then `npm run build` → Vite production build succeeds (`dist/`) |
| Console typecheck | `npm run typecheck` (tsc strict on `src/main.tsx` graph) → no errors |
| Browser UI audit | `npm run ui:audit` (`web/e2e/ui-audit.mjs`, headless Edge via `playwright-core`) against live API/PostgreSQL/Redis/NATS/worker: 43 checks passed, 0 page errors; auth, projects, repositories, environments, applications, variables/secrets, deploy queue, live deployment SSE logs/events, error states, mobile 375 px layout, no overflow and 44 px targets verified. Runtime-dependent controls were not reachable (see below and `docs/UI_VERIFICATION.md`) |
| Live API smoke (PostgreSQL 16 + Redis + NATS JetStream) | migration applied; register/login/me, project+3 environments, repository, application, variables/secrets (secret not leaked), deployment create, idempotency replay, 409 second in-flight, cancel, events, list, runtime overview, cross-tenant 404, unauth 401: see `docs/SMOKE_TEST.md` |
| Live outbox → JetStream → worker | `orbit-worker` consumed via JetStream: cancelled deployment settled `CANCELLED` with events; a second deployment ran real `git ls-remote` failure and settled `FAILED` with real reason: see `docs/SMOKE_TEST.md` |

### Unit test coverage that actually runs

- `internal/deployments`: status validity/settled classification, complete transition allow-list (allowed & denied transitions, terminal states, initial stage per deployment kind).
- `internal/platform/security`: AES-256-GCM roundtrip, AAD binding, tamper detection, unknown key version, key rotation; key ring parsing/validation; Argon2id hash/verify, wrong-password errors, malformed hashes, rehash detection; opaque token generation/hash; JWT issue/verify, tamper rejection, expiry, wrong audience, old-key acceptance after rotation, issuer/TTL/key validation; `alg=none`/HS512 rejection.
- `internal/platform/naming`: deterministic namespace/application names, ingress host bounds and suffixes, image repo/tag, ownership labels.
- `internal/platform/slug`: slug normalization, length bounds, random suffixes.
- `internal/platform/resilience`: circuit breaker open/half-open/close lifecycle, single probe, doubled open duration on failed probe; bounded retry with backoff, permanent error short-circuit, max-attempt bound, context cancellation.
- `internal/platform/httpx`: cursor encode/decode, page parameter validation, list response pagination/empty slice, validation field errors and JSON envelope.
- `internal/config`: development defaults and key-ring loading, invalid environment/duration/limit rejection, production secret requirement, explicit key rings.
- `internal/platform/database`: embedded forward/down migration discovery.

## Implemented (code + build verified; smoke-tested where noted)

### Backend domain & HTTP API

- Identity: Argon2id registration/login, HS256 JWT access tokens with key ring, rotating refresh tokens with family reuse detection, cookie/CSRF flow for browsers and CLI JSON token mode, `/auth/me`, change password.
- Organizations & RBAC: organizations, members (invite/list/update/remove), roles owner/admin/developer/viewer, action matrix in `internal/authz`.
- Projects/environments, repositories and applications: CRUD endpoints, default environments (production/staging/development), repository connection with optional encrypted credential (write-only), application build/runtime configuration.
- Environment variables & secrets: list metadata, PUT variables/secrets, DELETE entry; AES-256-GCM at rest with AAD; snapshots carried into deployments; values never returned by API.
- Deployments: creation with `Idempotency-Key`, pagination, get, cancel, rollback (new deployment kind rollback targeting prior RUNNING release), events, logs, live SSE stream (`/deployments/{id}/stream`); one in-flight deployment per app+environment enforced in DB; outbox event enqueue in the same transaction.
- Runtime API: overview, status, metrics samples, scale, restart, SSE runtime logs; explicit `AGENT_UNAVAILABLE`/unavailable metadata rather than fabricated data.
- Outbox publisher (API process): ordered batch publish to JetStream with stable message id; NATS optional in dev, mandatory in production.
- Worker: JetStream durable consumer, resumable pipeline (fetch via git with token env/credential helper, docker build, push, digest inspect, agent apply, readiness polling), cancellation checks, business failure vs redelivery classification, attempts, events and logs.
- Reconciler: advisory lock, stale deployment settlement, runtime drift re-apply/scale, metrics sample recording only when metrics available, cleanup of old samples/outbox/processed markers.
- Agent: gRPC server/client, bearer token auth in metadata, TLS requirements in production, interceptors; Kubernetes adapter with server-side apply (namespace PSS labels, quota, SA without token, ConfigMap/Secret, Deployment/Service/Ingress/NetworkPolicy), pod/condition status, metrics-server usage, pod logs streaming, ownership-checked delete.
- Graceful shutdown and presence heartbeats in component commands; Prometheus metrics and admin listener.

### CLI (`cmd/orbit`)

Built and type-checked by compiler (no CLI unit tests, no live API run verified): login/register/logout/whoami, projects, init (`.orbit.json`), deploy (idempotency key), deployments, rollback, status, logs (deployment logs + SSE follow + runtime logs), env list/set/set-secret/unset, scale, restart, `--json`, token refresh on 401, credentials in OS config dir.

### Frontend (`web/`)

Builds, typechecks and passes the local browser audit (`npm run ui:audit`; see `docs/UI_VERIFICATION.md`). Implements: login/register (RHF+Zod), auth bootstrap via cookie refresh + CSRF, projects list/create, project detail (environments, applications, repositories, connect repository, add environment), environment variables/secrets management, application workspace with live runtime status (polled), scale/restart, Recharts CPU/memory charts from metrics samples (empty-state message when unavailable), deployments table with status pills, deploy dialog, rollback, cancel, queued deployment live logs + lifecycle events modal (SSE via fetch streaming), runtime container log modal. Dark-first Orbit branding; only real API calls; error/unavailable states shown. The browser audit verified the flows listed in `docs/UI_VERIFICATION.md`; runtime actions that require a `RUNNING` release (scale, restart, rollback, runtime logs, cancel, charts) remain unexercised in a browser.

### Infra & docs artifacts in repo

- `api/openapi/openapi.yaml` (OpenAPI 3.1, core routes).
- `deploy/docker/` Dockerfiles (api, worker, reconciler, agent, web/nginx), `deploy/docker-compose.yml`, Prometheus config, Kubernetes manifests, `Makefile`, `.env.example`, GitHub Actions CI workflow, examples.

## NOT verified (blockers / gaps)

1. **Docker & Compose**: Docker not installed; no image was built locally, no compose stack started. Compose/Dockerfiles are best-effort, not execution-verified.
2. **Kubernetes agent behavior**: kubectl/kind/cluster unavailable; server-side apply, namespace PSS enforcement, ingress/network policy/quota effects, metrics-server integration, pod log streaming, scale/restart/delete were not executed against a real cluster or envtest.
3. **Worker container execution**: `docker build`/`docker push`/`git`-based fetch against real repositories with private credentials were not run here (no Docker daemon).
4. **Database-backed automated tests in the repository**: a live manual smoke run passed (see above and `docs/SMOKE_TEST.md`), but the repo does not yet contain automated DB-backed Go integration tests for CRUD, IDOR, idempotency, outbox/JetStream or worker resume. Reconciler and runtime APIs were not exercised live. Add these as CI integration tests with service containers.
5. **CLI end-to-end**: compiled but not exercised against a running API server (the smoke test used HTTP directly).
6. **Browser UI with a running workload**: the local browser audit passed for all flows reachable without a runtime (see `docs/UI_VERIFICATION.md`). Scale, restart, rollback, cancel deployment, runtime container logs and Recharts charts were not exercised because no `RUNNING` deployment can be produced without Docker, a registry and a Kubernetes agent. The production bundle served by nginx was not clicked through; the audit used the Vite dev server.
7. **Go race detector**: `go test -race ./...` not run in this environment (optional follow-up).
8. **Rate limiting / Redis fail-closed behavior**: the live smoke ran with Redis up; fail-closed behavior and limiter thresholds were not tested.

### Bugs found by verification (fixed)
- Live smoke: `config.Load` validated before loading key rings → every service failed to start. Fixed + unit tests.
- Live smoke: embedded migrations included duplicate/legacy SQL and loader used `./name` paths rejected by `embed.FS`. Fixed + unit test.
- Live smoke: `applications.Service.Create` dereferenced optional `Build` pointer before nil check (panic → HTTP 500). Fixed.
- Browser audit: `Input`, `Textarea` and `Select` lacked `forwardRef`, breaking react-hook-form refs. Fixed.
- Browser audit: missing favicon caused a 404 request on every page. Added `web/public/favicon.svg` and linked it from `web/index.html`.
- Browser audit: refresh after reload returned HTTP 500 because `refresh_sessions.replaced_by` was missing from the embedded forward schema. Added the column, removed the stale legacy schema draft, and patched the local dev database.
- Browser audit: mobile brand link and application back link were below the 44 px target minimum. Fixed and enforced by the audit script.

## Known design limitations / follow-ups

- Secret key rotation exists at primitive level; automated re-encryption of historical rows is not implemented.
- Helm chart is not included (raw Kubernetes manifests provided); operators may adapt. See deploy/k8s.
- S3 configuration exists in config but is not used by a storage pipeline in this snapshot.
- Web SSE streaming uses fetch (correct for bearer auth); behind some proxies buffering must be disabled (X-Accel-Buffering handled server-side).
- No MFA/OIDC/SSO; no email delivery for invites/password reset (invite creates membership; no email sent).
- Docker image build uses local Docker daemon on worker hosts; no rootless/remote buildkit yet.
- Reconciler drift repair re-applies from stored snapshot; image pull secret / private registry credentials for Kubernetes workloads are not configured automatically.
- Agent metrics/status depend on metrics-server; without it UI shows unavailable as designed.
- The first design considered Cobra for the CLI; it was implemented with stdlib `flag` instead to avoid adding a dependency.

## Next verification steps (recommended order)

1. Automate the already-manually-passed smoke flow (see `docs/SMOKE_TEST.md`) as Go integration tests with Postgres/Redis/NATS service containers, including tenant isolation (IDOR), idempotency, worker resume/cancellation and reconciler behavior.
2. Provision Docker + registry + Kubernetes (kind) + agent; run a full deploy of an example app; verify states, events, logs, rollout, runtime status/metrics, scale, restart, rollback, delete cleanup. Then extend the browser audit to exercise the runtime controls and charts against a `RUNNING` release.
3. Build/push Docker images and run the compose stack, including a click-through of the production console bundle served by nginx; run the reconciler live; test the CLI against the API.
4. Add CI integration jobs with services (postgres, redis, nats) and race tests.
