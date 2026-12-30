# Validation Patterns

This lab folder contains runnable examples for regex validation, CEL validation, cross-field rules, action `resultSchema`, JSON Schema validation (`validate schema`), and two-phase cross-resolver validation.

## Files

- `regex-patterns.yaml`: Regex matching (`match`, `notMatch`) for emails, semver, and Kubernetes names.
- `cel-validation.yaml`: CEL expressions and multi-rule password checks.
- `cross-field.yaml`: Cross-resolver validation between `min_replicas`/`max_replicas` and `environment`/`replicas`.
- `result-schema.yaml`: Action `resultSchema` enforcement with JSON Schema constraints.
- `schema.json` and `data.json`: Arbitrary JSON Schema and conforming payload for `{{ .bin }} validate schema`.
- `two-phase-regions.yaml`: Inline + deferred cross-resolver validation (`region` vs `backupRegion`).

## Run Validation Labs

~~~{{ .shell }}
# Goal: run regex, CEL, and cross-resolver validation examples
{{ .bin }} run resolver -f regex-patterns.yaml
{{ .bin }} run resolver -f cel-validation.yaml
{{ .bin }} run resolver -f cross-field.yaml

# Goal: enforce an action resultSchema and validate external JSON against schema.json
{{ .bin }} run solution -f result-schema.yaml
{{ .bin }} validate schema --schema schema.json --data data.json

# Goal: verify two-phase cross-resolver validation passes with distinct primary and backup regions
{{ .bin }} run resolver -f two-phase-regions.yaml -r region=us-east1 -r backupRegion=us-west1
~~~

Takeaway: Combine inline `validate.with` rules, deferred cross-resolver rules, and action `resultSchema` to catch bad inputs and malformed outputs early.
