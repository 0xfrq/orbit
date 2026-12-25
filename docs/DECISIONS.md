# Architecture Decision Records (summary)

## ADR-001: Modular monolith control plane + separate worker/reconciler/agent

**Decision:** Ship one Go module with domain packages. `orbit-api` serves HTTP and runs the outbox publisher; `orbit-worker` consumes JetStream and runs the build/deploy pipeline; `orbit-reconciler` handles time-based repair; `orbit-agent` owns Kubernetes mutations behind gRPC.

**Why:** A single deployable API keeps transactions and RBAC straightforward; separating CPU/disk-heavy builds and privileged cluster access gives independent scaling and least privilege. No microservice mesh complexity.

**Consequences:** Shared schema and model packages; worker and reconciler must be operated alongside the API for full functionality; agent is a per-cluster component.

## ADR-002: PostgreSQL as the only source of truth; outbox + JetStream for work

**Decision:** Persist users, organizations, projects, apps, deployments, attempts, events, logs, runtime snapshots and an outbox in PostgreSQL. Domain mutations and outbox rows commit in one transaction. A publisher forwards to NATS JetStream (`NATS` optional in dev, mandatory in prod). Workers are at-least-once with resumable state.

**Why:** Avoid dual-write inconsistency; leverage database constraints for one in-flight deployment per app/environment; keep queue semantics for fan-out and retries. JetStream provides durable delivery and DLQ.

**Consequences:** Pipeline handlers must be idempotent and split business vs infrastructure failures; reconciler heals stale leases.

## ADR-003: Explicit persisted deployment state machine

**Decision:** Enumerated statuses with an immutable allow-list (`internal/deployments/state.go`), conditional updates in SQL, no background mutation outside defined transitions. Rollback/restart are distinct kinds starting in ROLLING_BACK/DEPLOYING. `RUNNING` can only transition to `ROLLED_BACK` when superseded.

**Why:** Predictable auditing, UI and worker resume semantics; prevents fabricated or skipped states.

## ADR-004: AES-256-GCM with versioned key rings and AAD binding

**Decision:** All secret material (environment secrets, repo credentials, deployment snapshots) encrypted with AES-256-GCM. Key ring `version→32-byte key` stored in configuration; ciphertext carries version separately; AAD binds each record to its environment/resource context. Write-only APIs never return secret values.

**Why:** Authenticated encryption prevents tampering; AAD blocks ciphertext swapping across tenants/environments; key versioning enables rotation without downtime.

**Consequences:** Rotating keys requires keeping old versions in the ring; re-encryption job not yet automated.

## ADR-005: Authentication: Argon2id, HS256 JWT with kid ring, rotating refresh tokens in HttpOnly cookie

**Decision:** Passwords use Argon2id (OWASP-aligned 64MiB/t=3/p=2). Access tokens are 15-minute HS256 JWTs with key id rotation. Refresh tokens are 256-bit opaque, stored hashed, rotated with reuse detection. Browsers keep refresh token only in `HttpOnly; SameSite=Strict` cookie; cookie-authenticated refresh/logout require CSRF header. CLI opts into JSON refresh tokens.

**Why:** Balanced security/complexity for self-hosted product; stateless verification with server-side revocation for refresh sessions; avoids localStorage token theft.

## ADR-006: RBAC via organization membership (owner/admin/developer/viewer)

**Decision:** Every scoped resource resolves its organization and checks the actor's role against an action matrix in `internal/authz`. Queries are organization-scoped. Cross-tenant IDs return not-found/forbidden.

**Why:** Multi-tenant safety by construction, simple mental model.

## ADR-007: Runtime boundary: gRPC Agent with server-side apply, deterministic names

**Decision:** Only `orbit-agent` talks to Kubernetes. It exposes typed RPCs, authenticates bearer tokens, requires TLS in production, and creates resources via server-side apply with field manager `orbit-agent` using deterministic UUID-derived names and ownership labels. Each environment gets namespace `orbit-<org8>-<env8>` with restricted Pod Security labels, ResourceQuota, NetworkPolicy and no automounted service account tokens.

**Why:** Clear privilege boundary; repeatable, safe reconciliation; avoids orphaned resources after renames.

**Consequences:** Requires cluster RBAC setup and reachable ingress/registry/metrics-server; untested without a cluster.

## ADR-008: Frontend: React + TypeScript + Vite + Tailwind + TanStack Query, cookie refresh with CSRF

**Decision:** Dark-first SPA; access token in memory only; refresh cookie flow with `X-Orbit-CSRF`; SSE consumed via fetch streaming so bearer auth works; local shadcn/ui-style primitives using Tailwind and class-variance-authority; Recharts for runtime metric samples; only real API data, explicit empty/unavailable states.

**Why:** Fast, typed UI with predictable data fetching; no fake dashboards.

## ADR-009: CLI with standard library flags (no Cobra)

**Decision:** The `orbit` CLI uses only the standard library and the public HTTP API. Credentials in user config dir; per-directory `.orbit.json` context; JSON output via `--json`.

**Why:** Zero extra dependency footprint and simple static binary; API remains the sole integration surface. (The project initially planned Cobra; avoiding it removed the module dependency.)

## ADR-010: Rate limiting in Redis with configurable fail-closed behavior

**Decision:** Fixed-window counters keyed per IP/category stored in Redis; development can run without Redis with warnings; production expects Redis, and fail-closed is the default on Redis errors.

**Why:** Prevent brute force and API floods across replicas without sticky sessions.

## ADR-011: OpenAPI 3.1 as API contract; modular packages over generated server

**Decision:** Hand-written domain services and handlers, with an OpenAPI 3.1 document maintained alongside. gRPC protobuf is generated and committed.

**Why:** Keeps control over transactions and error envelopes while still publishing a machine-readable contract.
