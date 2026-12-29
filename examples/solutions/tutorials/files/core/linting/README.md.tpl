# Solution Validation & Rules

This lab folder contains runnable and intentionally broken solutions for exploring `{{ .bin }} validate`, rule explanations, and `--fix` auto-remediation.

## Files

- `solution.yaml`: Valid solution that passes `{{ .bin }} validate --strict`.
- `broken-solution.yaml`: Intentionally invalid solution demonstrating `unknown-resolver-reference`, `missing-description`, and `unused-resolver`.
- `lint-fix-demo.yaml`: Solution with hyphenated resolver names (`app-name`, `db-host`) ready for `{{ .bin }} validate --fix`.

## Validate and Inspect Rules

~~~{{ .shell }}
{{ .bin }} validate -f solution.yaml --strict
{{ .bin }} validate -f broken-solution.yaml
{{ .bin }} validate -f broken-solution.yaml -o json
{{ .bin }} validate rules
{{ .bin }} validate rules -i
{{ .bin }} validate rules --severity error -i
{{ .bin }} validate rules unknown-resolver-reference
~~~

## Preview and Apply Auto-Fix

~~~{{ .shell }}
{{ .bin }} validate --fix-dry-run --diff -f lint-fix-demo.yaml
{{ .bin }} validate --fix -f lint-fix-demo.yaml
~~~
