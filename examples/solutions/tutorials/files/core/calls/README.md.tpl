# Parameterized Calls Tutorial

This lab folder contains runnable solutions for `spec.calls` reusable provider requests.

## Files

- `calls-demo.yaml`: Reusable `greet` call with default and required arguments.
- `calls-validate.yaml`: Reusable `nonEmpty` validation call invoked from `validate.with` using `__self`.
- `calls-actions.yaml`: Workflow actions invoking a shared `announce` call with `dependsOn`.

## Validate and Run

~~~{{ .shell }}
# Goal: validate and run reusable calls inside resolve.with
{{ .bin }} validate -f calls-demo.yaml
{{ .bin }} run resolver -f calls-demo.yaml

# Goal: validate and run a reusable validation call in validate.with
{{ .bin }} validate -f calls-validate.yaml
{{ .bin }} run resolver -f calls-validate.yaml

# Goal: validate and run reusable calls across workflow.actions
{{ .bin }} validate -f calls-actions.yaml
{{ .bin }} run solution -f calls-actions.yaml
~~~

Takeaway: `spec.calls` shares typed, argument-isolated provider templates across resolvers, validations, and actions without duplicating input maps.
