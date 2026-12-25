# syntax=docker/dockerfile:1.7
# Generic Go service image. Build: docker build -f deploy/docker/service.Dockerfile --build-arg SERVICE=orbit-api .
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG SERVICE=orbit-api
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/app ./cmd/$SERVICE

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata wget && addgroup -S orbit && adduser -S -G orbit orbit
COPY --from=build /out/app /usr/local/bin/orbit-app
USER orbit
ENTRYPOINT ["/usr/local/bin/orbit-app"]
