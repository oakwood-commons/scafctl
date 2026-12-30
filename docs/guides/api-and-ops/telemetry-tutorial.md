---
title: "Telemetry (Traces, Metrics, Logs)"
weight: 90
aliases:
  - "/docs/tutorials/telemetry-tutorial/"
---

# Telemetry Tutorial

scafctl emits **all three OpenTelemetry signals** -- logs, traces, and metrics.
By default, telemetry is silent (noop providers). When you point scafctl at an
OTLP endpoint every signal is exported for backend analysis.

---

## Overview

| Signal  | Default output | With `--otel-endpoint` or `telemetry.endpoint` |
|---------|---------------|-------------------------------------------------|
| Logs    | slog text/JSON -> stderr (via `--log-level`) | Also batched via OTLP (`grpc` or `http/protobuf`) |
| Traces  | Disabled (noop) | Exported via OTLP (`grpc` or `http/protobuf`) |
| Metrics | Prometheus `/metrics` (MCP server) | Also pushed via OTLP (`grpc` or `http/protobuf`) |

---

## Configuration

> [!TIP]
> **Ready-made lab files:** Materialize `hello-world.yaml`, `telemetry-config.yaml`, `docker-compose.yaml`, and `collector-config.yaml` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=operations/telemetry
> cd scafctl-tutorials/operations/telemetry
> ~~~

### Flags (per-invocation)

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Point at a local OTel Collector (gRPC default)
scafctl run solution -f hello-world.yaml \
  --otel-endpoint localhost:4317 \
  --otel-insecure          # disable TLS (development only)

# Override with environment variables (OTLP/HTTP)
OTEL_EXPORTER_OTLP_ENDPOINT=https://otel.example.com \
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf \
  scafctl run solution -f hello-world.yaml
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Point at a local OTel Collector
scafctl run solution -f hello-world.yaml `
  --otel-endpoint localhost:4317 `
  --otel-insecure          # disable TLS (development only)

# Override with environment variable instead
$env:OTEL_EXPORTER_OTLP_ENDPOINT = 'localhost:4317'
scafctl run solution -f hello-world.yaml
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

| Flag / Env | Env override | Default | Description |
|------------|-------------|---------|-------------|
| `--otel-endpoint` | `OTEL_EXPORTER_OTLP_ENDPOINT` | _(none)_ | OTLP collector endpoint (`host:port` or `http(s)://host[:port][/path]`). When unset, remote export is disabled (noop). |
| `--otel-insecure` | `OTEL_EXPORTER_OTLP_INSECURE` | `false` | Skip TLS verification. Use in local dev only. |
| _(config)_ | `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` | OTLP transport protocol: `grpc` or `http/protobuf`. |
| _(config)_ | `OTEL_EXPORTER_OTLP_HEADERS` | _(none)_ | Comma-separated `key=value` request headers (values redacted in `config view`). |
| _(config)_ | `OTEL_EXPORTER_OTLP_CERTIFICATE` | _(none)_ | Path to PEM-encoded CA bundle appended to system roots. |

### Persistent `config.yaml` (OTLP/HTTP, Private PKI & Non-Interactive Auth)

Validate the sample configuration in `telemetry-config.yaml` (`scafctl config validate telemetry-config.yaml`) or copy these settings into your `~/.config/scafctl/config.yaml`:

<!-- tutorial-file: operations/telemetry/telemetry-config.yaml -->
~~~yaml
version: 1
telemetry:
  enabled: true
  endpoint: "https://otel-gateway.example.com"
  protocol: "http/protobuf"
  caFile: "/etc/ssl/certs/internal-ca.pem"
  headers:
    X-Tenant: "platform"
  authProvider: "entra"              # or "entra@work" for a named profile
  authScope: "api://otel/.default"
  shutdownTimeout: "1500ms"
~~~
<!-- /tutorial-file -->

When `telemetry.protocol: http/protobuf` is configured, scafctl honors `HTTPS_PROXY`, `HTTP_PROXY`, and `NO_PROXY`. When `telemetry.authProvider` is set, cached OAuth tokens are injected non-interactively (never prompting for login or blocking CLI startup). Unreachable collectors time out silently within `shutdownTimeout` (`1500ms` default) unless `--debug` is active.

### Opting Out (`DO_NOT_TRACK` & `OTEL_SDK_DISABLED`)

Users and CI environments can disable remote telemetry export (including defaults shipped by an embedded CLI) via any of:

- `telemetry.enabled: false` in `config.yaml` or `config.d/*.yaml`
- `DO_NOT_TRACK=1` (any non-empty value other than `0` or `false`)
- `OTEL_SDK_DISABLED=true`
- `SCAFCTL_TELEMETRY_DISABLED=true` (or `<BINARY>_TELEMETRY_DISABLED=true` for embedded CLIs)

---

## Signals in Detail

### Logs

Logs use the `go-logr/logr` interface throughout the codebase. The underlying
sink is a `multiSink` that fans out to:

1. **slog handler** -> stderr (text or JSON via `--log-format`)
2. **otellogr bridge** -> OTel `LoggerProvider` -> OTLP when an endpoint is set

When no OTLP endpoint is configured, only the slog handler is active -- no OTel
log records are emitted to stderr. When an active span is in scope, the OTLP log
record carries the `trace_id` and `span_id` automatically (correlation without
any extra code).

Control verbosity:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl run solution -f hello-world.yaml \
  --log-level debug \
  --log-format json \
  --otel-endpoint localhost:4317 \
  --otel-insecure
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl run solution -f hello-world.yaml `
  --log-level debug `
  --log-format json `
  --otel-endpoint localhost:4317 `
  --otel-insecure
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

See the [Logging Tutorial](logging-tutorial.md) for full flag reference.

### Traces

Spans are created at every major execution boundary:

| Subsystem | Span name | Key attributes |
|-----------|-----------|----------------|
| HTTP client | `http.client.request` (otelhttp) | `http.method`, `http.url`, `http.status_code` |
| Provider executor | `provider.Execute` | `provider.name` |
| Resolver executor | `resolver.Execute` | `resolver.count` |
| Resolver (single) | `resolver.executeResolver` | `resolver.name`, `resolver.phase`, `resolver.sensitive` |
| Solution loader | `solution.Get` | `solution.path` |
| Solution loader (bundle) | `solution.GetWithBundle` | `solution.path` |
| Solution (local FS) | `solution.FromLocalFileSystem` | `solution.path` |
| Solution (URL) | `solution.FromURL` | `solution.url` |
| Action workflow | `action.Execute` | `action.count` |
| Action (single) | `action.executeAction` | `action.name` |
| MCP tool call | `mcp.tool` | `mcp.tool.name` |

All spans propagate W3C `traceparent` / `tracestate` headers on outbound HTTP
requests via `otelhttp.NewTransport`, enabling distributed tracing when calling
instrumented backends.

#### Local trace debugging

Without `--otel-endpoint`, tracing is disabled (noop). To inspect traces locally,
run a local collector such as [otel-desktop-viewer](https://github.com/CtrlSpice/otel-desktop-viewer)
or Jaeger and point scafctl at it:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Start local Jaeger (from the operations/telemetry lab folder)
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 \
  scafctl run solution -f hello-world.yaml --otel-insecure
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Start local Jaeger (from the operations/telemetry lab folder)
$env:OTEL_EXPORTER_OTLP_ENDPOINT = 'localhost:4317'
scafctl run solution -f hello-world.yaml --otel-insecure
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Metrics

Metrics are exported via the Prometheus bridge exporter. The MCP server exposes
a `/metrics` endpoint (Prometheus scrape format). When an OTLP endpoint is set,
the same metrics are also pushed via OTLP (`grpc` or `http/protobuf`).

Key metrics:

| Metric | Type | Labels |
|--------|------|--------|
| `scafctl_provider_execution_duration_seconds` | Histogram | `provider_name`, `status` |
| `scafctl_provider_execution_total` | Counter | `provider_name`, `status` |
| `scafctl_http_client_duration_seconds` | Histogram | `status_code`, `url`, `method` |
| `scafctl_http_client_requests_total` | Counter | `status_code`, `url`, `method` |
| `scafctl_resolver_execution_duration_seconds` | Histogram | `resolver_name`, `status` |
| `scafctl_resolver_executions_total` | Counter | `resolver_name`, `status` |
| `scafctl_get_solution_time_histogram` | Histogram | `path` |

---

## Running Locally with Jaeger

The `operations/telemetry` lab folder bundles a Docker Compose stack (`docker-compose.yaml`), OTel Collector config (`collector-config.yaml`), and sample solution (`hello-world.yaml`).

### Lab Files

Sample solution (`hello-world.yaml`):

<!-- tutorial-file: operations/telemetry/hello-world.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: hello-world-telemetry
  version: 1.0.0
  description: Simple workflow solution for testing OpenTelemetry traces, metrics, and logs

spec:
  resolvers:
    greeting:
      description: A greeting message
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Hello from OpenTelemetry!"

  workflow:
    actions:
      greet:
        description: Display a greeting message
        provider: message
        inputs:
          message:
            expr: "_.greeting"
          type: success

  testing:
    cases:
      basic-run:
        description: Verify hello-world-telemetry executes cleanly
        command: [run, solution]
        assertions:
          - expression: __exitCode == 0
          - contains: "Hello from OpenTelemetry!"
```
<!-- /tutorial-file -->

Docker Compose stack (`docker-compose.yaml`):

<!-- tutorial-file: operations/telemetry/docker-compose.yaml -->
```yaml
# docker-compose.yaml -- local observability stack for scafctl development.
#
# Services:
#   jaeger          -- all-in-one Jaeger backend + UI (http://localhost:16686)
#   otel-collector  -- OTel Collector; receives OTLP from scafctl on :4317 / :4318
#
# Quick start:
#   docker compose up -d
#   scafctl run solution -f hello-world.yaml --otel-endpoint localhost:4317 --otel-insecure
#   open http://localhost:16686

services:
  jaeger:
    image: cr.jaegertracing.io/jaegertracing/all-in-one:latest
    environment:
      # Accept OTLP gRPC on the internal network (collector -> jaeger).
      - COLLECTOR_OTLP_ENABLED=true
    ports:
      - "16686:16686"   # Jaeger UI
      - "14250:14250"   # Jaeger native gRPC (optional, for direct export)
    restart: unless-stopped

  otel-collector:
    image: ghcr.io/open-telemetry/opentelemetry-collector-releases/opentelemetry-collector-contrib:0.105.0
    command: ["--config=/etc/otel/config.yaml"]
    volumes:
      - ./collector-config.yaml:/etc/otel/config.yaml:ro
    ports:
      - "4317:4317"   # OTLP gRPC (used by --otel-endpoint)
      - "4318:4318"   # OTLP HTTP
      - "8888:8888"   # Collector internal Prometheus metrics
    depends_on:
      - jaeger
    restart: unless-stopped
```
<!-- /tutorial-file -->

OpenTelemetry Collector pipeline (`collector-config.yaml`):

<!-- tutorial-file: operations/telemetry/collector-config.yaml -->
```yaml
# OTel Collector configuration for local scafctl development.
# Receives all three signals from scafctl via OTLP gRPC/HTTP and forwards traces to Jaeger.

receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 0.0.0.0:4317
      http:
        endpoint: 0.0.0.0:4318

processors:
  batch:
    timeout: 1s
    send_batch_size: 1024

  # Adds host metadata to every span/metric/log.
  resourcedetection:
    detectors: [env, system]
    timeout: 5s
    override: false

exporters:
  # Forward traces to Jaeger via OTLP gRPC.
  otlp/jaeger:
    endpoint: jaeger:4317
    tls:
      insecure: true

  # Debug exporter -- prints a short summary of each received batch to stdout.
  debug:
    verbosity: normal

service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [resourcedetection, batch]
      exporters: [otlp/jaeger, debug]

    metrics:
      receivers: [otlp]
      processors: [resourcedetection, batch]
      exporters: [debug]

    logs:
      receivers: [otlp]
      processors: [resourcedetection, batch]
      exporters: [debug]

  # Expose Collector's own internal metrics via Prometheus.
  telemetry:
    metrics:
      address: 0.0.0.0:8888
```
<!-- /tutorial-file -->

### Prerequisites

- Docker and Docker Compose

### Start the stack

From `scafctl-tutorials/operations/telemetry`:

```bash
docker compose up -d
```

Services started:

| Service | URL |
|---------|-----|
| Jaeger UI | http://localhost:16686 |
| OTel Collector (OTLP gRPC) | localhost:4317 |
| OTel Collector (OTLP HTTP) | localhost:4318 |
| Prometheus metrics (collector) | http://localhost:8888/metrics |

### Run a traced command

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 \
  scafctl run solution -f hello-world.yaml \
  --otel-insecure \
  --log-level debug
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
$env:OTEL_EXPORTER_OTLP_ENDPOINT = 'localhost:4317'
scafctl run solution -f hello-world.yaml `
  --otel-insecure `
  --log-level debug
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### View traces in Jaeger

1. Open http://localhost:16686
2. Select service **scafctl** from the dropdown
3. Click **Find Traces**
4. Click any trace to see the waterfall of spans

### Tear down

```bash
docker compose down
```

---

## Running with a Production Collector

Point scafctl at your organisation's OTLP endpoint (no `--otel-insecure` flag
for TLS-enabled collectors):

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl run solution -f hello-world.yaml \
  --otel-endpoint otel-collector.example.com:4317 \
  --log-level info
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl run solution -f hello-world.yaml `
  --otel-endpoint otel-collector.example.com:4317 `
  --log-level info
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

Use the environment variable in CI/CD pipelines instead of flags:

```yaml
# GitHub Actions
env:
  OTEL_EXPORTER_OTLP_ENDPOINT: otel-collector.example.com:4317
steps:
  - run: scafctl run solution -f hello-world.yaml --log-level info
```

---

## Resource Attributes

Every span, metric, and log record produced by scafctl includes:

| Attribute | Value |
|-----------|-------|
| `service.name` | `scafctl` (or embedder `BinaryName` / `telemetry.serviceName`) |
| `service.version` | Build version or embedder `VersionExtra.BuildVersion` (e.g. `1.2.3`) |
| `scafctl.engine.version` | Underlying `scafctl` Go module build version |
| `commit` | Git commit SHA |
| `build_time` | Binary build timestamp |
| `os.type` | Host OS (e.g. `darwin`, `linux`) |
| `host.name` | Hostname |

---

## Next Steps

- [Logging Tutorial](logging-tutorial.md) -- Log levels, formats, and file output
- [MCP Server Tutorial](mcp-server-tutorial.md) -- Host the MCP server and scrape `/metrics`
- [examples/telemetry/README.md](https://github.com/oakwood-commons/scafctl/blob/main/examples/telemetry/README.md) -- Local Jaeger + Collector setup
