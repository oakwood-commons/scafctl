# HCL Provider

This lab folder contains runnable examples for parsing, auditing, formatting, validating, and generating Terraform/OpenTofu HCL with the `hcl` provider.

## Files

- `main.tf`: Sample Terraform configuration parsed by `audit-hcl.yaml`.
- `parse-hcl.yaml`: Parse inline HCL variable definitions.
- `audit-hcl.yaml`: Parse `main.tf` and summarize variables, resources, modules, and backend settings with CEL.
- `fmt-hcl.yaml`: Format unformatted HCL content into canonical style.
- `generate-hcl.yaml`: Generate both native HCL and Terraform JSON (`.tf.json`) from structured blocks.
- `format-input.yaml`: Direct provider input payload for `{{ .bin }} run provider hcl`.

## Run the Solutions and Direct Provider

~~~{{ .shell }}
# Goal: Parse, audit, format, and generate HCL or `.tf.json` both via solutions and direct `run provider hcl`.
{{ .bin }} run resolver -f parse-hcl.yaml -o json
{{ .bin }} run resolver -f audit-hcl.yaml -o json
{{ .bin }} run resolver -f fmt-hcl.yaml -o json
{{ .bin }} run resolver -f generate-hcl.yaml -o json
{{ if .isWindows }}{{ .bin }} run provider hcl --input '@format-input.yaml' -o json{{ else }}{{ .bin }} run provider hcl --input @format-input.yaml -o json{{ end }}
~~~

Takeaway: The `hcl` provider inspects and emits Terraform/OpenTofu HCL safely without shelling out to external binaries.
