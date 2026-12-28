# Solution Auto-Discovery

This lab folder demonstrates flag-free solution and action auto-discovery, non-scafctl `taskfile.yaml` skipping, and `--cwd` discovery.

## Files

- `solution.yaml`: Root solution discovered automatically by `{{ .bin }} run solution`, `validate`, and `test`.
- `actions.yaml`: Action file discovered first by `{{ .bin }} run action`.
- `taskfile.yaml`: Non-scafctl taskfile automatically skipped during discovery.
- `subfolder-demo/scafctl/solution.yaml`: Solution in a `scafctl/` subfolder discovered via `--cwd subfolder-demo`.

## Run Flag-Free Discovery Commands

~~~{{ .shell }}
{{ .bin }} validate
{{ .bin }} run solution
{{ .bin }} run action --list
{{ .bin }} run action check
{{ .bin }} test functional
{{ .bin }} run solution --cwd subfolder-demo
~~~
