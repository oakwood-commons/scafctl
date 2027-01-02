---
title: "Refactoring"
weight: 70
aliases:
  - "/docs/tutorials/refactor-tutorial/"
---

# Refactoring

This tutorial covers `scafctl refactor`, which applies source-preserving edits to
a solution file. It can rename a **resolver** (`refactor rename resolver`), a
**workflow action** (`refactor rename action`), a reusable **call**
(`refactor rename call`), or an author-defined **function**
(`refactor rename function`), rewriting every reference to the renamed symbol.

## Overview

Renaming a resolver by hand is error-prone: a resolver can be referenced in
several different ways, and missing one leaves a dangling reference that breaks
the solution. `refactor rename resolver` finds and rewrites all of them in a
single, comment-preserving edit.

```mermaid
flowchart LR
  A["<b>Solution YAML</b><br/>Original symbols"] --> B["<b>scafctl refactor</b><br/>rename resolver"] --> C["<b>Updated File</b><br/>All references updated"]

  classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
  classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
  classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
  class A subtle
  class B primary
  class C accent
```

It updates every form of reference:

- the resolver definition (the map key under `spec.resolvers`)
- `dependsOn` entries
- `rslvr:` references
- CEL `_.name` uses (in inputs and in `when`/`until` conditions)
- explicit Go-template `._.name` uses

Only the exact bytes of each reference are replaced, so comments, key order, and
formatting are preserved -- there is no YAML round-trip.

## A solution to rename

> [!TIP]
> **Ready-to-run lab files:** Materialize the refactoring lab files (`solution.yaml`, `action-solution.yaml`, `call-function-solution.yaml`, and `ext-templates/`) plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=core/refactor
> cd scafctl-tutorials/core/refactor
> ~~~

The bundled `solution.yaml` in `core/refactor` references the
`environment` resolver four different ways:

<!-- tutorial-file: core/refactor/solution.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: refactor-rename-demo
  description: >-
    Demonstrates `scafctl refactor rename resolver`. The resolver `environment`
    is referenced four different ways -- a dependsOn entry, a CEL `_.name` use,
    an explicit template `._.name` use, and a rslvr reference -- so a single
    rename updates all of them while preserving comments and formatting.
spec:
  resolvers:
    # The resolver we will rename (try: refactor rename resolver environment env).
    environment:
      description: Target deployment environment
      resolve:
        with:
          - provider: static
            inputs:
              value: dev

    # Reference #1: an explicit dependsOn entry.
    appName:
      description: Application name derived from environment
      dependsOn:
        - environment
      resolve:
        with:
          - provider: static
            inputs:
              # Reference #2: a CEL expression using the `_.` resolver namespace.
              value:
                expr: '_.environment == "dev" ? "app-dev" : "app-prod"'

    # Reference #3: an explicit Go-template resolver reference (`._.name`).
    greeting:
      description: Deployment banner rendered from template
      resolve:
        with:
          - provider: go-template
            inputs:
              name: deployment-banner
              template:
                tmpl: "Deploying {{ ._.appName }} to {{ ._.environment }}"

    # Reference #4: a direct rslvr reference.
    envAlias:
      description: Direct reference to environment
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: environment
~~~
<!-- /tutorial-file -->

## Preview a rename with --dry-run

Always preview first. `--dry-run` lists every occurrence that would change and
leaves the file untouched:

```shell
scafctl refactor rename resolver environment env -f solution.yaml --dry-run
```

```text
Would rename resolver "environment" to "env" (5 occurrence(s)):
  solution.yaml:13:5  environment -> env
  solution.yaml:25:11  environment -> env
  solution.yaml:32:26  environment -> env
  solution.yaml:43:60  environment -> env
  solution.yaml:53:24  environment -> env
```

## Apply the rename

Drop `--dry-run` to write the change in place:

```shell
scafctl refactor rename resolver environment env -f solution.yaml
```

```text
Renamed resolver "environment" to "env" (5 occurrence(s)) in solution.yaml
```

The definition, the `dependsOn` entry, the CEL expression, the template, and the
`rslvr` reference are all updated; every comment and blank line is preserved.

If you omit `-f`, the command auto-discovers a solution file in the current
directory. Because rename modifies a file, discovery is strict: if more than one
solution file matches, the command errors and asks you to pass `-f`.

## The safety guarantee: it refuses partial renames

A rename either updates every reference or does nothing. If the tool cannot
locate a reference to the target resolver byte-exact, it aborts with a non-zero
exit code rather than performing a partial (and potentially breaking) rewrite.

References that cannot be positioned today include:

- a context-dependent bare template accessor, `{{ .name }}`
- a `$`-rooted template accessor, `{{ $.name }}`
- an inline reference nested inside a literal value (for example a `rslvr:`
  buried in a literal map or list)

If any such reference targets the resolver you are renaming, you will see:

```text
rename resolver: N reference(s) to "environment" could not be located; aborting to avoid a partial rename
```

This check is name-scoped: an unlocatable reference to a *different* resolver
does not block your rename. When a rename is refused, update the ambiguous
reference to an explicit form (`._.name` in templates, `_.name` in CEL) and try
again.

Renaming also refuses when a solution is split across multiple YAML files with
`compose:` -- both on a root file that declares `compose:` and on a composed
partial file (which has `spec` or `bundle` without `apiVersion`, `kind`, or
`metadata`) -- so references in sibling files are never left out of sync.

## Renaming actions

`refactor rename action <old> <new>` renames a workflow action defined under
`spec.workflow.actions` (or `spec.workflow.finally`) and rewrites every
reference to it:

- the action definition (the map key)
- `dependsOn` entries
- CEL `__actions.name` uses (in inputs and in `when`/`until` conditions)
- explicit Go-template `.__actions.name` uses

```shell
# Preview, then apply (using action-solution.yaml in the lab folder)
scafctl refactor rename action build compile -f action-solution.yaml --dry-run
scafctl refactor rename action build compile -f action-solution.yaml
```

`action-solution.yaml` in `core/refactor` references the
action `build` three ways (a `dependsOn` entry, a CEL `__actions.build.results.success` use, and
a template `.__actions.build.results.message` use) plus its definition, so the rename reports
four occurrences. The action also carries `alias: b`, which is left unchanged.

An action's `alias` is a **separate** top-level name, not a reference to the
action, so renaming the action leaves the `alias` untouched. The rename is
kind-scoped: renaming an action never rewrites a resolver that happens to share
its name (and vice versa). Every other guarantee -- byte-exact edits,
comment/formatting preservation, and the all-or-nothing fail-safe below --
applies identically to actions.

## Renaming calls

`refactor rename call <old> <new>` renames a reusable call defined under
`spec.calls` and rewrites every `call:` reference to it -- in resolver
`with`/`transform`/`validate` steps and in workflow actions -- plus the
definition key. Calls are only referenced structurally through the `call:`
field, never from CEL or templates, so this is the simplest rename.

```shell
scafctl refactor rename call fetch download -f call-function-solution.yaml --dry-run
scafctl refactor rename call fetch download -f call-function-solution.yaml
```

The rename is kind-scoped: a resolver or action that happens to share the call's
name is not touched. See `call-function-solution.yaml` in `core/refactor`, where
`fetch` is referenced from a resolve step and a workflow action.

## Renaming functions

`refactor rename function <old> <new>` renames an author-defined function under
`spec.functions` and rewrites every `{{ name ... }}` invocation of it across all
templates -- including invocations inside **other function bodies** -- plus the
definition key.

```shell
scafctl refactor rename function greet salute -f call-function-solution.yaml --dry-run
scafctl refactor rename function greet salute -f call-function-solution.yaml
```

Only author-defined functions are renamed. Built-in and extension helpers
(`printf`, `upper`, sprig functions, ...) that share the new name are left
untouched, because the rename is scoped to the names declared in
`spec.functions`. See `call-function-solution.yaml`, where
`greet` is invoked from a resolver template and from inside the `loud` function's
body.

## Renaming across external template files

By default, `refactor rename` only edits the single solution YAML file. This
keeps the headline guarantee intact: within a single file, every reference is
statically known, so the tool can promise to update all of them or abort with
zero changes.

When a solution renders external template files on disk (for example `.tf`,
`.yaml`, or `.tpl` files included via `bundle.include` globs or read by a
`directory` provider), pass `--include-templates` to also rewrite byte-exact
references inside those files:

- explicit resolver references (`{{ ._.name }}`)
- explicit action references (`{{ .__actions.name }}`)
- author-defined function invocations (`{{ name ... }}`)

Custom `leftDelim` and `rightDelim` settings from `go-template` `render-tree`
steps are honored, and files matched by `render-tree` `rawGlobs` are skipped
because they are copied verbatim rather than parsed as templates.

> **Note:** For `refactor rename call`, `--include-templates` is accepted for
> CLI consistency and is a no-op because `spec.calls` are only referenced
> structurally via `call:` in YAML, never in Go templates.

### Why `--include-templates` is opt-in

External-file discovery is necessarily heuristic: a `directory` provider's
`path`, `recursive`, or `filterGlob` input (or a `render-tree` step's `entries`)
can be computed at runtime via a CEL expression or template. Static analysis
cannot prove that it found every file rendered at runtime.

Making external template rewriting opt-in preserves the strict single-file
guarantee by default. Within the set of discovered in-tree files, the byte-exact
fail-safe still applies: if any located reference in a discovered in-tree
template cannot be positioned (such as a bare `{{ .name }}` accessor), the
entire rename aborts without modifying any file.

Whenever discovery encounters an input it cannot resolve statically, `scafctl`
sets `incomplete: true` and prints a warning listing each reason (both in
`--dry-run` and on real runs) so you always know which runtime-chosen paths to
check manually.

### Out-of-tree files are never rewritten

A `directory` provider `path` can point outside the solution directory (for
example `../shared` or via a symlink escaping the solution root). To avoid
silently mutating shared files outside the solution tree, out-of-tree files are
never read or rewritten during a rename. Instead, they are reported in the
discovery warnings (`skipped N file(s) outside the solution directory: ...`) so
you can inspect or update them explicitly.

### Walkthrough with `--dry-run --include-templates`

`ext-templates/solution.yaml` in `core/refactor` includes
`ext-templates/templates/main.tf` via `bundle.include`, which references `{{ ._.environment }}`
twice:

```shell
scafctl refactor rename resolver environment env -f ext-templates/solution.yaml --include-templates --dry-run
```

```text
Would rename resolver "environment" to "env" (6 occurrence(s) across 2 file(s)):
  ext-templates/solution.yaml (4 occurrence(s)):
    ext-templates/solution.yaml:16:5  environment -> env
    ext-templates/solution.yaml:27:11  environment -> env
    ext-templates/solution.yaml:33:26  environment -> env
    ext-templates/solution.yaml:43:60  environment -> env
  .../ext-templates/templates/main.tf (2 occurrence(s)):
    .../ext-templates/templates/main.tf:4:24  environment -> env
    .../ext-templates/templates/main.tf:5:41  environment -> env
```

Drop `--dry-run` to apply the edits across both files. All new buffers are
computed in memory and pre-flight checked for writability before any file is
touched; each file is then written atomically. If an OS-level write fails after
pre-flight, `scafctl` stops immediately and prints an exact report of which
files were written and which remain unwritten.

## Exit codes

| Code | Meaning |
| ---- | ------- |
| 0    | Rename applied (or previewed with `--dry-run`) |
| 2    | Validation error: split/composed solution, invalid new name, name collision, undefined symbol, or an unlocatable reference blocked the rename |
| 4    | The solution file could not be resolved, read, or parsed |

## Summary

- `refactor rename resolver <old> <new>` renames a resolver and every reference
  to it, preserving comments and formatting.
- `refactor rename action <old> <new>` does the same for a workflow action
  (rewriting `dependsOn`, CEL `__actions.name`, and template `.__actions.name`
  uses); the action's `alias` is left unchanged.
- `refactor rename call <old> <new>` renames a reusable call (`spec.calls`),
  rewriting every `call:` reference.
- `refactor rename function <old> <new>` renames an author-defined function
  (`spec.functions`), rewriting every `{{ name ... }}` invocation (including in
  other function bodies); built-in/extension helpers are left unchanged.
- Use `--dry-run` to preview; use `-f` to target a specific file.
- Pass `--include-templates` to opt into rewriting byte-exact references in
  discovered in-tree external template files (off by default; out-of-tree files
  are skipped and reported).
- The rename refuses rather than performing a partial, solution-breaking rewrite.

## See also

- [Resolver Tutorial](../../getting-started/resolver-tutorial.md) -- how resolvers and references work
- [Linting](linting-tutorial.md) -- validate a solution after refactoring
