# Reference-Data Lookups

This lab folder contains runnable solutions and a JSON dataset demonstrating taxonomy lookups by composing `static`, `file`, and `cel`.

## Files

- `inline-lookup.yaml`: Inline `static` lookup table with guarded `in` fallback.
- `regions.json`: Curated JSON taxonomy file.
- `lookup.yaml`: Combined inline + local-file (`file` `read` with `parse: json`) lookup solution.

## Run and Inspect

~~~{{ .shell }}
# Run the inline table example
{{ .bin }} run resolver -f inline-lookup.yaml -o json
{{ .bin }} run resolver -f inline-lookup.yaml -r region=eu-west -o json

# Run the combined inline + local file example
{{ .bin }} run resolver -f lookup.yaml -o json
{{ .bin }} run resolver -f lookup.yaml -r region=eu-west -o json
{{ .bin }} run resolver -f lookup.yaml -r region=antarctica -o json
~~~
