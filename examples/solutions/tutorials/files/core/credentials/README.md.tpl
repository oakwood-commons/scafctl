# Credential Injection and Redaction

This lab folder contains the runnable solutions and input fixtures for `scrt:` and `tkn:` credential injection and dry-run redaction.

## Files

- `deploy-service.yaml`: Nested `scrt:` and `tkn:` references in `spec.calls` headers and `exec` `env`.
- `inputs.yaml`: Input file with `scrt:` header reference for `{{ .bin }} run provider`.
- `sensitive-resolver.yaml`: Resolver marked `sensitive: true` formatting a `Bearer` token from `tkn: github`.

## Render and Preview Safely

~~~{{ .shell }}
# Goal: validate, render, and dry-run deploy-service.yaml while verifying secret redaction
{{ .bin }} validate -f deploy-service.yaml
{{ .bin }} render solution -f deploy-service.yaml -o yaml
{{ .bin }} run solution -f deploy-service.yaml --dry-run -o json

# Goal: inspect how sensitive: true redacts resolved token outputs
{{ .bin }} validate -f sensitive-resolver.yaml
{{ .bin }} render solution -f sensitive-resolver.yaml -o yaml

# Goal: dry-run an individual provider with scrt: inputs
{{ if .isWindows }}{{ .bin }} run provider http '@inputs.yaml' --dry-run -o json{{ else }}{{ .bin }} run provider http @inputs.yaml --dry-run -o json{{ end }}
~~~

Takeaway: `scrt:` and `tkn:` references stay redacted across `render`, `--dry-run`, and `sensitive: true` human outputs.

## Store Secrets Interactively

~~~{{ .shell }}
# Goal: store encrypted secrets interactively without leaking values into shell history
{{ .bin }} secrets set -i
{{ .bin }} secrets set api-token -i
~~~

Takeaway: `secrets set -i` prompts with masked input and encrypts values in your local store.
