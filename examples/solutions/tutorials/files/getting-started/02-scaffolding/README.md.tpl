# Solution Scaffolding

This lab folder contains a baseline scaffold produced by `{{ .bin }} new solution` and a customized file-generator solution with `defaultOutputDir` and inline functional tests.

## Files

- `my-app.yaml`: Output of `{{ .bin }} new solution my-app -d "My application configuration"`.
- `project-generator.yaml`: Customized file-writing scaffold with `defaultOutputDir: ./output` and `spec.testing.cases`.

## Validate, Test, and Run

~~~{{ .shell }}
# Goal: validate, test, and run the baseline scaffolded solution
{{ .bin }} validate -f my-app.yaml
{{ .bin }} test -f my-app.yaml
{{ .bin }} run solution -f my-app.yaml

# Goal: validate, test, and run the customized file-generator scaffold
{{ .bin }} validate -f project-generator.yaml
{{ .bin }} test -f project-generator.yaml
{{ .bin }} run solution -f project-generator.yaml appName=billing-api environment=prod
~~~

Takeaway: Newly scaffolded solutions pass `--strict` validation and ship with ready-to-run `spec.testing.cases` sandboxes.

## Scaffold Your Own Solution

~~~{{ .shell }}
# Goal: open the interactive scaffolding wizard or browse providers/examples
{{ .bin }} new solution -i
{{ .bin }} get provider -i
{{ .bin }} get examples --category solutions -i

# Goal: scaffold a new solution non-interactively with selected providers
{{ if .isWindows }}{{ .bin }} new solution api-collector `
  -d "Collect data from APIs" `
  --providers http,exec,go-template `
  --output-file api-collector.yaml{{ else }}{{ .bin }} new solution api-collector \
  -d "Collect data from APIs" \
  --providers http,exec,go-template \
  --output-file api-collector.yaml{{ end }}
~~~

Takeaway: Choose `-i` for live YAML preview while scaffolding, or pass `--providers` flags directly for scripted setup.
