---
title: "Telemetry (Traces, Metrics, Logs)"
weight: 96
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

### Flags (per-invocation)

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Point at a local OTel Collector (gRPC default)
scafctl run solution -f solution.yaml \
  --otel-endpoint localhost:4317 \
  --otel-insecure          # disable TLS (development only)

# Override with environment variables (OTLP/HTTP)
OTEL_EXPORTER_OTLP_ENDPOINT=https://otel.example.com \
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf \
  scafctl run solution -f solution.yaml
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Point at a local OTel Collector
scafctl run solution -f solution.yaml `
  --otel-endpoint localhost:4317 `
  --otel-insecure          # disable TLS (development only)

# Override with environment variable instead
$env:OTEL_EXPORTER_OTLP_ENDPOINT = 'localhost:4317'
scafctl run solution -f solution.yaml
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

~~~yaml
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
scafctl run solution -f solution.yaml \
  --log-level debug \
  --log-format json \
  --otel-endpoint localhost:4317 \
  --otel-insecure
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl run solution -f solution.yaml `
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
# Start local Jaeger (see examples/telemetry/ for Docker Compose)
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 \
  scafctl run solution -f solution.yaml --otel-insecure
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Start local Jaeger (see examples/telemetry/ for Docker Compose)
$env:OTEL_EXPORTER_OTLP_ENDPOINT = 'localhost:4317'
scafctl run solution -f solution.yaml --otel-insecure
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

The `examples/telemetry/` directory contains a ready-to-use Docker Compose stack
with Jaeger (all-in-one) and an OTel Collector.

### Prerequisites

- Docker and Docker Compose

### Start the stack

```bash
cd examples/telemetry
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
  scafctl run solution -f examples/actions/hello-world.yaml \
  --otel-insecure \
  --log-level debug
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
$env:OTEL_EXPORTER_OTLP_ENDPOINT = 'localhost:4317'
scafctl run solution -f examples/actions/hello-world.yaml `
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
cd examples/telemetry
docker compose down
```

---

## Running with a Production Collector

Point scafctl at your organisation's OTLP endpoint (no `--otel-insecure` flag
for TLS-enabled collectors):

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl run solution -f solution.yaml \
  --otel-endpoint otel-collector.example.com:4317 \
  --log-level info
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl run solution -f solution.yaml `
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
  - run: scafctl run solution -f solution.yaml --log-level info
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
