# File Provider

This lab folder contains runnable examples for reading, writing, and managing multi-file trees with the `file` provider.

## Files

- `config.yaml`: Sample YAML file read by `read-file.yaml`.
- `read-file.yaml`: Read and auto-parse `config.yaml` into structured data.
- `write-file.yaml`: Write `README.md` into `./output` using `defaultOutputDir`.
- `write-tree.yaml`: Write multiple files with per-entry conflict, deduplication, and backup strategies.

## Run and Preview

~~~{{ .shell }}
# Goal: Parse structured YAML files and preview single-file and conflict-aware multi-file tree writes.
{{ .bin }} run resolver -f read-file.yaml -o json
{{ .bin }} run solution -f write-file.yaml
{{ .bin }} run solution -f write-tree.yaml --dry-run -o json
{{ .bin }} run solution -f write-tree.yaml
~~~

Takeaway: `file` handles automatic parsing on reads and per-file conflict/deduplication policies on multi-file writes.
