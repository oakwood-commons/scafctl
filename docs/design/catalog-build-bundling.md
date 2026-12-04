---
title: "Catalog Build Bundling"
weight: 15
---

# Solution File Bundling

**Date:** February 9, 2026

---

## Problem Statement

When a solution is built (`scafctl package solution`) and pushed to a catalog, only the solution YAML file is stored as a single OCI layer. Three categories of dependencies are lost:

1. **Local file references** — template files read by the `file` provider, sub-solutions used by the `solution` provider, or other local resources.
2. **Multi-file solution parts** — solutions split across multiple YAML files (e.g., `resolvers.yaml`, `workflow.yaml`) that compose the complete solution.
3. **Remote catalog dependencies** -- sub-solutions published to a catalog (e.g., `deploy-to-k8s` at `^2.0.0`) that must be fetched from a registry at runtime.

This means solutions are not portable across machines, teams, or environments.

### Examples of Broken Portability

**Template files via the `file` provider:**
```yaml
resolvers:
  mainTfTemplate:
    resolve:
      with:
        - provider: file
          inputs:
            operation: read
            path: templates/main.tf.tmpl   # ← Not included in build
```

**Sub-solutions via the `solution` provider:**
```yaml
bundle:
  solutions:
    - name: child
      source:
        path: ./child.yaml               # ← Not included in build
    - name: deploy-to-k8s
      version: "^2.0.0"                  # ← Requires network access at runtime

spec:
  resolvers:
    child-data:
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
    infra:
      resolve:
        with:
          - provider: solution
            inputs:
              source: deploy-to-k8s
```

**Dynamic paths computed via CEL or Go templates:**
```yaml
inputs:
  path:
    expr: "'templates/' + _.environment + '/main.tf.tmpl'"   # ← Cannot be statically analyzed
```

**Multi-file solutions:**
```
my-solution/
  solution.yaml       # root — references other files via compose
  resolvers.yaml       # ← Not included in build
  workflow.yaml        # ← Not included in build
```

After `scafctl package solution -f ./solution.yaml && scafctl catalog push ...`, a consumer running `scafctl run solution my-solution@1.0.0` on a different machine will get file-not-found errors for every local reference, and network errors for unavailable catalog dependencies.

---

## Design Goals

1. **Solutions built from local files must be self-contained** — all referenced files travel with the artifact.
2. **Zero-config for statically analyzable paths** — if scafctl can see a literal path in the YAML, it should bundle the file automatically.
3. **Explicit inclusion for dynamic paths** — when paths are computed at runtime (CEL, Go template, resolver binding), the author must declare what to include.
4. **Multi-file solutions merge into one at build time** — solutions split across multiple YAML files are composed into a single solution YAML in the artifact.
5. **Remote catalog dependencies are vendored** -- sub-solutions declared in `bundle.solutions` are resolved, locked, and embedded in the artifact at build time for offline, reproducible execution.
6. **Backward compatible build output** — existing solutions with no local file references produce identical artifacts.
7. **No execution-time behavior change** — bundled files are transparently available; providers do not need modification.

---

## Terminology

| Term | Definition |
|------|------------|
| **Bundle** | The collection of files (solution YAML + additional resources) packaged into a single OCI artifact |
| **Static path** | A file path that appears as a literal string in the solution YAML (e.g., `path: ./templates/main.tf.tmpl`) |
| **Dynamic path** | A file path computed at runtime via CEL (`expr:`), Go template (`tmpl:`), or resolver binding (`rslvr:`) |
| **Bundle root** | The directory containing the solution YAML file; all relative paths are resolved from here |
| **Manifest** | A JSON file within the bundle that maps original relative paths to their blob locations |
| **Compose** | The mechanism for splitting a solution across multiple YAML files that are merged at load/build time |
| **Vendored dependency** | A catalog sub-solution declared in `bundle.solutions`, fetched at build time and embedded in the bundle |
| **Sub-solution alias** | The `name` of a `bundle.solutions` entry; the only value the `solution` provider's `source` input accepts |

---

## Design

### Approach: Multi-Layer OCI Artifact with File Manifest

The solution artifact transitions from a single content layer to a multi-layer OCI artifact:

| Layer | Media Type | Content |
|-------|-----------|---------|
| 0 | `application/vnd.scafctl.solution.v1+yaml` | Solution YAML (unchanged) |
| 1 | `application/vnd.scafctl.solution.bundle.v1+tar` | Tar archive of bundled files |

A **bundle manifest** is embedded inside the tar at `.scafctl/bundle-manifest.json`:

```json
{
  "version": 1,
  "root": ".",
  "files": [
    { "path": "templates/main.tf.tmpl", "size": 1234, "digest": "sha256:abc123..." },
    { "path": "child.yaml", "size": 567, "digest": "sha256:def456..." }
  ],
  "plugins": [
    { "name": "aws-provider", "kind": "provider", "version": "^1.5.0" },
    { "name": "vault-auth", "kind": "auth-handler", "version": "~1.2.0" }
  ]
}
```

When no files need bundling, layer 1 is omitted, preserving backward compatibility.

---

### File Discovery

File discovery happens during `scafctl package solution` and employs two complementary strategies:

#### 1. Static Analysis (Automatic)

The build command walks the parsed solution YAML and extracts literal file paths from known provider inputs:

| Provider | Input Field | Example |
|----------|------------|---------|
| `file` | `path` (when `operation` is `read`) | `path: ./templates/main.tf.tmpl` |

`bundle.solutions` entries with `source.path` are bundled as local files too (see [Declared Sub-Solutions](#declared-sub-solutions-bundlesolutions)); the `solution` provider's `source` input is an alias, never a path.

**Rules:**
- Only literal `ValueRef` values are analyzed (not `expr:`, `tmpl:`, or `rslvr:` forms).
- Paths starting with `./`, `../`, or lacking a scheme are treated as local file paths.
- Absolute paths are rejected during build with a clear error — bundled solutions must use relative paths.
- Discovered paths are resolved relative to the bundle root (the directory containing the solution YAML).
- Both resolvers and workflow actions are analyzed. For the `file` provider, only `read` operations are bundled — `write` actions produce output paths that should not be treated as bundle inputs.

**Recursive discovery for sub-solutions:** For each `source.path` child, the build command recursively analyzes the child's YAML for its own local file references and `bundle.include` globs. All paths are normalized relative to the parent solution's bundle root.

#### 2. Explicit Includes (Author-Declared)

For files referenced via dynamic paths (CEL, Go templates, resolver bindings), the solution author declares them in the top-level `bundle` section:

```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dynamic-paths-example
  version: 1.0.0

bundle:
  include:
    - templates/**/*.tmpl
    - configs/*.yaml
    - scripts/setup.sh

spec:
  resolvers:
    templatePath:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'templates/' + _.env + '/main.tf.tmpl'"
```

**`bundle.include` specification:**

| Field | Type | Description |
|-------|------|-------------|
| `include` | `[]string` | Glob patterns or explicit file paths, relative to the bundle root |

**Glob support:** Standard Go `doublestar` glob patterns (`**` for recursive matching, `*` for single-level).

**Deduplication:** Files matched by both static analysis and explicit includes are bundled once.

**Validation:** At build time, every include pattern must match at least one file. Patterns that match nothing produce a warning (not an error) to avoid breaking builds when optional files don't exist yet.

#### Why `bundle` at the Top Level (Not Under `spec`)?

The solution YAML separates concerns by top-level section:

| Section | Concern | Affects Execution? |
|---------|---------|--------------------|
| `metadata` | What the solution *is* | No |
| `catalog` | How it's *distributed* | No |
| `compose` | How it's *authored* on disk | No |
| `bundle` | How it's *packaged* | No |
| `spec` | How it *executes* | **Yes** |

`bundle` is build-time packaging metadata. Placing it under `spec` would blur the boundary between "what runs" and "how it's built." The existing precedent — `catalog` is already top-level despite being non-execution metadata — confirms this pattern. Everything under `spec` is execution-relevant; everything outside `spec` is lifecycle metadata.

### Plugin Dependencies

Solutions that use external plugins (providers or auth handlers distributed as OCI artifacts) declare them in `bundle.plugins`. This ensures that when a solution is built and pushed to a catalog, all required plugins are recorded and can be resolved at runtime.

#### Plugin Declaration

Each plugin entry has a `kind` field to distinguish plugin types:

```yaml
bundle:
  include:
    - templates/**/*.tmpl
  plugins:
    - name: aws-provider
      kind: provider
      version: "^1.5.0"
      defaults:
        region: us-east-1                  # literal
        output_format: json                # literal
        account_id:
          expr: "params.aws_account_id"    # CEL — resolved at execution time
    - name: azure-provider
      kind: provider
      version: ">=2.0.0"
    - name: vault-auth
      kind: auth-handler
      version: "~1.2.0"
```

**Why a `kind` field instead of grouped sections?**

Alternatives considered:
- **Grouped sections** (`bundle.providers`, `bundle.authHandlers`): Works for two types but doesn't extend cleanly if future plugin kinds are added. Separate arrays fragment the plugin list.
- **Infer from catalog metadata**: Requires fetching each plugin at build time to determine its type. Fails for offline builds and adds latency.
- **Flat list with `kind` field** (chosen): Each entry self-describes. Adding a new plugin kind in the future requires no schema changes — just a new `kind` value. The full list is visible in one place.

#### Plugin Defaults

The `defaults` map provides default values for all providers/auth-handlers from that plugin. Values use the full `ValueRef` type — supporting literal values, CEL expressions (`expr:`), Go templates (`tmpl:`), and resolver bindings (`rslvr:`). Defaults are shallow-merged beneath inline provider inputs at execution time:

```yaml
# In bundle.plugins:
plugins:
  - name: aws-provider
    kind: provider
    version: "^1.5.0"
    defaults:
      region: us-east-1
      output_format: json

# In spec — inline inputs override defaults:
spec:
  resolvers:
    s3Bucket:
      resolve:
        with:
          - provider: aws-provider
            inputs:
              operation: create-bucket
              bucket_name: my-bucket
              region: eu-west-1           # ← overrides default "us-east-1"
              # output_format: json       # ← inherited from defaults
```

**Merge semantics:**
1. Start with `defaults` from the matching `bundle.plugins` entry.
2. Overlay with inline `inputs` from the provider usage.
3. Inline always wins — no deep merge, no conflict errors.
4. If no `defaults` are declared, behavior is unchanged from today.

**Defaults support the full `ValueRef` type** — literal values, `expr:` (CEL), `tmpl:` (Go template), and `rslvr:` (resolver binding). This means defaults can reference parameters, other providers, metadata, and CEL functions:

```yaml
plugins:
  - name: aws-provider
    kind: provider
    version: "^1.5.0"
    defaults:
      region: us-east-1                              # literal
      account_id:
        expr: "params.aws_account_id"                 # CEL — resolved at execution time
      naming_prefix:
        tmpl: "{{ .metadata.name }}-{{ .params.env }}" # Go template
      vpc_id:
        rslvr: network-setup                           # resolver binding
```

**DAG integration:** Defaults are merged beneath inline inputs *before* DAG construction. The DAG analyzes the merged result, so:
- If a default contains `expr: "providers.vpc.cidr"`, a DAG edge is created from `vpc` → current provider.
- If an inline input overrides that default with a literal value, the edge disappears naturally — DAG construction operates on the merged result, not the defaults in isolation.
- No special handling is needed — defaults are "pre-filled inputs" and the existing resolution and DAG machinery handles them transparently after the merge step.

**Available execution-time context in default expressions:**
- `params.*` — user-supplied parameters
- `providers.<name>.*` — outputs from previously-executed providers
- `metadata.*` — solution metadata
- CEL functions (env vars, etc.)

#### Build-Time Plugin Handling

During `scafctl package solution`:
1. **Validate** that all `bundle.plugins` entries have valid `name`, `kind`, and `version` fields.
2. **Record** plugin dependencies in the bundle manifest for auditability.
3. Plugins are **not vendored** into the bundle — they are binary artifacts executed via gRPC, not YAML content. The lock file records resolved versions and digests.

During `scafctl run solution` from a catalog artifact:
1. **Read** plugin declarations from the bundle manifest.
2. **Resolve** each plugin from the local plugin cache or remote catalog, respecting version constraints.
3. **Fail fast** with a clear error if a required plugin is not available and cannot be fetched.

> **Runtime provider resolution.** Solution execution (`run solution`, `run
> resolver`, `render`) loads the compiled-in built-ins, the providers declared in
> `bundle.plugins`, and any **official** provider referenced by short name
> (resolved implicitly from the official catalog at its default version).
> A declared non-official provider without a `source` resolves through the
> catalog chain (first match); official names never walk the chain.
> Referencing a provider that is none of these fails preparation before any
> fetch is attempted. `--strict` disables implicit official resolution for both
> providers and auth handlers, so every plugin must be declared;
> `package solution --strict` enforces the same rule at build time. How the lock
> file is consulted when resolving declared plugins -- exact pin, constraint
> range, or best-effort -- is controlled by the **lock mode**; see the
> [Plugin Lock Modes tutorial](../tutorials/lock-modes-tutorial.md).

#### Why Plugins Are Not Under a `dependencies` Section

Alternatives considered:
- **Central `dependencies` section**: Groups all external references (sub-solutions, plugins) in one place. But plugins require `kind`, `defaults`, and binary-specific handling that sub-solutions don't need. Mixing them overcomplicates the schema.
- **No formal declaration**: Discover plugins implicitly from provider names in `spec`. This fails for version pinning and defaults.
- **Under `bundle`** (chosen): Plugins are packaging-and-distribution metadata, not execution logic. They sit alongside `include` (files to bundle) and `solutions` (sub-solutions) as "external things this solution needs." Each list has its own entry shape and its own section of the lock file.

---

#### Why Not a Separate Manifest File?

Alternatives considered:
- **`.scafctlbundle` file**: Adds a second file to track alongside the solution YAML. Easy to forget.
- **`bundle.yaml`**: Same issue — two files that must stay in sync.
- **Inline in solution YAML** (chosen): Single file, version-controlled together, validated during build.

The `bundle` section sits at the top level alongside `metadata`, `catalog`, `compose`, and `spec`. It has no effect on execution — it is build-time metadata only.

---

### Build-Time Behavior

The `scafctl package solution` command gains the following behavior:

```
scafctl package solution -f ./my-solution.yaml
```

1. **Parse** the solution YAML.
2. **Compose**: If `compose` is present, load and merge all composed files into a single solution. Validate merge rules (no duplicate resolvers/actions, no conflicting top-level fields).
3. **Static analysis**: Walk the merged spec and extract literal file paths from `file` provider `path` inputs. Add each `bundle.solutions` `source.path` child and, recursively, its own files.
4. **Explicit includes**: Expand `bundle.include` glob patterns relative to the bundle root. Filter against `.scafctlignore`.
5. **Plugin validation**: Validate all `bundle.plugins` entries (name, kind, version). Record in bundle manifest.
6. **Vendor catalog sub-solutions**: Resolve each `bundle.solutions` entry without `source.path` (replaying the lock entry when it still matches), and store the child and its bundle files under `.scafctl/vendor/<name>@<version>/`. Record each in the lock file's `solutions` map, keyed by alias. No `source` value is rewritten.
7. **Merge and deduplicate** the file list.
8. **Validate**:
   - All discovered files exist on disk.
   - All paths are relative (no absolute paths).
   - No path escapes the bundle root (no `../../etc/passwd`).
   - No symlinks pointing outside the bundle root.
   - Total bundle size does not exceed a configurable limit (default: 50 MB).
9. **Package**: Create a tar archive of the discovered files (including vendored dependencies), preserving directory structure relative to the bundle root.
10. **Store**: Push the merged solution YAML as layer 0 and the tar archive as layer 1 to the OCI store.

#### New Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--no-bundle` | `false` | Skip file bundling; store only the solution YAML (legacy behavior) |
| `--no-vendor` | `false` | Skip vendoring catalog sub-solutions |
| `--bundle-max-size` | `50MB` | Maximum total size of bundled files |
| `--dry-run` | `false` | Show what would be bundled without building |
| `-o`, `--output` | (none) | Emit a machine-readable build report on stdout (`json` or `yaml`) |
| `--composed-out` | (none) | Write the composed (flattened) solution document to a path (`.json` for JSON, otherwise YAML) |

#### Machine-Readable Build Report

Passing `-o json` (or `-o yaml`) emits a structured `PackageReport` on **stdout**
and routes all human progress to **stderr**, so the report can be piped into
tooling without contamination:

```bash
$ scafctl package solution -f ./solution.yaml -o json | jq .reference
"dynamic-paths-example@1.0.0"
```

The report captures the resolved identity, storage digest, catalog path, build
fingerprint/cache status, the bundle manifest (files, vendored sub-solutions, plugins),
the completeness-verification summary, and the fully composed solution document
(under `solution`). Vendored sub-solutions are listed per alias under
`bundle.vendoredSolutions` (alias, name, version, digest, origin, resolving
catalog, `vendoredAt`, file count, and whether the entry was replayed from the
lock); this replaces the earlier `vendoredRefs` list. Reports are emitted for the normal store path, build-cache
hits, and `--dry-run` (where `dryRun: true` and no `digest`/`catalog` are set,
since nothing is stored). Under `--no-verify` the `verification` section is
omitted.

`--composed-out <path>` additionally writes just the composed (flattened)
solution document to a file, mirroring what is stored: composed when bundling
ran, or the original document under `--no-bundle` (composition only runs inside
the bundle pipeline). The format follows the extension (`.json` for pretty JSON,
otherwise YAML).

#### Dry-Run Output

```bash
$ scafctl package solution -f ./solution.yaml --dry-run

Bundle analysis for ./solution.yaml:

  Composed files:
    resolvers.yaml                 (2.1 KB)  → merged into solution
    workflow.yaml                  (1.8 KB)  → merged into solution

  Static analysis discovered:
    templates/main.tf.tmpl         (1.2 KB)
    templates/auto.tfvars.tmpl     (0.4 KB)
    child.yaml                     (0.6 KB)

  Explicit includes (bundle.include):
    configs/dev.yaml               (0.8 KB)
    configs/prod.yaml              (0.9 KB)

  Sub-solutions:
    child (path)                   ./child.yaml
    deploy-to-k8s (short-name)     deploy-to-k8s ^2.0.0

  Plugin dependencies:
    aws-provider (provider)        ^1.5.0   defaults: region, output_format
    vault-auth (auth-handler)      ~1.2.0

  Total: 5 bundled files + 2 sub-solutions + 2 plugins

  Would build: dynamic-paths-example@1.0.0
```

The build progress lists each vendored catalog child as `alias -> name@version (catalog, N files[, from lock])`.

---

### Runtime Behavior (Execution from Catalog)

When `scafctl run solution my-solution@1.0.0` loads an artifact from the catalog:

1. **Detect bundle**: Check if the manifest has more than one layer.
2. **Extract bundle**: If a bundle layer exists, extract the tar archive to a temporary directory.
3. **Set working directory context**: The solution executes with the temporary directory as its effective working directory for file resolution. This is transparent to providers — the `file` provider resolves relative paths against the working directory as it does today.
4. **Cleanup**: The temporary directory is removed after execution completes (or on error).

This approach requires **no changes to existing providers**. The `file` provider, `solution` provider, and all other providers continue to resolve relative paths against the working directory. The only change is that `scafctl run` sets the working directory to the extracted bundle directory when running a catalog artifact.

---

### Path Rewriting

**No path rewriting is performed.** All local paths in the solution YAML remain as authored. The runtime extracts bundled files into a directory structure that mirrors the original layout, so relative path resolution works identically to local development.

Sub-solution `source` values are aliases and are never rewritten either. The solution provider looks each alias up in `bundle.solutions` and `solution.lock` (stored as the artifact's lock layer): a `source.path` child is read from the bundle tree, and a catalog child from the directory its lock entry's `vendoredAt` names.

```
bundle-root/
  solution.yaml              # parent (merged from compose files)
  child.yaml                 # bundle.solutions: {name: child, source: {path: ./child.yaml}}
  templates/
    main.tf.tmpl              # path: templates/main.tf.tmpl
  .scafctl/
    bundle-manifest.json
    vendor/
      deploy-to-k8s@2.0.0/      # vendored catalog child
        solution.yaml
        .scafctl/bundle-manifest.json
        ...                     # the child's own bundled files
```

---

### OCI Artifact Structure (Before and After)

**Before (current):**
```
Manifest
├── Config: solution metadata JSON
└── Layer 0: solution.yaml (application/vnd.scafctl.solution.v1+yaml)
```

**After (with bundled files):**
```
Manifest
├── Config: solution metadata JSON
├── Layer 0: solution.yaml (application/vnd.scafctl.solution.v1+yaml)  ← merged from compose files
└── Layer 1: bundle.tar (application/vnd.scafctl.solution.bundle.v1+tar)
              ├── .scafctl/bundle-manifest.json
              ├── .scafctl/vendor/deploy-to-k8s@2.0.0/solution.yaml
              ├── templates/main.tf.tmpl
              ├── templates/auto.tfvars.tmpl
              └── child.yaml
```

**After (no files to bundle — backward compatible):**
```
Manifest
├── Config: solution metadata JSON
└── Layer 0: solution.yaml (application/vnd.scafctl.solution.v1+yaml)
```

---

### Solution Struct Changes

New `Compose` and `Bundle` fields are added to the `Solution` struct:

```go
type Solution struct {
    APIVersion string   `json:"apiVersion" yaml:"apiVersion"`
    Kind       string   `json:"kind" yaml:"kind"`
    Metadata   Metadata `json:"metadata" yaml:"metadata"`
    Catalog    Catalog  `json:"catalog,omitempty" yaml:"catalog,omitempty"`
    Compose    []string `json:"compose,omitempty" yaml:"compose,omitempty" doc:"Relative paths to partial YAML files merged into this solution" maxItems:"100"`
    Bundle     Bundle   `json:"bundle,omitempty" yaml:"bundle,omitempty"`
    Spec       Spec     `json:"spec,omitempty" yaml:"spec,omitempty"`
}

// Bundle defines files and plugins to include when building a solution into a catalog artifact.
// This section is build-time metadata only and does not affect execution.
type Bundle struct {
    // Include is a list of glob patterns or explicit file paths to bundle.
    // Paths are relative to the directory containing the solution YAML file.
    Include []string `json:"include,omitempty" yaml:"include,omitempty" doc:"Glob patterns or file paths to include in the bundle" maxItems:"1000"`
    // Plugins declares external plugins required by this solution.
    Plugins []PluginDependency `json:"plugins,omitempty" yaml:"plugins,omitempty" doc:"External plugins required by this solution" maxItems:"50"`
    // Solutions declares the sub-solutions the solution provider may run,
    // referenced by alias.
    Solutions []SubSolution `json:"solutions,omitempty" yaml:"solutions,omitempty" doc:"Sub-solutions run through the solution provider, referenced by alias" maxItems:"1000"`
}

// PluginDependency declares an external plugin required by a solution.
type PluginDependency struct {
    // Name is the plugin's catalog reference (e.g., "aws-provider").
    Name string `json:"name" yaml:"name" doc:"Plugin catalog reference" example:"aws-provider"`
    // Kind is the plugin type.
    Kind PluginKind `json:"kind" yaml:"kind" doc:"Plugin type" example:"provider"`
    // Version is a semver constraint (e.g., "^1.5.0", ">=2.0.0", "3.1.2").
    Version string `json:"version" yaml:"version" doc:"Semver version constraint" example:"^1.5.0" pattern:"^[~^>=<]*[0-9]" patternDescription:"semver constraint"`
    // Defaults provides default values for plugin inputs using the full ValueRef type.
    // Supports literal values, expr (CEL), tmpl (Go template), and rslvr (resolver binding).
    // These are shallow-merged beneath inline provider inputs (inline always wins).
    Defaults map[string]spec.ValueRef `json:"defaults,omitempty" yaml:"defaults,omitempty" doc:"Default input values for this plugin (supports ValueRef)"`
}

type PluginKind string

const (
    PluginKindProvider    PluginKind = "provider"
    PluginKindAuthHandler PluginKind = "auth-handler"
)
```

---

### Static Analysis Implementation

A new package `pkg/solution/bundler` handles file discovery and composition:

```go
package bundler

// Compose loads and merges all composed files referenced by the solution.
// Returns a new Solution with all parts merged. The original is not modified.
func Compose(sol *solution.Solution, bundleRoot string) (*solution.Solution, error)

// DiscoverFiles performs static analysis on a parsed (and composed) solution
// to find local file references, then combines them with explicit bundle
// includes and test files. WithSolutionPlan adds each source.path child of
// bundle.solutions and the child's own files.
//
// Returns a deduplicated list of local files.
func DiscoverFiles(sol *solution.Solution, bundleRoot string, opts ...DiscoverOption) (*DiscoveryResult, error)

// DiscoveryResult contains all files discovered during analysis.
type DiscoveryResult struct {
    // LocalFiles are local file paths relative to the bundle root.
    LocalFiles []FileEntry
    // UnmatchedIncludes lists bundle.include patterns that matched no files.
    UnmatchedIncludes []UnmatchedInclude
    // DynamicPaths lists dynamic file path warnings.
    DynamicPaths []DynamicPathWarning
}

// FileEntry represents a local file to be bundled.
type FileEntry struct {
    // RelPath is the path relative to the bundle root.
    RelPath string
    // Source indicates how the file was discovered.
    Source  DiscoverySource
}

type DiscoverySource int

const (
    StaticAnalysis  DiscoverySource = iota
    ExplicitInclude
    TestInclude
)
```

The static analysis walker inspects resolver and action provider inputs:

1. For each resolver's `resolve.with` entries, check if `provider == "file"` and if the `path` input is a literal string.
2. For each action, check if `provider == "file"` and if the `path` input is a literal string.
3. Repeat for `transform.with` entries that use the `file` provider.
4. For each `source.path` entry of `bundle.solutions`, bundle the child file and recursively analyze the child.

Catalog sub-solutions are not discovered by the walker: they are the `bundle.solutions` entries without `source.path`, vendored separately (see [Declared Sub-Solutions](#declared-sub-solutions-bundlesolutions)).

Dynamic `ValueRef` forms (`expr:`, `tmpl:`, `rslvr:`) are skipped — these are the author's responsibility to declare in `bundle.include`.

---

### Catalog Store Changes

The `LocalCatalog.Store` method signature gains an optional second layer:

```go
// Store saves an artifact to the catalog.
// For solutions with bundled files, bundleData contains the tar archive.
// If bundleData is nil, only the primary content layer is stored.
func (c *LocalCatalog) Store(ctx context.Context, ref Reference, content []byte,
    bundleData []byte, annotations map[string]string, force bool) (ArtifactInfo, error)
```

When `bundleData` is non-nil, a second layer is added to the OCI manifest:

```go
layers := []ocispec.Descriptor{contentDesc}
if bundleData != nil {
    bundleDesc, err := c.pushBlob(ctx, MediaTypeSolutionBundle, bundleData)
    if err != nil { ... }
    layers = append(layers, bundleDesc)
}
```

The `Fetch` method is updated to return all layers, not just the first:

```go
// FetchSolution returns the solution YAML and, if present, the bundle tar.
func (c *LocalCatalog) FetchSolution(ctx context.Context, ref Reference) (
    solutionYAML []byte, bundleTar []byte, info ArtifactInfo, err error)
```

---

### Sub-Solution Vendoring

#### Declared Sub-Solutions (`bundle.solutions`)

A solution lists every sub-solution it runs in `bundle.solutions`, and the `solution` provider's `source` input names one of those entries by alias. The build vendors from the declarations; it never scans `source` inputs for catalog references.

```yaml
bundle:
  solutions:
    - name: deploy-to-k8s          # short name: highest ^2.0.0 across the catalog chain
      version: "^2.0.0"
    - name: setup-env
      version: "2.0.0"
      source:
        registry: registry.example.com/solutions   # a configured catalog
    - name: helper
      source:
        path: ./children/helper.yaml               # bundled as a local file
```

- **`source.path` entries** are bundled by file discovery as local files. A path child may not run sub-solutions of its own; publish it to a catalog and declare it by name instead. Its lock digest is a sha256 over the child's file set (each bundled file's relative path and content digest), so a change to any of its files is detected.
- **Every other entry** (short name, `source.registry`, `source.built`) is fetched through the catalog chain. The child's stored document and its bundle layer are unpacked into `.scafctl/vendor/<name>@<version>/` (one directory per artifact; aliases resolving to the same artifact version share it), and stale vendor directories from earlier builds are pruned.
- **Versions**: `version` is an exact version or any [Masterminds/semver constraint](https://github.com/Masterminds/semver#checking-version-constraints) (`^`, `~`, `>=`, `<=`, `>`, `<`, `!=`, hyphen ranges, `||`). Empty or `latest` selects the newest stable version (`lock update --pre-release` widens it). Each entry resolves on its own: two aliases may pin different versions of the same artifact, and a child's own pins are never upgraded by the parent.
- **Lock first**: a lock entry with the same name, constraint, and source that came from a configured remote is replayed (fetched pinned to its digest) and reported as "from lock". Otherwise the entry is resolved by origin: `source.registry` must name a configured catalog, `source.built` searches local builds only, and a short name takes the highest matching version across the whole chain (ties go to the higher-priority catalog), then fetches that version pinned to the catalog it came from.
- **Local builds** are never replayed. A short name that resolved to a local build adds a warning, because rebuilding elsewhere needs that build in the local catalog.
- **Scoped child locks**: each entry's `lock` holds that child's pins, never merged into the parent's top-level `plugins`. A catalog child's published lock is copied unchanged (with the sha256 of its lock layer as `lock.digest`, and paths relative to the child's own bundle root), so grandchildren stay pinned exactly as the child was built. A catalog child that declares `bundle.plugins` or `bundle.solutions` but was published without a lock fails the build; rebuild and republish it. A `source.path` child's plugins are pinned by the parent build, exactly as the root's are, into `lock.plugins` (no `lock.digest`); rebuilds replay those pins and `lock update` re-resolves them. Siblings may pin different versions of the same plugin.
- **Verification** reads the lock (stored as the artifact's lock layer) to check each vendored directory and path child, so `package`, cached builds, and `catalog pull` verify declared bundles the same way.
- **`scafctl lock update`** re-resolves declared entries (ignoring the lock), rewrites `solution.lock`, refreshes the vendored directories, and prunes the old ones. `--dependency <alias>` limits it to one entry; `--dry-run` previews the changes without writing.

Lint checks the declarations before any build: `undeclared-solution-dependency` (a literal `source` that is not a declared alias), `invalid-solution-dependency` (a malformed entry), `unused-solution-dependency`, `built-solution-dependency`, and `solution-source-unresolved` (an offline check that the alias can be found). See [Declaring Sub-Solutions](solution-provider.md#declaring-sub-solutions) for the runtime side.

#### Lock File (`solution.lock`)

After the first successful build, a `solution.lock` file is written alongside the solution YAML:

```yaml
# Auto-generated by scafctl build. Do not edit.
version: 1
solutions:
  deploy-to-k8s:
    name: deploy-to-k8s
    constraint: "^1.5.0"
    version: "1.5.2"
    digest: sha256:abc123...
    resolvedFrom: company-catalog
    resolvedCanonical: registry.example.com/solutions
    vendoredAt: .scafctl/vendor/deploy-to-k8s@1.5.2/
  setup-env:
    name: setup-env
    constraint: "2.0.0"
    version: "2.0.0"
    digest: sha256:def456...
    resolvedFrom: company-catalog
    resolvedCanonical: registry.example.com/solutions
    source:
      registry: registry.example.com/solutions
    vendoredAt: .scafctl/vendor/setup-env@2.0.0/
  helper:
    digest: sha256:9a8b7c...
    source:
      path: ./children/helper.yaml
plugins:
  - name: aws-provider
    kind: provider
    version: "^1.5.0"
    resolved: 1.5.3
    digest: sha256:789abc...
    resolvedFrom: registry.example.com/plugins/aws-provider
  - name: vault-auth
    kind: auth-handler
    version: "~1.2.0"
    resolved: 1.2.4
    digest: sha256:def012...
    resolvedFrom: registry.example.com/plugins/vault-auth
```

Sub-solutions are recorded in the `solutions` map, keyed by alias. `constraint` is the declared `version` exactly as written (omitted when the declaration has none), `version` is the exact version it resolved to, and `source` mirrors the declared source (omitted for short names). A lock is capped at 1000 sub-solution entries, counted recursively through nested locks.

Locks written before `bundle.solutions` (with a top-level `dependencies` list) are rejected with an invalid-lock error; delete `solution.lock` and run `scafctl package solution` (or `scafctl lock update`) to rebuild it.

Subsequent builds replay the lock file to ensure reproducibility. An entry is replayed only while it still matches its declaration (same name, constraint, and source); after a declaration changes, the entry is re-resolved from the catalog. Run `scafctl lock update` to re-resolve and update the lock.

##### Nested dependency locks

When a catalog sub-solution was itself packaged with a `solution.lock`, a copy of that child lock is embedded under the entry's `lock` field, along with the sha256 digest of the child's published lock layer:

```yaml
solutions:
  deploy-to-k8s:
    name: deploy-to-k8s
    version: 1.5.2
    digest: sha256:abc123...
    vendoredAt: .scafctl/vendor/deploy-to-k8s@1.5.2/
    lock:
      digest: sha256:0fe1d2...
      solutions:
        setup-env:
          name: setup-env
          version: 2.0.0
          digest: sha256:def456...
      plugins:
        - name: aws-provider
          kind: provider
          version: "^1.5.0"
          resolved: 1.5.3
```

The `lock` field is omitted when the child artifact has no lock layer. Replaying a lock whose vendored directory is present keeps the recorded nested lock as-is. When a vendored directory is missing and the pinned sub-solution is re-fetched, its lock layer must match the recorded nested lock digest; if it differs or is missing, the build fails with a lock digest mismatch. Run `scafctl lock update --dependency <alias>` to re-resolve the entry and accept the new child lock.

#### Opting Out

Use `--no-vendor` to skip vendoring catalog sub-solutions. The solution then fetches them from the catalog at runtime (pinned by the lock when it has an entry), which requires network access.

#### Nested Sub-Solutions

Sub-solutions nest through catalog children only. A catalog child is vendored as published: its own vendored directories and its scoped lock come with it, and at runtime it is located against that lock, not the parent's. Cycles are detected at run time (by file path for path children and `name@version` for catalog children) and fail with a clear error.

A `source.path` child cannot declare `bundle.solutions` of its own, but its files are discovered recursively:

1. **Recursive file discovery** -- `DiscoverFiles` (with `WithSolutionPlan`) parses each path child and adds its own local file references and `bundle.include` globs. All discovered paths are normalized relative to the parent solution's bundle root, and a path that escapes the bundle root fails the build (`path escapes bundle root`).

2. **Nested tar extraction** -- When extracting a bundle that contains nested `.bundle.tar` files (from sub-solutions that were independently built), `ExtractBundleTar` recursively extracts them into the appropriate subdirectories. Circular nested tars are detected via content digest tracking.

3. **Nested bundle completeness** -- Completeness checking validates that all files referenced by sub-solutions are present in the bundle, checking each path child and vendored directory. This runs automatically during `scafctl package solution` (the build fails if incomplete; `--strict` makes warnings fatal, `--no-verify` skips) and again on `scafctl catalog pull` (warns by default, or fails with `--strict`).

**Example: Nested directory structure after bundling**
```
bundle-root/
  solution.yaml
  parent-template.tmpl
  sub/
    child.yaml                    # bundle.solutions source.path child
    child-template.tmpl           # discovered from child.yaml's file provider refs
    configs/
      dev.yaml                    # discovered from child.yaml's bundle.include
      prod.yaml
  .scafctl/
    bundle-manifest.json
    vendor/
      shared-lib@1.0.0/           # catalog child declared by the parent
        solution.yaml
        .scafctl/vendor/...       # the child's own vendored sub-solutions
```

---

### Security Considerations

| Threat | Mitigation |
|--------|----------|
| Path traversal (`../../../etc/passwd`) | Validate all paths stay within the bundle root |
| Symlink escape | Resolve symlinks and verify targets remain within the bundle root |
| Zip/tar bomb | Enforce `--bundle-max-size` limit (default 50 MB) |
| Sensitive file inclusion | Build dry-run shows all files; `.scafctlignore` filters apply |
| Binary file inclusion | Files are included as-is; no execution occurs during build |
| Vendored artifact tampering | Digest recorded in lock file; verified on subsequent builds |

---

### `.scafctlignore`

A `.scafctlignore` file in the bundle root controls which files are excluded from bundling. It uses the same syntax as `.gitignore`.

```
# .scafctlignore
*.test.yaml
testdata/
*.bak
.env
secrets/
```

**Why `.scafctlignore` instead of `.gitignore`?**

Different tools have different inclusion needs:
- Generated files might be git-ignored but needed in a bundle.
- Test fixtures might be tracked in git but shouldn't ship in an artifact.
- `.env` files might be in `.gitignore` already, but relying on that conflates two concerns.

A dedicated `.scafctlignore` gives precise, purpose-specific control. There is no fallback to `.gitignore` — this avoids the confusion of mixing two ignore systems.

Files explicitly listed by name in `bundle.include` (not via glob) bypass `.scafctlignore` — if the author names a specific file, it's intentional.

---

## Example: Complete Solution with Bundling

### Directory Structure

```
my-solution/
  solution.yaml          # root solution file
  resolvers.yaml         # composed: resolver definitions
  workflow.yaml          # composed: action definitions
  templates/
    main.tf.tmpl
    auto.tfvars.tmpl
    dev/main.tf.tmpl     # environment-specific template
    prod/main.tf.tmpl
  configs/
    dev.yaml
    prod.yaml
  infra/
    database.yaml        # local sub-solution
  .scafctlignore
```

### Solution Files

```yaml
# solution.yaml — root
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: terraform-scaffold
  version: 2.0.0
  description: Scaffold Terraform environments with bundled templates

compose:
  - resolvers.yaml
  - workflow.yaml

bundle:
  include:
    # Dynamic paths computed via CEL — must be explicitly declared
    - templates/**/*.tmpl
    # Shared configuration files
    - configs/*.yaml
  plugins:
    - name: aws-provider
      kind: provider
      version: "^1.5.0"
      defaults:
        region: us-east-1
  solutions:
    # Local sub-solution -- bundled with the parent
    - name: database
      source:
        path: ./infra/database.yaml
    # Catalog sub-solution -- vendored and locked at build time
    - name: deploy-to-k8s
      version: "^2.0.0"
```

```yaml
# resolvers.yaml — composed partial
resolvers:
  # Static path — automatically discovered, no bundle.include needed
  mainTfTemplate:
    description: main.tf template content
    resolve:
      with:
        - provider: file
          inputs:
            operation: read
            path: templates/main.tf.tmpl  # ← auto-discovered

  # Dynamic path — requires bundle.include entry above
  envConfig:
    description: Environment-specific configuration
    resolve:
      with:
        - provider: file
          inputs:
            operation: read
            path:
              expr: "'configs/' + _.env + '.yaml'"  # ← dynamic, covered by include glob

  # Local sub-solution -- declared with source.path, auto-bundled
  childResult:
    resolve:
      with:
        - provider: solution
          inputs:
            source: database  # alias from bundle.solutions

  # Remote catalog sub-solution -- vendored at build time
  k8sDeployment:
    resolve:
      with:
        - provider: solution
          inputs:
            source: deploy-to-k8s  # alias from bundle.solutions
```

```yaml
# workflow.yaml — composed partial
workflow:
  actions:
    deploy:
      description: Deploy infrastructure
      provider: exec
      inputs:
        command: terraform apply -auto-approve
```

### Build

```bash
$ scafctl package solution -f ./solution.yaml

  Composed 2 files into solution
  Bundled 7 files (15.5 KB)
  Vendored 1 sub-solution(s)
    deploy-to-k8s -> deploy-to-k8s@2.0.0 (company-catalog, 4 files)
  Built terraform-scaffold@2.0.0
    Digest: sha256:abc123...
    Catalog: ~/.scafctl/catalog
```

---

## Alternatives Considered

### 1. Inline All File Content into the Solution YAML

Embed file contents directly in the YAML using multi-line strings or base64. This avoids the bundling problem entirely but makes solutions unreadable, breaks editor tooling for template files, and doesn't scale.

**Rejected**: Poor developer experience.

### 2. Require All Files in a Single Directory, Bundle the Entire Directory

Always tar the entire solution directory. Simple but includes unnecessary files (tests, docs, build artifacts) and provides no control.

**Rejected**: Too coarse-grained; wastes space and risks leaking sensitive files.

### 3. External Manifest File (`.scafctlbundle`)

A separate file listing all files to include. Works but adds cognitive overhead — developers must remember to update two files.

**Rejected**: Easy to forget; inline `bundle` section is simpler.

### 4. Only Explicit Includes, No Static Analysis

Require the author to list every file, even those with literal paths. Safest but adds friction for the common case.

**Rejected**: Unnecessarily tedious for the 80% case where paths are static.

---

## Bundle Completeness (automatic)

Bundle completeness is verified automatically -- there is no standalone verify
command. Completeness checking confirms that a built artifact contains all files
needed for execution by performing a dry-run resolve against the bundled files.
It runs in two places:

- **Producer side -- `scafctl package solution`:** completeness is checked as
  part of building the artifact. The build **fails** if the bundle is incomplete.
- **Consumer side -- `scafctl catalog pull`:** completeness is re-checked when
  acquiring an artifact. It **warns** by default, or fails with `--strict`.

Both commands accept `--strict` (make warnings fatal) and `--no-verify` (skip the
completeness check). On `package solution`, `--strict` also requires every
official provider the solution references to be declared in `bundle.plugins`,
matching `lint`, `validate solution`, and `run` under `--strict`; it applies
even with `--no-verify`.

### Completeness Checks

1. **Extract bundle** to a temporary directory.
2. **Parse** the solution YAML and construct the resolver/action DAG.
3. **Static path check:** For every literal `path` or `source` in the solution, verify the file exists in the extracted bundle.
4. **Glob coverage check:** For every `bundle.include` pattern, verify at least one matching file exists.
5. **Sub-solution check:** For every `bundle.solutions` entry in the lock, verify the `source.path` child's files or the vendored directory (`solution.yaml` plus the child's bundle files) exist.
6. **Plugin availability check:** For every `bundle.plugins` entry, verify the plugin can be resolved (local cache or registry).
7. **Dry-run resolve:** Execute resolvers in dry-run mode to catch runtime path errors that depend on parameter values.

### Output

When a completeness problem is detected during `scafctl catalog pull` (warning by
default) or during `scafctl package solution` (fatal), the missing items are
reported:

~~~text
  Static paths:
    [ok] templates/main.tf.tmpl
    [x]  templates/missing.tf.tmpl -- not found in bundle
    [x]  .scafctl/vendor/old-dep@0.5.0/solution.yaml -- not found in bundle

Completeness check failed: 2 errors
~~~

### Implementation Notes

- Reuses the static analysis walker from `pkg/solution/bundler`.
- Dry-run resolve executes resolvers normally (they are side-effect-free) and uses the WhatIf model for action descriptions.
- On the producer side an incomplete bundle fails the build; on the consumer side it warns (or fails under `--strict`).

---

## Bundle Diffing (`scafctl diff bundle`)

Show what changed between two versions of a bundled artifact, enabling informed upgrade decisions and change auditing.

### Command Specification

```bash
scafctl diff bundle <ref-a> <ref-b>
```

| Argument | Description |
|----------|-------------|
| `<ref-a>` | First artifact reference (e.g., `my-solution@1.0.0`) |
| `<ref-b>` | Second artifact reference (e.g., `my-solution@2.0.0`) |

| Flag | Default | Description |
|------|---------|-------------|
| `--output` | `text` | Output format: `text`, `json`, `yaml` |
| `--files-only` | `false` | Show only file changes, skip solution YAML diff |
| `--solution-only` | `false` | Show only solution YAML diff, skip file changes |
| `--ignore` | — | Glob patterns to exclude from diff (repeatable) |

### Diff Categories

1. **Solution YAML diff:** Structural comparison of the merged solution (resolvers added/removed/modified, actions changed, metadata updates).
2. **Bundled files diff:** Files added, removed, or modified between versions.
3. **Vendored sub-solutions diff:** Sub-solutions added, removed, or version-changed.
4. **Plugin dependencies diff:** Plugin version constraint or default value changes.

### Output

```bash
$ scafctl diff bundle my-solution@1.0.0 my-solution@2.0.0

Comparing my-solution@1.0.0 → my-solution@2.0.0

Solution YAML:
  resolvers:
    + newResolver              (added)
    ~ mainTfTemplate           (modified: provider inputs changed)
    - legacyResolver           (removed)
  workflow.actions:
    ~ deploy                   (modified: command changed)

Bundled files:
    + templates/new.tf.tmpl                    (added, 1.2 KB)
    ~ templates/main.tf.tmpl                   (modified, +15 -3 lines)
    - templates/old.tf.tmpl                    (removed)

Vendored dependencies:
    ~ deploy-to-k8s@2.0.0 → deploy-to-k8s@2.1.0   (upgraded)
    + logging-sidecar@1.0.0                        (added)

Plugins:
    ~ aws-provider: ^1.5.0 → ^1.6.0            (constraint changed)
      defaults.region: us-east-1 → us-west-2   (default changed)

Summary: 2 resolvers changed, 3 files changed, 1 dependency upgraded, 1 plugin updated
```

### JSON Output Structure

```json
{
  "refA": "my-solution@1.0.0",
  "refB": "my-solution@2.0.0",
  "solution": {
    "resolvers": {
      "added": ["newResolver"],
      "removed": ["legacyResolver"],
      "modified": ["mainTfTemplate"]
    },
    "actions": {
      "modified": ["deploy"]
    }
  },
  "files": {
    "added": [{"path": "templates/new.tf.tmpl", "size": 1234}],
    "removed": [{"path": "templates/old.tf.tmpl"}],
    "modified": [{"path": "templates/main.tf.tmpl", "linesAdded": 15, "linesRemoved": 3}]
  },
  "vendoredDependencies": {
    "upgraded": [{"name": "deploy-to-k8s", "from": "2.0.0", "to": "2.1.0"}],
    "added": [{"name": "logging-sidecar", "version": "1.0.0"}]
  },
  "plugins": {
    "modified": [{
      "name": "aws-provider",
      "versionFrom": "^1.5.0",
      "versionTo": "^1.6.0",
      "defaultsChanged": {"region": {"from": "us-east-1", "to": "us-west-2"}}
    }]
  }
}
```

### Implementation Notes

- Extracts both bundles to temporary directories.
- Solution YAML diff uses deep structural comparison (not line-by-line text diff) to produce semantic differences.
- File content diff uses standard unified diff format internally; summary shows line counts.
- Vendored dependency comparison uses digest matching — same digest = unchanged regardless of filename.

---

## Selective Extraction (`scafctl extract bundle`)

Extract only the files needed for a specific resolver or action, enabling partial bundle inspection and reduced extraction for large bundles.

### Command Specification

```bash
scafctl extract bundle <artifact-ref> [--output-dir <dir>]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--output-dir` | `.` | Directory to extract files into |
| `--resolver` | — | Extract only files needed by this resolver (repeatable) |
| `--action` | — | Extract only files needed by this action (repeatable) |
| `--include` | — | Additional glob patterns to extract (repeatable) |
| `--list-only` | `false` | List files that would be extracted without extracting |
| `--flatten` | `false` | Extract all files to a flat directory (no subdirectories) |

### Behavior

1. **No filters:** Extract all bundled files (equivalent to full extraction).
2. **With `--resolver` or `--action`:** Perform static analysis to determine which files are referenced by the specified resolver(s) or action(s), including transitive dependencies (e.g., if resolver A depends on sub-solution B, include B's files).
3. **With `--include`:** Add files matching the glob patterns to the extraction set.

### Output

```bash
$ scafctl extract bundle my-solution@1.0.0 --resolver mainTfTemplate --list-only

Files needed for resolver 'mainTfTemplate':
  templates/main.tf.tmpl       (1.2 KB)
  templates/auto.tfvars.tmpl   (0.4 KB)

Total: 2 files, 1.6 KB

$ scafctl extract bundle my-solution@1.0.0 --resolver mainTfTemplate --output-dir ./extracted

Extracted 2 files (1.6 KB) to ./extracted/
```

### Use Cases

- **Debugging:** Extract only the files used by a failing resolver to inspect them.
- **Auditing:** Review templates used by a specific action before approving a solution.
- **Partial deployment:** Extract configuration files for a specific environment without pulling the entire bundle.

### Implementation Notes

- Builds on the static analysis walker; each resolver/action's file dependencies are traced through the DAG.
- Resolver dependencies (via `rslvr:` bindings) are followed transitively.
- Dynamic paths (`expr:`, `tmpl:`) cannot be traced without parameter values; `--resolver` extraction for dynamic paths emits a warning and skips those files unless `--include` explicitly adds them.

---

## Content-Addressable Deduplication

When multiple solutions share the same template files, store them once in the OCI registry using content-addressable layers, reducing storage costs and push/pull times.

### Concept

Instead of embedding all files in a single tar layer, split the bundle into multiple layers:

| Layer | Content |
|-------|---------|
| 0 | Solution YAML |
| 1 | Bundle manifest (JSON) |
| 2+ | Individual files or file groups, each as a separate blob |

Each file blob is stored by its content digest. When two solutions include the same file (e.g., a shared `terraform-module.tf.tmpl`), the registry stores one blob referenced by both manifests.

### OCI Artifact Structure (Deduplicated)

```
Manifest (my-solution@1.0.0)
├── Config: solution metadata JSON
├── Layer 0: solution.yaml
├── Layer 1: bundle-manifest.json
├── Layer 2: sha256:abc123... (templates/main.tf.tmpl)
├── Layer 3: sha256:def456... (templates/shared-module.tf.tmpl)  ← shared
└── Layer 4: sha256:789abc... (child.yaml)

Manifest (other-solution@2.0.0)
├── Config: solution metadata JSON
├── Layer 0: solution.yaml
├── Layer 1: bundle-manifest.json
├── Layer 2: sha256:def456... (templates/shared-module.tf.tmpl)  ← same blob
└── Layer 3: sha256:fedcba... (config.yaml)
```

### Bundle Manifest (Deduplicated Format)

```json
{
  "version": 2,
  "root": ".",
  "files": [
    { "path": "templates/main.tf.tmpl", "digest": "sha256:abc123...", "layer": 2 },
    { "path": "templates/shared-module.tf.tmpl", "digest": "sha256:def456...", "layer": 3 },
    { "path": "child.yaml", "digest": "sha256:789abc...", "layer": 4 }
  ]
}
```

### Build Behavior

1. **Compute digests** for all files to be bundled.
2. **Check registry** for existing blobs matching each digest (using OCI blob existence check).
3. **Skip upload** for blobs that already exist; only push new content.
4. **Construct manifest** referencing all layers (existing and new).

### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--dedupe` | `true` | Enable content-addressable deduplication |
| `--dedupe-threshold` | `4KB` | Minimum file size for individual layer extraction (smaller files are tarred together) |

Files below `--dedupe-threshold` are grouped into a single tar layer to avoid excessive layer counts for many small files.

### Benefits

- **Storage efficiency:** Shared files stored once across the registry.
- **Faster pushes:** Only new/changed files are uploaded.
- **Faster pulls:** Layer caching means unchanged files aren't re-downloaded.

### Implementation Notes

- Requires manifest version bump (`"version": 2`) to distinguish from tar-based bundles.
- Backward compatible: older scafctl versions that don't understand version 2 fall back to full extraction (or fail gracefully with a version error).
- Registry must support OCI blob mount/cross-repository mounting for full deduplication benefit.

---

## Lock Update (`scafctl lock update`)

Re-resolve and update vendored sub-solution dependencies and locked `bundle.plugins` entries without a full rebuild, enabling quick dependency upgrades without manually editing or deleting `solution.lock` (`scafctl vendor update` is retained as a hidden deprecated alias).

### Command Specification

~~~bash
scafctl lock update [-f solution-path]
~~~

| Flag | Default | Description |
|------|---------|-------------|
| `-f`, `--file` | `auto-discover` | Path to solution YAML file; if omitted, auto-discover a solution file and fall back to `./solution.yaml` only when discovery finds nothing |
| `--dependency` | -- | Update only this sub-solution alias or plugin (repeatable; accepts a direct sub-solution alias, plugin `name`, `source.artifact`, or `<kind>/<name>`). A sub-solution's own dependencies are pinned by that sub-solution and cannot be targeted. |
| `--dry-run` | `false` | Show what would be updated without making changes |
| `--lock-only` | `false` | Update `solution.lock` without writing files under `.scafctl/vendor/` (subsequent `scafctl package solution` runs materialize the pinned versions from the configured catalog chain) |
| `--pre-release` | `false` | Include pre-release versions when resolving `latest`/unversioned refs and sub-solution constraints (plugin semver ranges use `-0` suffixes such as `^0.1.0-0`) |
| `-o`, `--output` | (none) | Emit a machine-readable `VendorUpdateResult` report on stdout (`json` or `yaml`); routes human progress to stderr |

### Behavior

1. **Parse and compose:** Load the solution YAML (merging any `compose:` partial files) and load `solution.lock` (if missing, instruct the user to run `scafctl package solution` first).
2. **Plan declarations:** Validate `bundle.solutions` into a sub-solution plan (`PlanSolutionDeps`), and read `bundle.plugins` declarations.
3. **Re-resolve live catalogs in memory:** Re-resolve the declared sub-solutions through `VendorSolutions` against the configured solution catalog chain (`BuildCatalogChain` with `WithoutRemoteCache()`), replaying untargeted lock entries when `--dependency` is set and failing before any disk write on fetch errors; and the live plugin catalog chain (`BuildPluginFetcher` with `WithoutRemoteCache()`, honoring `source.registry`, `source.built`, short-name chain priority, `--pre-release`, and active `SignaturePolicy`). `source.path` children are re-digested and their plugin pins re-resolved.
4. **Diff against existing lock:** Diff `existingLock` against the resolved sub-solutions and plugins (`added`, `updated`, `unchanged`, `pruned`), preserving multi-platform primary digests across OS/arch when platform digests and version are unchanged.
5. **Write updates:** Write newly fetched `.scafctl/vendor/<name>@<version>/` directories, delete vendored directories no longer referenced by the new lock (`PruneVendored`), and atomically update `solution.lock` only when changes apply.

### Output

~~~bash
$ scafctl lock update --dry-run

Checking vendored dependencies for ./solution.yaml...

  deploy-to-k8s:
    locked:   2.0.0 (sha256:abc123...)
    latest:   2.1.0 (sha256:def456...)
    action:   would update

  - logging-sidecar: up to date (1.0.0)

  aws-provider (provider):
    locked:   1.5.3 (sha256:aaa111...)
    latest:   1.5.5 (sha256:bbb222...)
    action:   would update

Summary: 2 dependency(ies) would be updated

$ scafctl lock update

Updating vendored dependencies...

  deploy-to-k8s: 2.0.0 -> 2.1.0 (sha256:abc123... -> sha256:def456...)
  - logging-sidecar: up to date (1.0.0)
  aws-provider (provider): 1.5.3 -> 1.5.5 (sha256:aaa111... -> sha256:bbb222...)

Updated solution.lock
~~~

### Selective Update

~~~bash
# Target a single direct sub-solution by alias
$ scafctl lock update --dependency deploy-to-k8s

# Target a single plugin (disambiguating kind when needed)
$ scafctl lock update --dependency provider/aws-provider
~~~

### Lock File Changes

After `lock update`, `solution.lock` preserves `version`, `constraint`, `resolvedFrom`, `resolvedCanonical`, and multi-platform `digests`:

~~~yaml
version: 1
solutions:
  deploy-to-k8s:
    name: deploy-to-k8s
    constraint: ^2.0.0
    version: 2.1.0
    digest: sha256:def456...
    resolvedFrom: acme-catalog
    vendoredAt: .scafctl/vendor/deploy-to-k8s@2.1.0/
plugins:
  - name: aws-provider
    kind: provider
    version: 1.5.5
    constraint: ^1.5.0
    digest: sha256:bbb222...
    digests:
      darwin/arm64: sha256:ccc333...
      linux/amd64: sha256:bbb222...
    resolvedFrom: acme-catalog
    resolvedCanonical: registry.example.com/plugins
~~~

### Use Cases

- **Security patches:** Update a plugin or sub-solution dependency to pick up a security fix without rebuilding.
- **Dependency hygiene:** Regularly upgrade locked plugins and vendored sub-solutions to the newest versions satisfying their constraints.
- **CI / automation checks:** Run `scafctl lock update --dry-run -o json` in CI to detect available updates cleanly on stdout.

### Implementation Notes

- Reuses `PlanSolutionDeps`, `VendorSolutions`, `VendorAllPlugins`, and `BuildLockSignatureVerifier` so `lock update` and `package solution` share identical resolution and signature-policy semantics without custom graph solvers.
- Atomic in-memory resolution: `VendorSolutions` resolves every declared sub-solution in memory before any disk writes; superseded `.scafctl/vendor/` directories and unused lock entries are pruned when updates apply.
- `--lock-only` updates `solution.lock` without writing `.scafctl/vendor/`; subsequent `scafctl package solution` runs materialize missing locked sub-solutions at their pinned `version` and verify their locked SHA-256 digest.
- Skips rewriting `solution.lock` when zero updates apply.
- If `--dependency` specifies a name that matches neither a direct sub-solution alias nor a declared plugin, exits with an invalid-input error. Naming a lock-only entry (a transitive or stale sub-solution) is also rejected; run a full update to re-resolve or prune it.

---

## Future Enhancements

1. **`scafctl plugins install`** — Pre-fetch plugins declared in `bundle.plugins` for offline execution.
2. **Per-provider defaults within a plugin** — If a single plugin exposes multiple providers with different default needs, allow scoping defaults to individual provider names.

---

## Implementation Plan

### Phase 1: Multi-File Composition
- Add `Compose` field to `Solution` struct
- Implement `pkg/solution/bundler.Compose()` (load, merge, validate)
- Merge rules: resolvers by name, actions by name, bundle.include union
- Circular reference detection for recursive compose
- Update `scafctl run solution` to support compose at load time

### Phase 2: Bundle Infrastructure
- Add `Bundle` struct to `Solution`
- Implement static analysis and glob expansion in `pkg/solution/bundler`
- Add bundle tar creation utilities
- Add new media type constant `MediaTypeSolutionBundle`
- Implement `.scafctlignore` support

### Phase 3: Build Command Integration
- Update `scafctl package solution` to compose + discover + package
- Update `LocalCatalog.Store` to support multi-layer artifacts
- Add `--no-bundle`, `--no-vendor`, `--bundle-max-size`, `--dry-run` flags
- Security validations (path traversal, symlinks, size limits)

### Phase 4: Catalog Vendoring
- Declare sub-solutions in `bundle.solutions`; the `solution` provider's `source` input takes an alias
- Fetch and unpack vendored artifacts into `.scafctl/vendor/<name>@<version>/`
- Lock file generation and replay (`solution.lock`), with scoped child locks
- Runtime lookup of each alias against the lock (no source rewriting)

### Phase 5: Runtime Extraction
- Update `LocalCatalog.Fetch` / `FetchSolution` to return bundle layers
- Update `scafctl run solution` to extract bundle to temp directory
- Set working directory context for bundled solutions
- Update `RemoteCatalog` push/pull to handle multi-layer artifacts

### Phase 6: Plugin Dependencies
- Add `Plugins` field to `Bundle` struct with `PluginDependency` type
- Plugin validation during build (name, kind, version)
- Record plugin dependencies in bundle manifest and lock file
- Plugin resolution and version constraint checking at runtime
- ValueRef defaults merge implementation (shallow merge beneath inline inputs, DAG-aware)
- CLI integration tests for plugin declaration and resolution

### Phase 7: Bundle Completeness
- Implement automatic completeness checking folded into `scafctl package solution` (fails the build if incomplete) and `scafctl catalog pull` (warns, or fails with `--strict`); both gain `--strict` and `--no-verify` flags
- Static path, glob coverage, and vendored dependency checks
- Plugin availability check
- Dry-run resolve
- CLI integration tests

### Phase 8: Bundle Diffing
- Implement `scafctl diff bundle` command
- Structural solution YAML comparison (resolvers, actions, metadata)
- Bundled file diff with line-count summaries
- Vendored dependency and plugin diff
- `text`, `json`, `yaml` output formats
- CLI integration tests

### Phase 9: Selective Extraction
- Implement `scafctl extract bundle` command
- DAG-based file dependency tracing per resolver/action
- Transitive dependency following for sub-solutions
- `--list-only`, `--flatten`, `--include` flag support
- CLI integration tests

### Phase 10: Content-Addressable Deduplication
- Bundle manifest version 2 schema
- Per-file digest computation and OCI blob existence check
- Multi-layer artifact construction with individual file blobs
- `--dedupe-threshold` for small-file grouping
- Backward compatibility handling for version 1 manifests
- CLI integration tests

### Phase 11: Vendor Update
- Implement `scafctl vendor update` command
- Lock file parsing and comparison against registry state
- Selective update with `--dependency` flag
- Conditional lock file writes (`0600`, skipped when unchanged)
- `--dry-run`, `--lock-only`, `--pre-release`, `-o`/`--output` flag support
- CLI integration tests

### Phase 12: Polish
- Warning diagnostics for unresolvable dynamic paths
- Dry-run output formatting
- End-to-end integration tests
- Documentation and examples

---

## Build Caching

The build system includes three caching layers to improve performance:

### 1. Build-Level Incremental Cache

A SHA-256 fingerprint is computed from all build inputs:
- Solution YAML content
- Discovered file contents (sorted for determinism)
- Plugin versions from `bundle.plugins`
- Lock file digest

Cache entries are stored as JSON files in `$XDG_CACHE_HOME/scafctl/build-cache/<fingerprint>.json`. When the fingerprint matches a previous build, the entire build pipeline is skipped.

**Files:** `pkg/solution/bundler/build_cache.go`

### 2. Remote Catalog Fetch Cache

When `autoCacheRemoteArtifacts` is enabled (default), artifacts fetched from remote catalogs are automatically stored in the local catalog. This enables:
- Offline access to previously fetched solutions
- Faster subsequent fetches (local disk vs network)
- Transparent caching — no user action required

Caching is best-effort; errors are logged but do not fail the fetch.

**Files:** `pkg/catalog/registry.go`

### 3. Plugin Lock File Integration

Plugin dependencies declared in `bundle.plugins` are resolved against the catalog registry and recorded in `solution.lock`. On subsequent builds:
- If the locked version still satisfies the version constraint, it is replayed
- If the constraint has changed, the plugin is re-resolved from the catalog
- Resolved plugin versions contribute to the build fingerprint

At **run time**, the recorded lock entries are applied according to the active
**lock mode** (exact pin, constraint range, or best-effort). See
[Plugin Lock Modes](../tutorials/lock-modes-tutorial.md).

**Files:** `pkg/solution/bundler/vendor_plugins.go`

### Configuration

Build caching is configurable via `BuildConfig` in the application config:

```yaml
build:
  enableCache: true                          # Master cache toggle
  cacheDir: ~/.cache/scafctl/build-cache     # Build fingerprint cache
  autoCacheRemoteArtifacts: true             # Auto-cache remote fetches
  pluginCacheDir: ~/.cache/scafctl/plugins   # Plugin resolution cache
```

The `--no-cache` flag on `scafctl package solution` bypasses the cache for a single build.

Cache can be cleared with `scafctl cache clear --kind build`.

---

## Summary

Solution file bundling makes solutions portable by collecting all dependencies into the OCI artifact at build time. Multi-file composition lets developers split large solutions across files while producing a single merged YAML in the artifact. Static analysis handles the common case for local files automatically, while `bundle.include` gives explicit control over dynamically referenced files. Sub-solution vendoring embeds the catalog sub-solutions declared in `bundle.solutions` for offline, reproducible execution. Plugin dependencies declared in `bundle.plugins` ensure external providers and auth handlers are versioned, recorded in the lock file, and resolvable at runtime -- with ValueRef-aware defaults reducing repetition across provider usages. Bundle completeness is verified automatically -- when you `package` a solution (the build fails if incomplete) and when you `pull` one (warns, or fails with `--strict`) -- bundle diffing (`scafctl diff bundle`) enables change auditing between versions, and selective extraction (`scafctl extract bundle`) supports targeted file inspection. Content-addressable deduplication reduces registry storage by sharing identical files across solutions, and `scafctl lock update` enables dependency management without full rebuilds. The design preserves backward compatibility, requires no changes to existing providers, and follows OCI conventions by using multi-layer manifests.
