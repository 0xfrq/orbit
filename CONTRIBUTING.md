# Contributing to Orbit

Thanks for helping improve Orbit.

## Ground rules

- **No fabricated state.** Statuses, logs, metrics and runtime data must come from real execution; if a dependency is unavailable, surface an explicit error.
- **Security first.** Never log tokens, passwords, secret values or decrypted snapshots. Use the existing crypto helpers in `internal/platform/security` and keep AAD context per record.
- **Honest docs.** Update `docs/IMPLEMENTATION_STATUS.md` when you implement or verify something. Do not mark items verified without commands/evidence.
- **Keep layers separated.** HTTP handlers validate and authorize; services own transactions and state transitions; the worker talks to git/Docker/agent only through the pipeline; the agent is the only component that mutates Kubernetes.

## Development

```bash
cp .env.example .env
make build
make test
make web-install && make web-typecheck && make web-build
```

See `docs/DEVELOPMENT.md` for running Postgres/Redis/NATS locally and `docs/ARCHITECTURE.md` for the design.

## Pull requests

1. Keep changes focused and include tests for new logic.
2. Run `gofmt -w cmd internal migrations`, `go vet ./...` and `go test ./...`, plus `npm run typecheck && npm run build` when touching `web/`.
3. Describe verification honestly (what was run locally, what remains unverified).
