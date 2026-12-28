# Authoring & Publishing Catalog Solutions

This lab folder contains the complete `service-scaffold` catalog solution (`configs/`, `templates/`, and `solution.yaml`) from the Publishing Solutions guide.

## Files

- `solution.yaml`: Distributable `service-scaffold` solution with typed parameters, `bundle.include`, `metadata.usage`, default and opt-in `clean` actions, and inline `spec.testing.cases`.
- `configs/dev.yaml` and `configs/prod.yaml`: Environment sizing files.
- `templates/service.yaml.tmpl`: Kubernetes Deployment Go template.

## Verify Locally Before Packaging

~~~{{ .shell }}
{{ .bin }} validate -f solution.yaml --strict
{{ .bin }} test -f solution.yaml
{{ .bin }} get solution -f solution.yaml --usage
{{ .bin }} package solution -f solution.yaml --dry-run
~~~

## Run Locally

~~~{{ .shell }}
{{ .bin }} run solution -f solution.yaml serviceName=billing-api environment=prod
{{ .bin }} run solution -f solution.yaml -a clean
~~~
