# Eval Tutorial

This lab folder contains the data, template, and solution fixtures for `{{ .bin }} eval` and `{{ .bin }} validate`.

## Files

- `data.json`: Sample JSON dataset for `{{ .bin }} eval cel --file`.
- `greeting.tmpl`: Multi-line Go template for `{{ .bin }} eval template --template-file`.
- `config.tmpl` + `values.json`: Config template and values JSON for `{{ .bin }} eval template --template-file --file`.
- `sample-solution.yaml`: Valid solution file for `{{ .bin }} validate`.

## Run and Validate

~~~{{ .shell }}
# Evaluate CEL against a data file
{{ .bin }} eval cel --expression '_.items.filter(i, i.active).map(i, i.name)' --file data.json

# Render Go templates against inline data or a data file
{{ .bin }} eval template --template-file greeting.tmpl --data '{"name": "Alice", "items": ["task-1", "task-2", "task-3"]}'
{{ .bin }} eval template --template-file config.tmpl --file values.json

# Validate the sample solution
{{ .bin }} validate -f sample-solution.yaml
{{ .bin }} validate -f . -o quiet
~~~
