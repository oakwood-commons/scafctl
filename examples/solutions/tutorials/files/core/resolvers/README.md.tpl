# Resolver Tutorial

This lab folder contains 9 progressive solutions covering the 3-stage resolver pipeline (`resolve -> transform -> validate`), parameters, dependencies, validation, conditions, fallbacks, HTTP lookups, `forEach` iteration, and `sensitive` redaction.

## Files

- `hello.yaml`: Minimal static resolver (`-o auto` flat `KEY / VALUE` table).
- `greet.yaml` + `params.yaml`: CLI parameters (`parameter` with `default`), `@params.yaml`, and `--interactive-params`.
- `config.yaml`: Auto-inferred DAG dependencies across waves (`-o auto` tree view for nested objects).
- `transform.yaml`: Chained `transform` steps using `__self` and `map.merge`.
- `validation.yaml`: Single-rule, multi-rule aggregated, and `when`-gated validation rules.
- `conditional.yaml`: Resolver-level and transform-step `when` conditions.
- `fallback.yaml`: `resolve.with` fallback chain, conditional `continueOnError`, and custom `messages.error`.
- `http-lookup.yaml`: Read-only HTTP GET lookups, `acceptableStatusCodes: [200, 404]`, and `sensitive: true` auth headers.
- `pipeline.yaml`: `forEach` filtering/formatting combined with `sensitive: true` table redaction.

## Run and Inspect

~~~{{ .shell }}
# Goal: run a minimal static resolver and observe -o auto table formatting
{{ .bin }} run resolver -f hello.yaml

# Goal: override a parameter from the CLI and inspect the updated greeting
{{ .bin }} run resolver -f greet.yaml -r user_name=Alice

# Goal: load parameters from a YAML file
{{ if .isWindows }}{{ .bin }} run resolver -f greet.yaml -r '@params.yaml'{{ else }}{{ .bin }} run resolver -f greet.yaml -r @params.yaml{{ end }}

# Goal: observe -o auto switch to a tree view for nested objects and show wave progress
{{ .bin }} run resolver -f config.yaml --progress=plain

# Goal: verify multi-step __self transforms in transform.yaml
{{ .bin }} run resolver -f transform.yaml

# Goal: trigger multi-rule validation warnings and compare validate resolver exit code
{{ .bin }} run resolver -f validation.yaml -r email=not-an-email.test
{{ .bin }} validate resolver -f validation.yaml -r port=80

# Goal: test conditional execution when switching environments
{{ .bin }} run resolver -f conditional.yaml -r env=production

# Goal: verify fallback recovery from a missing local file to static defaults
{{ .bin }} run resolver -f fallback.yaml

# Goal: run read-only HTTP lookups without extra projection flags
{{ .bin }} run resolver -f http-lookup.yaml

# Goal: inspect forEach filtering and sensitive redaction in table vs revealed output
{{ .bin }} run resolver -f pipeline.yaml
{{ .bin }} run resolver -f pipeline.yaml --show-sensitive
~~~

Takeaway: `run resolver` executes `resolve -> transform -> validate` per resolver in DAG waves and adapts `-o auto` formatting from flat tables to trees automatically; pass `validate resolver` when validation failures should exit non-zero.

## Interactive Exploration

~~~{{ .shell }}
# Goal: fill parameter values using the schema-driven terminal form
{{ .bin }} run resolver -f greet.yaml --interactive-params

# Goal: inspect the resolver dependency DAG interactively
{{ .bin }} run resolver -f config.yaml -o graph -i
~~~

Takeaway: `--interactive-params` prompts for declared parameters and `-o graph -i` lets you drill into resolver phases and outputs interactively.
