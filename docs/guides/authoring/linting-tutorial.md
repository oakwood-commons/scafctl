---
title: "Solution Validation & Rules Tutorial"
weight: 55
aliases:
  - "/docs/tutorials/linting-tutorial/"
---

# Solution Validation & Rules Tutorial

This tutorial covers using `scafctl validate` to check solution files, explore available validation rules, auto-fix findings, and gate CI pipelines.

## Overview

`scafctl validate` checks solution YAML files statically for:

- **Schema violations** -- Invalid field names, wrong types, missing required fields
- **Best practices** -- Missing descriptions, unused resolvers, naming conventions
- **Correctness** -- Broken resolver references, invalid CEL expressions, circular dependencies

```mermaid
flowchart LR
  A["Solution<br/>YAML"] --> B["scafctl<br/>validate"] --> C["Findings<br/>(warnings, errors)"]
```

> **`scafctl validate` is the single check verb.** Errors (including JSON Schema
> violations) always fail; warnings are surfaced by default, and `--strict` makes
> warnings fatal too. Older `scafctl lint` and `scafctl check` invocations remain
> supported as hidden, deprecated aliases forwarding to `validate`. See the
> [Validation Patterns tutorial](validation-patterns-tutorial.md#5-the-validate-gate)
> for resolver and arbitrary JSON Schema validation.

## 1. Validating a Solution

> [!TIP]
> **Ready-to-run lab files:** Materialize the runnable validation examples (`solution.yaml`, `broken-solution.yaml`, and `lint-fix-demo.yaml`) plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution tutorials track=core/linting
> cd scafctl-tutorials/core/linting
> ~~~

### Basic Validation

```shell
scafctl validate -f solution.yaml
scafctl validate solution -f solution.yaml
```

If your solution file is in a well-known location (`solution.yaml`, `scafctl.yaml`, etc. in the current directory or `scafctl/`/`.scafctl/` subdirectories), you can omit `-f`:

```shell
scafctl validate
```

When a solution has zero findings, `scafctl validate` confirms `Solution is valid (<path>).`. When findings exist, output shows a table with severity, rule, location, and message.

### JSON Output

Get structured results for CI/CD integration (try this on `broken-solution.yaml` in the lab folder):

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

```shell
scafctl validate -f broken-solution.yaml -o json
```

```json
{
  "file": "broken-solution.yaml",
  "findings": [
    {
      "ruleName": "unused-resolver",
      "severity": "info",
      "message": "resolver 'config' is defined but never referenced",
      "location": "resolvers.config"
    },
    {
      "ruleName": "missing-description",
      "severity": "info",
      "message": "resolver lacks description",
      "location": "resolvers.config"
    },
    {
      "ruleName": "unknown-resolver-reference",
      "severity": "error",
      "message": "reference to undefined resolver \"settings\"",
      "location": "spec.resolvers.config.resolve.with[0].inputs.expression"
    }
  ],
  "errorCount": 1,
  "warnCount": 0,
  "infoCount": 2
}
```

### Quiet Mode

For scripts and CI pipelines -- exit code only:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
if scafctl validate -f solution.yaml -o quiet; then
  echo "Validation passed"
else
  echo "Validation failed"
  exit 1
fi
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
if (scafctl validate -f solution.yaml -o quiet) {
  Write-Output "Validation passed"
} else {
  Write-Output "Validation failed"
  exit 1
}
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## 2. Exploring Validation Rules

### List All Rules

See all available validation rules:

```shell
scafctl validate rules
```

This shows:

| ID | Severity | Category | Description |
|----|----------|----------|-------------|
| missing-description | warning | best-practice | Solution should have a description |
| unused-resolver | warning | usage | Resolver is defined but never referenced (reported at `info` in workflow-less solutions -- see below) |
| unknown-resolver-reference | error | dependency | An unambiguous reference (`_.name`, `rslvr:`, `{{ ._.name }}` / `{{ ._name }}`) names a resolver that is not defined |
| exec-source-without-fail-on-error | warning | provider | Non-final `exec` source in `resolve.with` does not set `failOnError: true`, preventing fallback sources from running on non-zero exit codes |
| prefer-provider-over-exec | warning | provider | Literal `exec` command invokes a shell stand-in (`curl`, `git rev-parse`, `gh`, `rm -rf`, `cosign`, `crane`, `uname`/`GOHOSTOS`) covered by a deterministic first-party provider |
| parameter-numeric-matches | warning | type-inference | Numeric `parameter` default without an explicit `type` is used with `matches()`, which fails at runtime because inference coerces it to an integer |
| deferred-validation-not-fail-fast | info | validation | Resolver has a cross-resolver validation rule that runs in the deferred phase rather than failing fast |
| ... | ... | ... | ... |

### Filter by Format, Severity, or Category

```shell
# Show only error-level rules
scafctl validate rules --severity error

# Filter by category
scafctl validate rules --category naming

# Launch interactive explorer (/ to search, Right/l for rationale, fix steps, and examples)
scafctl validate rules -i
scafctl validate rules --severity error -i
scafctl validate rules -w '_.fixable' -i

# JSON or YAML output for tooling
scafctl validate rules -o json
scafctl validate rules -o yaml
```

## 3. Understanding a Rule

Pass a rule name to `scafctl validate rules` (or its singular alias `scafctl validate rule`):

```shell
scafctl validate rules <rule-id>
```

For example:

```shell
scafctl validate rules missing-description
```

> **Migration note:** older `scafctl lint rules`, `scafctl lint rule <rule-id>`,
> and `scafctl lint explain <rule-id>` invocations continue to work as hidden,
> deprecated aliases. Prefer `scafctl validate rules [rule-id]` in new scripts.

This shows:

- **Description** -- What the rule checks
- **Severity** -- Error, warning, or info
- **Category** -- Which category (e.g., best-practice, correctness, schema)
- **Why it matters** -- Why this rule exists
- **How to fix** -- Step-by-step fix instructions
- **Examples** -- Before/after YAML showing the fix

### JSON Output

```shell
scafctl validate rules missing-description -o json
```

### Example: Catching `.orValue()` on a Concrete Value

Some rules catch subtle bugs that pass a plain syntax check but fail at runtime.
The `orvalue-on-non-optional` rule (severity: error) flags `.orValue(...)` calls on
a provably non-optional receiver, such as a plain identifier or a field-access chain:

```yaml
# Triggers orvalue-on-non-optional: __self is concrete, not optional.
transform:
  with:
    - provider: cel
      inputs:
        expression: '__self.orValue([])'
```

`orValue()` only has an overload on CEL optional types, so calling it on a concrete
value has no matching overload and fails at runtime even though the expression parses.
This commonly happens when an optional marker (`.?`) is dropped during editing. Fix it
by making the receiver optional, or by removing `.orValue(...)` and supplying the
fallback another way:

```yaml
# Fixed: optional access makes orValue() apply.
transform:
  with:
    - provider: cel
      inputs:
        expression: '_.?items.orValue([])'
```

Explain the rule for full guidance:

```shell
scafctl validate rules orvalue-on-non-optional
```

### Example: Catching Deprecated Fields

The linter also flags fields that have been superseded by a newer field. The
`deprecated-field` rule (severity: warning) reports each deprecated field still
in use and names its replacement, while `deprecated-field-conflict` (severity:
error) fires when both the deprecated field and its replacement are set on the
same object.

For example, the `onError` enum on resolver sources, transforms, and actions is
deprecated in favor of `continueOnError`:

```yaml
# Triggers deprecated-field: onError is deprecated, use continueOnError.
resolve:
  with:
    - provider: http
      onError: continue
      inputs:
        url: https://config.example.com/settings
    - provider: static
      inputs:
        value: { debug: false }
```

Migrate `onError: continue` to `continueOnError: true` and `onError: fail` to
`continueOnError: false`:

```yaml
# Fixed: continueOnError replaces the deprecated onError enum.
resolve:
  with:
    - provider: http
      continueOnError: true
      inputs:
        url: https://config.example.com/settings
    - provider: static
      inputs:
        value: { debug: false }
```

Setting both at once triggers the `deprecated-field-conflict` error. At runtime
`continueOnError` wins and the deprecated `onError` is silently ignored, so the
linter forces you to remove one:

```yaml
# Triggers deprecated-field-conflict: remove onError, keep continueOnError.
- provider: http
  onError: continue
  continueOnError: true
  inputs:
    url: https://config.example.com/settings
```

Explain either rule for full guidance:

```shell
scafctl validate rules deprecated-field
scafctl validate rules deprecated-field-conflict
```

## 4. Validating in CI/CD

### Multi-Target Validation (`-f` and `--exclude`)

Pass repeatable `-f` / `--file` flags with files, directories, or `**` globs, and use `--exclude` to skip intentionally invalid test fixtures in a single invocation:

```yaml
- name: Validate solutions
  run: |
    scafctl validate \
      -f actions.yaml \
      -f ./solutions \
      -f "tests/**/solution.yaml" \
      --exclude "**/bad-solution-yaml/**"
```

Add `--strict` to treat warnings as fatal and require every official provider a
solution references to be declared in `bundle.plugins`, matching `run --strict`
and `package solution --strict`. An undeclared one is reported as a
`missing-provider` error:

~~~text
strict mode: official provider 'exec' must be declared in bundle.plugins
~~~

### Pre-commit Hook

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
#!/bin/bash
# .git/hooks/pre-commit
git diff --cached --name-only --diff-filter=ACM | grep 'solution.yaml$' | while read -r file; do
  scafctl validate -f "$file" -o quiet || exit 1
done
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# PowerShell equivalent
# .git/hooks/pre-commit
git diff --cached --name-only --diff-filter=ACM |
  Select-String 'solution.yaml$' |
  ForEach-Object {
    scafctl validate -f $_.Line -o quiet
    if ($LASTEXITCODE -ne 0) { exit 1 }
  }
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Task Runner Integration

The project's root `actions.yaml` includes a `lint-solutions` action that validates `actions.yaml`, all solution examples, and integration test solutions:

~~~bash
scafctl run action lint-solutions
~~~

## 5. Common Lint Findings and Fixes

### Missing Description

```yaml
# Before (triggers warning)
metadata:
  name: my-solution
  version: 1.0.0

# After (fixed)
metadata:
  name: my-solution
  version: 1.0.0
  description: "Collects configuration from multiple sources"
```

### Unused Resolver (severity depends on the solution shape)

`unused-resolver` fires when nothing references a resolver -- no other resolver,
action input, `when` clause, `dependsOn` entry, or expression. Its severity
depends on whether the solution has a workflow:

| Solution shape | Severity | Rationale |
|----------------|----------|-----------|
| Has `spec.workflow` | `warning` | A workflow could have consumed the resolver, so an unreferenced one is a genuine orphan -- dead config or a typo'd reference. |
| No `spec.workflow` | `info` | Every graph-terminal resolver IS the intended output. Resolver-only solutions are reference/demo material run directly with `run resolver <name>`, so "nothing references it" is expected. |

```yaml
# Workflow-less: 'greeting' is the output -> info, no action needed.
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: "hello"
```

```yaml
# Has a workflow that never uses 'greeting' -> warning (genuine orphan).
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: "hello"
  workflow:
    actions:
      build:
        provider: exec
        inputs:
          command: "make build"
```

An explicit but empty `workflow: {}` counts as "has a workflow" and opts back
into `warning`. To get `info`, omit the workflow block entirely.

Note that `validate` exits non-zero only on **error**-severity findings by
default, so neither tier fails on its own unless `--strict` is set. The tier
matters when you filter (`validate --severity warning`) or gate with
`validate --strict`, which treats warnings as failures. A typo'd reference is
still caught regardless -- see the next section.

### Unknown Resolver Reference

`unknown-resolver-reference` is an **error**: an unambiguous reference names a
resolver that does not exist, which fails at run time when the dependency graph
is built ("depends on X but X wasn't present").

```yaml
# Typo: '_.greetng' -> unknown-resolver-reference (error)
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: "hello"
    consumer:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '_.greetng'
```

Only *unambiguous* references are checked -- hard CEL access (`_.name`,
`_["name"]`), explicit `rslvr:` references, and explicit template accessors in
either form (`{{ ._.name }}` or `{{ ._name }}`). Two related rules cover the
ambiguous cases:

- **Bare template accessors** (`{{ .field }}`) are handled by
  `template-unknown-accessor`, which knows about a step's `data` keys and
  `forEach` aliases -- a bare accessor may legitimately resolve against those
  rather than a resolver.
- **Optional CEL access** (`_.?name`) is handled by
  `undefined-optional-reference` at `info`, since optional access explicitly
  declares that the resolver may be absent.

Engine-injected context keys are never reported: the whole `__` namespace
(`__actions`, `__item`, `__index`, `__error`, `__plan`, ...) is reserved for the
engine, so `_["__plan"]["build"].phase` is not an unknown resolver reference.

If a value may legitimately be missing, switch to optional access and pair it
with `.orValue(...)`:

```yaml
expression: '_.?maybeMissing.orValue("default")'
```

### Invalid Resolver Reference

```yaml
# Before (triggers error -- 'settings' doesn't exist)
resolvers:
  config:
    type: string
    resolve:
      with:
        - provider: cel
          inputs:
            expression: '_.settings.key'

# After (add the missing resolver)
resolvers:
  settings:
    type: object
    resolve:
      with:
        - provider: static
          inputs:
            value:
              key: "value"
  config:
    type: string
    resolve:
      with:
        - provider: cel
          inputs:
            expression: '_.settings.key'
```

### Unknown Fields

```yaml
# Before (triggers error -- 'deps' is not a valid field)
resolvers:
  greeting:
    type: string
    deps: [config]  # Wrong! Use 'dependsOn'
    resolve:
      with:
        - provider: static
          inputs:
            value: "hello"

# After (use correct field name)
resolvers:
  greeting:
    type: string
    dependsOn: [config]
    resolve:
      with:
        - provider: static
          inputs:
            value: "hello"
```

### Unreachable Test Path

```yaml
# Before (triggers warning -- file doesn't exist)
testing:
  cases:
    my-test:
      files:
        - testdata/config.json   # this file doesn't exist
      command: [render, solution]
      assertions:
        - expression: __exitCode == 0

# After (use correct path, glob, or directory)
testing:
  cases:
    my-test:
      files:
        - testdata/config.yaml     # exact file that exists
        - templates/*.yaml          # glob pattern matching files
        - data/                     # entire directory
      command: [render, solution]
      assertions:
        - expression: __exitCode == 0
```

The `unreachable-test-path` rule detects `files` entries in test cases that reference paths not found on disk and don't match any files via glob expansion. This catches typos and stale references before they cause confusing sandbox setup failures.

For more details:

```shell
scafctl validate rules unreachable-test-path
```

## 6. Hyphenated Resolver Names

The `hyphenated-name` rule warns when resolver names contain hyphens. While valid YAML, hyphens require quoting in CEL expressions:

```yaml
# WARNING: hyphenated names require quoting in CEL
spec:
  resolvers:
    my-service-name:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello

    otherResolver:
      dependsOn: [my-service-name]
      resolve:
        with:
          - provider: cel
            inputs:
              # Must quote: _["my-service-name"] instead of _.my_service_name
              expression: '_["my-service-name"]'
```

**Fix**: Use camelCase for CEL-friendly access:

```yaml
spec:
  resolvers:
    myServiceName:  # Can use _.myServiceName in CEL
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
```

This is a **warning**-level finding (not an error) because hyphenated names are valid -- they just require bracket notation in CEL expressions.

### Auto-fixing hyphenated names

The `hyphenated-name` rule is **auto-fixable**. Instead of renaming by hand,
let scafctl rewrite the definition and every reference (dependsOn entries,
`rslvr:` values, and CEL `_["name"]` uses) in one pass, preserving comments and
formatting:

{{< tabs >}}
{{% tab "Preview (diff)" %}}

```shell
# Show a unified diff of what would change, without writing.
scafctl validate --fix-dry-run --diff -f ./solution.yaml
```

{{% /tab %}}
{{% tab "Preview (summary)" %}}

```shell
# Report what would be fixed, without writing.
scafctl validate --fix-dry-run -f ./solution.yaml
```

{{% /tab %}}
{{% tab "Apply" %}}

```shell
# Rewrite the file in place.
scafctl validate --fix -f ./solution.yaml
```

{{% /tab %}}
{{< /tabs >}}

The `--diff` output is a standard unified diff, so it can be piped to `patch`
or reviewed in a code review. A rename is applied only when it is unambiguous:
if the camelCase target would collide with an existing resolver, that finding is
**skipped** (reported, but the file is left untouched) rather than producing a
broken solution. For finer-grained control -- renaming to a name other than the
camelCase default, or renaming actions, calls, and functions -- use
[`scafctl refactor rename`](refactor-tutorial.md).

A runnable demo is bundled as `lint-fix-demo.yaml` in the `core/linting` lab folder: two hyphenated
resolvers, each referenced via `dependsOn`, a CEL `expr:` value, and a `rslvr:`
reference, so `--fix` rewrites the definition and every reference in one pass:

<!-- tutorial-file: core/linting/lint-fix-demo.yaml -->
~~~yaml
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

```shell
scafctl validate --fix-dry-run --diff -f lint-fix-demo.yaml
scafctl validate --fix -f lint-fix-demo.yaml
```

## 7. Redundant dependsOn

The `redundant-depends-on` rule detects when a resolver's `dependsOn` entries are already auto-inferred from value references. scafctl automatically infers dependencies from `expr:`, `rslvr:`, and `tmpl:` references -- explicit `dependsOn` is only needed for pure ordering dependencies (where a resolver must wait for another without referencing its value).

```yaml
# INFO: dependsOn is redundant -- all listed dependencies are already inferred
spec:
  resolvers:
    registry:
      resolve:
        with:
          - provider: static
            inputs:
              value: docker.io

    namespace:
      resolve:
        with:
          - provider: static
            inputs:
              value: myteam

    imageRef:
      dependsOn: [registry, namespace]  # Redundant! Inferred from expr below
      resolve:
        with:
          - provider: cel
            inputs:
              expression:
                expr: '_.registry + "/" + _.namespace + "/app"'
```

**Fix**: Remove the `dependsOn` field -- the dependencies are already inferred from the `expr:` reference to `_.registry` and `_.namespace`:

```yaml
    imageRef:
      resolve:
        with:
          - provider: cel
            inputs:
              expression:
                expr: '_.registry + "/" + _.namespace + "/app"'
```

Only keep explicit `dependsOn` for ordering without a data dependency:

```yaml
    deploy:
      dependsOn: [setup]  # Must wait for setup, but doesn't read its value
      resolve:
        with:
          - provider: exec
            inputs:
              command: deploy.sh
```

## 8. Missing Fallback Source

The `missing-fallback-source` rule warns when all sources in a resolver's `resolve.with` have `when` conditions, leaving no unconditional fallback. If none of the conditions are met at runtime, the resolver fails with "no sources produced a value".

```yaml
# WARNING: all resolve sources have 'when' conditions with no unconditional fallback
spec:
  resolvers:
    endpoint:
      resolve:
        with:
          - provider: static
            when:
              expr: '_.environment == "prod"'
            inputs:
              value: https://api.prod.example.com
          - provider: static
            when:
              expr: '_.environment == "staging"'
            inputs:
              value: https://api.staging.example.com
```

If `_.environment` is `"dev"`, neither condition matches and the resolver fails.

**Fix**: Add an unconditional source as a fallback (typically at the end):

```yaml
    endpoint:
      resolve:
        with:
          - provider: static
            when:
              expr: '_.environment == "prod"'
            inputs:
              value: https://api.prod.example.com
          - provider: static
            when:
              expr: '_.environment == "staging"'
            inputs:
              value: https://api.staging.example.com
          - provider: static
            inputs:
              value: https://api.dev.example.com
```

The unconditional source acts as a default when no other condition is satisfied.

### Exec Sources in Fallback Chains

The `exec-source-without-fail-on-error` rule warns when an `exec` source in `resolve.with` is followed by another source without setting `failOnError: true`. For the `from` and `transform` capabilities, `exec` defaults `failOnError` to `false` so callers can inspect exit codes. In a fallback chain, however, a non-zero exit code therefore "succeeds" with empty output and prevents subsequent fallback sources from running:

```yaml
# WARNING: failing exec source succeeds with "" instead of falling back to env
spec:
  resolvers:
    token:
      resolve:
        with:
          - provider: exec
            inputs:
              command: some-cli create token
              raw: true
          - provider: env
            inputs:
              operation: get
              name: FEDERATED_TOKEN
```

**Fix**: Set `failOnError: true` on the `exec` source (or via `bundle.plugins[].defaults.failOnError: true` for direct `provider: exec` steps; when invoking a reusable call via `call:`, set `failOnError: true` in `spec.calls.<name>.inputs`) so non-zero exit codes fall through to the next source:

```yaml
    token:
      resolve:
        with:
          - provider: exec
            inputs:
              command: some-cli create token
              raw: true
              failOnError: true
          - provider: env
            inputs:
              operation: get
              name: FEDERATED_TOKEN
```

For more details:

```shell
scafctl validate rules exec-source-without-fail-on-error
```

### Shell Stand-ins Covered by Deterministic Providers

The `prefer-provider-over-exec` rule warns when a literal `exec` command invokes a standalone shell utility or OS-detection snippet that has a dedicated built-in or official provider:

| Shell pattern | Suggested replacement |
|---------------|-----------------------|
| `curl` / `wget` | `provider: http` |
| `git rev-parse` / `git status` / `git branch` / `git tag` / `git clone` | `provider: git` (`branch`, `log`, `status`, `tag`, `clone`) |
| `gh <subcommand>` | `provider: github` |
| Standalone `mkdir -p` / `rm -rf` | `provider: directory` (`mkdir`, `rmdir`) or `provider: file` (`delete`), paired with `when: { expr: 'filepath.exists(...)' }` when the target path may not exist |
| `cosign sign` / `sign-blob` / `verify-blob` | `provider: cosign` in `workflow.actions` |
| `crane` / `skopeo` | `provider: oci` |
| `uname` (OS/arch flags) / `go env GOHOSTOS` | `provider: metadata` + `when` conditions |

External CLI toolchains without a dedicated provider (`go`, `golangci-lint`, `govulncheck`, `npm`, `goreleaser`, `terraform`) produce zero warnings. When shelling out is intentional, suppress the warning on the resolver, action, or step with `# scafctl-lint-ignore: prefer-provider-over-exec`.

```shell
scafctl validate rules prefer-provider-over-exec
```

## 9. Transform Shape Mismatch

The `transform-shape-mismatch` rule warns when a transform step accesses provider-specific fields (like `__self.body`) but the resolve chain includes a fallback that produces a different shape. When the fallback path is taken at runtime, the transform will fail because the expected fields don't exist.

```yaml
# WARNING: transform accesses '__self.body' but static fallback produces []
spec:
  resolvers:
    api_data:
      description: Fetch data from API with empty fallback
      resolve:
        with:
          - provider: http
            when:
              expr: 'has(_.credentials)'
            inputs:
              url: https://api.example.com/data
          - provider: static
            inputs:
              value: []
      transform:
        with:
          - provider: cel
            inputs:
              expression: '__self.body.items'
```

When `_.credentials` is not set, the static fallback returns `[]` (an array). The transform then tries to access `__self.body` on an array, which fails.

**Fix**: Add a `when` guard to the transform step so it only runs when the structured shape is present:

```yaml
      transform:
        with:
          - provider: cel
            when:
              expr: 'type(__self) != list_type'
            inputs:
              expression: '__self.body.items'
```

Or use `has()` to check for the field:

```yaml
      transform:
        with:
          - provider: cel
            when:
              expr: 'type(__self) == map_type && has(__self.body)'
            inputs:
              expression: '__self.body.items'
```

For more details:

```shell
scafctl validate rules transform-shape-mismatch
```

## 10. Resolver Cycles

The `resolver-cycle` rule detects circular dependencies in the resolver dependency graph. Cycles prevent the DAG scheduler from ordering resolvers and always cause runtime failures.

```yaml
# ERROR: circular dependency detected
spec:
  resolvers:
    alpha:
      dependsOn: [beta]
      resolve:
        with:
          - provider: static
            inputs:
              value: a

    beta:
      dependsOn: [alpha]
      resolve:
        with:
          - provider: static
            inputs:
              value: b
```

The cycle `alpha -> beta -> alpha` means neither resolver can run first.

**Fix**: Break the cycle by reordering or removing one of the dependencies so the
references flow in one direction.

```yaml
spec:
  resolvers:
    alpha:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: inputA

    beta:
      dependsOn: [alpha]
      resolve:
        with:
          - provider: cel
            inputs:
              expression:
                expr: '_.alpha + "-derived"'
```

> **Note**: Only `resolve`, `transform`, and `when:` references create resolution
> edges. A cross-resolver reference inside a `validate` block no longer causes a
> cycle -- it is handled by [deferred validation](../../contributing/design/two-phase-validation.md).
> The old workaround of extracting cross-resolver validation into a dedicated
> "sink" resolver is no longer needed.

This is an **error**-level finding because cycles always prevent execution.

For more details:

```shell
scafctl validate rules resolver-cycle
```

## 11. Missing Template Dependencies

The `missing-template-dependency` rule checks render-tree resolvers that process external template files. If a template file references a resolver name (e.g., `{{ .appName }}`) that isn't in the render-tree resolver's dependency graph, the lint warns you. Discovery is **role-based, not extension-based**: any file reached via `bundle.include` or a directory provider is treated as a go-template source, so references inside non-standard extensions (`.tf`, `.yaml`, and others -- not just `.tpl`/`.tmpl`/`.gotmpl`) are still detected.

```yaml
# WARNING: render-tree resolver 'rendered' uses template files that reference
# resolver 'port', but 'port' is not in its dependency graph
spec:
  resolvers:
    appName:
      resolve:
        with:
          - provider: static
            inputs:
              value: my-app

    port:
      resolve:
        with:
          - provider: static
            inputs:
              value: "8080"

    templateFiles:
      resolve:
        with:
          - provider: directory
            inputs:
              operation: list
              path: templates
              recursive: true
              filterGlob: "*.tpl"
              includeContent: true

    rendered:
      dependsOn: [templateFiles, appName]  # Missing 'port'!
      resolve:
        with:
          - provider: go-template
            inputs:
              operation: render-tree
              entries:
                expr: '_.templateFiles.entries'
              data:
                rslvr: _
```

If `templates/main.tpl` contains `{{ .appName }} on port {{ .port }}`, the `port` resolver may not be resolved before the template renders, causing a "map has no entry for key" error at runtime.

**Fix**: Add the missing resolver to `dependsOn`:

```yaml
    rendered:
      dependsOn: [templateFiles, appName, port]
      resolve:
        with:
          - provider: go-template
            inputs:
              operation: render-tree
              entries:
                expr: '_.templateFiles.entries'
              data:
                rslvr: _
```

This is a **warning**-level finding. The linter scans template files on disk to discover references that the DAG cannot auto-detect from the solution YAML alone.

For more details:

```shell
scafctl validate rules missing-template-dependency
```

## 12. Undefined Optional References

The `undefined-optional-reference` rule reports **optional** CEL access
(`_.?name` or `_[?"name"]`) that targets a resolver which is not defined.

Optional access is a **soft** dependency: unlike a hard `_.name` reference (which
fails the build when `name` is missing so typos are caught), an optional
reference to an undefined resolver loads successfully and lets `.orValue()`
supply a fallback at runtime. That is useful on purpose, but it also hides
genuine typos -- so this rule surfaces them as **info**-level findings.

```yaml
# INFO: optional reference targets an undefined resolver
spec:
  resolvers:
    app:
      resolve:
        with:
          - provider: cel
            inputs:
              # 'profil' is a typo for 'profile' -- this silently falls back
              expression: '_.?profil.orValue("default")'
```

**Fix**: correct the name, define the resolver, or -- if the fallback is
intentional -- suppress the finding. A name accessed **hard anywhere** stays a
strict dependency even when it is also accessed optionally, so the safest fix for
a required value is to reference it with `_.name`.

This is an **info**-level finding because optional access is valid and often
deliberate; it exists to catch accidental typos in optional references.

## 13. Undefined Dependencies

The `resolver-undefined-dependency` rule reports a `dependsOn` entry that names a
resolver which does not exist (or is empty, or points at the resolver itself).

A `dependsOn` edge is a **hard** dependency used to order the resolver DAG, so an
undefined target cannot be satisfied. What makes this rule valuable is *how* it
reports the problem. Structural errors like this used to abort the whole load,
so lint could surface only the first one and every other finding stayed hidden
behind it ("onion peeling"). Lint and `validate` now load the solution
**leniently** and report the undefined dependency as a finding, so it appears
**alongside** all other findings in a single pass.

```yaml
# ERROR: dependsOn targets a resolver that is not defined
spec:
  resolvers:
    app:
      dependsOn: [doesNotExist] # 'doesNotExist' is never defined
      resolve:
        with:
          - provider: static
            inputs:
              value: hello

    # A separate, unrelated issue -- this hyphenated name still surfaces in the
    # same lint run instead of being hidden behind the dependency error.
    my-service-name:
      resolve:
        with:
          - provider: static
            inputs:
              value: world
```

**Fix**: correct the name to an existing resolver, define the missing resolver,
or remove the `dependsOn` entry if the dependency is not needed.

This is an **error**-level finding because an undefined `dependsOn` target can
never be resolved. Execution paths (`run` and `build`) still fail strictly when a
dependency is undefined -- only advisory tooling (`lint` / `validate`) degrades
gracefully so it can report the full picture.

For more details:

```shell
scafctl validate rules resolver-undefined-dependency
```

## 14. Suppressing Findings

When a finding is a deliberate, reviewed exception, you can suppress it with an
inline YAML comment directive instead of disabling the rule globally. Directives
are read directly from the solution file, so they travel with the code they
annotate.

### Ignore a Single Location

`# scafctl-lint-ignore` suppresses findings on the next line. Placed as an inline
comment, it suppresses findings on its own line:

```yaml
spec:
  resolvers:
    # scafctl-lint-ignore: missing-description
    api_data:
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/data # scafctl-lint-ignore: insecure-url
```

Without a rule list (`# scafctl-lint-ignore`) the directive suppresses **all**
rules at that location. With a comma-separated list
(`# scafctl-lint-ignore: rule-a, rule-b`) it only suppresses the named rules.

### Block-Scoped Suppression

When the directive annotates a YAML block key (such as `transform:`), it
suppresses matching findings anywhere inside that block -- even when the
finding's reported line is deeper than the directive. This is handy for rules
like `transform-shape-mismatch` whose finding points at a nested step:

```yaml
spec:
  resolvers:
    api_data:
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/data
          - provider: static
            inputs:
              value: []
      # scafctl-lint-ignore: transform-shape-mismatch
      transform:
        with:
          - provider: cel
            inputs:
              expression: '__self.body.items'
```

The same works inline on the block key:

```yaml
      transform: # scafctl-lint-ignore: transform-shape-mismatch
```

### Disable a Range or a Whole File

Use a `disable`/`enable` pair to suppress findings across a range of lines, or
`disable-file` to suppress them for the entire file:

```yaml
# scafctl-lint-disable: missing-description
spec:
  resolvers:
    a: { resolve: { with: [{ provider: static, inputs: { value: 1 } }] } }
    b: { resolve: { with: [{ provider: static, inputs: { value: 2 } }] } }
# scafctl-lint-enable: missing-description
```

```yaml
# scafctl-lint-disable-file: unused-resolver
```

| Directive | Scope |
|-----------|-------|
| `# scafctl-lint-ignore[: rules]` | Next line (or current line when inline); block-scoped when on a block key |
| `# scafctl-lint-disable[: rules]` | From this line until a matching `enable` (or end of file) |
| `# scafctl-lint-enable[: rules]` | Ends a preceding `disable` block |
| `# scafctl-lint-disable-file[: rules]` | The entire file |

> **Tip:** Prefer a narrow `scafctl-lint-ignore` on the exact line or block over
> `disable-file`. Targeted suppressions keep the rest of the file linted and make
> the intent obvious to reviewers.

## 15. Using Validation with the MCP Server

When using AI agents (VS Code Copilot, Claude, Cursor), the MCP server exposes validation and rule inspection through stable MCP tool identifiers:

- **`lint_solution` tool** -- Same analysis as `scafctl validate`, returning structured JSON to the AI
- **`list_lint_rules` / `explain_lint_rule` tools** -- Same as `scafctl validate rules` / `scafctl validate rules <rule>`
- **`validate_expressions` tool** -- Validate CEL expressions without running them

The AI agent can lint your solution as part of its workflow -- for example, the `debug_solution` and `update_solution` prompts automatically include linting steps.

## Next Steps

- [Eval Tutorial](eval-tutorial.md) -- Validate and test expressions
- [Functional Testing Tutorial](functional-testing.md) -- Automated solution testing
- [MCP Server Tutorial](../api-and-ops/mcp-server-tutorial.md) -- AI-assisted development with linting
