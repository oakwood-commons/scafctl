# Getting Started

This lab folder contains the runnable solutions for the Getting Started guide.

## Files

- `hello.yaml`: Minimal resolver + action solution (`static` + `exec`).
- `action-deps.yaml`: Automatic action dependency inference via `__actions`.

## Run the Solutions

~~~{{ .shell }}
{{ .bin }} run solution -f hello.yaml
{{ .bin }} run solution -f action-deps.yaml
~~~

## Inspect and Validate

~~~{{ .shell }}
{{ .bin }} validate -f hello.yaml
{{ .bin }} run resolver -f hello.yaml -o yaml
{{ .bin }} run solution -f action-deps.yaml --dry-run
~~~
