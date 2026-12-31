---
title: "Run Your First Solution"
weight: 10
aliases:
  - "/docs/tutorials/getting-started/"
---

# Run Your First Solution

- **Estimated time:** 10 minutes
- **What you will build / learn:** Inspect and run the zero-prerequisite official catalog solution (`hello-world`), preview actions with `--dry-run`, explore parameters interactively, and author your first `hello.yaml` and parallel `action-deps.yaml` solutions.

## What is `scafctl`?

`scafctl` is a declarative CLI and workflow engine for Day-0 project scaffolding and Day-2 operational automation:

- **Resolvers** gather, transform, and validate data before any side effect runs.
- **Actions** execute side effects in dependency order after resolvers finish.
- **Providers** are the typed building blocks used by both resolvers and actions.

## Installation

{{< install-tabs "getting-started" "source" >}}

Verify your installation:

~~~shell
# Goal: confirm scafctl is installed and inspect its build version
scafctl version
~~~

You should see the semantic version, commit, and Go runtime details for your binary.

## Part 1: Run a Premade Catalog Solution First

Before writing YAML from scratch, inspect and run `hello-world` from the official catalog. It uses only built-in providers (`parameter` and `message`) and works from any directory with zero external prerequisites.

### 1. Browse Solutions and Inspect Usage

~~~shell
# Goal: list solutions available across local, default, and official catalogs
scafctl get solutions
~~~

~~~shell
# Goal: read the consumer usage card, parameters, and examples for hello-world
scafctl get solution hello-world --usage
~~~

`--usage` prints the solution's synopsis, declared parameters (with types and defaults), and exact runnable commands so you know what it needs before running anything.

### 2. Run and Preview Safely with `--dry-run`

~~~shell
# Goal: run hello-world from the catalog with its default greeting
scafctl run solution hello-world
~~~

```output
[ok] displayGreeting (0ms)
Hello, World!
```

~~~shell
# Goal: override the greeting parameter inline
scafctl run solution hello-world -r greeting="Hello, team!"
~~~

```output
[ok] displayGreeting (0ms)
Hello, team!
```

~~~shell
# Goal: run resolvers and preview what actions would execute without making changes
scafctl run solution hello-world --dry-run
~~~

```output
Phase 1
-------
  [run] displayGreeting: Would output success message: "Hello, World!" to stdout

Dry run: hello-world (v0.1.0) -- 1 action(s) across 1 phase(s)
```

Resolvers evaluate real read-only state while workflow actions print their planned `WhatIf` descriptions without modifying files or external systems.

### 3. Fill Parameters Interactively (`--interactive-params`)

~~~shell
# Goal: open the schema-driven parameter form before execution (requires a terminal)
scafctl run solution hello-world --interactive-params
~~~

```output
╭──────────────────────────────── Hello World Parameters ────────────────────────────────╮
│  Provide parameter values and press Ctrl+S to run (y to copy command).                 │
│                                                                                        │
│  ▸ Greeting Message  — Greeting message printed by the workflow                        │
│    > Hello, World!                                                                     │
│                                                                                        │
│  Command: scafctl run solution hello-world                                             │
│    [ Submit ]    [ Copy Command ]    [ Shell: Bash ]                                   │
╰───────────────────────────────────────────────────────────────────────────── form: 1/1 ╯
F1 help Tab/↑↓ field Ctrl+s submit Alt+t shell Esc cancel
```

Use `[ Copy Command ]` (`y`) to copy the exact CLI invocation (toggle Bash/PowerShell quoting with `Alt+t`) or `Ctrl+S` to execute immediately. When you are ready for multi-tool operational catalog solutions such as `dev-bootstrap`, `repo-drift-audit`, and `ai-harness-sync`, see [Catalog Solutions](../examples/catalog-solutions.md).

## Part 2: Author Your First Solution

Now materialize Lesson 01's lab files into `./scafctl-tutorials/`:

~~~shell
# Goal: drop hello.yaml, action-deps.yaml, and an OS-native README into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=getting-started/01-getting-started
cd scafctl-tutorials/getting-started/01-getting-started
~~~

### 1. Minimal Resolver + Action (`hello.yaml`)

Inspect `hello.yaml`:

<!-- tutorial-file: getting-started/01-getting-started/hello.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: hello-world
  version: 1.0.0

spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Hello, World!"

  workflow:
    actions:
      say-hello:
        provider: exec
        inputs:
          command:
            expr: "'echo ' + _.greeting"
```
<!-- /tutorial-file -->

First evaluate only the resolver stage so you can inspect the resolved data table (`-o auto` selects a `KEY / VALUE` table for flat maps):

~~~shell
# Goal: evaluate spec.resolvers without running workflow actions
scafctl run resolver -f hello.yaml
~~~

```output
╭─ scafctl run resolver ─╮
│KEY       VALUE         │
│─────────────────────── │
│greeting  Hello, World! │
╰ _ ─────────── map: 1/1 ╯
```

Then run the full solution (resolvers followed by `workflow.actions`):

~~~shell
# Goal: execute the full solution workflow
scafctl run solution -f hello.yaml
~~~

```output
Hello, World!
```

`greeting` resolved first using the `static` provider, and `say-hello` consumed `_.greeting` inside its `expr:` input.

### 2. Parallel Fan-Out & Fan-In (`action-deps.yaml`)

Actions automatically infer dependencies from `__actions.<name>` references and run independent steps concurrently. Look at lines 28-49 of `action-deps.yaml`:

<!-- tutorial-file: getting-started/01-getting-started/action-deps.yaml hl="__actions.prepare" hl="block:dependsOn:" -->
```yaml {hl_lines=[32,39,44,45,46,49]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: action-deps
  version: 1.0.0
  description: Parallel fan-out and fan-in workflow with automatic dependency inference

spec:
  resolvers:
    service:
      description: Service name to build and verify
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: billing-api

  workflow:
    actions:
      prepare:
        description: Initialize build metadata
        provider: cel
        inputs:
          expression: '{"service": _.service, "version": "1.2.0"}'

      lint:
        description: Run static analysis in parallel with unit tests
        provider: exec
        inputs:
          command:
            expr: "'echo Linting ' + __actions.prepare.results.service"

      test:
        description: Run unit tests in parallel with linting
        provider: exec
        inputs:
          command:
            expr: "'echo Testing ' + __actions.prepare.results.service + '@' + __actions.prepare.results.version"

      package:
        description: Package artifact after lint and test both succeed
        provider: exec
        dependsOn:
          - lint
          - test
        inputs:
          command:
            expr: "'echo Packaged ' + __actions.prepare.results.service + ':' + __actions.prepare.results.version"
```
<!-- /tutorial-file -->

Run `action-deps.yaml`:

~~~shell
# Goal: run the parallel fan-out/fan-in workflow
scafctl run solution -f action-deps.yaml
~~~

```output
Linting billing-api
Testing billing-api@1.2.0
Packaged billing-api:1.2.0
```

Render the completed phased execution graph statically for CI logs and terminal output (`-o graph`), or append `-i` in an interactive terminal to explore phases and node details live:

~~~shell
# Goal: render the completed phased DAG statically
scafctl run solution -f action-deps.yaml -o graph
~~~

```output
   Action Phase 1     ->      Action Phase 2     ->            Action Phase 3
╭───────────────────╮     ╭────────────────────╮     ╭────────────────────────────────╮
│ ✓ prepare         │ ──▶ │ ✓ lint             │ ──▶ │ ✓ package                      │
│ succeeded · 467µs │     │ succeeded · 149µs  │     │ succeeded · 97µs               │
╰───────────────────╯     │ dependsOn: prepare │     │ dependsOn: lint, prepare, test │
                          ╰────────────────────╯     ╰────────────────────────────────╯
                          ╭────────────────────╮
                          │ ✓ test             │
                          │ succeeded · 170µs  │
                          │ dependsOn: prepare │
                          ╰────────────────────╯
```

~~~shell
# Goal: stream the live phased DAG in an interactive terminal
scafctl run solution -f action-deps.yaml -o graph -i
~~~

`lint` and `test` executed in parallel once `prepare` finished, and `package` waited on both via `dependsOn: [lint, test]`.

## Key Concepts & Lookups

- **Resolvers** execute before any action and form a dependency DAG (`spec.resolvers`).
- **Actions** perform side effects after resolvers succeed (`spec.workflow.actions` and `spec.workflow.finally`).
- **Live lookups**: browse every command with `scafctl explore`, inspect YAML schemas with `scafctl explain solution`, or consult the [CLI Command Reference](../reference/cli-reference.md) and [Built-In Provider & Official Catalog Reference](../reference/builtin-providers-reference.md).

## Next Step

- **STEP 02 OF 06:** [Resolvers](resolver-tutorial.md) -- Master the 3-stage resolver pipeline (`resolve -> transform -> validate`), parameters, fallbacks, and HTTP lookups.
