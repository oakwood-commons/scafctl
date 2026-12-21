---
title: "REST API Server Tutorial"
weight: 70
---

# REST API Server Tutorial

This tutorial walks you through starting scafctl's REST API server and interacting with its endpoints. The API mirrors all major CLI features — solutions, providers, catalogs, schemas, eval, config, and more — over HTTP with OpenAPI documentation.

## Prerequisites

- scafctl installed and on your `$PATH` (`scafctl version` should work)
- curl or any HTTP client for testing

## Quick Start

### Start the Server

```shell
scafctl serve
```

The server starts on `http://localhost:8080` by default.

### Verify It Works

```bash
# Root endpoint — lists available API links
curl http://localhost:8080/

# Health check
curl http://localhost:8080/health

# Liveness probe (for orchestrators)
curl http://localhost:8080/health/live

# Readiness probe
curl http://localhost:8080/health/ready
```

## Configuration

### Custom Port and Host

```shell
# Start on a custom port
scafctl serve --port 9090

# Bind to a specific interface
scafctl serve --host 127.0.0.1 --port 3000
```

### TLS

```shell
scafctl serve --enable-tls --tls-cert cert.pem --tls-key key.pem
```

### Configuration File

The API server can be fully configured via the scafctl config file:

```yaml
apiServer:
  host: "127.0.0.1"   # use 0.0.0.0 to expose publicly
  port: 8080
  apiVersion: "v1"
  shutdownTimeout: "30s"
  requestTimeout: "60s"
  idleTimeout: "60s"          # keep-alive idle timeout
  maxHeaderBytes: 1048576     # 1MB request header cap
  maxRequestSize: 10485760  # 10MB

  # DNS-rebinding protection: permitted Host header values.
  # An EMPTY list accepts any Host. Set this when exposing the server.
  # Supports wildcards, e.g. "*.example.com" (subdomains only, not the
  # bare apex -- list that separately). Applies to /v1/* only --
  # /health and /metrics stay exempt so k8s probes keep working.
  allowedHosts:
    - "api.example.com"

  compression:
    level: 6
  cors:
    enabled: true
    allowedOrigins:
      - "http://localhost:3000"
    allowedMethods:
      - "GET"
      - "POST"
    maxAge: 3600
  rateLimit:
    global:
      maxRequests: 100
      window: "1m"
  audit:
    enabled: true
  plugins:
    allowExternal: false
    # Blocks "exec" by default when omitted; set [] to clear.
    deniedPlugins:
      - "exec"
  sandbox:
    allowedEnvPrefixes: []
    allowedUpstreamHosts:
      - "https://api.example.com"
  requestContext:
    allowedHeaders: []
    includePII: false
    trustProxy: false
```

### Plugin Credentials

Plugins the server runs start with a minimal environment and no access to the
server's auth handlers or user secrets. A solution grants what a plugin needs on its
`bundle.plugins` entry (`env`, `authHandlers`, `secrets`; see
[Plugin Isolation and Credential Scoping](../design/plugin-isolation.md)). The
official providers are preloaded at startup without grants, so with
`allowExternal: false` (the default) a solution that declares grants for one of them
is refused with HTTP 403, and the preloaded provider keeps serving every other
request. Set `allowExternal: true` to let such a request restart the provider with
its grants. Variables every plugin should see are listed once under
`plugins.env.allow` in the server's configuration. The server passes no proxy or
CA bundle variable to its plugins on its own: list `HTTPS_PROXY`, `NO_PROXY`, and
`SSL_CERT_FILE` there (and the lower-case spellings your tools read) if they
need them.

## API Endpoints

### Solutions

```bash
# List available solutions
curl http://localhost:8080/v1/solutions

# List with CEL filter
curl 'http://localhost:8080/v1/solutions?filter=item.name.startsWith("my-")'

# Lint a solution
curl -X POST http://localhost:8080/v1/solutions/lint \
  -H "Content-Type: application/json" \
  -d '{"path": "./my-solution"}'

# Render a solution
curl -X POST http://localhost:8080/v1/solutions/render \
  -H "Content-Type: application/json" \
  -d '{"path": "./my-solution", "inputs": {"name": "test"}}'

# Run a solution (dry-run)
curl -X POST http://localhost:8080/v1/solutions/dryrun \
  -H "Content-Type: application/json" \
  -d '{"path": "./my-solution", "inputs": {"name": "test"}}'
```

### Providers

```bash
# List registered providers
curl http://localhost:8080/v1/providers

# Get provider details
curl http://localhost:8080/v1/providers/file

# Get provider JSON schema
curl http://localhost:8080/v1/providers/file/schema
```

### CEL & Template Evaluation

```bash
# Evaluate a CEL expression
curl -X POST http://localhost:8080/v1/eval/cel \
  -H "Content-Type: application/json" \
  -d '{"expression": "1 + 2"}'

# Evaluate a Go template
curl -X POST http://localhost:8080/v1/eval/template \
  -H "Content-Type: application/json" \
  -d '{"template": "Hello, {{.name}}!", "data": {"name": "World"}}'
```

### Catalogs

```bash
# List catalogs
curl http://localhost:8080/v1/catalogs

# Get catalog details
curl http://localhost:8080/v1/catalogs/default

# List solutions in a catalog
curl http://localhost:8080/v1/catalogs/default/solutions
```

### Config & Settings

```bash
# Get current configuration
curl http://localhost:8080/v1/config

# Get runtime settings
curl http://localhost:8080/v1/settings
```

### Admin Endpoints

```bash
# Server info (version, uptime, provider count)
curl http://localhost:8080/v1/admin/info

# Hot-reload configuration
curl -X POST http://localhost:8080/v1/admin/reload-config

# Clear caches
curl -X POST http://localhost:8080/v1/admin/clear-cache
```

## Pagination and Filtering

List endpoints support pagination and CEL filtering:

```bash
# Paginate results
curl 'http://localhost:8080/v1/solutions?page=1&per_page=10'

# Filter with CEL expressions
curl 'http://localhost:8080/v1/providers?filter=item.name=="helm"'
```

## Metrics and Observability

```bash
# Prometheus metrics
curl http://localhost:8080/metrics
```

The server also supports OpenTelemetry tracing when configured:

```yaml
telemetry:
  endpoint: "localhost:4317"
  insecure: true
```

## OpenAPI Documentation

The API automatically generates OpenAPI documentation:

```bash
# View interactive docs
open http://localhost:8080/v1/docs

# Get OpenAPI spec
curl http://localhost:8080/v1/openapi.json

# Export OpenAPI spec without starting the server
scafctl get openapi -o json --output-file openapi.json
scafctl get openapi -o yaml --output-file openapi.yaml
```

## Authentication

When Entra OIDC is enabled, all business endpoints require a valid JWT token:

```yaml
apiServer:
  auth:
    azureOIDC:
      enabled: true
      tenantId: "your-tenant-id"
      clientId: "your-client-id"
```

```bash
# Authenticated request
curl -H "Authorization: Bearer <token>" http://localhost:8080/v1/solutions
```

Health probes (`/health`, `/health/live`, `/health/ready`) and metrics (`/metrics`) bypass authentication for orchestrator compatibility.

## Graceful Shutdown

The server handles `SIGINT` and `SIGTERM` signals gracefully:

1. Sets the readiness probe to return 503 (stops receiving new traffic)
2. Waits for in-flight requests to complete (up to `shutdownTimeout`)
3. Stops plugin processes (the plugin pool and any preloaded providers)
4. Shuts down cleanly

```bash
# Send SIGTERM to gracefully stop
kill -SIGTERM $(pgrep scafctl)
```
