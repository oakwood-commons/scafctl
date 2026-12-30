# Eval Tutorial

This lab folder contains the data, template, and solution fixtures for `{{ .bin }} eval` and `{{ .bin }} validate`.

## Files

- `data.json`: Sample JSON dataset for `{{ .bin }} eval cel --file`.
- `greeting.tmpl`: Multi-line Go template for `{{ .bin }} eval template --template-file`.
- `config.tmpl` + `values.json`: Config template and values JSON for `{{ .bin }} eval template --template-file --file`.
- `sample-solution.yaml`: Valid solution file for `{{ .bin }} validate`.

## Run and Validate

~~~{{ .shell }}
# Goal: evaluate a CEL expression against a local JSON dataset
{{ .bin }} eval cel --expression '_.items.filter(i, i.active).map(i, i.name)' --file data.json

# Goal: render Go templates against inline JSON or a values file
{{ .bin }} eval template --template-file greeting.tmpl --data '{"name": "Alice", "items": ["task-1", "task-2", "task-3"]}'
{{ .bin }} eval template --template-file config.tmpl --file values.json

# Goal: validate sample-solution.yaml and check the directory silently
{{ .bin }} validate -f sample-solution.yaml
{{ .bin }} validate -f . -o quiet
~~~

Takeaway: `eval cel` and `eval template` let you test expressions and templates in isolation before wiring them into a solution.
