# Plugin Auto-Fetching

This lab folder demonstrates implicit official plugin auto-fetching versus explicit `bundle.plugins` constraints required by `--strict`.

## Files

- `implicit-official.yaml`: Uses the official `exec` provider with no `bundle.plugins` entry.
- `pinned-official.yaml`: Declares `exec` in `bundle.plugins` so `--strict` validation, pre-fetching, and execution succeed.

## Validate, Install, and Run

~~~{{ .shell }}
# Goal: Observe implicit plugin auto-fetching in normal mode and why `--strict` rejects unpinned plugins.
{{ .bin }} run resolver -f implicit-official.yaml -o json
{{ .bin }} validate --strict -f implicit-official.yaml

# Goal: Pin the plugin in `bundle.plugins`, pre-install it, and run cleanly with `--strict`.
{{ .bin }} validate --strict -f pinned-official.yaml
{{ .bin }} plugins install -f pinned-official.yaml
{{ .bin }} run resolver -f pinned-official.yaml --strict -o json
{{ .bin }} plugins list
~~~

Takeaway: Explicit `bundle.plugins` constraints plus `plugins install` make CI builds reproducible and offline-safe under `--strict`.
