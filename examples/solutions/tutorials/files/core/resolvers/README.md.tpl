# Resolver Tutorial

This lab folder contains the runnable solutions for the Resolver Tutorial.

## Files

- `hello.yaml`: Minimal static resolver example.
- `greet.yaml` + `params.yaml`: Parameterized greeting with default value and parameter file.
- `config.yaml`: Auto-inferred resolver dependencies across phases.
- `transform.yaml` / `enrich.yaml`: Multi-step value transformation pipelines.
- `validated-config.yaml` / `email-validator.yaml` / `conditional-validation.yaml`: Validation rules and error aggregation.
- `conditional.yaml` / `phase-condition.yaml`: Resolver-level and step-level `when` conditions.
- `fallback.yaml` / `messages-error.yaml`: Fallback chains and custom error messages.
- `http-example.yaml` / `optional-lookup.yaml` / `auth-api.yaml`: HTTP requests, acceptable status codes, and header templates.
- `env-config.yaml` / `feature-toggles.yaml` / `secrets.yaml` / `pipeline.yaml`: Common configuration and redaction patterns.
- `foreach-demo.yaml` / `foreach-filter-demo.yaml`: Array transformation and filtering with `forEach`.

## Run and Inspect

~~~{{ .shell }}
{{ .bin }} run resolver -f hello.yaml
{{ .bin }} run resolver -f greet.yaml -r user_name=Alice
{{ if .isWindows }}{{ .bin }} run resolver -f greet.yaml -r '@params.yaml'{{ else }}{{ .bin }} run resolver -f greet.yaml -r @params.yaml{{ end }}
{{ .bin }} run resolver -f config.yaml --progress=plain
{{ .bin }} run resolver -f transform.yaml -o json
{{ .bin }} run resolver -f env-config.yaml
{{ .bin }} run resolver -f pipeline.yaml -o json
{{ .bin }} run resolver doubled -f foreach-demo.yaml -o json
{{ .bin }} run resolver activeUsers -f foreach-filter-demo.yaml -o json
{{ .bin }} run resolver -f greet.yaml --interactive-params
{{ .bin }} run resolver -f config.yaml -o graph -i
~~~
