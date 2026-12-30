# Authoring & Publishing Catalog Solutions

This lab folder contains the complete `service-scaffold` catalog solution (`configs/`, `templates/`, and `solution.yaml`) from the Publishing Solutions guide.

## Files

- `solution.yaml`: Distributable `service-scaffold` solution with typed parameters, `bundle.include`, `metadata.usage`, default and opt-in `clean` actions, and inline `spec.testing.cases`.
- `configs/dev.yaml` and `configs/prod.yaml`: Environment sizing files.
- `templates/service.yaml.tmpl`: Kubernetes Deployment Go template.

## Verify Locally Before Packaging

~~~{{ .shell }}
# Goal: validate strictly, run sandboxed functional tests, and inspect consumer usage
{{ .bin }} validate -f solution.yaml --strict
{{ .bin }} test -f solution.yaml
{{ .bin }} get solution -f solution.yaml --usage

# Goal: preview bundled files before creating an OCI catalog artifact
{{ .bin }} package solution -f solution.yaml --dry-run
~~~

Takeaway: Every distributable catalog solution should pass `validate --strict`, `test`, and `package --dry-run` before publishing.

## Run Locally

~~~{{ .shell }}
# Goal: run service-scaffold with prod sizing and clean up generated output afterwards
{{ .bin }} run solution -f solution.yaml serviceName=billing-api environment=prod
{{ .bin }} run solution -f solution.yaml -a clean
~~~

Takeaway: Opt-in `-a clean` actions give consumers a predictable way to tear down scaffolded outputs.
