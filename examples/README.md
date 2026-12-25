# Orbit examples

Each example is a small application with a `Dockerfile` that Orbit's worker can build and that the Kubernetes agent can run. Runtime port configuration is per application:

- **go-api**: listens on `PORT` (Orbit default 8080), exposes `/healthz` and `/`.
- **node-api**: listens on `PORT`, exposes `/healthz` and `/`.
- **static-site**: nginx serving a single page on port 80 (set runtime port 80 in the application settings).

To deploy one: push it to a Git repository, connect the repository in a project, create an application pointing at it (default port 8080; static-site 80), set any required variables, and press **Deploy** or run `orbit deploy`.
