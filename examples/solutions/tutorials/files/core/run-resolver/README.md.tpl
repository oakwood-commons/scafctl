# Run Resolver Tutorial

This lab folder contains the runnable solutions for inspecting and debugging resolvers with `{{ .bin }} run resolver` and `{{ .bin }} validate resolver`.

## Files

- `demo.yaml`: Multi-resolver example for running all or selected resolvers.
- `dep-demo.yaml`: Transitive dependency resolution and `--graph` visualization.
- `plan-aware.yaml`: Pre-execution `__plan` topology checks.
- `phases-demo.yaml`: Resolve -> transform -> validate phases and `--skip-transform` / `--on-validation-error`.
- `param-demo.yaml` + `params.yaml`: Passing CLI parameters and parameter files.
- `param-default-demo.yaml`: Default values on the `parameter` provider.
- `param-string-demo.yaml`: Explicit `type: string` and `type: csv` parameter coercion.

## Run and Inspect

~~~{{ .shell }}
# Goal: run all resolvers or scope execution to one target resolver and view its DAG
{{ .bin }} run resolver -f demo.yaml
{{ .bin }} run resolver endpoint -f dep-demo.yaml
{{ .bin }} run resolver -f dep-demo.yaml --graph
{{ .bin }} run resolver -f plan-aware.yaml -o json

# Goal: compare run resolver (warn, exit 0) vs validate resolver (error, exit 2) on port=68000
{{ .bin }} run resolver -f phases-demo.yaml
{{ .bin }} validate resolver -f phases-demo.yaml

# Goal: pass parameters via positional key=value, @params.yaml, and explicit type coercions
{{ .bin }} run resolver -f param-demo.yaml environment=staging
{{ if .isWindows }}{{ .bin }} run resolver -f param-demo.yaml '@params.yaml'{{ else }}{{ .bin }} run resolver -f param-demo.yaml @params.yaml{{ end }}
{{ .bin }} run resolver -f param-string-demo.yaml billingId=00042 regions=us-east-1,us-west-2 -o json
~~~

Takeaway: `run resolver` surfaces warnings without blocking inspection, while `--graph` and `validate resolver` expose topology and strict validation gates.
