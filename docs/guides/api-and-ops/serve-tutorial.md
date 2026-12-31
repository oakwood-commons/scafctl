---
title: "REST API Server Guide"
weight: 10
aliases:
  - "/docs/tutorials/serve-tutorial/"
---

# REST API Server Guide

This guide walks you through starting `scafctl`'s built-in REST API server (`scafctl serve`), configuring host allowlists and sandboxing, and invoking endpoints over HTTP. For exhaustive endpoint tables, `apiServer` configuration keys, and middleware order, see the [REST API Reference](../../reference/api-reference.md).

## Prerequisites

- scafctl installed and on your `$PATH` (`scafctl version` should work)
- curl or any HTTP client for testing

## Quick Start

> [!TIP]
> **Ready-made lab files:** Materialize `api-server-config.yaml` and `demo-solution.yaml` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=operations/serve
> cd scafctl-tutorials/operations/serve
> ~~~

### Start the Server

```shell
scafctl serve
```

The server starts on `http://localhost:8080` by default.

### Verify It Works

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Root endpoint -- lists available API links
curl http://localhost:8080/

# Health check
curl http://localhost:8080/health

# Liveness probe (for orchestrators)
curl http://localhost:8080/health/live

# Readiness probe
curl http://localhost:8080/health/ready
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Root endpoint -- lists available API links
Invoke-RestMethod http://localhost:8080/

# Health check
Invoke-RestMethod http://localhost:8080/health

# Liveness probe (for orchestrators)
Invoke-RestMethod http://localhost:8080/health/live

# Readiness probe
Invoke-RestMethod http://localhost:8080/health/ready
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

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

The API server can be configured via `api-server-config.yaml` in the `operations/serve` lab folder (or in your `~/.config/scafctl/config.yaml`):

<!-- tutorial-file: operations/serve/api-server-config.yaml -->
```yaml
version: 1
apiServer:
  host: "127.0.0.1"   # use 0.0.0.0 to expose publicly
  port: 8080
  apiVersion: "v1"
  shutdownTimeout: "30s"
  requestTimeout: "60s"
  idleTimeout: "60s"          # keep-alive idle timeout
  maxHeaderBytes: 1048576     # 1MB request header cap
  maxRequestSize: 10485760    # 10MB

  # DNS-rebinding protection: permitted Host header values.
  # An EMPTY list accepts any Host. Set this when exposing the server.
  # Supports wildcards, e.g. "*.example.com" (subdomains only, not the
  # bare apex -- list that separately). Applies to /v1/* only --
  # /health and /metrics stay exempt so k8s probes keep working.
  allowedHosts:
    - "localhost"
    - "127.0.0.1"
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
<!-- /tutorial-file -->

Validate the config and start the server with it:

```shell
scafctl config validate api-server-config.yaml
scafctl serve --config api-server-config.yaml
```

## API Endpoints

### Solutions

By default, `scafctl serve` loads solutions from configured catalogs and URLs rather than arbitrary local filesystem paths. First package the lab's `demo-solution.yaml` into your local catalog:

<!-- tutorial-file: operations/serve/demo-solution.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: demo-solution
  version: 1.0.0
  description: Sample solution for exercising REST API lint, render, and dryrun endpoints

spec:
  resolvers:
    name:
      type: string
      description: Name to greet
      resolve:
        with:
          - provider: parameter
            inputs:
              key: name
              default: World

    greeting:
      type: string
      description: Computed greeting message
      dependsOn:
        - name
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '"Hello, " + _.name + "!"'

  workflow:
    actions:
      greet:
        provider: message
        description: Display the computed greeting
        inputs:
          message:
            expr: "_.greeting"
          type: success

  testing:
    cases:
      render-greeting:
        description: Verify greeting resolver renders parameter input
        command: [run, resolver]
        args: ["-o", "json", "-r", "name=API"]
        assertions:
          - expression: __exitCode == 0
          - expression: __output.greeting == "Hello, API!"
```
<!-- /tutorial-file -->

```shell
scafctl package solution -f demo-solution.yaml
```

Then query the solution endpoints using the catalog reference `demo-solution@1.0.0`:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Inspect a solution
curl -X POST http://localhost:8080/v1/solutions/inspect \
  -H "Content-Type: application/json" \
  -d '{"path": "demo-solution@1.0.0"}'

# Lint a solution
curl -X POST http://localhost:8080/v1/solutions/lint \
  -H "Content-Type: application/json" \
  -d '{"path": "demo-solution@1.0.0"}'

# Render a solution
curl -X POST http://localhost:8080/v1/solutions/render \
  -H "Content-Type: application/json" \
  -d '{"path": "demo-solution@1.0.0", "params": {"name": "test"}}'

# Run a solution (dry-run)
curl -X POST http://localhost:8080/v1/solutions/dryrun \
  -H "Content-Type: application/json" \
  -d '{"path": "demo-solution@1.0.0", "verbose": true}'
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Inspect a solution
Invoke-RestMethod -Method Post -Uri http://localhost:8080/v1/solutions/inspect -ContentType "application/json" -Body (@{ path = "demo-solution@1.0.0" } | ConvertTo-Json)

# Lint a solution
Invoke-RestMethod -Method Post -Uri http://localhost:8080/v1/solutions/lint -ContentType "application/json" -Body (@{ path = "demo-solution@1.0.0" } | ConvertTo-Json)

# Render a solution
Invoke-RestMethod -Method Post -Uri http://localhost:8080/v1/solutions/render -ContentType "application/json" -Body (@{ path = "demo-solution@1.0.0"; params = @{ name = "test" } } | ConvertTo-Json)

# Run a solution (dry-run)
Invoke-RestMethod -Method Post -Uri http://localhost:8080/v1/solutions/dryrun -ContentType "application/json" -Body (@{ path = "demo-solution@1.0.0"; verbose = $true } | ConvertTo-Json)
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Providers

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# List registered providers
curl http://localhost:8080/v1/providers

# Get provider details
curl http://localhost:8080/v1/providers/file

# Get provider JSON schema
curl http://localhost:8080/v1/providers/file/schema
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# List registered providers
Invoke-RestMethod http://localhost:8080/v1/providers

# Get provider details
Invoke-RestMethod http://localhost:8080/v1/providers/file

# Get provider JSON schema
Invoke-RestMethod http://localhost:8080/v1/providers/file/schema
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### CEL & Template Evaluation

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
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
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Evaluate a CEL expression
Invoke-RestMethod -Method Post -Uri http://localhost:8080/v1/eval/cel -ContentType "application/json" -Body (@{ expression = "1 + 2" } | ConvertTo-Json)

# Evaluate a Go template
Invoke-RestMethod -Method Post -Uri http://localhost:8080/v1/eval/template -ContentType "application/json" -Body (@{ template = "Hello, {{.name}}!"; data = @{ name = "World" } } | ConvertTo-Json)
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Catalogs

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# List catalogs
curl http://localhost:8080/v1/catalogs

# Get catalog details
curl http://localhost:8080/v1/catalogs/default

# List solutions in a catalog
curl http://localhost:8080/v1/catalogs/default/solutions
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# List catalogs
Invoke-RestMethod http://localhost:8080/v1/catalogs

# Get catalog details
Invoke-RestMethod http://localhost:8080/v1/catalogs/default

# List solutions in a catalog
Invoke-RestMethod http://localhost:8080/v1/catalogs/default/solutions
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Config & Settings

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Get current configuration
curl http://localhost:8080/v1/config

# Get runtime settings
curl http://localhost:8080/v1/settings
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Get current configuration
Invoke-RestMethod http://localhost:8080/v1/config

# Get runtime settings
Invoke-RestMethod http://localhost:8080/v1/settings
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Admin Endpoints

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Server info (version, uptime, provider count)
curl http://localhost:8080/v1/admin/info

# Hot-reload configuration
curl -X POST http://localhost:8080/v1/admin/reload-config

# Clear caches
curl -X POST http://localhost:8080/v1/admin/clear-cache
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Server info (version, uptime, provider count)
Invoke-RestMethod http://localhost:8080/v1/admin/info

# Hot-reload configuration
Invoke-RestMethod -Method Post -Uri http://localhost:8080/v1/admin/reload-config

# Clear caches
Invoke-RestMethod -Method Post -Uri http://localhost:8080/v1/admin/clear-cache
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Pagination and Filtering

List endpoints support pagination and CEL filtering:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Paginate results
curl 'http://localhost:8080/v1/providers?page=1&per_page=10'

# Filter with CEL expressions
curl --get --data-urlencode 'filter=item.name=="helm"' http://localhost:8080/v1/providers
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Paginate results
Invoke-RestMethod "http://localhost:8080/v1/providers?page=1&per_page=10"

# Filter with CEL expressions
$filter = [uri]::EscapeDataString('item.name=="helm"')
Invoke-RestMethod "http://localhost:8080/v1/providers?filter=$filter"
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Metrics and Observability

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Prometheus metrics
curl http://localhost:8080/metrics
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Prometheus metrics
Invoke-RestMethod http://localhost:8080/metrics
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

The server also supports OpenTelemetry tracing when configured:

```yaml
telemetry:
  endpoint: "localhost:4317"
  insecure: true
```

## OpenAPI Documentation

The API automatically generates OpenAPI documentation:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# View interactive docs
open http://localhost:8080/v1/docs

# Get OpenAPI spec
curl http://localhost:8080/v1/openapi.json

# Export OpenAPI spec without starting the server
scafctl get openapi -o json --output-file openapi.json
scafctl get openapi -o yaml --output-file openapi.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# View interactive docs
Start-Process "http://localhost:8080/v1/docs"

# Get OpenAPI spec
Invoke-RestMethod http://localhost:8080/v1/openapi.json

# Export OpenAPI spec without starting the server
scafctl get openapi -o json --output-file openapi.json
scafctl get openapi -o yaml --output-file openapi.yaml
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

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

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Authenticated request
curl -H "Authorization: Bearer <token>" http://localhost:8080/v1/providers
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Authenticated request
Invoke-RestMethod -Headers @{ Authorization = "Bearer <token>" } http://localhost:8080/v1/providers
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

Health probes (`/health`, `/health/live`, `/health/ready`) and metrics (`/metrics`) bypass authentication for orchestrator compatibility.

## Graceful Shutdown

The server handles `SIGINT` and `SIGTERM` signals gracefully:

1. Sets the readiness probe to return 503 (stops receiving new traffic)
2. Waits for in-flight requests to complete (up to `shutdownTimeout`)
3. Stops plugin processes (the plugin pool and any preloaded providers)
4. Shuts down cleanly

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Send SIGTERM to gracefully stop
kill -SIGTERM $(pgrep scafctl)
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Press Ctrl+C in the terminal running 'scafctl serve' to send SIGINT for graceful shutdown
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Next Steps

- [REST API Reference](../../reference/api-reference.md) -- Full endpoint inventory, OpenAPI export, config schema, and middleware order
- [API Mode Authentication](api-authentication.md) -- Validate caller JWTs and delegate downstream tokens
- [Configuration](config-tutorial.md) -- Application configuration file management
