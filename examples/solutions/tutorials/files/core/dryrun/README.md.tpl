# Dry-Run Execution

This lab folder contains solutions demonstrating `--dry-run` WhatIf action plans, JSON reporting, `--verbose` materialized inputs, and conditional / `finally` actions.

## Files

- `basic-dryrun.yaml`: Multi-phase `exec` workflow without side effects under `--dry-run`.
- `conditional-dryrun.yaml`: Conditional `when` actions and `finally` cleanup actions under `--dry-run`.

## Preview Action Plans

~~~{{ .shell }}
# Goal: preview basic-dryrun.yaml planned actions as human text, JSON, and verbose inputs
{{ .bin }} run solution -f basic-dryrun.yaml --dry-run
{{ .bin }} run solution -f basic-dryrun.yaml --dry-run -o json
{{ .bin }} run solution -f basic-dryrun.yaml --dry-run --verbose

# Goal: preview conditional and finally action plans in JSON
{{ .bin }} run solution -f conditional-dryrun.yaml --dry-run -o json
~~~

Takeaway: `--dry-run` executes read-only resolvers for real and prints action `WhatIf` plans without performing any workflow mutations.
