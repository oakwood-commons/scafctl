---
title: "Glossary"
weight: 20
---

# Glossary

User-facing definitions for core terms used throughout `scafctl` documentation, YAML specs, and CLI output. See [Mental Model & Execution Lifecycle](mental-model-and-lifecycle.md) for how these pieces interact at runtime.

### Action

A side-effect step declared under `spec.workflow.actions` (or cleanup under `spec.workflow.finally`). Actions run in a DAG after all resolvers finish, support `when` conditions, `forEach` fan-out, `retry`, `continueOnError`, `explicit: true` (opt-in), `internal: true` (hidden from consumer `--usage`), and `alias`.

### Auth Handler

A stateful credential manager (such as `entra`, `github`, `gcp`, or `openshift`) that handles interactive or workload-identity login, token caching, and `Authorization` injection for providers and OCI registries. See [Extension Concepts](extension-concepts.md).

### Bundle

A packaged, self-contained OCI artifact containing a composed Solution YAML plus all statically discovered and `bundle.include`-matched local files, optionally accompanied by `bundle.plugins` requirements and `solution.lock`.

### Call (`spec.calls`)

A reusable, typed provider request defined once under `spec.calls.<name>` and invoked from multiple `resolve`, `transform`, `validate`, or `action` steps via `call:` and `args:`. Arguments are referenced via `_.args.<name>` in CEL and `{{ .args.<name> }}` in Go templates.

### Capability

A declared execution role on a Provider (`from`, `transform`, `validation`, `action`, `authentication`) or Auth Handler (`scopes_on_login`, `scopes_on_token_request`, `tenant_id`, `hostname`, `federated_token`).

### Catalog

An OCI-backed local (`~/.local/share/scafctl/catalog/`) or remote registry store for packaging, pushing, pulling, searching, and running versioned solutions and plugins (`name@version`).

### Compose

The top-level `compose:` list on a Solution that deep-merges partial YAML files (such as separate resolvers, workflow actions, or test suites) into the effective Solution at load time.

### Context Variables

Runtime variables automatically injected into CEL and Go-template evaluation, including `_`, `__self`, `__result`, `__actions`, `__item`, `__index`, `__plan`, `__execution`, `__cwd`, `__outputDir`, `__request`, `__params`, `__error`, and `__file*`. See [Context Variables by Phase](mental-model-and-lifecycle.md#context-variables-by-phase).

### DAG Execution Phase

A topological wave (`Phase 1`, `Phase 2`, ...) computed from explicit `dependsOn` edges and implicit `_.resolver` / `__actions.name` references. Independent nodes within the same phase execute concurrently.

### Dry-Run (`WhatIf`)

An execution preview (`scafctl run solution --dry-run`) that evaluates resolvers normally while replacing workflow action execution with `WhatIf` plan descriptions, skipping state persistence, and keeping `scrt:`/`tkn:` action credentials symbolic.

### Plugin

A standalone executable (packaged as a `provider` or `auth-handler` catalog artifact) that communicates with `scafctl` over gRPC (`hashicorp/go-plugin`) and can be auto-fetched on demand from OCI catalogs.

### Provider

A stateless execution primitive (such as `cel`, `http`, `file`, `exec`, `hcl`, or `git`) with a typed JSON Schema and declared capabilities. Providers execute both resolver steps and workflow actions.

### Resolver

A named data-gathering pipeline under `spec.resolvers.<name>` that computes a value through three stages (`resolve` -> `transform` -> `validate`). Resolvers run in parallel DAG phases before workflow actions start.

### Resolver Stage

One of the three ordered stages inside a single resolver: `resolve` (first-success fallback chain), `transform` (sequential pipeline over `__self`), and `validate` (aggregated inline `__self` checks or deferred cross-resolver checks).

### Snapshot

A captured JSON record of resolved values, execution timing, and diagnostics (`scafctl run resolver --snapshot`) used for offline inspection and comparison with `scafctl diff snapshot`.

### Solution

A declarative `apiVersion: scafctl.io/v1`, `kind: Solution` YAML specification combining metadata, optional `bundle` / `catalog` / `state` configuration, `spec.resolvers`, `spec.workflow`, and `spec.testing`.

### State

Opt-in parameter replay and immutable resolver locking configured under a Solution's top-level `state:` block (`load`, `save` with `full` or `intent` format, `checkpoint: true`, and `immutable: true`).

### ValueRef

A uniform input field shape accepted across resolvers, actions, and calls, supporting literal values, `rslvr:` references, `expr:` CEL expressions, `tmpl:` Go templates, `scrt:` secrets, and `tkn:` tokens.
