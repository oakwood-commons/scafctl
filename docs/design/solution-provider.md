---
title: "Solution Provider"
weight: 14
---

# Solution Provider

**Date:** February 9, 2026

---

## Design Philosophy

Three guiding principles:

1. **Fail loud by default, opt into silence.** Sub-solution failures should be Go errors unless the user explicitly asks for envelope-only reporting. This prevents the most common mistake (forgetting to check `status`).

2. **Reuse existing types everywhere.** The codebase already has `ValueRef`, `load.Loader`, `resolver.Context`, `action.ExecutionResult`, etc. The solution provider should compose these, not reinvent them.

3. **Separation of locating vs execution.** The provider should do one thing -- execute a located solution. Which child an alias names, and which pinned copy to run, comes from the parent's `bundle.solutions` declarations and `solution.lock` (the solution scope); reading a child file is delegated to a small `Loader` interface. This makes testing trivial and keeps the provider focused.

---

## Purpose

The `solution` provider enables **solution composition** — executing a sub-solution as an opaque unit of work and consuming its results. The parent solution never sees the sub-solution's internal resolvers, actions, or DAG; it receives only the final output.

This supports a composition model where reusable solutions are published to the catalog and consumed as building blocks. A team maintains `deploy-to-k8s` in the catalog, and any parent solution declares it in `bundle.solutions` and invokes it by alias without knowing its internals.

---

## What This Provider Does

- Loads a sub-solution the parent declares in `bundle.solutions` (a file in the parent's bundle, or a catalog artifact pinned by `solution.lock`)
- Executes the sub-solution's resolvers (and optionally its workflow) as a self-contained unit
- Returns the sub-solution's results to the parent as structured data
- Passes parameters from the parent into the sub-solution
- Detects circular references and enforces depth limits

## What This Provider Does Not Do

- Expose the sub-solution's internal resolvers or actions to the parent
- Interleave sub-solution execution with parent execution
- Modify the sub-solution in any way
- Manage sub-solution lifecycle or state beyond a single execution

---

## Capabilities

| Capability | Context | Behavior |
|------------|---------|----------|
| `from` | Resolver `resolve.with` | Runs resolvers only, returns resolver values |
| `action` | Workflow `actions` | Runs resolvers + workflow, returns full result |

---

## Declaring Sub-Solutions

A parent declares every child it runs in `bundle.solutions`, and the provider's `source` input names one of those declarations by its alias (`name`). The declaration says where the child comes from and which versions are acceptable; `scafctl package solution` resolves it, records the exact version and digest in `solution.lock`, and vendors catalog children into the bundle. At run time the provider runs the pinned copy.

~~~yaml
bundle:
  solutions:
    # Short name: highest version matching the constraint across the whole
    # catalog chain (local builds included).
    - name: deploy-to-k8s
      version: "^2.0.0"

    # Registry: only this configured catalog; the alias differs from the
    # artifact name.
    - name: greeter
      version: "1.0.0"
      source:
        registry: registry.example.com/solutions
        artifact: scn-greeter

    # Built: only local builds (scafctl package solution output).
    - name: dev-tools
      version: "^0.3.0"
      source:
        built: true

    # Path: a solution file inside this solution's bundle.
    - name: database
      source:
        path: ./infra/database.yaml

spec:
  resolvers:
    infra:
      resolve:
        with:
          - provider: solution
            inputs:
              source: deploy-to-k8s     # an alias, never a path or reference
~~~

| Field | Description |
|-------|-------------|
| `name` | Alias the `source` input uses. For catalog children it is also the artifact name unless `source.artifact` is set. |
| `version` | Exact version or semver constraint (`latest` is accepted). Not allowed with `source.path`. |
| `source.registry` (+ `artifact`) | Resolve only from this configured catalog. |
| `source.built` | Resolve only from local builds. |
| `source.path` | A solution file relative to the bundle root; it cannot escape the bundle root. |

At most one of `registry`, `built`, or `path` may be set; omitting `source` declares a short name.

**`source` is an alias only.** File paths, versioned names (`name@1.2.3`), registry references, `oci://` references, and URLs are rejected with a hint that shows the declaration replacing them:

~~~text
solution "./child.yaml": failed to load: source "./child.yaml" is a path, not an alias
Declare it and reference the alias:

  bundle:
    solutions:
      - name: child
        source:
          path: "./child.yaml"

  inputs:
    source: child
~~~

An alias missing from `bundle.solutions` fails with `source "<alias>" is not declared in bundle.solutions` and, when a declared name is close, a `Did you mean` suggestion.

### Locating the Child at Run Time

The provider looks the alias up in the scope of the solution that is running (the root, or the child that invoked it) and uses that solution's lock entry when it still matches the declaration (same source, artifact name, and constraint):

| Declaration | Usable lock entry | Loaded from |
|-------------|-------------------|-------------|
| `source.path` | any | The file in the bundle tree (the source tree when run locally, the extracted bundle when run from a catalog) |
| catalog (short name, `registry`, `built`) | yes | The vendored directory `vendoredAt` (`.scafctl/vendor/<name>@<version>/solution.yaml`); when it is missing, the artifact is fetched at the pinned digest from the catalog it was resolved from |
| catalog | no | Resolved from the declaration, as a build would, with a warning such as `sub-solution "greeter" has no lock entry; resolved from its declaration (run build to lock it)` |

An entry is unusable when it is missing or stale (`has a stale lock entry (its bundle.solutions declaration changed since the last build)`). A run that requires a lock fails instead of resolving: local files run in `bestEffort` lock mode by default, while catalog artifacts that carry a lock run in `strict` mode (override with `--lock-mode`).

Fetched children are materialized into a temporary directory (`<binaryName>-solution-*`, or `<binaryName>-bundle-*` when the artifact has a bundle layer) laid out like a vendored copy, and removed when `Execute` returns.

Each child runs on its own scope: its own `bundle.solutions` and the scoped lock embedded in the parent's lock entry (`lock`), so grandchildren stay pinned exactly as the child was built. A `source.path` child shares the parent's bundle root and cannot declare or run sub-solutions of its own; publish it and declare it by name instead.

### Up-Front Check

Before the root solution runs (including under `--dry-run`), every declared child in the tree is located and its providers are ensured, so a missing, undeclared, or unfetchable child fails the run before any resolver executes. `propagateErrors: false` does not tolerate a child that cannot be located.

See [catalog-build-bundling.md](catalog-build-bundling.md#declared-sub-solutions-bundlesolutions) for how builds resolve, vendor, and lock declarations, and `scafctl lock update` for upgrading them.

---

## Input Schema

1. **`source` is a `ValueRef`** -- allowing dynamic resolution via CEL. This unlocks patterns like selecting one of several declared children based on a resolved environment value.

2. **`inputs` is explicitly `map[string]*spec.ValueRef`** — the same type used by `ProviderSource.Inputs` and `Action.Inputs`, giving us expr/tmpl/rslvr/literal support for free.

3. **`propagateErrors`** — controls error behavior, defaulting to `true` (Go error on failure). Set `false` for envelope-only reporting.

4. **`maxDepth`** — a hard recursion limit as defense in depth beyond circular detection.

~~~yaml
source:
  type: ValueRef
  required: true
  description: >
    Alias of a sub-solution declared in the parent's bundle.solutions.
    Supports literal string, CEL expression, resolver reference, or Go
    template. Resolved value must be a declared alias.
  example:
    literal: "deploy-to-k8s"
    # or dynamically:
    # expr: "'deploy-to-' + _.target"

inputs:
  type: map[string]*ValueRef
  required: false
  description: >
    Key-value map passed as resolver parameters to the sub-solution.
    Each value supports the full ValueRef surface (literal, expr, rslvr, tmpl).
    Injected via provider.WithParameters() — consumed by `parameter` provider
    resolvers in the sub-solution.

propagateErrors:
  type: boolean
  required: false
  default: true
  description: >
    When true (default), sub-solution failures cause the provider to return
    a Go error. When false, failures are reported only in the output envelope's
    `status` and `errors` fields.

maxDepth:
  type: integer
  required: false
  default: 10
  description: >
    Maximum nesting depth for recursive solution composition.
    Prevents runaway recursion even without direct cycles.

resolvers:
  type: array
  required: false
  items:
    type: string
  description: >
    List of resolver names to execute from the child solution.
    When omitted or empty, all resolvers in the child solution run.
    When specified, only the listed resolvers are executed, which reduces
    execution time when only a subset of the child's values is needed.
    An error is returned if any listed name does not exist in the child.

actions:
  type: array
  required: false
  maxItems: 100
  items:
    type: string
  description: >
    Action names or aliases to execute from the child workflow with their
    transitive dependsOn dependencies and finally actions (action capability
    only). Allows targeting explicit: true entry points in reusable child
    workflows. When omitted or empty, all non-explicit actions run. When
    non-empty and resolvers is omitted, child resolver execution is scoped to
    resolvers referenced by the selected actions and finally section. Passing
    actions outside action capability always returns a Go error.

timeout:
  type: string
  required: false
  description: >
    Maximum duration for sub-solution execution, as a Go duration string
    (e.g. "30s", "5m", "1h"). When set, a context deadline is applied to
    the child's resolver and workflow execution. If the timeout expires,
    the child execution is cancelled and an error is returned (or reported
    in the envelope if propagateErrors is false).
  example: "30s"
~~~

### Dynamic `source`

Making `source` a `ValueRef` enables composition patterns like:

~~~yaml
bundle:
  solutions:
    - name: infra-us
      version: "^1.0.0"
    - name: infra-eu
      version: "^1.0.0"

spec:
  resolvers:
    infra-solution:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source:
                expr: "'infra-' + _.region"
~~~

The evaluated value must be one of the declared aliases. A build cannot tell which alias a dynamic `source` picks, so it locks and vendors every declared child, and lint skips `unused-solution-dependency` for a solution with any dynamic `source`.

Since the existing `InputResolver` already handles `ValueRef` resolution for all input fields, this is free -- no extra implementation work.

The `ExtractDependencies` function on the descriptor handles `source` as well, ensuring that if `source` contains `_.someResolver`, the DAG correctly orders it.

### Output Shaping

The provider returns the full output envelope. To extract or reshape specific values, use the resolver's **transform phase**:

~~~yaml
infra-config:
  type: any
  resolve:
    with:
      - provider: solution
        inputs:
          source: infra-config
  transform:
    with:
      - provider: cel
        inputs:
          expression: "__self.resolvers"
~~~

This keeps the provider focused on execution and delegates post-processing to the existing framework-level mechanism. The transform phase supports CEL, Go templates, and any other transform-capable provider.

---

## Value Override Contract

A recurring composition need (issue #616) is for a parent to **override a value the child computes internally** -- for example, the parent enriches a map with extra fields and wants the child's downstream rendering (actions, templates) to consume the enriched version.

The provider deliberately keeps the child **opaque and isolated**: the parent cannot reach in and overwrite an arbitrary child resolver value. Instead, the child **opts in** to an override using mechanisms the engine already provides. This preserves encapsulation -- the child author decides which values are overridable and how the override is merged.

### The contract

The child author exposes an overridable value as three small resolvers:

1. **Override input** -- a `parameter` resolver with a `default` (typically `{}`), so it is empty when the parent passes nothing. The `exists` flag lives in provider **metadata**, not in the resolver value, so downstream expressions cannot read it; rely on the default instead.
2. **Internal value** -- the child's own computation.
3. **Effective value** -- the internal value merged with the override, using `map.merge(internal, override)` (the second argument wins on key conflicts).

~~~yaml
# child.yaml
spec:
  resolvers:
    labels_override:        # 1. optional parent override (empty by default)
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: labels_override
              default: {}

    labels_internal:        # 2. the child's own computation
      type: any
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "{'app': 'child', 'tier': 'backend'}"

    labels:                 # 3. effective value the child renders from
      type: any
      dependsOn: [labels_internal, labels_override]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "map.merge(_.labels_internal, _.labels_override)"
~~~

The parent enriches the value and passes it into the child's override input using the nested `expr` form (a bare string would be a literal, not a resolver reference):

~~~yaml
# parent.yaml
bundle:
  solutions:
    - name: child
      source:
        path: ./child.yaml

spec:
  resolvers:
    enriched_labels:
      type: any
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "{'team': 'platform', 'costCenter': 'CC-42'}"

    child_data:
      type: any
      dependsOn: [enriched_labels]
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
              inputs:
                labels_override:
                  expr: "_.enriched_labels"
~~~

The child's `labels` now contains both its internal keys (`app`, `tier`) and the parent's overrides (`team`, `costCenter`). When the parent omits `labels_override`, `map.merge(internal, {})` yields the internal value unchanged.

### Conventions

- **Use a distinct override key** (e.g. `labels_override`), never the effective resolver's own name (`labels`). Reusing the name triggers name-collision auto-wiring and can invent spurious dependency cycles.
- **Scalars have no `exists` to test**, so use a sentinel default and a CEL ternary, e.g. `default: ""` with `_.x_override == "" ? _.x_internal : _.x_override`.
- **Type/shape is the child's responsibility.** A shape mismatch (e.g. override is a scalar but the child expects a map) surfaces as a `map.merge` error at child resolve time and propagates through the normal `propagateErrors` path.

A runnable example lives in [examples/solutions/composition/](../../examples/solutions/composition/) (`child.yaml` + `parent.yaml`).

### Why not an engine-level override API

An earlier proposal (issue #608, item 3) suggested letting the parent override arbitrary child resolver values directly from the `solution` provider input. This was rejected because it breaks the isolation invariant, has no clean answer for override precedence versus the child's own resolve/transform phases, and multiplies type/shape and validation-visibility concerns -- all with no safe default. The opt-in contract above delivers the same outcome while keeping the child in control.

---

## Output Envelope

### `from` Capability

~~~json
{
  "resolvers": {
    "resolver-name": "<value>"
  },
  "status": "success | failed",
  "errors": [
    {"resolver": "name", "message": "description"}
  ]
}
~~~

### `action` Capability

~~~json
{
  "resolvers": {
    "resolver-name": "<value>"
  },
  "workflow": {
    "finalStatus": "succeeded | failed | cancelled | partial-success",
    "failedActions": [],
    "skippedActions": []
  },
  "status": "success | failed",
  "errors": [],
  "success": true
}
~~~

The `workflow` field provides only aggregate status — `finalStatus`, `failedActions`, and `skippedActions`. Individual sub-action results are **not** included, maintaining the opacity boundary. If a sub-solution author wants to expose specific results to the parent, they should do so through the sub-solution's resolvers (visible via `resolvers` in the envelope).

If the parent truly needs sub-action details (escape hatch), a `verbose: true` input could include the full `workflow.actions` map. But the default is opaque.

---

## Error Handling

### Default: Propagate Errors

When `propagateErrors` is `true` (the default), the provider:

1. Executes the sub-solution.
2. If any resolver fails or the workflow has `finalStatus != "succeeded"`, returns a Go error with a descriptive message:
   ~~~
   solution "deploy-k8s": resolver "db-host" failed: connection refused
   ~~~
3. The parent's own `onError` mechanism handles it (fallback to next source, `continue`, or `fail`).

This integrates naturally with the existing resolver fallback chain. A resolver using the solution provider with `onError: continue` can fall back to another source if the sub-solution fails.

### Opt-in: Envelope-Only

When `propagateErrors: false`, the provider always returns `*Output{Data: envelope}` — never a Go error (except for circular references and context cancellation). The provider adds a warning via `Output.Warnings` when `status == "failed"`:

~~~
sub-solution "deploy-k8s" failed: 1 resolver error(s). Check _.status and _.errors fields.
~~~

This ensures failures appear in logs even if the parent doesn't inspect the envelope.

### Always a Go Error

Circular reference detection, max depth violations, a `source` that is not a declared alias or whose child cannot be located, exceeding `actions` `maxItems` (100), and supplying `actions` outside `action` capability (such as in `from` capability) always return a Go error regardless of `propagateErrors`, since these are caller configuration mistakes.

---

## Circular Reference & Depth Detection

Sub-solutions can themselves use the `solution` provider, enabling multi-level composition. Two mechanisms prevent runaway recursion:

### Ancestor Stack

A `[]string` ancestor stack in context, using the existing `With*/From*` pattern:

~~~go
// pkg/provider/builtin/solutionprovider/context.go

type ancestorStackKey struct{}

func WithAncestorStack(ctx context.Context, stack []string) context.Context
func AncestorStackFromContext(ctx context.Context) []string
func PushAncestor(ctx context.Context, name string) (context.Context, error)
~~~

`PushAncestor` checks for duplicates and returns an error with the full chain if found.

### Max Depth

In addition to cycle detection, a hard depth limit (default 10, configurable via `maxDepth` input) catches non-cyclic but pathologically deep composition (A → B → C → D → ... → Z).

The current depth is derived from `len(AncestorStackFromContext(ctx))`. If adding the new solution would exceed `maxDepth`, return an error.

### Canonical Names

| Declaration | Canonical Name |
|-------------|---------------|
| `source.path` | Absolute path of the child file (e.g., `/home/user/app/infra/database.yaml`) |
| Catalog (short name, `registry`, `built`) | `name@version` of the resolved artifact (e.g., `deploy-to-k8s@2.0.0`) |

The same keys guard the up-front check, so a cycle fails before the root runs.

Error example:

~~~text
solution: circular reference detected: parent-solution → infra-config@1.0.0 → parent-solution
~~~

---

## Context Isolation

Each sub-solution runs in an isolated context. This is critical for correctness — the sub-solution must not see the parent's resolver values or parameters.

### Propagated (parent → sub-solution)

| Value | Mechanism | Rationale |
|-------|-----------|-----------|
| Logger | `logger.WithLogger(ctx, scoped)` | Scoped with sub-solution name prefix |
| Writer | `writer.FromContext(ctx)` (pass through) | Sub-solution output goes to same terminal |
| Dry-run | `provider.DryRunFromContext(ctx)` | Sub-solutions observe dry-run mode |
| Auth registry | `auth.WithRegistry(ctx, reg)` | Sub-solutions need the same auth |
| App config | `config.WithConfig(ctx, cfg)` | Sub-solutions read the same config |
| Redaction tracker | `redact.FromContext(ctx)` (shared) | Secrets resolved in child are tracked and redacted across parent output |
| Parent CEL cost limit | `celexp.CostLimitFromContext(ctx)` (capped) | Child CEL cost limit cannot raise an enclosing parent's ceiling |
| Inherited executor config | `action.InheritedExecutorConfigFromContext(ctx)` | Child workflows inherit parent timeout, grace period, concurrency, `IOStreams`, `Cwd`, and prefixed progress callbacks |
| Output directory, conflict strategy, backup | `provider.OutputDirectoryFromContext(ctx)`, `ConflictStrategyFromContext(ctx)`, `BackupFromContext(ctx)` | Child action writes land in the parent's `--output-dir` (with path-containment validation) and honor `--on-conflict` / `--backup` |
| Ancestor stack | Custom context key | For recursion detection |

### Replaced / Cleared (parent context stripped, sub-solution gets fresh values)

| Value | Mechanism | Rationale |
|-------|-----------|-----------|
| Resolver context | Cleared via `isolatedContext`, then `provider.WithResolverContext(ctx, map{})` | Sub-solution starts fresh; parent's `_` and `*resolver.Context` are not visible |
| Parameters | Cleared via `isolatedContext`, then `provider.WithParameters(ctx, inputs)` when `inputs` is non-nil | `inputs` map replaces parent's `-r` params; parent CLI parameters never leak |
| Solution directory | Cleared via `isolatedContext`, then `provider.WithSolutionDirectory(ctx, childSolutionDir)` | Child reads resolve against the child's own file directory, its vendored directory, or its temporary materialization |
| Solution scope | Replaced via `WithScope(ctx, childScope)` | The child's own `bundle.solutions` and scoped lock decide what its `source` aliases name |
| Working directory | Cleared via `isolatedContext` during child resolvers; restored via `provider.WithWorkingDirectory(childActionCtx, parentWorkDir)` for child actions | Prevents parent action `WorkingDirectory` from shadowing `childSolutionDir` during child resolver reads while keeping child action writes anchored to parent working/output directory |
| Iteration context | Cleared via `isolatedContext` | Sub-solution is not part of parent's `forEach` |
| Persisted state | Cleared via `isolatedContext` | Sub-solution does not read parent's `state.Data` snapshot |
| Template functions | Cleared via `isolatedContext`, then child's own `spec.functions` bound by `execute.Resolvers` / `execute.Actions` | Parent's author-defined Go template functions do not leak into child |
| Parent step metadata | Cleared via `isolatedContext` (`ExecutionMode`, `PreResolvedInputs`, `SecretProperties`, `DeclaredScalarType`) | Parent resolver/action step flags never affect child `ValueRef` evaluation or scalar type coercion |
| Solution metadata | Replaced by `execute.Resolvers` / `execute.Actions` (`provider.WithSolutionMetadata`) | Child providers observe the child solution's own metadata and provenance |
| Action context | Not shared | Sub-solution builds its own `action.Context` |

### Path Resolution & Bundle Extraction Contract

`provider.AbsFromContext` checks `WorkingDirectory` before `SolutionDirectory`. When a parent workflow action invokes `provider: solution`, the parent's `WorkingDirectory` is set on `ctx`, so inheriting it into child resolvers would shadow `childSolutionDir`. The solution provider splits directory scoping across two phases:

| Operation in child | Resolves against |
|--------------------|------------------|
| Resolver reads (`file` read, templates, `relativeTo: solution`) | Child's own directory: `filepath.Dir` of a `source.path` child, the vendored directory of a vendored catalog child, or the temporary materialization of a fetched one |
| Workflow action reads (`file` `read` / `exists`) | With `relativeTo: solution`: child's own directory or extracted bundle directory (validated against the child directory even when `--output-dir` points elsewhere). With `relativeTo: cwd`: parent's working directory (validated against that working directory). With default `relativeTo: auto`: follows `provider.ResolvePath` (`--output-dir` when set, else parent's working directory) so multi-step workflows can read prior action outputs |
| Workflow action writes (`file` `write`, `write-tree`, `delete`, `exec` CWD, `__cwd`) | Parent's `--output-dir` (with path-containment validation across all `relativeTo` modes) when set, otherwise the parent's logical working directory (`WorkingDirectoryFromContext` -> `InheritedExecutorConfig.Cwd` -> `os.Getwd()`) -- never inside the ephemeral bundle temp directory |
| Nested composition (`parent -> child -> grandchild`) | Each level resolves its own `source` aliases in its own scope and resolver/`relativeTo: solution` reads against its own directory while propagating the root caller's output/working directory to action writes |

A catalog child that is fetched rather than vendored is materialized into `<binaryName>-solution-*` under `os.TempDir()` (or, when the artifact has a bundle layer, extracted into `<binaryName>-bundle-*` via `bundler.ExtractBundleTarLimited` with `DefaultMaxBundleSize`) and removed via `defer` when `Execute` returns (including on child failure or context cancellation). Vendored and `source.path` children are read in place.

### NOT Propagated

| Value | Rationale |
|-------|-----------|
| Parent `resolver.Context` | Would leak parent resolver names into sub-solution's `_` namespace |
| Parent `__actions` | Sub-solution's actions are independent |
| Execution mode | Set independently based on whether `from` or `action` capability is active |
| Metrics | Sub-solution records its own metrics; aggregated at output |

### Logger Scoping

The logger passed to the sub-solution is scoped with the solution name:

~~~go
subLogger := logger.FromContext(ctx).WithName("solution:" + name)
ctx = logger.WithLogger(ctx, subLogger)
~~~

This produces log output like:
~~~
solution:deploy-k8s  Resolving 5 resolvers in 3 phases
solution:deploy-k8s  Phase 1: executing 2 resolvers concurrently
~~~

---

## Execution Model

### `from` Capability (Resolver Context)

~~~
Execute(ctx, input) -> *Output
  1. Read the solution scope (`ScopeFromContext`; `ErrNoScope` outside a prepared run)
  2. Locate the child (`locateChild`): look the `source` alias up in `bundle.solutions`, then load it from the bundle tree, the vendored copy, or a fetch at the pinned digest (or from its declaration when unlocked); a fetched child is materialized to a temp dir (`defer` cleanup)
  3. Resolve `inputs` -> map[string]any params
  4. Check ancestor stack + depth; push the child's canonical name
  5. Normalize names, merge `bundle.plugins` defaults, and build the child's provider registry (`ChildRegistryBuilder`; shares plugin processes with the parent)
  6. Short-circuit if `provider.DryRunFromContext(ctx)` (returns dry-run envelope plus locate warnings)
  7. Compute `childSolutionDir` and capture `parentWorkDir`; build isolated context:
     - Mask parent parameters, iteration context, state snapshot, template functions, step metadata, and parent working/solution directories
     - Fresh resolver context (empty)
     - Attach `childSolutionDir`, the child's scope, and `inputs` parameters
     - Scoped logger
  8. Filter resolvers when `resolvers` allowlist is specified
  9. Execute child resolvers via `execute.Resolvers(...)` (injects child SolutionMetadata, compiles child `spec.functions`, applies parent-capped CEL cost limit)
  10. Build `from` envelope (preserving partial resolved values on failure when `propagateErrors: false`)
  11. If sub-solution failed AND `propagateErrors` -> return Go error
  12. Return &Output{Data: envelope, Warnings: warnings} (locate warnings first)
~~~

### `action` Capability (Workflow Context)

Same as above through step 5, then:

~~~
   6. Validate `timeout` duration (when set), and when `actions` is non-empty validate that the child defines `spec.workflow` and resolve target action names/aliases + transitive `dependsOn` closure (`action.FilterWorkflowActions(workflow, actions)`) ahead of dry-run
   7. Short-circuit if `provider.DryRunFromContext(ctx)` (returns dry-run action envelope)
   8. Compute `childSolutionDir` / `parentWorkDir`, and build isolated context
   9. Select child resolvers:
      - If `resolvers` is explicitly provided (including `resolvers: []` to run all child resolvers) -> `filterResolvers`
      - Else if `actions` is non-empty -> `execute.ResolversForWorkflow` over the filtered child workflow
      - Else -> all child resolvers (`sol.Spec.ResolversToSlice()`)
  10. Execute selected child resolvers via `execute.Resolvers(...)`
  11. If child defines no `spec.workflow` (and `actions` is empty), emit `BuildActionEnvelope` with `success: true`
  12. Restore `provider.WithWorkingDirectory(childActionCtx, parentWorkDir)` alongside inherited `OutputDirectory`, `ConflictStrategy`, and `Backup`; inherit parent `action.Executor` settings (`InheritedExecutorConfig`: default timeout, grace period, max concurrency, IOStreams, Cwd) and wrap parent `ProgressCallback` with `[solution:<name>] ` prefix
  13. Execute child workflow via `execute.Actions(...)` with `TargetActions: in.Actions`:
      - Validate workflow (`action.ValidateWorkflow`)
      - Filter actions (`action.FilterWorkflowActions(workflow, actions)` -- narrowing to requested targets + transitive `dependsOn` closure + `finally`, or excluding standalone `explicit: true` actions when `actions` is empty)
      - Inject child `SolutionMetadata`, `__execution` metadata, `spec.functions`, and parent-capped CEL cost limit
  14. Build `action` envelope with resolver values + workflow summary (recording `PartialResult` or `_workflow` error when `propagateErrors: false`)
  15. If sub-solution failed AND `propagateErrors` -> return Go error
  16. Return &Output{Data: envelope, Warnings: warnings}
~~~

### Progress Reporting

The action executor exposes its runtime settings via `action.InheritedExecutorConfig` on context and supports `WithProgressCallback` for reporting execution progress. When the solution provider runs in `action` capability mode, it wraps the parent's `ProgressCallback` with `action.NewSolutionProgressCallback`, serializing concurrent events through a mutex and prefixing child action names with `[solution:<name>] ` to distinguish them from parent-level progress:

~~~
==> [solution:deploy-k8s] provision-cluster: Provision target cluster
    done: [solution:deploy-k8s] provision-cluster (120ms)
~~~

This ensures the parent does not block silently during long-running sub-solution workflows.

### Timeout

The provider accepts an optional `timeout` input as a Go duration string (e.g. `"30s"`, `"5m"`). When specified, a `context.WithTimeout` deadline is applied to the child solution's resolver and workflow execution. If the timeout expires, child execution is cancelled and the error is either returned (default) or reported in the envelope (when `propagateErrors: false`).

The parent resolver/action `Timeout` field also applies to the entire provider execution via context deadline propagation, so the provider-level `timeout` acts as an inner bound within the outer deadline.

### Resolver Filtering

The provider accepts an optional `resolvers` input -- a list of resolver names to execute from the child solution. When omitted (with `actions` empty) or explicitly set to `[]`, all resolvers in the child solution run (default behavior; when `actions` is non-empty and `resolvers` is omitted, resolvers are scoped automatically to those referenced by the selected actions and `finally` section). When non-empty, only the listed resolvers are executed, which reduces execution time when only a subset of the child's values is needed.

An error is returned if any listed name does not exist in the child solution. This catches typos early rather than silently returning partial results.

~~~yaml
child-config:
  type: any
  resolve:
    with:
      - provider: solution
        inputs:
          source: infra-config
          resolvers:
            - database-url
            - cache-ttl
~~~

### Action Target Filtering

In `action` capability mode, the provider accepts an optional `actions` input (up to `MaxActionTargets = 100` action names or aliases) mirroring `scafctl run solution --action` and `scafctl run action`:

- **Target closure:** Each entry resolves by action name or `alias` in `spec.workflow.actions` (including `explicit: true` entry points) and pulls in its transitive `dependsOn` dependencies. `spec.workflow.finally` actions always run.
- **Resolver scoping:** When `actions` is non-empty and `resolvers` is omitted, child resolver execution is scoped via `execute.ResolversForWorkflow` to only the resolvers referenced by the filtered child workflow (plus their transitive dependencies), preventing unrelated child entry points with unset parameters or credentials from failing. Supplying `resolvers` explicitly (including `resolvers: []` to execute all child resolvers) overrides automatic scoping.
- **Error routing:** Targeting an unknown action or targeting actions on a child solution without `spec.workflow` fails before child resolvers execute (and during provider dry-run when `provider.DryRunFromContext` is set), returning a Go error by default or recording a `_workflow` entry in `errors` when `propagateErrors: false`.
- **Capability guard:** Supplying `actions` (even `actions: []`) outside `action` capability returns a Go error immediately regardless of `propagateErrors`.
- **WhatIf:** When `actions` is non-empty, `WhatIf` includes the target list: `Would execute solution "deploy-app" (actions: deploy)`.

~~~yaml
workflow:
  actions:
    deploy:
      provider: solution
      inputs:
        source: deploy-app
        actions:
          - deploy
        inputs:
          environment: prod
~~~

### Dry Run (WhatIf)

In dry-run mode, the solution provider's `WhatIf` function generates a description of what execution would do (e.g., `Would execute solution "infra-config"`). The provider is **not invoked** during dry-run — only its WhatIf description is included in the report.

The WhatIf function extracts `source` (and `actions` when non-empty) from the inputs to provide a context-specific message. When source information is unavailable, it falls back to a generic description.

Example WhatIf output in the dry-run report:

~~~json
// action capability (in actionPlan):
{
  "name": "run-child",
  "provider": "solution",
  "wouldDo": "Would execute solution \"infra-config\"",
  "phase": 1,
  "section": "actions"
}
~~~

### Static Offline Lint Validation

`lint` (and the `lint_solution` MCP tool) statically validates `bundle.solutions` and `provider: solution` steps across resolver phases (`resolve.with`, `transform.with`, `validate.with`) and workflow sections (`workflow.actions`, `workflow.finally`):

| Rule | Severity | Check |
|------|----------|-------|
| `undeclared-solution-dependency` | `error` | Literal `inputs.source` is not an alias declared in `bundle.solutions`, or uses a removed path, catalog, registry, or URL form |
| `invalid-solution-dependency` | `error` | A `bundle.solutions` entry has a bad or duplicate name, a bad version constraint, conflicting sources, or a `source.path` that is missing, escapes the bundle, or is not a solution that runs no sub-solutions |
| `unused-solution-dependency` | `warning` | A declared entry is not referenced by any step (skipped when any `inputs.source` is dynamic) |
| `built-solution-dependency` | `warning` | An entry sets `source.built: true`, so it builds only where the child was built locally |
| `solution-source-unresolved` | `info` | A declared child cannot be loaded offline (no `source.path` file, no vendored or locally cataloged pinned copy, and no local catalog version matching the declaration) |
| `solution-input-unknown` | `warning` | Literal key in `inputs.inputs` is not a declared parameter of the child solution (`inspect.BuildUsage` and `parameter` resolver steps) |
| `solution-input-missing` | `error` | Executed child resolver declares an unconditional required `parameter` (no `default` or guaranteed fallback) omitted from `inputs.inputs` (downgraded to `warning` when `propagateErrors: false`) |
| `solution-target-unknown` | `error` | Literal entry in `inputs.actions` (name or `alias` in `spec.workflow.actions`) or `inputs.resolvers` does not exist in the child solution (`inputs.actions` mismatches downgrade to `warning` when `propagateErrors: false`; `inputs.resolvers` mismatches remain `error`) |

Key invariants:

- **Strictly offline:** Lint loads a child the way a run would, without the network: a `source.path` file (within an `os.Root`-contained handle that rejects `..` traversal, escaping symlinks, and non-regular files), else the vendored copy or local catalog version that `solution.lock` pins, else the declaration resolved against the local catalog. Lint never performs network or remote OCI requests and never creates catalog files on disk.
- **Dynamic ValueRef skips:** Dynamic `inputs.source` (`expr`, `tmpl`, `rslvr`, `scrt`, `tkn`) skips child validation completely. A whole-map dynamic `inputs.inputs` (`expr`, `tmpl`, `rslvr`, `scrt`, `tkn`) skips `solution-input-unknown` and `solution-input-missing`, while literal map keys whose values use nested `expr`/`rslvr`/`tmpl`/`scrt`/`tkn` wrappers are still checked. Child solutions using `parameter` `all: true` (or dynamic `key`/`keys`) skip `solution-input-unknown`.
- **Selective target scoping:** `solution-input-missing` scopes required child parameter checks to the child resolvers selected by `inputs.resolvers` or `inputs.actions` (via `action.FilterWorkflowActions` and `execute.ResolversForWorkflow`), matching runtime execution.
- **Cycle guard:** Recursive child references are tracked via a canonical visited set so cyclic composition terminates cleanly without infinite recursion.

---

## Usage Examples

The examples below assume the parent declares its children once:

~~~yaml
bundle:
  solutions:
    - name: infra-config
      version: "^1.0.0"
    - name: infra-us
      version: "^1.0.0"
    - name: infra-eu
      version: "^1.0.0"
    - name: deploy-k8s
      version: "2.0.0"
      source:
        registry: registry.example.com/solutions
    - name: common-config
      source:
        path: ./shared/common-config.yaml
~~~

### Resolver: Import Values from a Catalog Solution

~~~yaml
spec:
  resolvers:
    environment:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "production"

    infra-config:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: infra-config
              inputs:
                environment:
                  expr: "_.environment"
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.resolvers"
~~~

Result: `_.infra-config` = `{"db_host": "db.prod.internal", "db_port": 5432}`

### Resolver: Extract a Specific Value with CEL

~~~yaml
    db-connection:
      type: string
      resolve:
        with:
          - provider: solution
            inputs:
              source: infra-config
              inputs:
                environment:
                  expr: "_.environment"
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.resolvers.db_host + ':' + string(__self.resolvers.db_port)"
~~~

Result: `_.db-connection` = `"db.prod.internal:5432"`

### Resolver: Dynamic Source

~~~yaml
    infra:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source:
                expr: "'infra-' + _.region"   # must evaluate to infra-us or infra-eu
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.resolvers"
~~~

### Resolver: Solution File in the Bundle

~~~yaml
    local-config:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: common-config
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.resolvers"
~~~

### Workflow: Compose Deployment Steps

~~~yaml
spec:
  resolvers:
    region:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "us-east-1"

  workflow:
    actions:
      setup:
        provider: exec
        inputs:
          command: "echo 'Preparing...'"

      deploy-infra:
        provider: solution
        dependsOn:
          - setup
        inputs:
          source: deploy-k8s
          inputs:
            region:
              expr: "_.region"
            cluster: "main-cluster"

      verify:
        provider: exec
        dependsOn:
          - deploy-infra
        inputs:
          command:
            expr: "'Deploy status: ' + string(__actions['deploy-infra'].results.workflow.finalStatus)"
~~~

### Error Handling in Parent (envelope mode)

~~~yaml
    infra:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: infra-config
              propagateErrors: false

    app-config:
      type: any
      dependsOn:
        - infra
      when:
        expr: "_.infra.status == 'success'"
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "_.infra.resolvers.db_host"
~~~

### Error Handling in Parent (fallback chain)

~~~yaml
    infra:
      type: any
      resolve:
        with:
          - provider: solution
            inputs:
              source: infra-config
            onError: continue
          - provider: static
            inputs:
              value:
                db_host: "localhost"
                db_port: 5432
~~~

---

## Implementation

### Key Files

| File | Purpose |
|------|---------|
| `pkg/provider/builtin/solutionprovider/solution.go` | Provider struct, `Descriptor()`, `Execute()` |
| `pkg/provider/builtin/solutionprovider/child.go` | `locateChild`: alias lookup, lock pinning, vendored/fetched/path loading |
| `pkg/provider/builtin/solutionprovider/scope.go` | `Scope` (per-solution declarations, lock, bundle root, catalog) and `ChildRegistryBuilder` |
| `pkg/provider/builtin/solutionprovider/ensure.go` | `EnsureTree`: up-front walk of the whole child tree |
| `pkg/provider/builtin/solutionprovider/solution_test.go` | Unit tests with mock loader |
| `pkg/provider/builtin/solutionprovider/context.go` | Ancestor stack + depth context helpers |
| `pkg/provider/builtin/solutionprovider/envelope.go` | Envelope construction for `from` and `action` |
| `pkg/solution/bundler/runtime_solutions.go` | `LookupSubSolution`, `LockEntryMatches`, `FetchLockedSolution`, `ResolveSubSolution` |
| `pkg/solution/prepare/childscope.go` | Builds the root scope and child registries for CLI/MCP runs |
| `pkg/lint/solution_provider.go` | Static offline lint validation of parent `inputs`, `actions`, and `resolvers` against child solutions |
| `pkg/cmd/scafctl/run/solution.go` | Registration wiring |
| `tests/integration/cli_test.go` | Integration tests |
| `tests/integration/solutions/lint-child-solution/solution.yaml` | Declarative child-solution lint integration tests |

### Provider Structure

~~~go
// pkg/provider/builtin/solutionprovider/solution.go

// Loader loads a child solution from its absolute local file path.
type Loader interface {
    Get(ctx context.Context, path string) (*solution.Solution, error)
}

type SolutionProvider struct {
    loader Loader
    // ...
}

type Option func(*SolutionProvider)

func WithLoader(l Loader) Option

func New(opts ...Option) *SolutionProvider
~~~

~~~go
// pkg/provider/builtin/solutionprovider/scope.go

type Scope struct {
    Solution    *solution.Solution // declares bundle.solutions
    Lock        *bundler.LockFile  // pins the declarations; nil when unbuilt
    BundleRoot  string             // path children and vendoredAt resolve here
    Build       ChildRegistryBuilder
    Catalog     func(ctx context.Context) (bundler.SolutionResolver, error) // nil: no fetching
    RequireLock bool               // fail instead of resolving an unlocked child
    // ...
}

func WithScope(ctx context.Context, s *Scope) context.Context
func ScopeFromContext(ctx context.Context) *Scope
func WithChildRegistryBuilder(ctx context.Context, b ChildRegistryBuilder) context.Context
~~~

The provider never classifies or fetches a free-form `source`. It reads the scope that `prepare` attaches to the run context, resolves the alias with `bundler.LookupSubSolution`, and loads the located file through `Loader` (the local file loader by default; tests supply a mock). Fetching a catalog child goes through `Scope.Catalog`, which is nil in the API server, so an unvendored catalog child fails there with a hint to vendor it.

Each child gets its own provider registry from `Scope.Build` (`ChildRegistryBuilder`), which registers the child's `bundle.plugins` pins while sharing plugin processes with the parent. Embedders replace it with `RootOptions.ChildRegistryBuilder`.

### Registration

The solution provider is registered in `builtin.go` without a scope. The scope depends on the parent solution, its lock, its bundle root, and the catalog configuration, so it is attached per execution rather than at registration time.

`prepare` builds the root scope, runs `EnsureTree` over it, and attaches it to the provider context:

~~~go
// In pkg/solution/prepare/prepare.go (simplified):

ctx = solutionprovider.WithScope(ctx, scope)
ctx = solutionprovider.WithLoaderCtx(ctx, subLoader)
~~~

`Execute` reads them with `solutionprovider.ScopeFromContext(ctx)` and `solutionprovider.LoaderFromContext(ctx)`, and returns `ErrNoScope` when no scope is attached. Embedders can alternatively call `Configure(WithLoader(...))` on the registered provider.

### Custom Dependency Extraction

The provider implements `ExtractDependencies` on its descriptor to scan `source` and nested `inputs` for resolver references:

~~~go
desc.ExtractDependencies = func(inputs map[string]any) []string {
    var deps []string
    if source, ok := inputs["source"]; ok {
        deps = append(deps, extractRefsFromValue(source)...)
    }
    if subInputs, ok := inputs["inputs"].(map[string]any); ok {
        for _, v := range subInputs {
            deps = append(deps, extractRefsFromValue(v)...)
        }
    }
    return deps
}
~~~

### Schema Definition

Input schema:

~~~yaml
type: object
required: [source]
properties:
  source:
    description: "Alias of a sub-solution declared in bundle.solutions"
  inputs:
    type: object
    description: "Parameters passed to the sub-solution's parameter provider"
    additionalProperties: true
  propagateErrors:
    type: boolean
    default: true
    description: "Whether sub-solution failures cause a Go error"
  maxDepth:
    type: integer
    default: 10
    minimum: 1
    maximum: 100
    description: "Maximum nesting depth for recursive composition"
  resolvers:
    type: array
    items:
      type: string
    description: "Resolver names to execute; when empty all resolvers run"
  actions:
    type: array
    maxItems: 100
    items:
      type: string
    description: "Action names or aliases to execute from the child workflow with transitive dependsOn and finally actions (action capability only)"
  timeout:
    type: string
    description: "Maximum duration for sub-solution execution (e.g. 30s, 5m)"
    example: "30s"
~~~

Output schemas per capability:

~~~yaml
from:
  type: object
  properties:
    resolvers:
      type: object
    status:
      type: string
    errors:
      type: array

action:
  type: object
  required: [success]
  properties:
    success:
      type: boolean
    resolvers:
      type: object
    workflow:
      type: object
    status:
      type: string
    errors:
      type: array
~~~

Note: `action` capability requires a `success` boolean field in the output schema (enforced by `ValidateDescriptor`). The provider sets this to `status == "success"`.

---

## Test Strategy

### Unit Tests (`solution_test.go`)

1. **Basic `from` — success:** Mock loader returns solution with 2 resolvers. Assert envelope has correct `resolvers` map and `status: success`.
2. **Basic `action` — success:** Mock loader returns solution with resolvers + workflow. Assert envelope includes `workflow.finalStatus` and `success: true`.
3. **`propagateErrors: true` (default):** Mock loader returns solution whose resolvers fail. Assert `Execute` returns a Go error.
4. **`propagateErrors: false`:** Same failing solution, but now `Execute` returns `*Output` with `status: failed` and `Output.Warnings` populated.
5. **Circular detection — direct:** A → A. Assert error message includes chain.
6. **Circular detection — indirect:** A → B → A. Push "A" onto ancestor stack in context, then execute with source "A". Assert error.
7. **Max depth exceeded:** Push 10 ancestors onto stack, execute with `maxDepth: 10`. Assert depth error.
8. **WhatIf:** Call `DescribeWhatIf(ctx, input)` with source set. Assert message contains the source name. Also test fallback when source is missing.
9. **Context isolation:** Assert sub-solution does not see parent's resolver values or parameters.
10. **Dynamic source:** `source` with a CEL expression resolving to a declared alias. Assert the correct child is located.
11. **Locating:** Path, vendored, fetched-at-digest, and unlocked children; stale lock entries; `RequireLock`; missing scope (`ErrNoScope`); undeclared aliases and old-form sources.

### Integration Tests (`cli_test.go`)

1. **End-to-end resolver composition:** Parent solution declaring a `source.path` child in `bundle.solutions` and a resolver using `provider: solution` with its alias. Assert parent resolver gets child's resolver values.
2. **End-to-end workflow composition:** Parent workflow invokes child solution as an action. Assert `__actions` contains envelope with workflow status.
3. **Circular reference:** Two solution files referencing each other. Assert clear error message.
4. **Parameter passthrough:** Parent passes `inputs` to child. Child's `parameter` resolver receives the value. Assert child resolver resolves correctly.
5. **Transform phase integration:** Parent uses transform to extract specific values from the solution provider envelope.