# Orbit Security Guide

This document covers the threat model and day-2 procedures.

## Assets

- User credentials, access tokens and refresh sessions.
- Organization data and per-environment secret values / repository credentials.
- Deployment snapshots (which contain decrypted secrets in memory before encryption).
- Agent control channel (can mutate cluster workloads).
- Container images and source metadata.

## Authentication & sessions

| Mechanism | Details |
| --- | --- |
| Passwords | Argon2id (default 64 MiB, 3 iterations, 2 lanes, 16-byte salt, 32-byte key). Parameters are stored in PHC strings; `NeedsRehash` detects weaker stored hashes. Max 128 chars, min 12 on registration. Dummy hash verification keeps login timing uniform for unknown emails. |
| Access tokens | HS256 JWT signed with key ring by `kid`; claims: issuer `orbit`, audience `orbit-api`, subject = user UUID, short expiry (default 15m), nbf/iat, random jti. Verification pins HS256 and validates issuer/audience/expiry/nbf/iat. Only non-sensitive identity is embedded. |
| Refresh tokens | 256-bit random opaque tokens, stored only as SHA-256 hashes, grouped in rotation families. Each refresh rotates the token; reuse of a rotated token revokes the family. Browser refresh token is delivered only in an `HttpOnly; SameSite=Strict; Secure` cookie scoped to `/api/v1/auth`. |
| CLI | Sends `X-Orbit-Client: cli` to receive tokens in JSON. Stores credentials under the user config dir (`0600`), never in repositories. |
| CSRF | Cookie-authenticated `POST /auth/refresh` and `/auth/logout` require `X-Orbit-CSRF: orbit-console`. The console sends it; attacker sites cannot read/set custom headers cross-origin and SameSite=Strict blocks the cookie. |
| Logout / password change | Revokes the refresh token/family and clears the cookie. Password change requires the current password. |

## Authorization (RBAC)

Roles: `owner`, `admin`, `developer`, `viewer`. Permissions are resolved server-side from organization membership for the resource's organization; handlers call `Authorize(action)` before reading or mutating. Examples: deployment creation requires `deployments:create`, runtime scale/restart requires `runtime:operate`, variables/secrets writes require environment write, membership management requires admin/owner.

Tenant isolation: resource lookups always join to the organization and verify the actor membership. Unknown or foreign IDs respond with not-found/forbidden without confirming existence. Data access using UUIDs is never treated as authorization. In the local live smoke test, a second tenant received HTTP 404 when reading another user's project and application (`docs/SMOKE_TEST.md`); automated database-backed IDOR tests still need to be added.

## Secrets encryption

- Algorithm: AES-256-GCM, 12-byte random nonce per encryption, 16-byte tag; stored format `nonce || ciphertext+tag`. Key ring maps integer version → 32-byte key; the active version encrypts, all versions decrypt.
- AAD binds ciphertext to context:
  - environment secret: `orbit:env:<environment-id>:<name>`
  - repository credential: `orbit:credential:<provider>:<repo>`
  - deployment snapshot: `orbit:deployment-snapshot:<environment-id>`
- AAD mismatches or tampering fail authentication; wrong key versions are rejected.
- API never returns secret values or tokens after creation. List endpoints return names/kinds/timestamps only. Logs and error messages never include secret material; desired state persisted for runtime omits values.
- Development fallback keys are only allowed when not production and emit startup warnings. Production requires explicit `ORBIT_SECRET_KEYS` and `ORBIT_SECRET_ACTIVE_KEY`.

### Key rotation

1. Generate a new 32-byte key and add it to `ORBIT_SECRET_KEYS` as a new version; keep old versions.
2. Switch `ORBIT_SECRET_ACTIVE_KEY` to the new version and restart API/worker.
3. New writes use the new version; reads transparently use stored versions. Re-encrypting existing rows can be done by an offline job/script later (not automated yet; see status).

## Runtime isolation (agent code behavior, runtime verification pending)

The agent implements the controls below in code. Kubernetes enforcement of these controls has not been exercised against a live cluster in this repository snapshot; see `docs/IMPLEMENTATION_STATUS.md` for the verification gap.

- Namespaces per environment: `orbit-<org8>-<env8>`; names derive from UUIDs, not user strings.
- Managed namespaces carry Pod Security Admission labels for the `restricted` profile (enforce, audit, warn). The agent creates a ResourceQuota and a NetworkPolicy that allows ingress on the application port only from namespaces labeled `orbit.dev/ingress-allowed=true`; egress is not restricted by this policy.
- Pod templates set `runAsNonRoot`, `seccompProfile: RuntimeDefault`, `allowPrivilegeEscalation: false`, drop all Linux capabilities, and disable service account token automount on both the ServiceAccount and the pod. A read-only root filesystem is not configured by the agent.
- Ownership labels (`orbit.dev/*-id`) are set on every managed object and checked before deletion to avoid deleting unmanaged resources.
- Secrets for workloads are sent to Kubernetes Secrets in the workload namespace; the agent receives them over authenticated gRPC and does not log them.

## Agent channel

- gRPC with bearer token in `authorization` metadata; tokens compared in constant time.
- Production requires TLS (server cert/key, optional CA for client verification). Plaintext is rejected when `ORBIT_ENV=production`.
- Unary/stream interceptors enforce auth and structured logging/metrics; operation errors are mapped to gRPC codes without leaking internals.

## SSRF / input safety

- Repository identifiers are validated as `owner/name`; branches and commit SHAs are validated against strict patterns; git arguments are passed as argv lists (no shell), and tokens go through environment-based git credential config, never argv or logs.
- Image/dockerfile/context paths are validated to remain inside the workspace.
- HTTP request bodies are bounded (2 MiB) and strict JSON decoding rejects unknown fields. Path parameters must be UUIDs.

## Rate limiting

Redis counters keyed per client IP/category: global API, `/auth/*`, and deployment/rollback creation. Buckets use atomic increments with TTL. Fail-closed by default if Redis errors (configure `ORBIT_RATE_LIMIT_FAIL_CLOSED`).

## Known limitations / follow-ups

- CSP header is conservative; tighten per deployment with your asset origins.
- No built-in MFA or SSO/OIDC yet.
- Secret key ring supports decryption across versions but automatic re-encryption of historical rows is not implemented.
- Audit log is written for key operations but retention/export is left to operators.
- Dependency/container scanning is not wired in CI in this snapshot.
