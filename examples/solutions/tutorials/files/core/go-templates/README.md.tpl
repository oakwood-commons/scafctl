# Go Templates Tutorial

This lab folder contains runnable Go template solutions and template fixtures from the Go Templates Tutorial.

## Files

- `template-basics.yaml`: Minimal `go-template` resolver example.
- `template-conditionals.yaml`: Branching with `if`, `else if`, `else`, and `-r env=...`.
- `template-loops.yaml`: Iterating over lists with `range`.
- `template-maps.yaml`: Iterating over map entries.
- `template-whitespace.yaml`: Comparing untrimmed vs trimmed templates.
- `template-from-file.yaml` + `templates/config.yaml.tmpl`: Reading a template file and writing `./output/config.yaml`.
- `template-missing-keys.yaml`: Comparing `missingKey` default vs `"error"`.
- `template-extra-data.yaml`: Injecting ad-hoc `data` into template context.
- `template-delimiters.yaml`: Custom `leftDelim` / `rightDelim` (`<%` / `%>`).
- `template-tmpl-field.yaml`: Inline `tmpl:` vs `expr:` in action inputs.
- `template-foreach.yaml`: Generating per-service files under `./output/services/` with `forEach`.
- `render-tree-demo.yaml` + `render-tree/`: Batch directory rendering with `render-tree` and `write-tree`.
- `template-readme-generator.yaml`: Full README generator writing `./output/README.md`.
- `template-sprig.yaml`, `template-tohcl.yaml`, `template-yaml.yaml`, `slugify-demo.yaml`, `author-functions-demo.yaml`: Sprig, HCL, YAML, DNS slugify, and author-defined `spec.functions` examples.

## Run and Inspect

~~~{{ .shell }}
{{ .bin }} run resolver -f template-basics.yaml -e _.greeting -o yaml
{{ .bin }} run resolver -f template-conditionals.yaml -r env=production -e _.deployment_config -o yaml
{{ .bin }} run resolver -f template-whitespace.yaml -e _.with_trim -o yaml
{{ .bin }} run resolver silent_mode -f template-missing-keys.yaml -o yaml
{{ .bin }} run solution -f template-from-file.yaml
{{ .bin }} run solution -f template-foreach.yaml
{{ .bin }} run solution -f render-tree-demo.yaml
{{ .bin }} run solution -f template-readme-generator.yaml
{{ .bin }} run resolver -f template-tohcl.yaml -e _.hclOutput -o yaml
{{ .bin }} run resolver -f author-functions-demo.yaml -o json
{{ .bin }} get template functions -i
{{ .bin }} get template functions --custom -i
~~~
