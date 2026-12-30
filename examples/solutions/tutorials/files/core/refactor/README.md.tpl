# Refactoring Solutions

This lab folder contains solutions demonstrating `{{ .bin }} refactor rename` across resolvers, workflow actions, reusable calls, author-defined functions, and external template files.

## Files

- `solution.yaml`: Renaming a resolver (`environment` -> `env`) across `dependsOn`, CEL, template, and `rslvr` references.
- `action-solution.yaml`: Renaming an action (`build` -> `compile`) while leaving its `alias` untouched.
- `call-function-solution.yaml`: Renaming a reusable call (`fetch` -> `download`) and an author-defined function (`greet` -> `salute`).
- `ext-templates/solution.yaml` and `ext-templates/templates/main.tf`: Renaming across external templates with `--include-templates`.

## Preview and Apply Renames

~~~{{ .shell }}
# Goal: preview and apply a source-preserving resolver rename across YAML and expressions
{{ .bin }} refactor rename resolver environment env -f solution.yaml --dry-run
{{ .bin }} refactor rename resolver environment env -f solution.yaml

# Goal: preview and apply an action rename while preserving its alias
{{ .bin }} refactor rename action build compile -f action-solution.yaml --dry-run
{{ .bin }} refactor rename action build compile -f action-solution.yaml

# Goal: preview renames for reusable calls and author-defined template functions
{{ .bin }} refactor rename call fetch download -f call-function-solution.yaml --dry-run
{{ .bin }} refactor rename function greet salute -f call-function-solution.yaml --dry-run

# Goal: include external Go template files when renaming a resolver
{{ .bin }} refactor rename resolver environment env -f ext-templates/solution.yaml --include-templates --dry-run
~~~

Takeaway: `refactor rename` updates definitions and every reference across YAML, CEL, and external templates while keeping comments and formatting intact.
