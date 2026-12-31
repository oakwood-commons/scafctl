---
title: "Getting Started"
weight: 1
bookCollapseSection: false
aliases:
  - "/docs/tutorials/"
---

# Getting Started

Follow this six-lesson onboarding track in order to install `scafctl`, run premade catalog solutions safely, author resolvers and workflows, validate and test your solutions, share them through OCI catalogs, and connect your AI coding agent.

## Choose Your On-Ramp

Both entry paths converge on the same six-lesson Core Onboarding Track:

- **Start from the CLI:** Begin at [Lesson 01: Run Your First Solution](getting-started.md) to run `hello-world` from the official catalog (`scafctl run solution hello-world`) and learn the execution model hands-on.
- **Start with AI:** Jump to [Lesson 06: Connect Your AI Agent](connect-ai-agent.md) to register `scafctl mcp serve` with `scafctl mcp init`, then follow Lessons 01-05 to review, validate, and test the Solutions your agent generates.

## Core Onboarding Track

1. [Run Your First Solution](getting-started.md) -- Install `scafctl`, run `hello-world` from the official catalog with `--dry-run` and `-o graph`, and author `hello.yaml` (`STEP 01 OF 06`, ~10 min)
2. [Resolvers](resolver-tutorial.md) -- Master the 3-stage resolver pipeline (`resolve -> transform -> validate`), dependencies, fallbacks, and HTTP lookups (`STEP 02 OF 06`, ~20 min)
3. [Actions](actions-tutorial.md) -- Orchestrate parallel workflows, `forEach`, retries, and guaranteed `finally` cleanup (`STEP 03 OF 06`, ~20 min)
4. [Scaffold, Lint & Test](scaffold-lint-test.md) -- Generate solutions with `scafctl new solution`, catch issues with `validate --fix`, and run sandboxed tests (`STEP 04 OF 06`, ~15 min)
5. [Package & Share](catalog-tutorial.md) -- Package bundles into local OCI catalogs, diff versions, and push or pull artifacts (`STEP 05 OF 06`, ~15 min)
6. [Connect Your AI Agent](connect-ai-agent.md) -- Register `scafctl mcp serve` with `mcp init` so editors and coding agents use live schemas (`STEP 06 OF 06`, ~10 min)

## Hands-On Workspace

Materialize the runnable tutorial workspace into `./scafctl-tutorials/` with one command so every lab file and OS-native `README.md` sits ready on disk:

~~~shell
# Goal: create ./scafctl-tutorials/ with all runnable lab files and OS-native READMEs
scafctl run solution scafctl-tutorials
~~~

From `./scafctl-tutorials/`, pass `-C <track>` to run any lab without switching directories (or `cd` into a track folder directly):

~~~shell
# Goal: run Lesson 01's hello.yaml from the workspace root without changing directories
scafctl -C getting-started/01-getting-started run solution -f hello.yaml
~~~

When you are finished experimenting, remove the generated `./scafctl-tutorials/` workspace cleanly:

~~~shell
# Goal: delete the generated ./scafctl-tutorials/ directory safely
scafctl run solution scafctl-tutorials -a clean
~~~

## Where to Go Next

- [Concepts](../concepts/_index.md) -- Mental model, execution lifecycle, and glossary
- [How-To Guides](../guides/_index.md) -- Deep-dive guides for CEL expressions, Go templates, output formatting, auth, state, and API mode
- [Multi-Auth & Keyless Workflows](../guides/auth/multi-auth-keyless-workflows.md) -- Combine GitHub, GCP, Entra, `scrt:` secrets, and keyless Cosign signing
- [Examples](../examples/_index.md) -- Curated starter examples (`scafctl get examples`) and catalog solutions
- [Reference](../reference/_index.md) -- Auto-generated CLI, schema, provider, function, and lint rule catalogs
