# Reference-Data Lookups

This lab folder contains runnable solutions and a JSON dataset demonstrating taxonomy lookups by composing `static`, `file`, and `cel`.

## Files

- `inline-lookup.yaml`: Inline `static` lookup table with guarded `in` fallback.
- `regions.json`: Curated JSON taxonomy file.
- `lookup.yaml`: Combined inline + local-file (`file` `read` with `parse: json`) lookup solution.

## Run and Inspect

~~~{{ .shell }}
# Goal: resolve region metadata from an inline lookup map
{{ .bin }} run resolver -f inline-lookup.yaml
{{ .bin }} run resolver -f inline-lookup.yaml -r region=eu-west

# Goal: resolve region metadata from regions.json with fallback handling for unknown keys
{{ .bin }} run resolver -f lookup.yaml
{{ .bin }} run resolver -f lookup.yaml -r region=eu-west
{{ .bin }} run resolver -f lookup.yaml -r region=antarctica
~~~

Takeaway: Guarded `in` checks plus `file` `parse: json` let solutions query external taxonomy datasets deterministically.
