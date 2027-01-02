---
title: "Solution Validation & Rules"
weight: 60
aliases:
  - "/docs/tutorials/linting-tutorial/"
---

# Solution Validation & Rules

Learn how to validate `scafctl` solutions offline, inspect rule explanations, auto-fix safe findings with `--fix`, integrate validation into CI, and suppress intentional exceptions cleanly.

> [!TIP]
> **Full Lint Rule Dictionary:** Every rule's severity, category, rationale, fix guidance, and YAML example is auto-generated from `pkg/lint` in [Validation & Lint Rules Reference](../../reference/lint-rules-reference.md) (or interactively via `scafctl validate rules -i`).

## Materialize the Lab Workspace

~~~shell
# Goal: drop solution.yaml, broken-solution.yaml, and lint-fix-demo.yaml into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=core/linting
cd scafctl-tutorials/core/linting
~~~

## 1. Validating a Solution

Inspect `broken-solution.yaml`, which mixes an `unknown-resolver-reference` error (`_.greetng`), a `missing-description` info notice, and an `unused-resolver` warning:

<!-- tutorial-file: core/linting/broken-solution.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: broken-validation-demo
  version: 1.0.0
spec:
  resolvers:
    config:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.settings"
```
<!-- /tutorial-file -->

Run `scafctl validate` in human table mode, JSON mode, or quiet CI mode:

~~~shell
# Goal: validate broken-solution.yaml and view findings in default output
scafctl validate -f broken-solution.yaml

# Goal: emit machine-readable findings for CI tooling
scafctl validate -f broken-solution.yaml -o json

# Goal: check exit status silently (0 = valid, 2 = failed)
scafctl validate -f solution.yaml --strict -o quiet
~~~

```output
Validated 1 file(s): 0 valid, 1 with errors (1 error(s), 1 warning(s), 1 info).
```

Use `--strict` in CI to treat warnings as fatal and enforce explicit `bundle.plugins` entries for official plugin providers.

## 2. Exploring Rules & Key Categories

Browse or filter rules right from the terminal without leaving your workflow:

~~~shell
# Goal: launch the interactive rule explorer (/ to search, Right/l for fix examples)
scafctl validate rules -i
~~~

~~~shell
# Goal: filter to error-severity rules or inspect one rule directly
scafctl validate rules --severity error
scafctl validate rules write-operation-in-resolver
~~~

Key rule categories you will encounter during authoring:

- **Schema & Expression Safety:** `schema-violation`, `invalid-expression`, `orvalue-on-non-optional` (calling `.orValue()` on a non-optional receiver), `invalid-template`, `template-unknown-accessor`, `deprecated-field`, and `deprecated-field-conflict`.
- **Dependency Graph:** `unknown-resolver-reference`, `resolver-undefined-dependency`, `resolver-self-reference` (`_.self` instead of `__self`), `resolver-cycle`, `redundant-depends-on`, `missing-template-dependency`.
- **Read-Only Resolvers & Safe Providers:**
  - `write-operation-in-resolver` (`error`): flags mutating provider operations (`file` `write`/`delete`/`merge`, `directory` `mkdir`/`rmdir`) inside `spec.resolvers` because resolvers execute during `--dry-run` and `render`. Move mutations to `spec.workflow.actions`.
  - `http-mutating-in-resolver` (`warning`): flags HTTP `PUT`/`PATCH`/`DELETE`, GraphQL mutations, and generic REST `POST` inside `spec.resolvers` (read-only GraphQL `query` `POST` payloads pass cleanly).
  - `prefer-provider-over-exec` (`warning`) and `exec-command-injection` (`warning`): prefer deterministic providers (`http`, `git`, `github`, `directory`, `file`, `metadata`, `oci`, `cosign`) over shell stand-ins, and pass dynamic inputs via `args` instead of interpolating `command`.
- **Fallback & Parameter Guardrails:** `missing-fallback-source`, `parameter-missing-default`, `prefer-parameter-default`, `exec-source-without-fail-on-error`, `transform-shape-mismatch`.
- **Workflow & Output Directory Guardrails:** `unused-resolver` (`warning` for `internal: true` resolvers and unreferenced public resolvers when a default workflow exists; `info` in workflow-less and all-explicit workflows with no `finally` steps), `no-default-action` (`info` when every action sets `explicit: true`, allowing opt-in task files to pass `--strict` under any filename), `missing-default-output-dir` (`warning` when `file` `write-tree` is used without `spec.workflow.defaultOutputDir`), and `invalid-default-output-dir` (`error`). Validation is content-based: identical YAML produces the same findings regardless of filename or stdin (`-f -`).

See [Validation & Lint Rules Reference](../../reference/lint-rules-reference.md) for the complete catalog and examples for every rule.

## 3. Auto-Fixing Findings (`--fix`)

Rules marked auto-fixable (such as `hyphenated-name` and `prefer-parameter-default`) can be previewed as a unified diff and rewritten safely in place (`lint-fix-demo.yaml`):

<!-- tutorial-file: core/linting/lint-fix-demo.yaml hl="app-name:" hl="- app-name" hl="db-host:" hl='["db-host"]' hl="rslvr: db-host" -->
~~~yaml {hl_lines=[21,30,41,47,50,59]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lint-fix-demo
  displayName: Lint Auto-fix Demo
  category: solutions
  tags:
    - lint
    - fix
    - naming
  description: >-
    Demonstrates `scafctl validate --fix`. Two resolvers use hyphenated names
    (`app-name`, `db-host`), which triggers the auto-fixable `hyphenated-name`
    warning. Each is referenced several ways -- a dependsOn entry, a CEL `expr:`
    value, and a rslvr reference -- so a single `--fix` renames the definition
    and every reference to camelCase (`appName`, `dbHost`) while preserving
    comments and formatting.
spec:
  resolvers:
    # hyphenated-name (auto-fixable): renamed to `appName` by `validate --fix`.
    app-name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: billing

    # hyphenated-name (auto-fixable): renamed to `dbHost` by `validate --fix`.
    db-host:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: db.internal

    connectionInfo:
      # Reference #1: an explicit dependsOn entry (updated by the fix).
      dependsOn:
        - app-name
      resolve:
        with:
          - provider: static
            inputs:
              # Reference #2: a CEL `expr:` value. A hyphenated name forces
              # bracket notation (`_["db-host"]`); the fix updates the name
              # inside it to `_["dbHost"]`.
              value:
                expr: '"host=" + _["db-host"]'

    hostAlias:
      resolve:
        with:
          - provider: static
            inputs:
              # Reference #3: a direct rslvr reference (updated by the fix).
              value:
                rslvr: db-host
~~~
<!-- /tutorial-file -->

{{< tabs "lint-fix-preview" >}}
{{% tab "Preview (diff)" %}}

~~~shell
# Goal: inspect unified diff without modifying files on disk
scafctl validate --fix-dry-run --diff -f lint-fix-demo.yaml
~~~

{{% /tab %}}
{{% tab "Apply" %}}

~~~shell
# Goal: apply safe renames in place across definitions and all references
scafctl validate --fix -f lint-fix-demo.yaml
~~~

{{% /tab %}}
{{< /tabs >}}

For custom non-camelCase renames or renaming actions, calls, and functions, use [`scafctl refactor rename`](refactor-tutorial.md).

## 4. Validating in CI/CD

Validate multiple files, directories, and globs in one pass while excluding negative test fixtures:

~~~shell
# Goal: validate all repo actions and solution trees strictly in CI
scafctl validate --strict -f actions.yaml -f ./solutions --exclude "**/broken-*.yaml"
~~~

## 5. Suppressing Intentional Exceptions

When a finding is deliberate (for example an intentionally read-only REST `POST` search endpoint inside a resolver), suppress only the exact rule on that line, block, range, or file:

| Directive | Scope |
|-----------|-------|
| `# scafctl-lint-ignore[: rules]` | Next line (or current line when inline; block-scoped when placed on a block key like `transform:`) |
| `# scafctl-lint-disable[: rules]` | From this line until matching `# scafctl-lint-enable` (or EOF) |
| `# scafctl-lint-disable-file[: rules]` | Entire file |

```yaml
spec:
  resolvers:
    searchResults:
      description: Intentionally read-only POST search endpoint
      resolve:
        with:
          - provider: http
            # scafctl-lint-ignore: http-mutating-in-resolver
            inputs:
              url: https://api.example.com/search
              method: POST
              body:
                queryText: "active"
```

## 6. Using Validation with MCP

When connected via `scafctl mcp serve`, AI coding agents call `lint_solution`, `list_lint_rules`, `explain_lint_rule`, and `validate_expressions` directly against the compiled-in registries.

## Next Steps

- [Validation & Lint Rules Reference](../../reference/lint-rules-reference.md) -- Complete rule catalog with rationale and fixes
- [Expression Evaluation](eval-tutorial.md) -- Validate and test CEL expressions and Go templates
- [Functional Testing](functional-testing.md) -- Write sandboxed `spec.testing.cases`
