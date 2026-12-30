# REST API Server

This lab folder contains an API server configuration (`api-server-config.yaml`) and a sample solution (`demo-solution.yaml`) for testing `{{ .bin }} serve` endpoints.

## Files

- `api-server-config.yaml`: Full REST API server configuration (CORS, rate limiting, host allowlist, sandbox, audit).
- `demo-solution.yaml`: Sample solution to package into the local catalog for `/v1/solutions/*` requests.

## Validate and Package the Demo Solution

The REST API server's default loader accepts catalog references and URLs rather than arbitrary server filesystem paths. Package `demo-solution.yaml` into your local catalog first:

~~~{{ .shell }}
# Goal: Validate the server config and package the demo solution into your local catalog before starting `serve`.
{{ .bin }} config validate api-server-config.yaml
{{ .bin }} validate -f demo-solution.yaml
{{ .bin }} test -f demo-solution.yaml
{{ .bin }} package solution -f demo-solution.yaml
~~~

Takeaway: Packaging the demo solution beforehand ensures the API server can resolve `demo-solution@1.0.0` from the catalog.

## Start the Server and Query Endpoints

Start the server in one terminal:

~~~{{ .shell }}
# Goal: Start the REST API server on port 8080 using the hardened demo configuration.
{{ .bin }} serve --config api-server-config.yaml
~~~

Query endpoints from another terminal:

~~~{{ .shell }}
# Goal: Exercise health, discovery, lint, render, dry-run, and CEL evaluation REST endpoints.
curl http://localhost:8080/health
curl http://localhost:8080/v1/providers
curl http://localhost:8080/v1/openapi.json

{{ if .isWindows }}curl.exe -X POST http://localhost:8080/v1/solutions/lint `
  -H "Content-Type: application/json" `
  -d '{"path": "demo-solution@1.0.0"}'

curl.exe -X POST http://localhost:8080/v1/solutions/render `
  -H "Content-Type: application/json" `
  -d '{"path": "demo-solution@1.0.0", "params": {"name": "test"}}'

curl.exe -X POST http://localhost:8080/v1/solutions/dryrun `
  -H "Content-Type: application/json" `
  -d '{"path": "demo-solution@1.0.0", "verbose": true}'

curl.exe -X POST http://localhost:8080/v1/eval/cel `
  -H "Content-Type: application/json" `
  -d '{"expression": "1 + 2"}'{{ else }}curl -X POST http://localhost:8080/v1/solutions/lint \
  -H "Content-Type: application/json" \
  -d '{"path": "demo-solution@1.0.0"}'

curl -X POST http://localhost:8080/v1/solutions/render \
  -H "Content-Type: application/json" \
  -d '{"path": "demo-solution@1.0.0", "params": {"name": "test"}}'

curl -X POST http://localhost:8080/v1/solutions/dryrun \
  -H "Content-Type: application/json" \
  -d '{"path": "demo-solution@1.0.0", "verbose": true}'

curl -X POST http://localhost:8080/v1/eval/cel \
  -H "Content-Type: application/json" \
  -d '{"expression": "1 + 2"}'{{ end }}
~~~

Takeaway: Every endpoint shares the same domain validation, rendering, and CEL evaluation logic as the CLI.
