---
title: "REST API Reference"
weight: 40
aliases:
  - "/docs/tutorials/api-server-tutorial/"
---

# REST API Reference

`scafctl` includes a built-in REST API server (`scafctl serve`) powered by [chi](https://github.com/go-chi/chi) for routing and [Huma](https://huma.rocks) for OpenAPI 3.1 endpoint schemas. For a step-by-step walkthrough with runnable lab fixtures, see the [REST API Server Guide](../guides/api-and-ops/serve-tutorial.md) and [API Mode Authentication](../guides/api-and-ops/api-authentication.md).

## CLI Startup Flags

```shell
# Start with defaults (127.0.0.1:8080)
scafctl serve

# Custom port and TLS
scafctl serve --port 9090
scafctl serve --enable-tls --tls-cert cert.pem --tls-key key.pem

# Custom API version prefix
scafctl serve --api-version v2
```

CLI flags override values from the `apiServer` configuration section.

## Configuration Schema (`apiServer`)

```yaml
apiServer:
  host: "127.0.0.1"          # use 0.0.0.0 to expose publicly
  port: 8080
  apiVersion: "v1"
  shutdownTimeout: "30s"
  requestTimeout: "60s"
  idleTimeout: "60s"         # keep-alive idle timeout
  maxHeaderBytes: 1048576    # 1MB request header cap
  maxRequestSize: 10485760   # 10MB
  maxConcurrent: 1000

  # DNS-rebinding protection: permitted Host header values.
  # An EMPTY list accepts any Host. Set this when exposing the server.
  # Supports wildcards, e.g. "*.example.com" (subdomains only, not the
  # bare apex -- list that separately). Applies to /v1/* only --
  # /health and /metrics stay exempt so probes keep working.
  allowedHosts:
    - "api.example.com"

  tls:
    enabled: false
    cert: "/etc/ssl/cert.pem"
    key: "/etc/ssl/key.pem"

  cors:
    enabled: true
    allowedOrigins: ["*"]
    allowedMethods: ["GET", "POST", "PUT", "DELETE"]
    allowedHeaders: ["Content-Type", "Authorization"]
    maxAge: 3600

  rateLimit:
    global:
      maxRequests: 100
      window: "1m"

  auth:
    azureOIDC:
      enabled: false
      tenantId: "your-tenant-id"
      clientId: "your-client-id"

  compression:
    level: 6

  audit:
    enabled: true

  tracing:
    enabled: false

  plugins:
    allowExternal: false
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

## Endpoints

### Health and Operational

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/` | API root with HATEOAS links |
| `GET` | `/health` | Health check with component status |
| `GET` | `/health/live` | Liveness probe (always 200) |
| `GET` | `/health/ready` | Readiness probe (503 during shutdown) |
| `GET` | `/metrics` | Prometheus metrics |

### Solutions

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/v1/solutions/lint` | Lint a solution |
| `POST` | `/v1/solutions/inspect` | Inspect solution structure |
| `POST` | `/v1/solutions/render` | Render solution resolvers/actions |
| `POST` | `/v1/solutions/dryrun` | Dry-run a solution without side effects |
| `POST` | `/v1/solutions/run` | Execute a solution |
| `POST` | `/v1/solutions/test` | Validate solution structure and workflow against the provider registry |

### Providers

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/v1/providers` | List registered providers (supports `page`, `per_page`, `filter`) |
| `GET` | `/v1/providers/{name}` | Get provider details |
| `GET` | `/v1/providers/{name}/schema` | Get provider JSON schema |

### Evaluation

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/v1/eval/cel` | Evaluate a CEL expression |
| `POST` | `/v1/eval/template` | Evaluate a Go template |

### Catalogs, Schemas, Config, Snapshots

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/v1/catalogs` | List catalogs |
| `GET` | `/v1/catalogs/{name}` | Get catalog details |
| `GET` | `/v1/catalogs/{name}/solutions` | List solutions in a catalog |
| `GET` | `/v1/schemas` | List available schemas |
| `GET` | `/v1/schemas/{name}` | Get a specific schema |
| `POST` | `/v1/schemas/validate` | Validate data against a schema |
| `GET` | `/v1/config` | Get current configuration |
| `GET` | `/v1/settings` | Get scafctl settings |
| `GET` | `/v1/snapshots` | List snapshots |
| `GET` | `/v1/snapshots/{id}` | Get a specific snapshot |

### Explain and Diff

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/v1/explain` | Explain a solution structure |
| `POST` | `/v1/diff` | Diff two solutions |

### Admin

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/v1/admin/info` | Server info (version, uptime) |
| `POST` | `/v1/admin/reload-config` | Reload configuration |
| `POST` | `/v1/admin/clear-cache` | Clear caches |

## Pagination and CEL Filtering

List endpoints accept `page`, `per_page`, and CEL `filter` query parameters:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
curl 'http://localhost:8080/v1/providers?page=1&per_page=10'
curl --get --data-urlencode 'filter=item.name.startsWith("h")' 'http://localhost:8080/v1/providers'
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
Invoke-RestMethod -Uri "http://localhost:8080/v1/providers?page=1&per_page=10"
$filter = [uri]::EscapeDataString('item.name.startsWith("h")')
Invoke-RestMethod -Uri "http://localhost:8080/v1/providers?filter=$filter"
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

## OpenAPI Specification

When the server is running, interactive docs are served at `/{version}/docs` and the OpenAPI JSON at `/{version}/openapi.json`. You can also export the full spec offline:

```shell
# JSON to stdout
scafctl get openapi

# YAML to file
scafctl get openapi -o yaml --output-file openapi.yaml
```

## Middleware Stack

The server applies two middleware layers:

**Global middleware** (all routes including health probes):
1. Recovery (panic handling)
2. Request ID generation
3. Trailing slash normalization
4. Request logging

**API middleware** (business endpoints only):
1. CORS
2. Request timeout
3. Concurrency throttling
4. Authentication (Entra OIDC)
5. Request context metadata (`__request`)
6. Admin authorization (`/v1/admin/*`)
7. Rate limiting
8. Request size limits
9. Response compression
10. Security headers
11. Prometheus metrics
12. Audit logging
13. OpenTelemetry tracing

## Graceful Shutdown

On `SIGINT` or `SIGTERM`:
1. The readiness probe returns `503`
2. In-flight requests complete within `shutdownTimeout`
3. New connections are rejected
4. Plugin processes (the plugin pool and preloaded providers) stop after in-flight requests finish
