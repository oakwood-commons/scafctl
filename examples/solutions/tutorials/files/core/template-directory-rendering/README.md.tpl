# Template Directory Rendering

This lab folder demonstrates batch-rendering a directory tree of Go templates with `directory` `list`, `go-template` `render-tree`, and `file` `write-tree`.

## Files

- `solution.yaml`: Reads `templates/*.tmpl`, renders entries with shared variables, strips `.tmpl`, and writes under `defaultOutputDir: ./output`.
- `templates/`: Template tree (`README.md.tmpl`, `config/app.yaml.tmpl`, `k8s/deployment.yaml.tmpl`, `k8s/service.yaml.tmpl`).

## Preview, Run, and Test

~~~{{ .shell }}
# Goal: validate, dry-run, materialize, redirect, and test template directory rendering
{{ .bin }} validate -f solution.yaml
{{ .bin }} run solution -f solution.yaml --dry-run
{{ .bin }} run solution -f solution.yaml
{{ .bin }} run solution -f solution.yaml --output-dir ./custom-output
{{ .bin }} test -f solution.yaml
~~~

Takeaway: `directory` `list` -> `go-template` `render-tree` -> `file` `write-tree` renders and writes an entire multi-folder template hierarchy in one solution.
