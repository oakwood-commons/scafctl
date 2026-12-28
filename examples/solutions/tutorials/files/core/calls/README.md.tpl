# Parameterized Calls Tutorial

This lab folder contains runnable solutions for `spec.calls` reusable provider requests.

## Files

- `calls-demo.yaml`: Reusable `greet` call with default and required arguments.
- `calls-validate.yaml`: Reusable `nonEmpty` validation call invoked from `validate.with` using `__self`.
- `calls-actions.yaml`: Workflow actions invoking a shared `announce` call with `dependsOn`.

## Validate and Run

~~~{{ .shell }}
{{ .bin }} validate -f calls-demo.yaml
{{ .bin }} run resolver -f calls-demo.yaml -o yaml

{{ .bin }} validate -f calls-validate.yaml
{{ .bin }} run resolver -f calls-validate.yaml -o json

{{ .bin }} validate -f calls-actions.yaml
{{ .bin }} run solution -f calls-actions.yaml
~~~
