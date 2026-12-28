# Plugin Auto-Fetching

This lab folder demonstrates implicit official plugin auto-fetching versus explicit `bundle.plugins` constraints required by `--strict`.

## Files

- `implicit-official.yaml`: Uses the official `exec` provider with no `bundle.plugins` entry.
- `pinned-official.yaml`: Declares `exec` in `bundle.plugins` so `--strict` validation, pre-fetching, and execution succeed.

## Validate, Install, and Run

~~~{{ .shell }}
# Implicit official auto-fetch (works in normal mode, rejected by --strict)
{{ .bin }} run resolver -f implicit-official.yaml -o json
{{ .bin }} validate --strict -f implicit-official.yaml

# Explicit plugin declaration for deterministic CI runs
{{ .bin }} validate --strict -f pinned-official.yaml
{{ .bin }} plugins install -f pinned-official.yaml
{{ .bin }} run resolver -f pinned-official.yaml --strict -o json
{{ .bin }} plugins list
~~~
