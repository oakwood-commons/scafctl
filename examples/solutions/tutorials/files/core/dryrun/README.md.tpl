# Dry-Run Execution

This lab folder contains solutions demonstrating `--dry-run` WhatIf action plans, JSON reporting, `--verbose` materialized inputs, and conditional / `finally` actions.

## Files

- `basic-dryrun.yaml`: Multi-phase `exec` workflow without side effects under `--dry-run`.
- `conditional-dryrun.yaml`: Conditional `when` actions and `finally` cleanup actions under `--dry-run`.

## Preview Action Plans

~~~{{ .shell }}
{{ .bin }} run solution -f basic-dryrun.yaml --dry-run
{{ .bin }} run solution -f basic-dryrun.yaml --dry-run -o json
{{ .bin }} run solution -f basic-dryrun.yaml --dry-run --verbose
{{ .bin }} run solution -f conditional-dryrun.yaml --dry-run -o json
~~~
