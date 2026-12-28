# Directory Provider

This lab folder contains runnable examples for listing directories, filtering and hashing files, and creating directory trees with `directory`.

## Files

- `list-dir.yaml`: List entries in the current directory.
- `scan-configs.yaml`: Recursively list `config/*.yaml` with file contents and SHA-256 checksums, then summarize with CEL.
- `create-dirs.yaml`: Create `./output/reports/2026` using `defaultOutputDir` and `mkdir`.
- `config/`: Sample YAML files (`app.yaml`, `logging.yaml`) scanned by `scan-configs.yaml`.

## Run and Preview

~~~{{ .shell }}
{{ .bin }} run resolver -f list-dir.yaml -o json
{{ .bin }} run resolver -f scan-configs.yaml -o json
{{ .bin }} run solution -f create-dirs.yaml --dry-run
{{ .bin }} run solution -f create-dirs.yaml
~~~
