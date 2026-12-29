---
title: "Stability & Versioning"
weight: 50
aliases:
  - "/docs/stability/"
---

# Stability & Versioning

`scafctl` is in **Beta (`v0.x`)**. Core Solution YAML (`apiVersion: scafctl.io/v1`) and CLI workflows are settled for day-to-day authoring, CI pipelines, and OCI catalog distribution, while internal Go packages and flexible pre-1.0 surfaces retain room to evolve ahead of `v1.0.0`.

## Version Guarantees (`0.MINOR.PATCH`)

While on the `v0.x` release line, `scafctl` follows pre-1.0 Semantic Versioning (`0.MINOR.PATCH`) with explicit guarantees per release type:

| Release Type | Example | Guarantee |
|--------------|---------|-----------|
| **Patch** (`0.x.PATCH`) | `0.18.0` -> `0.18.1` | Backward-compatible bug fixes and security patches only. **Zero breaking changes** across any surface. |
| **Minor** (`0.MINOR.0`) | `0.18.x` -> `0.19.0` | Additive features, providers, CEL/template functions, and validation rules. Stable-track surfaces are not removed or renamed without at least one prior `0.MINOR` release of deprecation warnings. Flexible pre-1.0 surfaces (or previously deprecated items completing their runway) may include targeted adjustments noted with `!` / `BREAKING CHANGE:` in release notes. |

No sweeping rewrites are planned for `apiVersion: scafctl.io/v1` Solution authoring or the core CLI grammar on the path to `v1.0.0`.

## Surface Stability Tiers

Not every interface in `scafctl` carries the same compatibility cost before `v1.0.0`. Surfaces are divided into two tiers:

| Tier | Surface | `v0.x` Beta Policy |
|------|---------|--------------------|
| **Stable-track** (`>= 1` minor deprecation runway) | **Solution YAML schema** (`apiVersion: scafctl.io/v1`) | All public fields and semantics in the `apiVersion: scafctl.io/v1` Solution schema -- across top-level `apiVersion`, `kind`, `metadata`, `catalog`, `compose`, `bundle`, `spec` (including sections such as `resolvers`, `calls`, `functions`, `workflow.actions`, `workflow.finally`, `workflow.outputs`, `workflow.env`, `workflow.resultSchemaMode`, `testing`, and `options`), and `state` -- are stable. Renames or removals ship with a schema/validation deprecation warning for at least one `0.MINOR` release first. |
| **Stable-track** (`>= 1` minor deprecation runway) | **Resolver & action execution semantics** | Dependency graph ordering, fallback chains, `when` conditions, `forEach` iteration, retries, timeouts, and secret/token redaction (`scrt:`, `tkn:`, `sensitive: true`) preserve behavior across `0.x` releases unless fixing a documented bug or security issue. |
| **Stable-track** (`>= 1` minor deprecation runway) | **CEL & template context variables** | Injected variables (`_`, `__self`, `__actions`, `__item`, `__plan`, `__execution`, and phase-scoped builtins such as `__index`, `__cwd`, `__request`, `__params`, `__error`, `__result`) maintain their names and shapes. |
| **Stable-track** (`>= 1` minor deprecation runway) | **Core CLI commands, flags & shorthands** | Primary verbs, flags, and reserved shorthands (`-f`, `-o`, `-i`, `-e`, `-w`, `-c`, `-k`, `-y`) keep working forwarding aliases or deprecated-flag shims for at least one `0.MINOR` release before removal. |
| **Stable-track** (`>= 1` minor deprecation runway) | **Machine-readable output** (`-o json`, `-o yaml`) | Structured CLI output contracts for scripts and CI pipelines follow the `>= 1` minor deprecation policy. |
| **Stable-track** (`>= 1` minor deprecation runway) | **Artifact & persistence formats** | `solution.lock` lockfiles, OCI solution bundle layouts, and persisted state file formats supported during Beta (for example, state `schemaVersion >= 2`) remain readable across `0.x` upgrades. Retiring a supported Beta format version keeps it readable with a deprecation warning through at least one `0.MINOR` release (and its `0.N.x` patches) and ships with a documented migration path before support is dropped. |
| **Stable-track** (protocol contract; warning + major release to raise floor) | **gRPC plugin wire & handshake protocol** | Governed by the [Plugin Protocol Contract](../contributing/design/plugin-protocol-contract.md): protobuf wire changes stay additive (unknown fields tolerated), hosts and plugins handle `Unimplemented` for new RPCs, and raising the minimum supported protocol version or changing a handshake version requires a warning release followed by a major release. |
| **Flexible pre-1.0** (release-note callout, no shim required) | **Go library & plugin SDK APIs** (`pkg/...`, `scafctl-plugin-sdk` Go types) | Exported Go types, function signatures, `RootOptions` embedder hooks, and Go-side plugin SDK helpers may change in `0.MINOR.0` releases while embedder seams settle ahead of `v1.0.0` (on-the-wire gRPC and handshake behavior continues to follow the [Plugin Protocol Contract](../contributing/design/plugin-protocol-contract.md)). |
| **Flexible pre-1.0** (release-note callout, no shim required) | **MCP tool schemas & REST API** (`scafctl mcp serve`, `scafctl serve`) | MCP tool names, input parameters, and result payloads, along with `scafctl serve` HTTP/OpenAPI endpoints, may be refined in `0.MINOR.0` releases ahead of `v1.0.0`. |
| **Flexible pre-1.0** (release-note callout, no shim required) | **Language server** (`scafctl lsp`) | Editor LSP capabilities and diagnostic wire details may evolve across minor releases. |
| **Flexible pre-1.0** (release-note callout, no shim required) | **Opt-in Beta providers & solutions** (`beta: true`) | Individual providers declaring `beta: true` in their descriptor or catalog solutions setting `catalog.beta: true` may iterate on inputs and outputs in minor releases. |
| **Flexible pre-1.0** (release-note callout, no shim required) | **Human TTY & TUI output** (`-o auto`, `-i`) | Table columns, alignment, human status prose, colors, and interactive TUI views are designed for human readability, not parsing. Scripts should target `-o json` or `-o yaml` (or filter directly with `-e` / `-w`). |

## How Deprecations Work in Practice

When a **Stable-track** field, command, or flag is superseded during `v0.x` Beta, `scafctl` provides an explicit transition window rather than an immediate break:

1. **Deprecation release (`0.N.0`)**: Both the deprecated form and its replacement remain functional:
   - **Solution YAML fields**: Marked `DEPRECATED` in `scafctl explain` (and `deprecated: true` in OpenAPI / MCP `get_solution_schema` and `explain_kind` schemas) and flagged as a warning by `scafctl validate` under the `deprecated-field` rule, naming the replacement key directly (for example, `onError` -> `continueOnError`). Setting both the deprecated key and its replacement on the same object raises a `deprecated-field-conflict` error; at runtime, the replacement field takes precedence.
   - **CLI commands & flags**: Retained as hidden forwarding commands or deprecated flags that emit a deprecation notice to `stderr` while keeping `stdout` clean for `-o json` and `-o yaml` consumers (for example, `scafctl lint` forwarding to `scafctl validate`, or `scafctl vendor` forwarding to `scafctl lock`).
2. **Minimum deprecation runway (`>= 1` minor release)**: Any Stable-track deprecation introduced in `0.N.0` stays functional throughout all `0.N.x` patches and is removed no earlier than `0.(N+1).0`, accompanied by a `!` / `BREAKING CHANGE:` release-note entry.

~~~shell
# Check Solutions in CI for deprecated fields before upgrading minor versions
scafctl validate -f ./solution.yaml

# Inspect details of the deprecated-field validation rule
scafctl validate rules deprecated-field
~~~

## Path to `v1.0.0`

`scafctl` will graduate from `v0.x` Beta to `v1.0.0` once the remaining flexible seams are ready for long-term SemVer commitments:

- **Locked Go embedder & plugin SDK APIs**: Finalizing `RootOptions` extension hooks and `scafctl-plugin-sdk` Go APIs (building on the wire-level [Plugin Protocol Contract](../contributing/design/plugin-protocol-contract.md)) so external Go CLIs and out-of-tree plugin authors receive full `1.x` Go API compatibility guarantees.
- **Production soak across core workflows**: Sustained real-world validation of `scafctl.io/v1` Solutions, OCI catalog signing/verification, state persistence, authentication handlers, and cross-platform shell execution.
- **Removal of pre-1.0 deprecation shims**: Retiring deprecated `0.x` fields and hidden CLI forwarding aliases so `v1.0.0` ships with a clean surface.
- **Standard SemVer `1.x` governance**: Beginning with `v1.0.0`, breaking changes to public surfaces require a new major version (`v2.0.0`), and Stable-track deprecation runways expand from at least one `0.MINOR` release to at least one full major version.
