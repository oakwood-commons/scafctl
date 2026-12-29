# Getting Started

This lab folder contains the runnable solutions for the Getting Started guide.

## Files

- `hello.yaml`: Minimal resolver + action solution (`static` + `exec`).
- `action-deps.yaml`: Parallel fan-out (`lint`, `test`) and fan-in (`package`) with `__actions` inference and `dependsOn`.

## Run the Solutions

~~~{{ .shell }}
{{ .bin }} run solution -f hello.yaml
{{ .bin }} run solution -f action-deps.yaml
{{ .bin }} run solution -f action-deps.yaml -o graph
{{ .bin }} run solution -f action-deps.yaml -o graph -i
~~~

## Inspect and Validate

~~~{{ .shell }}
{{ .bin }} validate -f hello.yaml
{{ .bin }} run resolver -f hello.yaml -o yaml
{{ .bin }} run resolver -f hello.yaml -i
{{ .bin }} run solution -f action-deps.yaml --dry-run
~~~
