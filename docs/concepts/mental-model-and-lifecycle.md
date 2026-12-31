---
title: "Mental Model & Execution Lifecycle"
weight: 10
---

# Mental Model & Execution Lifecycle

`scafctl` is built around four composable primitives: **Solutions**, **Resolvers**, **Actions**, and **Providers**. Understanding how they fit together -- and how **resolver stages** differ from **DAG execution phases** -- makes every other feature predictable.

## Core Mental Model

```mermaid
flowchart LR
    S["<b>Solution</b><br/>YAML / OCI Bundle"] --> R["<b>Resolvers</b><br/>Gather, Transform, Validate"]
    S --> A["<b>Workflow Actions</b><br/>Side Effects & Outputs"]
    P["<b>Providers</b><br/>Stateless Primitives"] --> R
    P --> A

    classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
    classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
    classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
    class S subtle
    class R,A primary
    class P accent
```

- **Solution (`kind: Solution`)**: A declarative YAML document (optionally split across `compose` files and packaged into an OCI `bundle`) stating *what data to gather* (`spec.resolvers`) and *what side effects to run* (`spec.workflow`).
- **Resolver**: A named pipeline unit under `spec.resolvers.<name>` that produces one typed or untyped value. Resolvers are side-effect-free data gatherers.
- **Action**: A workflow step under `spec.workflow.actions.<name>` (or cleanup step under `spec.workflow.finally.<name>`) that runs after resolvers finish and performs side effects (commands, file writes, HTTP mutations).
- **Provider**: A stateless execution primitive (20 built-in and 4 official plugins auto-fetched on demand) implementing `Descriptor()` and `Execute()`. Providers power both resolver steps and actions through declared **capabilities** (`from`, `transform`, `validation`, `action`, `authentication`).

### Value References (`ValueRef`)

Inputs across resolvers, actions, and reusable `spec.calls` accept a uniform `ValueRef`:

| Form | Example | Purpose |
|------|---------|---------|
| Literal | `"us-east-1"` | Bare YAML scalar, sequence, or map literal (any value without a `ValueRef` key) |
| Resolver ref | `rslvr: region` | Direct reference to another resolver (adds a DAG dependency) |
| CEL expression | `expr: "'https://' + _.host"` | Dynamic expression over `_` and phase context variables |
| Go template | `tmpl: "{{ .host }}/api"` | Template rendering using Sprig + `scafctl` functions |
| Secret ref | `scrt: npm-token` | Host secret store lookup with automatic output redaction |
| Token ref | `tkn: github` | Auth handler token minting with automatic output redaction |

## End-to-End Execution Lifecycle

When you run `scafctl run solution`, the engine executes in deterministic stages:

```mermaid
flowchart TB
    subgraph Prep ["Load & State Setup"]
        direction LR
        L["<b>Stage 1: Load</b><br/>Deep-merge compose files"] --> PA["<b>Stage 2: State A</b><br/>Load initial state"] --> Plan["<b>Stage 3: Plan</b><br/>Build DAG & bind __plan"]
    end

    subgraph ResPhase ["Resolver Execution"]
        direction LR
        Res["<b>Stage 4: Resolvers</b><br/>Execute DAG phases (parallel)"] --> DefVal["<b>Stage 5: Cross-Validate</b><br/>Deferred validations"] --> Ckpt["<b>Stage 6: Checkpoint</b><br/>Write checkpoint targets"]
    end

    subgraph ActPhase ["Workflow & Final State"]
        direction LR
        Act["<b>Stage 7: Actions</b><br/>Execute DAG phases (parallel)"] --> Fin["<b>Stage 8: Finally</b><br/>Run spec.workflow.finally"] --> Out["<b>Stage 9: Outputs</b><br/>Evaluate workflow.outputs"] --> Save["<b>Stage 10: Final State</b><br/>Write final state targets"]
    end

    Prep --> ResPhase --> ActPhase

    classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
    classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
    classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
    class L,PA,Plan subtle
    class Res,DefVal,Ckpt,Act primary
    class Fin,Out,Save accent
```

1. **Load & Compose**: Resolves the solution source (`-f`, catalog reference, or auto-discovery) and merges any `compose:` files in order.
2. **State Phase A & Load**: If `state` is configured, evaluates state-independent resolvers referenced by `state.enabled` or `state.load.inputs` ("Phase A"), loads persisted state via `state_load`, and merges saved parameters with `-r` CLI overrides (CLI wins).
3. **Resolver DAG Planning (`__plan`)**: Analyzes explicit `dependsOn` declarations and implicit `_.other` references to construct a Directed Acyclic Graph (DAG) and bind `__plan` before resolvers run.
4. **Resolver Execution**: Runs independent resolvers concurrently phase by phase, verifying any `immutable: true` values against loaded locks.
5. **Deferred Validation**: Executes validation rules that reference *other* resolvers (`_.other`), which do not add edges to the resolution DAG so mutual cross-resolver checks never create cycles.
6. **Checkpoint State**: Persists `checkpoint: true` state targets before actions mutate external systems.
7. **Workflow Actions**: Executes `spec.workflow.actions` concurrently along the action DAG (`dependsOn` and `__actions.<name>` inference).
8. **Cleanup (`finally`)**: Runs `spec.workflow.finally` actions regardless of whether main actions succeeded or failed.
9. **Workflow Outputs**: Evaluates `spec.workflow.outputs` after all main and `finally` actions finish.
10. **Final State Save**: Persists remaining `state.save` targets (`full` or `intent` format).

## Resolver Stages vs. DAG Execution Phases

Two distinct concepts share similar terminology in `scafctl`:

- **Resolver stages** are the three steps *inside a single resolver*:
  1. **`resolve`** -- Runs `with` steps in order as a **first-success fallback chain** (the first step that succeeds without error wins; optional `until` stops early on a matching value).
  2. **`transform`** -- Runs `with` steps **sequentially**, passing the running value in `__self`. Transform errors fail the resolver by default; when `continueOnError` (or the deprecated `onError: continue`) handles the error, the failed step is skipped, the current value is retained, and subsequent transforms continue.
  3. **`validate`** -- Runs **all** inline rules (`__self` only) and aggregates every failure before returning. Rules referencing another resolver (`_.other`) are deferred until all resolvers have resolved.
- **DAG execution phases** (`Phase 1`, `Phase 2`, ...) are topological *waves across multiple resolvers or actions*. All nodes with satisfied dependencies run concurrently in the same phase (`scafctl run resolver --graph` or `scafctl run solution -o graph`).

## Context Variables by Phase

`scafctl` injects special variables depending on which stage or phase is executing (inspect live via `scafctl mcp serve` tool `list_context_variables`):

| Variable | Available In | Meaning |
|----------|--------------|---------|
| `_` | `resolve`, `transform`, `validate`, `forEach`, `action`, `output` | Map of resolved values (`_.region` in CEL, `{{ ._.region }}` in templates) |
| `__self` | `transform`, `validate`, `until`, `retry.until`, `forEach` | Current value being transformed, validated, or polled |
| `__result` | Action `retry.until` | Candidate output from the most recent non-error provider attempt |
| `__item`, `__index` | `forEach` | Current element and 0-based index (alongside custom `item`/`index` aliases) |
| `__plan` | `resolve` (`when`, `inputs`) | Pre-execution resolver topology (`.phase`, `.dependsOn`, `.dependencyCount`) |
| `__execution` | `action`, `output` | Resolver phase, status, duration, and provider metadata |
| `__actions` | Downstream `action`, `output` | Results and status of completed actions (`__actions.<name>.results`) |
| `__cwd` | `resolve`, `transform`, `validate`, `forEach`, `action`, `output` | Caller's working directory before bundle extraction (`""` on multi-tenant API server) |
| `__outputDir` | `action`, `output` | Effective output directory (`--output-dir` > `action.outputDir` > `defaultOutputDir` > caller CWD) |
| `__request` | `resolve`, `transform`, `validate`, `forEach`, `action`, `output`, `error` | Sanitized inbound HTTP request & OIDC claims (`authenticated: false` defaults in CLI) |
| `__params` | `state` expressions | Raw or merged CLI `-r` parameters |
| `__error` | `continueOnError`, `retryIf`, `messages.error` | **String** in resolvers (`__error.contains(...)`); **structured map** in actions (`__error.message`, `.statusCode`, `.exitCode`, `.type`, `.attempt`, `.maxAttempts`) |
| `__file*` | Go-template `outputPath` / `pathTemplate` | `__filePath`, `__fileName`, `__fileStem`, `__fileExtension`, `__fileDir` |

## `--dry-run` Execution Semantics

Running `scafctl run solution --dry-run` (or `scafctl render solution`) previews what a solution *will* do without performing side effects:

- **Resolvers execute normally** (assuming resolvers remain read-only/side-effect-free) so `when` conditions, `forEach` expansions, and action `WhatIf` descriptions reflect real parameter and lookup values.
- **Actions do not execute side effects**: instead of invoking `exec`, `file` writes, or mutating HTTP calls, the engine computes a phased `WhatIf` action plan (`scafctl run solution -f solution.yaml --dry-run`).
- **State writes are skipped** (`state_save` does not run during `--dry-run`).
- **Deferred credentials stay symbolic**: action inputs containing `scrt:` or `tkn:` are never fetched or minted during `--dry-run` or `render solution`; previews emit symbolic placeholders such as `scrt:npm-token` or `tkn:github`.

## Next Steps

- [Glossary](glossary.md) -- Quick definitions of every `scafctl` term
- [Extension Concepts](extension-concepts.md) -- Built-ins vs. gRPC plugins and providers vs. auth handlers
- [Dry-Run Tutorial](../guides/authoring/dryrun-tutorial.md) -- Hands-on `--dry-run` walkthrough
- [State Tutorial](../guides/state-and-snapshots/state-tutorial.md) -- Parameter replay, checkpoints, and immutable locks
