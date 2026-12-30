---
title: "Run Your First Solution"
weight: 10
aliases:
  - "/docs/tutorials/getting-started/"
---

# Run Your First Solution

- **Estimated time:** 10 minutes
- **What you will build / learn:** Inspect and dry-run a premade catalog solution (`dev-bootstrap`), explore its parameters and live execution DAG, then author and run your first `hello.yaml` and parallel `action-deps.yaml` solutions.

## What is `scafctl`?

`scafctl` is a declarative CLI and workflow engine for configuration discovery, template rendering, and portable automation:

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

Before writing YAML from scratch, inspect and preview a published catalog solution safely.

### 1. Browse and Inspect Usage

~~~shell
# Goal: list solutions available across local and configured OCI catalogs
scafctl catalog list

# Goal: read the consumer usage card, parameters, and examples for dev-bootstrap
scafctl get solution dev-bootstrap --usage
~~~

`--usage` prints the solution's synopsis, declared parameters (with types and defaults), and exact runnable commands so you know what it needs before running anything.

### 2. Preview Safely with `--dry-run`

~~~shell
# Goal: run resolvers and preview what actions would execute without making changes
scafctl run solution dev-bootstrap --dry-run
~~~

Resolvers evaluate real read-only state while workflow actions print their planned `WhatIf` descriptions without modifying files or external systems.

### 3. Fill Parameters Interactively and Watch the Live DAG

~~~shell
# Goal: open the schema-driven parameter form before execution (requires a terminal)
scafctl run solution dev-bootstrap --interactive-params
~~~

![Interactive parameter form driven by solution schema](/images/tutorials/interactive-params-form.svg)

Use `[ Copy Command ]` (`y`) to copy the exact CLI invocation or `Ctrl+S` to execute immediately. When running any multi-step workflow in a terminal, add `-o graph -i` to watch phases execute live:

~~~shell
# Goal: watch live phased DAG execution in the interactive terminal viewer
scafctl run solution dev-bootstrap -o graph -i
~~~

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

<!-- tutorial-file: getting-started/01-getting-started/action-deps.yaml -->
```yaml {hl_lines=[31,38,44,45,46,48]}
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

Run `action-deps.yaml` and inspect its execution graph:

~~~shell
# Goal: run the parallel fan-out/fan-in workflow
scafctl run solution -f action-deps.yaml

# Goal: stream the live phased DAG in an interactive terminal (or omit -i for static output)
scafctl run solution -f action-deps.yaml -o graph -i
~~~

```output
Linting billing-api
Testing billing-api@1.2.0
Packaged billing-api:1.2.0
```

![Interactive phased DAG execution](/images/tutorials/getting-started-dag.svg)

`lint` and `test` executed in parallel once `prepare` finished, and `package` waited on both via `dependsOn: [lint, test]`.

## Key Concepts & Lookups

- **Resolvers** execute before any action and form a dependency DAG (`spec.resolvers`).
- **Actions** perform side effects after resolvers succeed (`spec.workflow.actions` and `spec.workflow.finally`).
- **Live lookups**: browse every command with `scafctl explore`, inspect YAML schemas with `scafctl explain solution`, or consult the [CLI Command Reference](../reference/cli-reference.md) and [Built-In Provider & Official Catalog Reference](../reference/builtin-providers-reference.md).

## Next Step

- **STEP 02 OF 06:** [Resolvers](resolver-tutorial.md) -- Master the 3-stage resolver pipeline (`resolve -> transform -> validate`), parameters, fallbacks, and HTTP lookups.
