# Solution Auto-Discovery

This lab folder demonstrates flag-free solution and action auto-discovery, non-scafctl `taskfile.yaml` skipping, and `--cwd` discovery.

## Files

- `solution.yaml`: Root solution discovered automatically by `{{ .bin }} run solution`, `validate`, and `test`.
- `actions.yaml`: Action file discovered first by `{{ .bin }} run action`.
- `taskfile.yaml`: Non-scafctl taskfile automatically skipped during discovery.
- `subfolder-demo/scafctl/solution.yaml`: Solution in a `scafctl/` subfolder discovered via `--cwd subfolder-demo`.

## Run Flag-Free Discovery Commands

~~~{{ .shell }}
# Goal: validate and run the auto-discovered root solution.yaml without -f
{{ .bin }} validate
{{ .bin }} run solution

# Goal: list and run actions from the auto-discovered actions.yaml
{{ .bin }} run action --list
{{ .bin }} run action check

# Goal: run tests and target a nested subfolder solution with --cwd
{{ .bin }} test functional
{{ .bin }} run solution --cwd subfolder-demo
~~~

Takeaway: `{{ .bin }}` auto-discovers `solution.yaml` / `actions.yaml` across `.`, `scafctl/`, and `.scafctl/`, while skipping non-scafctl `taskfile.yaml` files.
