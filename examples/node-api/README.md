# node-api example

```bash
docker build -t orbit-example-node-api .
docker run --rm -p 8080:8080 -e APP_MESSAGE="Hello from Orbit" orbit-example-node-api
curl localhost:8080/healthz
```

Deploy via Orbit with runtime port **8080** and readiness path `/healthz`.
