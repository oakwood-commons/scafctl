---
title: "Getting Started"
weight: 10
aliases:
  - "/docs/tutorials/getting-started/"
---

# Getting Started with scafctl

This guide will help you get up and running with scafctl in under 10 minutes.

## What is scafctl?

scafctl is a CLI tool for declarative configuration and workflow automation. It uses:

- **Resolvers** to gather and transform data
- **Actions** to perform side effects
- **Providers** as the execution primitives for both

Think of it as a way to define "what you want" (data + operations) in YAML, and let scafctl figure out "how to do it" (dependency order, parallelization, error handling).

## Installation

{{< install-tabs "getting-started" "source" >}}

## Quick Start

> [!TIP]
> **Skip manual copy-pasting:** Drop the ready-to-run lab files (`hello.yaml` and `action-deps.yaml`) plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution tutorials track=getting-started/01-getting-started
> cd scafctl-tutorials/getting-started/01-getting-started
> ~~~

### 1. Your First Solution

Create a file called `hello.yaml` (or use the one materialized above):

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

Run it:

```shell
scafctl run solution -f hello.yaml
```

Output:

```
Hello, World!
```

This solution has two parts:

- **Resolver** (`greeting`) -- gathers a value using the `static` provider
- **Action** (`say-hello`) -- runs a shell command that references the resolver via `_.greeting`

> [!NOTE]
> **Want to go deeper with resolvers?** The [Resolver Tutorial](resolver-tutorial.md) covers parameters, dependencies, transforms, validation, and more.

### 2. Action Dependencies

Actions can depend on other actions and access their results. scafctl automatically infers dependencies from `__actions` references in CEL expressions and Go templates, and runs independent actions in parallel. Create a new file called `action-deps.yaml`:

<!-- tutorial-file: getting-started/01-getting-started/action-deps.yaml -->
```yaml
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

Because `lint` and `test` both reference `__actions.prepare`, scafctl automatically schedules them in parallel after `prepare` completes. Then `package` uses `dependsOn: [lint, test]` to wait for both parallel steps before packaging.

Run it:

```shell
scafctl run solution -f action-deps.yaml
```

Output (`lint` and `test` run concurrently, so their lines may appear in either order):

```
Linting billing-api
Testing billing-api@1.2.0
Packaged billing-api:1.2.0
```

Watch the phases execute live in an interactive terminal DAG (or render the completed phased DAG statically):

```shell
# Live-streaming phased DAG TUI with node detail inspector (requires a terminal)
scafctl run solution -f action-deps.yaml -o graph -i

# Static phased DAG diagram (works in any terminal or pipe)
scafctl run solution -f action-deps.yaml -o graph
```

![Interactive phased DAG execution](/images/tutorials/getting-started-dag.svg)

## Key Concepts

### Solutions

A **Solution** is the top-level unit. It contains:

- `metadata` - Name, version, description
- `spec.resolvers` - Data gathering/transformation
- `spec.workflow.actions` - Side effects to perform
- `spec.workflow.finally` - Cleanup actions (always run)

### Resolvers

Resolvers compute values. They:

- Execute before any actions
- Form a dependency graph (DAG)
- Run in parallel when possible
- Support fallback chains (try providers in order)

```yaml
resolvers:
  config:
    resolve:
      with:
        - provider: env         # Try environment first
          inputs:
            operation: get
            name: APP_CONFIG
        - provider: file        # Fallback to file
          inputs:
            operation: read
            path: ./config.json
        - provider: static      # Final fallback
          inputs:
            value: "{}"
```

### Actions

Actions perform work. They:

- Execute after all resolvers complete
- Form a dependency graph (DAG)
- Can access resolver data via `_`
- Can access prior action results via `__actions`

### Providers

Providers are the execution primitives. Common ones:

| Provider | Type | Use Case |
|----------|------|----------|
| `static` | built-in | Return constant values |
| `parameter` | built-in | CLI parameters (`-r key=value`) |
| `env` | official | Environment variables |
| `file` | built-in | Read/write files |
| `http` | built-in | API calls |
| `exec` | official | Shell commands |
| `cel` | built-in | Expression evaluation |
| `hcl` | official | Parse Terraform/OpenTofu HCL files |
| `validation` | built-in | Data validation |
| `secret` | official | Encrypted secrets |

Built-in providers are always available. Official providers are auto-fetched from the catalog when first used -- no configuration needed.

See [Provider Reference](../reference/provider-reference.md) for full documentation.

## Common Commands

```shell
# Run a solution from file
scafctl run solution -f solution.yaml

# Run a solution from catalog (by name)
scafctl run solution my-solution

# Build a solution to local catalog
scafctl package solution -f solution.yaml --version 1.0.0

# List cataloged solutions
scafctl catalog list

# Dry-run (show what would happen)
scafctl run solution -f solution.yaml --dry-run

# Render without executing
scafctl render solution -f solution.yaml

# Show resolver dependency graph
scafctl run resolver --graph -f solution.yaml

# List available providers (built-in + official)
scafctl get provider

# Get details about a specific provider
scafctl get provider http

# Pass parameters
scafctl run solution -f solution.yaml -r key1=value1 -r key2=value2

# Interactive output exploration and live phased DAG
scafctl run resolver -f solution.yaml -i
scafctl run solution -f solution.yaml -o graph -i

# JSON/YAML output
scafctl render solution -f solution.yaml -o json

# Scaffold a new solution (with flags or interactively)
scafctl new solution my-app -d "My application scaffold" --output-file my-app.yaml
scafctl new solution -i

# Compare two solution versions interactively
scafctl diff solution -f v1.yaml -f v2.yaml -i

# Browse and download examples
scafctl get examples
scafctl get examples resolvers/hello-world.yaml > hello.yaml

# Evaluate a CEL expression
scafctl eval cel --expression '"hello".upperAscii()'

# Validate a solution file
scafctl validate -f solution.yaml

# List validation rules (or explore interactively with -i)
scafctl validate rules
scafctl validate rules -i

# Explain a validation rule
scafctl validate rules <rule-id>
```

## Next Steps

- [Mental Model & Execution Lifecycle](../concepts/mental-model-and-lifecycle.md) -- Execution phases, resolver stages, context variables, and `--dry-run`
- [Glossary](../concepts/glossary.md) -- Core terminology reference
- [Solution Scaffolding Tutorial](../guides/authoring/scaffolding-tutorial.md) -- Create new solutions quickly
- [Resolver Tutorial](resolver-tutorial.md) -- Deep dive into resolvers
- [Actions Tutorial](actions-tutorial.md) -- Learn about workflows
- [Eval Tutorial](../guides/authoring/eval-tutorial.md) -- Test CEL expressions and Go templates
- [Solution Validation & Rules Tutorial](../guides/authoring/linting-tutorial.md) -- Validate solutions and explore validation rules
- [Catalog Tutorial](catalog-tutorial.md) -- Store and run solutions by name
- [Provider Reference](../reference/provider-reference.md) -- All providers documented
- [MCP Server Tutorial](../guides/api-and-ops/mcp-server-tutorial.md) -- AI-assisted development
- [Examples](https://github.com/oakwood-commons/scafctl/tree/main/examples) -- Working examples
