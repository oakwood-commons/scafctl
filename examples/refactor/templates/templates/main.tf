# External Terraform template referencing the `environment` resolver.
# Renamed alongside solution.yaml when `--include-templates` is passed.
locals {
  environment = "{{ ._.environment }}"
  service_tag = "{{ ._.appName }}-{{ ._.environment }}"
}
