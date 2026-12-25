SHELL := /bin/bash
GO ?= go
NPM ?= npm
VERSION ?= dev

.PHONY: help build test test-race vet fmt lint web-install web-build web-typecheck migrate run-api run-worker run-reconciler run-agent proto clean

help:
	@echo "Orbit targets:"
	@echo "  build           build all Go binaries into bin/"
	@echo "  test            run Go unit tests"
	@echo "  test-race       run Go tests with the race detector"
	@echo "  vet             run go vet"
	@echo "  fmt             gofmt all Go sources"
	@echo "  web-install     npm install frontend dependencies"
	@echo "  web-typecheck   typecheck the React console"
	@echo "  web-build       build web/dist"
	@echo "  migrate         apply database migrations (needs ORBIT_DATABASE_URL)"
	@echo "  run-api|run-worker|run-reconciler|run-agent   start services locally"
	@echo "  proto           regenerate agent gRPC stubs from api/proto"

build:
	@mkdir -p bin
	$(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/orbit ./cmd/orbit
	$(GO) build -trimpath -ldflags "-s -w" -o bin/orbit-api ./cmd/orbit-api
	$(GO) build -trimpath -ldflags "-s -w" -o bin/orbit-worker ./cmd/orbit-worker
	$(GO) build -trimpath -ldflags "-s -w" -o bin/orbit-reconciler ./cmd/orbit-reconciler
	$(GO) build -trimpath -ldflags "-s -w" -o bin/orbit-agent ./cmd/orbit-agent
	$(GO) build -trimpath -ldflags "-s -w" -o bin/orbit-migrate ./cmd/orbit-migrate

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w cmd internal migrations

web-install:
	cd web && $(NPM) install --no-audit --no-fund

web-typecheck:
	cd web && $(NPM) run typecheck

web-build:
	cd web && $(NPM) run build

migrate:
	$(GO) run ./cmd/orbit-migrate

run-api:
	$(GO) run ./cmd/orbit-api

run-worker:
	$(GO) run ./cmd/orbit-worker

run-reconciler:
	$(GO) run ./cmd/orbit-reconciler

run-agent:
	$(GO) run ./cmd/orbit-agent

proto:
	protoc --go_out=gen --go_opt=paths=source_relative --go-grpc_out=gen --go-grpc_opt=paths=source_relative api/proto/agent/v1/agent.proto

clean:
	rm -rf bin web/dist
