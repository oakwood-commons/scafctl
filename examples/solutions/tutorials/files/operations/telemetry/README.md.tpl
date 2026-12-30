# Telemetry (Traces, Metrics, Logs)

This lab folder contains a sample solution (`hello-world.yaml`), an OTLP configuration example (`telemetry-config.yaml`), and a local Docker Compose observability stack (`docker-compose.yaml` + `collector-config.yaml`).

## Files

- `hello-world.yaml`: Sample solution to execute with `--otel-endpoint`.
- `telemetry-config.yaml`: Persistent `telemetry:` config with OTLP/HTTP, private CA, custom headers, and auth provider settings.
- `docker-compose.yaml`: Local Jaeger and OpenTelemetry Collector stack.
- `collector-config.yaml`: OpenTelemetry Collector pipeline receiving OTLP gRPC (`:4317`) and HTTP (`:4318`).

## Validate Config and Sample Solution

~~~{{ .shell }}
# Goal: Validate the OTLP telemetry configuration and sample solution before starting Docker Compose.
{{ .bin }} config validate telemetry-config.yaml
{{ .bin }} validate -f hello-world.yaml
{{ .bin }} test -f hello-world.yaml
~~~

Takeaway: Checking config and tests offline catches bad collector URLs or schema typos before collecting live traces.

## Run Locally with Jaeger

Start the local stack, run a traced command, inspect traces at `http://localhost:16686`, and tear down when finished:

~~~{{ .shell }}
# Goal: Boot a local Jaeger + OpenTelemetry Collector stack, trace one solution run, then clean up.
docker compose up -d

{{ if .isWindows }}$env:OTEL_EXPORTER_OTLP_ENDPOINT = 'localhost:4317'
{{ .bin }} run solution -f hello-world.yaml `
  --otel-insecure `
  --log-level debug{{ else }}OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 \
  {{ .bin }} run solution -f hello-world.yaml \
  --otel-insecure \
  --log-level debug{{ end }}

docker compose down
~~~

Takeaway: Setting `OTEL_EXPORTER_OTLP_ENDPOINT` emits resolver, provider, and action spans without modifying solution YAML.
