# Credential Injection and Redaction

This lab folder contains the runnable solutions and input fixtures for `scrt:` and `tkn:` credential injection and dry-run redaction.

## Files

- `deploy-service.yaml`: Nested `scrt:` and `tkn:` references in `spec.calls` headers and `exec` `env`.
- `inputs.yaml`: Input file with `scrt:` header reference for `{{ .bin }} run provider`.
- `sensitive-resolver.yaml`: Resolver marked `sensitive: true` formatting a `Bearer` token from `tkn: github`.

## Render and Preview Safely

~~~{{ .shell }}
{{ .bin }} validate -f deploy-service.yaml
{{ .bin }} render solution -f deploy-service.yaml -o yaml
{{ .bin }} run solution -f deploy-service.yaml --dry-run -o json

{{ .bin }} validate -f sensitive-resolver.yaml
{{ .bin }} render solution -f sensitive-resolver.yaml -o yaml

{{ if .isWindows }}{{ .bin }} run provider http '@inputs.yaml' --dry-run -o json{{ else }}{{ .bin }} run provider http @inputs.yaml --dry-run -o json{{ end }}
~~~

## Store Secrets Interactively

~~~{{ .shell }}
{{ .bin }} secrets set -i
{{ .bin }} secrets set api-token -i
~~~
