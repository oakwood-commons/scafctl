# Output Directory

This lab folder demonstrates `--output-dir`, `spec.workflow.defaultOutputDir`, `~` home directory expansion, `__outputDir`, and `__cwd`.

## Files

- `source.txt`: Input file read from CWD by resolvers.
- `solution.yaml`: Separates CWD reads from `--output-dir` writes and uses `__cwd`.
- `generator.yaml`: Multi-file generator declaring `defaultOutputDir: my-project` with `write-tree` and `__outputDir`.

## Run with Output Directory Controls

~~~{{ .shell }}
{{ .bin }} run solution -f solution.yaml --output-dir ./demo-output --dry-run
{{ .bin }} run solution -f solution.yaml --output-dir ./demo-output

{{ .bin }} run solution -f generator.yaml
{{ .bin }} run solution -f generator.yaml --output-dir ./custom-project
~~~
