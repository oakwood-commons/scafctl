---
title: "scafctl Documentation"
type: docs
---

# scafctl Documentation

`scafctl` documentation is organized into six sections so you can start with the fundamentals and jump directly to the concept, task guide, starter example, or reference lookup you need.

> [!NOTE]
> **Status: Beta (`v0.x`)** -- Core Solution YAML (`scafctl.io/v1`) and CLI workflows are settled for day-to-day use, patch releases (`0.x.PATCH`) ship backward-compatible bug and security fixes only, and deprecations on Stable-track surfaces carry at least one minor (`0.x`) release of warning before removal. See [Stability & Versioning](concepts/stability.md) for full details.

## Documentation Map

- **[Getting Started](getting-started/_index.md)** -- Six-lesson onboarding track (`STEP 01` to `STEP 06`): installation, resolvers, actions, scaffolding/lint/testing, catalogs, and AI agent setup
- **[Concepts](concepts/_index.md)** -- Mental model, execution lifecycle, resolver stages vs. DAG phases, `--dry-run` semantics, glossary, security hardening, and stability guarantees
- **[How-To Guides](guides/_index.md)** -- Task-oriented guides grouped by job: Authoring & Validation, Auth & Credentials, State & Snapshots, Templates & Files, Packaging & Signing, REST API & MCP, and Extending with Plugins
- **[Examples](examples/_index.md)** -- Embedded starter examples (`scafctl get examples`) and out-of-the-box catalog solutions
- **[Reference](reference/_index.md)** -- CLI grammar and live lookups, all 24 providers, provider output shapes, and REST API endpoints
- **[Contributing](contributing/_index.md)** -- Hugo site guide, architecture specs, and design decision records

## Try Examples and Lab Workspaces Without Cloning

Every starter example and multi-file tutorial lab ships directly in the `scafctl` CLI and official catalog:

~~~shell
# Browse embedded starter YAML examples
scafctl get examples
~~~

~~~shell
# Browse embedded examples interactively
scafctl get examples -i
~~~

~~~shell
# Extract a specific embedded example to stdout
scafctl get examples resolvers/hello-world.yaml
~~~

~~~shell
# Materialize all runnable multi-file tutorial labs into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials
~~~

~~~shell
# Materialize a single Getting Started track into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=getting-started/01-getting-started
~~~
