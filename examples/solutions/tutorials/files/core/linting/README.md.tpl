# Solution Validation & Rules

This lab folder contains runnable and intentionally broken solutions for exploring `{{ .bin }} validate`, rule explanations, and `--fix` auto-remediation.

## Files

- `solution.yaml`: Valid solution that passes `{{ .bin }} validate --strict`.
- `broken-solution.yaml`: Intentionally invalid solution demonstrating `unknown-resolver-reference`, `missing-description`, and `unused-resolver`.
- `lint-fix-demo.yaml`: Solution with hyphenated resolver names (`app-name`, `db-host`) ready for `{{ .bin }} validate --fix`.

## Validate and Inspect Rules

~~~{{ .shell }}
# Goal: validate a clean solution strictly (warnings fail too)
{{ .bin }} validate -f solution.yaml --strict

# Goal: inspect lint findings on an intentionally broken solution (human and JSON views)
{{ .bin }} validate -f broken-solution.yaml
{{ .bin }} validate -f broken-solution.yaml -o json

# Goal: explore all validation rules and drill into a specific rule explanation
{{ .bin }} validate rules
{{ .bin }} validate rules -i
{{ .bin }} validate rules --severity error -i
{{ .bin }} validate rules unknown-resolver-reference
~~~

Takeaway: `validate --strict` catches schema, expression, dependency, and resolver-mutation errors before execution, while `validate rules` explains every rule offline.

## Preview and Apply Auto-Fix

~~~{{ .shell }}
# Goal: preview auto-fixable hyphenated-name renames as a unified diff without writing
{{ .bin }} validate --fix-dry-run --diff -f lint-fix-demo.yaml

# Goal: rewrite hyphenated resolver names and all references in place
{{ .bin }} validate --fix -f lint-fix-demo.yaml
~~~

Takeaway: `--fix-dry-run --diff` lets you inspect source-preserving rewrites before `--fix` updates definitions, `dependsOn`, `expr`, and `rslvr:` references.
