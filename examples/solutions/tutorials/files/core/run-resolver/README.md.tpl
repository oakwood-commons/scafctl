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
{{ .bin }} run resolver -f demo.yaml -o json
{{ .bin }} run resolver endpoint -f dep-demo.yaml -o json
{{ .bin }} run resolver -f dep-demo.yaml --graph
{{ .bin }} run resolver -f plan-aware.yaml -o json
# phases-demo.yaml intentionally exceeds the valid port range (68000 > 65535):
# 'run resolver' prints the value with a warning (exit 0); 'validate resolver' fails the gate (exit 2)
{{ .bin }} run resolver -f phases-demo.yaml -o json
{{ .bin }} validate resolver -f phases-demo.yaml -o json
{{ .bin }} run resolver -f param-demo.yaml environment=staging -o json
{{ if .isWindows }}{{ .bin }} run resolver -f param-demo.yaml '@params.yaml' -o json{{ else }}{{ .bin }} run resolver -f param-demo.yaml @params.yaml -o json{{ end }}
{{ .bin }} run resolver -f param-string-demo.yaml billingId=00042 regions=us-east-1,us-west-2 -o json
~~~
