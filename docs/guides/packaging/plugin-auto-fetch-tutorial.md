---
title: "Plugin Auto-Fetching"
weight: 20
aliases:
  - "/docs/tutorials/plugin-auto-fetch-tutorial/"
---

# Plugin Auto-Fetching from Catalogs

This tutorial explains how scafctl automatically fetches plugin binaries from remote catalogs at runtime. You can declare plugin dependencies in your solution, and scafctl will resolve, download, cache, and load them without a prior build step.

## Overview

The plugin auto-fetch flow:

```
Solution references      Source lookup            Plugin cache         Provider
provider / declares  ->  resolves version     ->  checks cache     ->  registration
bundle.plugins          (source, official,       (cache hit/miss)     (gRPC plugin)
                        or catalog chain)
```

1. **Declare** plugin dependencies in your solution's `bundle.plugins` section (optional for official providers referenced by short name)
2. **Resolve** -- scafctl looks up the plugin version in its bound catalog: the `source.registry` catalog, the local catalog for `source.built: true`, the `official` catalog for an official short name, or the catalog chain (local first, then remote OCI registries) for any other short name
3. **Cache** -- if the binary is already cached locally, it's reused; otherwise it's fetched and written to the cache
4. **Load** -- the cached binary is launched as a gRPC plugin and its providers are registered

## Declaring Plugin Dependencies

> [!TIP]
> **Skip manual copy-pasting:** Materialize the ready-to-run lab files (`implicit-official.yaml` and `pinned-official.yaml`) plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=providers/plugin-auto-fetch
> cd scafctl-tutorials/providers/plugin-auto-fetch
> ~~~

Add a `bundle.plugins` section to your solution:

```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-solution
  version: 1.0.0
bundle:
  plugins:
    - name: custom-provider
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    data:
      resolve:
        with:
          - provider: custom-provider
            inputs:
              query: "SELECT * FROM table"
```

### Fields

| Field | Description | Example |
| ------- | ------------- | --------- |
| `name` | Provider handle referenced from `provider:` fields | `aws-provider` |
| `kind` | Plugin type: `provider` or `auth-handler` | `provider` |
| `version` | Semver constraint | `^1.5.0`, `>=2.0.0`, `1.2.3` |
| `source` | Optional. Pins where the plugin comes from: `registry` (a configured catalog) or `built: true` (the local build). Without it, an official provider resolves from the `official` catalog and any other provider resolves through the catalog chain | `registry: registry.example.com/scafctl` |

### Provider short names

A provider declared or referenced without a `source` is a **short name**.
Like Terraform's default provider registry, official short names expand to one
place: the `official` catalog. Other short names are looked up in the
[catalog chain](#catalog-chain).

| Provider | `bundle.plugins` entry | Resolves from |
| --- | --- | --- |
| Built-in (`cel`, `exec`, `git`, `http`, `identity`, `static`, ...) | Not needed | The scafctl binary |
| Official (`cosign`, `github`, `hcl`, `kubeconfig`, `oci`) | Optional; add one to set a version constraint or defaults | The `official` catalog |
| Any other provider | Required; `source` is optional | `source.registry`, `source.built: true`, or -- with no `source` -- the catalog chain (first match) |

So a solution that only uses built-in and official providers needs no
`bundle.plugins` section at all:

```yaml
spec:
  resolvers:
    parsed:
      resolve:
        with:
          - provider: hcl         # official: fetched from the official catalog
            inputs:
              content: 'variable "host" { default = "localhost" }'
```

To pin an official provider to a version range, declare it without a `source`:

```yaml
bundle:
  plugins:
    - name: hcl
      kind: provider
      version: "^0.5.0"
```

Official short names never walk the catalog chain, so a locally built or
corporate plugin with the same name cannot shadow an official one. A
non-official short name resolves from the first catalog in the chain that has
a matching version; pin it with `source.registry` or a lock file when the name
may exist in more than one catalog. `scafctl validate` reports a provider that is
not built in, not official, and not declared as `missing-provider`, with a
paste-ready `bundle.plugins` entry as the suggestion. Run
`scafctl get providers -w '_.source == "official"'` or the
`list_official_providers` MCP tool to see the official providers.

Version constraints follow [semver](https://semver.org/) conventions:

- `^1.5.0` -- any 1.x.y where x >= 5
- `~1.5.0` -- any 1.5.x
- `>=2.0.0` -- 2.0.0 or higher
- `1.2.3` -- exact match

## Searching Available Plugins

Use `scafctl plugins search` to discover installable provider and auth-handler plugins across your local catalog and configured remote catalogs, alongside whether each plugin is already cached for your current platform:

```shell
# List all available plugins across catalogs
scafctl plugins search

# Search by keyword (matches name, displayName, description, tags, category)
scafctl plugins search github

# Narrow to provider or auth-handler plugins
scafctl plugins search --kind provider
scafctl plugins search --kind auth-handler

# Scope to one configured catalog or emit JSON
scafctl plugins search github --catalog official
scafctl plugins search github -o json
```

Browse plugins interactively in the terminal TUI:

```shell
scafctl plugins search github -i
```

## Pre-Fetching Plugins

Use `scafctl plugins install` to download plugin binaries before running a solution:

```shell
# Install plugins for a solution
scafctl plugins install -f pinned-official.yaml

# Install for a specific platform (useful in CI)
scafctl plugins install -f pinned-official.yaml --platform linux/amd64

# Use a custom cache directory
scafctl plugins install -f pinned-official.yaml --cache-dir ./plugin-cache

# Skip catalog resolution and subprocess probing when plugins are already cached
scafctl plugins install --if-missing hcl git github entra
```

This is useful for:

- **CI/CD**: Pre-fetch plugins in a setup step, then run solutions offline
- **Air-gapped environments**: Fetch once on a connected machine, copy the cache
- **Reproducibility**: Pin versions with a lock file, then install from locks

### Installing and Inspecting Pre-Release Plugins

By default, unpinned references prefer stable releases when any stable version exists (falling back to pre-releases only when none exist), and semver range constraints (such as `>=0.4.0`) match only stable releases. Pass `--pre-release` to `scafctl plugins install` or `scafctl catalog inspect` to include pre-release versions (such as `0.5.0-dev` or `1.0.0-rc.1`), or pass an explicit `name@version` to target one pre-release directly:

```shell
# Opt into pre-release versions for unpinned or range installs
scafctl plugins install hcl --pre-release
scafctl plugins install hcl --version ">=0.4.0" --pre-release

# Install an exact pre-release version directly (no --pre-release flag needed)
scafctl plugins install hcl@0.5.0-dev

# Inspect a provider or auth-handler artifact, including pre-releases
scafctl catalog inspect hcl --kind provider --pre-release
scafctl catalog inspect hcl@0.5.0-dev --kind provider
```

When installing from a solution that has an adjacent `solution.lock`, locked entries remain pinned to their exact locked version and digest even when `--pre-release` is passed.

## Listing Cached Plugins

View what's in your local plugin cache:

```shell
# Table view (default)
scafctl plugins list

# JSON output
scafctl plugins list -o json

# YAML output
scafctl plugins list -o yaml
```

> **Note:** By default, `plugins list` shows only the latest cached version of
> each plugin (per platform). Pass `--all-versions` (or its alias `--all`) to
> see every cached version:
>
> ```bash
> scafctl plugins list --all-versions
> ```

## Lock Files for Reproducibility

When you package a solution with `scafctl package solution`, plugin versions are pinned in a lock file (`.scafctl.lock.yaml`). The lock file records, **for every plugin**:

- Exact resolved version
- Content digest (sha256)
- Source catalog alias (`resolvedFrom`) and the machine-independent canonical
  origin (`resolvedCanonical`) it was fetched from

The `resolvedCanonical` origin is what makes the pin portable across machines and
catalog aliases; plugins declared with an explicit `source` block additionally
record that `source` block. See
[How the origin is recorded in the lock file](#how-the-origin-is-recorded-in-the-lock-file).

When running with a lock file, scafctl uses the pinned versions exactly. **Without a lock file**, scafctl resolves from catalogs and **requires the catalog to provide a digest**. If no digest is available, the fetch fails:

```
plugin my-plugin@1.0.0: no digest available for verification;
Run 'scafctl package solution' to generate a lock file with pinned digests
```

This mandatory digest verification prevents supply chain attacks where a compromised catalog or man-in-the-middle attacker could serve a malicious binary. Always use lock files for production deployments.

> **How the lock file is consulted** -- exact pins, constraint ranges, or
> best-effort -- is controlled by the **lock mode**. See
> [Plugin Lock Modes](lock-modes-tutorial.md) for the `--lock-mode` flag and the
> source-based defaults.

## Signature Verification

Beyond digest verification, scafctl supports [Sigstore/cosign](https://docs.sigstore.dev/) keyless signature verification for plugin binaries. This provides cryptographic proof that a plugin was built by a trusted identity.

### Configuring Signature Verification

Add the `plugins.signatures` section to your config:

~~~yaml
# ~/.config/scafctl/config.yaml
plugins:
  signatures:
    mode: "warn"          # or "enforce"
    trustedIssuers:
      - "https://token.actions.githubusercontent.com"
    trustedIdentities:
      - "https://github.com/oakwood-commons/*"
      - "https://github.com/my-org/scafctl-plugin-{name}/.github/workflows/*"
      - "https://github.com/my-org/scafctl-{kind}-{name}/.github/workflows/*"
~~~

`trustedIdentities` supports optional `{name}` (artifact short name) and `{kind}` (`solution`, `provider`, `auth-handler`) placeholders to bind repository-local signing workflows 1-to-1 to the verified artifact. See [OCI Artifact Signing & Verification](../../contributing/design/artifact-signing.md) for safe-identifier validation rules and how Fulcio URI SANs differ between repository-local release workflows and shared reusable workflows (`sign-plugin.yml`).

### Verification Modes

| Mode | Behavior |
| ------ | ---------- |
| `off` (default) | No signature check; digest verification only |
| `warn` | Verify signature; log a warning on failure but continue execution |
| `enforce` | Verify signature; fail with an error on missing or invalid signature |

### How Verification Works

When a plugin is fetched at runtime or pinned during `scafctl package solution`
with signature verification enabled:

1. The OCI artifact digest and image reference are resolved from the catalog
2. scafctl queries the Rekor transparency log for a cosign signature
3. The signing certificate is validated against Fulcio CA roots
4. The certificate's OIDC issuer and identity are matched against the policy
5. On success, the verification result is logged (and recorded under `signature` in `solution.lock` at package time)
6. On failure -- including locally built plugins that have no registry image reference -- `warn` mode logs a warning and continues, while `enforce` mode fails closed

### Build Tag Requirement

Signature verification requires the `cosign` build tag:

```shell
# Build scafctl with cosign signature verification support
go build -tags cosign -o scafctl ./cmd/scafctl/scafctl.go
```

Without the build tag, the stub verifier logs a warning (`warn` mode) or returns
an error (`enforce` mode) indicating that cosign support is not compiled in.

### Embedder Policy Override

Embedders can enforce a signature policy programmatically, overriding user config:

```go
opts := &scafctl.RootOptions{
    PluginSignaturePolicy: &plugin.SignaturePolicy{
        Mode:              plugin.SignatureModeEnforce,
        TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
        TrustedIdentities: []string{"https://github.com/my-org/*"},
    },
}
```

### CI/CD Recommendation

For production CI/CD pipelines, combine signature enforcement with strict mode:

```shell
# Enforce both explicit plugin declarations and valid signatures
scafctl run resolver -f pinned-official.yaml --strict
```

With `plugins.signatures.mode: "enforce"` in the CI config, this ensures all
plugins are declared, version-pinned, and cryptographically signed.

## Catalog Chain

A non-official provider short name (a `bundle.plugins` entry with no `source`)
is resolved through a catalog chain that tries sources in order. Official short
names are bound to the `official` catalog and never walk the chain. The chain:

1. **Local catalog** -- `$XDG_DATA_HOME/scafctl/catalog/`
2. **Remote OCI catalogs** -- configured in `~/.config/scafctl/config.yaml`

### Configuring Remote Catalogs

Add OCI registries to your config:

```yaml
# ~/.config/scafctl/config.yaml
catalogs:
  - name: company-solutions
    type: oci
    url: registry.example.com/solutions
    artifactKinds:
      - solution
  - name: company-registry
    type: oci
    url: registry.example.com/scafctl
  - name: community
    type: oci
    url: ghcr.io/scafctl-community
```

The chain stops at the first catalog that has the requested artifact:

- **Unpinned lookups (default)**: When a remote catalog is unreachable or rejects credentials, scafctl emits a warning and continues to the next catalog (such as `official`). Corrupt local builds and missing platforms still halt immediately.
- **Pinned, locked, `--strict`, and `scafctl serve` mode**: Lookups bound via `solution.lock`, `source.registry`, `source.built`, `--catalog`, `--strict`, or the API server run fail-closed and never substitute a lower-priority catalog on error.
- **`artifactKinds` filter**: Setting `artifactKinds` (valid values: `solution`, `provider`, `auth-handler`; empty means all kinds) skips catalogs that do not serve the requested kind without making any network requests.

### Pinning a plugin to a specific registry

By default a non-official plugin is resolved by its short `name` through the
catalog chain above -- the first catalog that has an artifact of that name
wins -- and an official short name resolves from the `official` catalog (see
[Provider short names](#provider-short-names)). To bind a plugin dependency to
an **explicit OCI registry** instead, add a `source` block:

```yaml
bundle:
  plugins:
    - name: exec                          # solution-local alias (the provider handle)
      kind: provider
      version: "^1.5.0"                    # semver constraint or "latest"
      source:
        registry: ghcr.io/oakwood-commons/providers   # OCI registry + namespace
        artifact: exec                                 # artifact leaf (defaults to name)
```

Field reference:

| Field | Required | Description |
| ------- | ---------- | ------------- |
| `source.registry` | One of `registry` or `built` | OCI registry and namespace the plugin is fetched from. Must map to a **configured catalog** (mutually exclusive with `source.built`). |
| `source.built` | One of `registry` or `built` | When `true`, resolves the plugin strictly from a locally built copy in the `local` catalog (mutually exclusive with `source.registry`). |
| `source.artifact` | No | Artifact leaf name within the catalog. Defaults to `name` when omitted. |

Behavior:

- **Without `source`** the dependency is a *short name*: an official provider
  resolves from the `official` catalog; any other provider resolves by `name`
  through the catalog chain (local catalog first, then remote catalogs in
  order).
- **With `source`** the dependency is *sourced*: fetched from the named
  registry (or the local build), bypassing chain order. This is useful when the
  same short name exists in multiple catalogs, to pin a provider to a trusted
  origin, or to take an official provider from a mirror.
- `name` is only the **solution-local alias** you reference from a resolver or
  action's `provider:` field. It can differ from `source.artifact` -- when the
  two differ the dependency is "aliased".
- `source.registry` **must resolve to a configured catalog**. scafctl will not
  fetch from an arbitrary registry: if the registry is not listed under
  `catalogs`, preparation fails with:

  ~~~text
  provider registry "ghcr.io/oakwood-commons/providers" is not a configured
  catalog; add it to the catalogs configuration or reference a configured registry
  ~~~

  Add the registry to your config to authorize it:

  ```yaml
  # ~/.config/scafctl/config.yaml
  catalogs:
    - name: oakwood
      type: oci
      url: ghcr.io/oakwood-commons/providers
  ```

For **official first-party providers**, the default registry
(`ghcr.io/oakwood-commons/providers/<name>`) is already known, so no
declaration is needed; a short `name` declaration only adds a version
constraint or defaults, and an explicit `source` is only needed to override the
origin. When `settings.disableOfficialCatalog` is set, official providers must
be declared and a declared short name resolves through the catalog chain. Use
the `list_official_providers` MCP tool to see each official
provider's default catalog reference.

### How the origin is recorded in the lock file

Every plugin -- short-name **and** sourced -- records its resolved origin in the
lock file, so later runs fetch the exact same artifact from the exact same place
regardless of catalog chain order or local catalog aliases. The fields common to
**all** lock entries are:

| Lock field | Value | Purpose |
| ------------ | ------- | --------- |
| `name` | the **resolved artifact leaf** (`source.artifact`, or `name` when omitted) | the real OCI leaf, not the solution-local alias |
| `version` | the exact resolved semver (e.g. `1.5.3`) | pins the moving constraint to one version |
| `constraint` | the requested constraint as written (e.g. `^1.5.0`) | refreshed on every build; used to decide whether the pin still satisfies the request |
| `digest` / `digests` | SHA-256 content digest(s) | supply-chain verification on every fetch |
| `resolvedCanonical` | the machine-independent canonical origin it was fetched from (e.g. `ghcr.io/org/plugins`), or empty for locally built copies | recorded for every remote-origin plugin; survives catalog **renames** and is portable across machines |
| `resolvedFrom` | the local catalog **alias** the origin mapped to | human-facing; may differ per machine |

A plugin declared with an explicit `source` block additionally stores a `source`
block in its lock entry:

| Lock field | Value | Purpose |
| ------------ | ------- | --------- |
| `source.registry` | the canonical registry origin from `source.registry` | marks the entry as registry-sourced and binds its lock identity to that origin |
| `source.built` | `true` when declared with `source.built: true` | marks the entry as resolved from a locally built plugin |

Do not confuse the two: `resolvedCanonical` records the remote registry origin a
plugin was fetched from (even for short-name declarations), while the `source`
block is present **only** on entries whose `bundle.plugins` declaration used
`source`.

The **solution-local alias** (`name` in `bundle.plugins`) is deliberately *not*
stored -- the lock records the resolved `(canonical origin, artifact leaf, kind)`
identity instead. Two aliases that point at the same origin+artifact therefore
dedupe to a single lock entry, and renaming the alias in the solution does not
churn the lock.

A **registry-sourced** lock entry is matched back to its dependency by the
`(source.registry, artifact leaf, kind)` tuple; a **built** entry matches
`(source.built, artifact leaf, kind)`; a **short-name** entry matches
`(artifact leaf, kind)` against entries with no `source` block. During
`scafctl package solution`:

- Locally built plugins (`source.built: true` or a local build shadowing a
  non-official short-name plugin) are always re-resolved from the `local`
  catalog so in-place `--force` rebuilds pick up the current digest. A local
  build never shadows an official short name.
- Official providers referenced without a declaration get a lock entry too, so
  the implicit dependency is pinned like a declared one.
- Remote lock entries (registry-sourced or short-name) replay their pinned
  `version`, origin, and content digests as long as the pinned version still
  satisfies `constraint` and the recorded `resolvedCanonical` still maps to a
  configured catalog. When a signature policy is active, the pinned artifact is
  reverified against the current policy before replay (`enforce` fails closed if
  the pinned artifact does not satisfy the active trust policy).

This is what makes a plugin deterministic: the origin (`resolvedCanonical`, plus
`source.registry` when sourced), the artifact (`name`), the exact `version`, and
the content `digest` are all frozen in the lock, so `scafctl run solution` pulls
byte-identical plugins on every machine. Always commit the lock file for
production deployments. See [Plugin Lock Modes](lock-modes-tutorial.md) for how
strictly those pins are enforced.

## Plugin Cache

Downloaded binaries are stored in a content-addressed cache:

~~~text
$XDG_CACHE_HOME/scafctl/plugins/
`-- custom-provider/
    `-- 1.5.3/
        `-- darwin-arm64/
            `-- custom-provider    # executable binary
~~~

### Cache Structure

- `<name>/<version>/<os>-<arch>/<name>` -- platform-safe directory layout
- Digest verification on cache reads (when lock file provides a digest)
- Atomic writes (temp file + rename) prevent corruption
- Cache is shared across all solutions

### Managing the Cache

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# List cached plugins
scafctl plugins list

# Cache is at $XDG_CACHE_HOME/scafctl/plugins/
# To clear the entire cache:
rm -rf ~/.cache/scafctl/plugins/
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# List cached plugins
scafctl plugins list

# Cache is at $env:LOCALAPPDATA\scafctl\plugins\ (Windows)
# To clear the entire cache:
Remove-Item -Recurse -Force "$env:LOCALAPPDATA\scafctl\plugins\"
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Schema Caching (Offline Access)

In addition to caching plugin binaries, scafctl caches **provider descriptor schemas** locally. This means that once a plugin provider's schema has been fetched via `get_provider_schema` or `get_provider_output_shape` in the MCP server, subsequent schema lookups can be served from disk without spawning the plugin process or requiring network access.

### How It Works

1. When `get_provider_schema` or `get_provider_output_shape` successfully resolves a plugin provider, the full descriptor (input schema, output schemas, capabilities, examples) is persisted to disk.
2. On subsequent requests, if the plugin binary is unavailable (offline, not yet installed, network error), the cached descriptor is returned with `"source": "cached"` in the response.
3. Cache entries expire after 24 hours by default. After expiry, scafctl attempts a fresh fetch and updates the cache.
4. Running `scafctl plugins install` automatically invalidates cached descriptors for the installed plugins so the next schema request returns up-to-date data.

### Cache Location

```
$XDG_CACHE_HOME/scafctl/provider-schemas/
|-- exec.json
|-- github.json
|-- hcl.json
|-- oci.json
|-- ...
```

| Platform | Default Path |
|----------|-------------|
| Linux    | `~/.cache/scafctl/provider-schemas/` |
| macOS    | `~/.cache/scafctl/provider-schemas/` |
| Windows  | `%LOCALAPPDATA%\cache\scafctl\provider-schemas\` |

### Managing the Schema Cache

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Schema cache is at $XDG_CACHE_HOME/scafctl/provider-schemas/
# To clear all cached schemas (forces re-fetch on next access):
rm -rf ~/.cache/scafctl/provider-schemas/

# To invalidate a single provider:
rm ~/.cache/scafctl/provider-schemas/exec.json
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Schema cache is at $env:LOCALAPPDATA\cache\scafctl\provider-schemas\
# To clear all cached schemas:
Remove-Item -Recurse -Force "$env:LOCALAPPDATA\cache\scafctl\provider-schemas\"

# To invalidate a single provider:
Remove-Item "$env:LOCALAPPDATA\cache\scafctl\provider-schemas\exec.json"
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Use Cases

- **CI/CD**: Pre-fetch plugin schemas in a warm-up step, then run MCP sessions offline
- **Air-gapped environments**: Copy the `provider-schemas/` directory to disconnected machines
- **Faster MCP startup**: Cached schemas avoid spawning plugin processes for schema-only queries

## Multi-Platform Support

Plugin artifacts can include platform-specific binaries. The `AnnotationPlatform` annotation on catalog artifacts identifies the target platform:

```
dev.scafctl.plugin.platform: linux/amd64
```

When fetching, scafctl:

1. Lists all artifacts for the plugin version
2. Matches the `dev.scafctl.plugin.platform` annotation against the current (or requested) platform
3. Falls back to a direct fetch if no platform annotation exists (single-platform plugin)

### Specifying a Target Platform

```shell
# Fetch for a different platform
scafctl plugins install -f pinned-official.yaml --platform linux/amd64
```

This is useful for cross-platform CI where you build on one architecture but deploy on another.

## Runtime Auto-Fetch (During Solution Execution)

When you run a solution that declares plugin dependencies:

```shell
scafctl run resolver -f pinned-official.yaml -o json
```

The prepare phase automatically:

1. Reads `bundle.plugins` from the solution
2. Checks the lock file for pinned versions
3. Fetches any missing plugins from the catalog chain
4. Caches the binaries locally
5. Loads the plugins and registers their providers
6. Cleans up plugin processes on exit

No explicit `plugins install` step is needed -- but pre-fetching is recommended for predictability.

## Official Providers

scafctl ships a built-in registry of **official providers** distributed as
external plugins from `ghcr.io/oakwood-commons/providers/<name>`:

| Provider | Description |
| ---------- | ------------- |
| `cosign` | OCI artifact signing and verification |
| `exec` | Shell command execution |
| `github` | GitHub API interactions |
| `hcl` | HCL/Terraform file parsing |
| `identity` | Identity token provider |
| `kubeconfig` | Kubeconfig exec-credential management |
| `oci` | OCI image and artifact operations |

Official providers are **plugins**, not built-ins. That distinction matters for
how they are resolved.

### Solution execution resolves official providers implicitly

During solution execution -- `scafctl run solution`, `scafctl run resolver`, and
`scafctl render solution` -- an official provider a solution references does
**not** need a `bundle.plugins` entry (`implicit-official.yaml` in the lab folder). An undeclared official provider resolves
from the `official` catalog at its default version; declare it (without a
`source`) only to set a version constraint or defaults. Every other non-built-in
provider must be declared; without a `source` it resolves through the catalog
chain (see [Provider short names](#provider-short-names)).

<!-- tutorial-file: providers/plugin-auto-fetch/implicit-official.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: implicit-official-demo
  version: 1.0.0

spec:
  resolvers:
    parsed:
      type: any
      resolve:
        with:
          - provider: hcl
            inputs:
              content: 'variable "greeting" { default = "Hello from auto-fetched official hcl plugin" }'
```
<!-- /tutorial-file -->

### `--strict` requires explicit declaration

`--strict` turns off implicit resolution, so every official provider a solution
references must be declared in `bundle.plugins`. This keeps runs deterministic
and auditable: the complete set of external plugins a solution depends on is
visible in the solution and pinned in its lock file. See
[Plugin Lock Modes](lock-modes-tutorial.md) for how those pins are applied.

The flag is available on the execution and gate commands:

| Command | Undeclared official provider under `--strict` |
| --- | --- |
| `run solution`, `run resolver`, `run action`, `validate resolver` | Preparation fails **before any network fetch**, exit code `2` |
| `validate solution`, `lint` | `missing-provider` lint error, exit code `2` |
| `package solution` (alias `build solution`) | The build fails before vendoring or storing anything |

For example, running `scafctl validate --strict -f implicit-official.yaml` fails with:

~~~text
strict mode: official provider 'hcl' must be declared in bundle.plugins
~~~

Declaring the provider fixes it (`pinned-official.yaml` in the lab folder):

<!-- tutorial-file: providers/plugin-auto-fetch/pinned-official.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pinned-official-demo
  version: 1.0.0

bundle:
  plugins:
    - name: hcl
      kind: provider
      version: ">=0.5.0"

spec:
  resolvers:
    parsed:
      type: any
      resolve:
        with:
          - provider: hcl
            inputs:
              content: 'variable "greeting" { default = "Hello from pinned official hcl plugin" }'
```
<!-- /tutorial-file -->

Run `scafctl validate --strict -f pinned-official.yaml` in CI to
catch undeclared official providers before a run does, and build with
`scafctl package solution --strict -f pinned-official.yaml` so a published artifact always pins every
external plugin it uses.

### `run provider <name>` auto-resolves

The direct provider-invocation command, `scafctl run provider <name>`, is the one
place that still fetches an official provider on demand. It is a convenience for
ad-hoc use and is **not** part of solution execution:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Fetches the hcl provider plugin on first use, then runs it
scafctl run provider hcl content='variable "x" {}' -o json

# Fetches the github provider plugin
scafctl run provider github operation=rate-limit -o json
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Fetches the hcl provider plugin on first use, then runs it
scafctl run provider hcl content='variable "x" {}' -o json

# Fetches the github provider plugin
scafctl run provider github operation=rate-limit -o json
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

> **PowerShell note:** Single-quoted inner double quotes target PowerShell 7.3+ (`Standard` mode); on PowerShell 5.1 or `Legacy` mode, escape inner quotes as `\"`.

The binary is fetched on first use and cached for subsequent calls. Dynamic help
(`--help`) also triggers the fetch so you can view the provider's schema.

### API server pre-loading

When you run the API server (`scafctl serve`), official providers are pre-loaded
into the shared plugin pool at **startup** as a warm-up optimization. This does
not change request-time behavior: a solution submitted to the server resolves
its providers exactly like a non-strict CLI run -- official providers
implicitly, every other external provider from its declared `source` or the
catalog chain.

### Disabling official-provider resolution

To turn off the `run provider` convenience fetch and the API startup pre-load
(for air-gapped or restricted environments), disable official providers in your
config:

```yaml
# ~/.config/scafctl/config.yaml
settings:
  disableOfficialProviders: true
```

### `--strict` and official auth handlers

Like official providers, official **auth handlers** (fetched when a solution
references them via the `identity` provider) are auto-resolved during solution
execution. The `--strict` flag on `run` disables that auth-handler
auto-resolution too, requiring every auth handler to be declared in
`bundle.plugins` as well:

~~~shell
# Also require official auth handlers to be declared explicitly
scafctl run resolver -f ./pinned-official.yaml --strict
~~~

Use `--strict` in CI so that neither providers nor auth handlers rely on implicit
resolution.

## Example: End-to-End Workflow

Using `pinned-official.yaml` from the materialized `providers/plugin-auto-fetch` lab folder:

```shell
# 1. Validate strictly (ensures bundle.plugins pins official dependencies)
scafctl validate --strict -f pinned-official.yaml

# 2. Pre-fetch declared plugins into the local cache
scafctl plugins install -f pinned-official.yaml

# 3. Run in strict mode (loads the cached plugin and verifies digest)
scafctl run resolver -f pinned-official.yaml --strict -o json

# 4. Inspect cached plugins
scafctl plugins list
```

## Troubleshooting

### Catalog unreachable or offline environment

~~~text
[error] plugin hcl (provider): resolving version: ... catalog "official" unreachable: ...
    Hint: run 'scafctl plugins install' while online or pre-populate the plugin cache for offline environments
~~~

- When a remote catalog cannot be contacted (DNS, dial, timeout, or proxy/gateway HTTP 407, 502, 503, 504) and the plugin cache is cold, scafctl exits with code `8` (`CatalogError`) and prints a `plugins install` hint instead of reporting a missing version.
- If a matching version is already present in `$XDG_CACHE_HOME/scafctl/plugins/` (or the local catalog's remote cache) and the dependency is not locked to enforce fresh signature checks, scafctl falls back to the cached binary automatically.
- Pre-populate `$XDG_CACHE_HOME/scafctl/plugins/` using `scafctl plugins install` while online before running in air-gapped or offline environments.

### Plugin not found in any catalog

```
Error: plugin my-plugin (provider): resolving version: ...not found in any catalog
```

- Verify the plugin is published to a configured catalog
- Check `scafctl catalog list --kind provider` to see available providers
- Ensure your config has the correct remote catalog URL

### Version constraint not satisfied

~~~text
Error: plugin my-plugin (provider): resolving version: resolving plugin my-plugin (provider): artifact "my-plugin" has no version matching "^1.0.0" in catalog "official" (available: 3.0.0, 2.1.0)
~~~

- The artifact exists in the catalog, but none of its published versions match your semver constraint
- Update the constraint in your solution (or pass `--pre-release` when targeting pre-release versions), or publish a compatible version

### Cache corruption

If a cached binary seems corrupt:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Remove the specific plugin from cache
rm -rf ~/.cache/scafctl/plugins/<plugin-name>/<version>/

# Re-fetch
scafctl plugins install -f pinned-official.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Remove the specific plugin from cache
Remove-Item -Recurse -Force "$env:LOCALAPPDATA\scafctl\plugins\<plugin-name>\<version>\"

# Re-fetch
scafctl plugins install -f pinned-official.yaml
```
{{< /shell-pane >}}
{{< /shell-toggle >}}
