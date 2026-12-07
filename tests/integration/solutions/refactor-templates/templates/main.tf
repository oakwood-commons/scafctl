locals {
  environment = "{{ ._.environment }}"
  service_tag = "{{ ._.appName }}-{{ ._.environment }}"
}
