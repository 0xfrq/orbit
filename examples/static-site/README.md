# static-site example

Build and run:

```bash
docker build -t orbit-example-static-site .
docker run --rm -p 8080:80 orbit-example-static-site
```

In Orbit set the application runtime port to **80** (or have the build listen on 8080 by customizing the image). Nginx in this example listens on port 80, so set the application's runtime port to 80 when creating it.
