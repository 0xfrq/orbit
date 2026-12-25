# syntax=docker/dockerfile:1.7
# Worker image: Go binary + git + Docker CLI (talks to a mounted Docker daemon).
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/orbit-worker ./cmd/orbit-worker

FROM docker:27-cli AS dockercli

FROM alpine:3.20
RUN apk add --no-cache ca-certificates git openssh-client tzdata && addgroup -S orbit && adduser -S -G orbit orbit
COPY --from=dockercli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=build /out/orbit-worker /usr/local/bin/orbit-worker
RUN mkdir -p /tmp/orbit-workspaces && chown -R orbit:orbit /tmp/orbit-workspaces
USER orbit
ENTRYPOINT ["/usr/local/bin/orbit-worker"]
