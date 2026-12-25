# Local smoke test record (2026-12-25)

This records a real local run of the control plane and worker using the tooling on D:.

## Environment

- PostgreSQL 16.16: cluster initialised at `D:\orbit\.tmp\pgdata`, port 55433, database `postgres` (user `orbit`, trust auth; local test only).
- Redis 8.12.2: port 56379.
- NATS 2.15.4 with JetStream: port 54222.
- `orbit-migrate`: applied migration `0001_initial_schema` (1 migration).
- `orbit-api`: built binary run on 127.0.0.1:58081 with development defaults (warnings logged for dev JWT/secret keys and agent token).
- `orbit-worker`: built binary run with the same DB/NATS config and unreachable dummy agent address 127.0.0.1:59443.

## API flow verified (PowerShell smoke script against the live server)

1. `POST /api/v1/auth/register` → 201, access token + personal organization.
2. `GET /api/v1/auth/me` → profile with 1 organization.
3. `POST /api/v1/auth/login` → new access token.
4. `POST /api/v1/projects` → project created with 3 environments (production/staging/development).
5. `POST /api/v1/organizations/{org}/repositories` → repository connected (credential_configured=false).
6. `POST /api/v1/projects/{id}/applications` → application created (`smoke-app`).
7. `PUT /api/v1/environments/{id}/variables` → variable `APP_MESSAGE` and secret `SESSION_KEY` stored.
8. `GET /api/v1/environments/{id}/variables` → metadata only; raw response did **not** contain the secret value.
9. `POST /api/v1/applications/{id}/deployments` with `Idempotency-Key` → 201 `QUEUED`, release #1.
10. Same request + same `Idempotency-Key` → returned the same deployment id (replay).
11. Second in-flight deployment with a new key → HTTP 409 (database-backed single in-flight guard).
12. `POST /api/v1/deployments/{id}/cancel` → status remains `QUEUED` with `cancel_requested_at` set.
13. `GET /api/v1/deployments/{id}/events` → `deployment.requested`, `deployment.cancel_requested` (+ later worker events).
14. `GET /api/v1/applications/{id}/deployments?environment_id=...` → 1 item.
15. `GET /api/v1/applications/{id}/runtime?environment_id=...` → runtime view (no running deployment; `live_error` empty with current_deployment nil).
16. Second registered user reading the first user's project or application → HTTP 404 (cross-tenant isolation).
17. Unauthenticated `GET /api/v1/projects` → HTTP 401.

## Outbox → JetStream → worker flow verified

- The API's outbox publisher was connected to local NATS JetStream (no NATS startup error logged).
- `orbit-worker` consumed the queued deployment message. The cancelled deployment settled to `CANCELLED` with events:
  - `status.changed: cancellation requested`
  - `deployment.cancelled: deployment cancelled before completion`
- A second deployment (not cancelled) was created for the same app/environment after the first settled. The worker attempted a real `git ls-remote` for `acme/demo-app`, which failed against GitHub, and the deployment settled to `FAILED` with the real git error in `status_reason` and `deployment.failed` event.

## Bugs found by smoke test and fixed

1. `internal/config/config.go`: `Load` ran `validate()` before `loadKeys()`, so every service failed with "secret key ring not loaded". Reordered to load keys before validation; regression tests added in `internal/config/config_test.go`.
2. `migrations/embed.go` + `internal/platform/database/migrate.go`: embed included legacy/duplicate SQL files and the loader read `./NAME` which `embed.FS` rejects. Embed now selects `*.up.sql` and `down/*.sql`; loader uses `path.Join`; loader test added.
3. `internal/applications/service.go`: `Create` dereferenced `in.Build` before its nil check (panic/HTTP 500 when build_configuration omitted). Fixed.

## Not covered by this smoke test

- No agent was running: runtime apply, readiness, status, scale/restart and container logs were not exercised.
- No Docker/registry: image build/push/digest extraction were not exercised.
- No successful source fetch/build/deploy path (the first deployment was cancelled; the second failed at git ls-remote by design).
- The browser click-through was run separately against this stack (Vite dev server plus API on port 8080) and is recorded in `docs/UI_VERIFICATION.md`.
- Reconciler was not started in this run.
- Runtime-dependent console actions (scale, restart, rollback, runtime logs, charts) were not exercised because no deployment reached `RUNNING`; see `docs/UI_VERIFICATION.md`.
