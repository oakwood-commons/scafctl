# Refactoring Solutions

This lab folder contains solutions demonstrating `{{ .bin }} refactor rename` across resolvers, workflow actions, reusable calls, author-defined functions, and external template files.

## Files

- `solution.yaml`: Renaming a resolver (`environment` -> `env`) across `dependsOn`, CEL, template, and `rslvr` references.
- `action-solution.yaml`: Renaming an action (`build` -> `compile`) while leaving its `alias` untouched.
- `call-function-solution.yaml`: Renaming a reusable call (`fetch` -> `download`) and an author-defined function (`greet` -> `salute`).
- `ext-templates/solution.yaml` and `ext-templates/templates/main.tf`: Renaming across external templates with `--include-templates`.

## Preview and Apply Renames

~~~{{ .shell }}
{{ .bin }} refactor rename resolver environment env -f solution.yaml --dry-run
{{ .bin }} refactor rename resolver environment env -f solution.yaml

{{ .bin }} refactor rename action build compile -f action-solution.yaml --dry-run
{{ .bin }} refactor rename action build compile -f action-solution.yaml

{{ .bin }} refactor rename call fetch download -f call-function-solution.yaml --dry-run
{{ .bin }} refactor rename function greet salute -f call-function-solution.yaml --dry-run

{{ .bin }} refactor rename resolver environment env -f ext-templates/solution.yaml --include-templates --dry-run
~~~
