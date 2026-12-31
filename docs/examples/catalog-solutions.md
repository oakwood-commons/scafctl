---
title: "Catalog Solutions"
weight: 20
aliases:
  - "/docs/cookbooks/catalog-solutions/"
---

# Out-of-the-Box Catalog Solutions

Catalog solutions package multi-file YAML, templates, plugin dependencies, and functional tests into versioned OCI artifacts (`name@version`) you can inspect and run directly by name.

## Curated Official Catalog Solutions

The official catalog ships ready-to-run solutions you can run without authoring YAML:

| Solution | Purpose | Source |
| --- | --- | --- |
| `hello-world` | Print a customizable greeting with zero external plugins or prerequisites (`scafctl run solution hello-world`) | [hello-world](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/hello-world/solution.yaml) |
| `dev-bootstrap` | Verify required CLI tools and minimum semver versions in parallel, then non-destructively merge missing `.env.example` keys into `.env` | [dev-bootstrap](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/catalog/dev-bootstrap/solution.yaml) |
| `repo-drift-audit` | Scan `go.mod`, `Dockerfile`, `.devcontainer`, and `.github/workflows` for Go version drift in one pass, and align pins with `-a fix` | [repo-drift-audit](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/catalog/repo-drift-audit/solution.yaml) |
| `ai-harness-sync` | Resolve OS-appropriate config paths across macOS, Linux, and Windows and deep-merge team MCP server entries with `.bak` backups | [ai-harness-sync](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/catalog/ai-harness-sync/solution.yaml) |
| `scafctl-tutorials` | Materialize runnable, OS-native tutorial lab workspaces synced with the Getting Started and How-To tracks | [scafctl-tutorials](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/tutorials/solution.yaml) |

> [!IMPORTANT]
> **First-publish GHCR visibility:** Newly created GitHub Container Registry packages default to private. After the first publish workflow pushes a new catalog solution package to `ghcr.io/oakwood-commons/solutions/<name>`, set its package visibility to **Public** in GitHub Packages settings before unauthenticated users can list or pull it.

## Discover Available Solutions

```shell
# List solutions across local, default, and official catalogs
scafctl get solutions
```

```shell
# Browse catalog solutions interactively
scafctl get solutions -i
```

```shell
# List or search artifacts in the official catalog
scafctl catalog list --catalog official --kind solution
```

```shell
# Search catalog artifacts by keyword
scafctl catalog search dev-bootstrap
```

## Inspect Usage Before Running

Use `--usage` to inspect a catalog solution's synopsis, parameters, defaults, allowed values, and runnable actions before executing anything:

```shell
# Show consumer-facing usage summary for hello-world
scafctl get solution hello-world --usage
```

```shell
# Show consumer-facing usage summary for dev-bootstrap
scafctl get solution dev-bootstrap --usage
```

```shell
# Scope usage to a single workflow action
scafctl get solution repo-drift-audit --usage -a fix
```

```shell
# Include internal steps in usage output
scafctl get solution dev-bootstrap --usage --all
```

```shell
# Inspect full metadata, resolvers, and plugin dependencies as JSON
scafctl get solution dev-bootstrap -o json
```

## Run Official Catalog Solutions

Every official catalog solution supports `--dry-run` to preview changes safely and `--interactive-params` to edit parameters in an interactive form before running:

### `hello-world` -- Zero-Prerequisite Starter

```shell
# Run from any directory with the default greeting
scafctl run solution hello-world
```

```shell
# Override the greeting parameter inline
scafctl run solution hello-world -r greeting="Hello, team!"
```

### `dev-bootstrap` -- Developer Environment Onboarding

```shell
# Check default CLI tools (git, go) and merge missing .env.example keys into .env
scafctl run solution dev-bootstrap
```

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Check a custom list of tools using human-friendly <tool>>=<semver> strings
scafctl run solution dev-bootstrap -r 'tools=["git>=2.20.0","jq>=1.6"]'
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Check a custom list of tools using human-friendly <tool>>=<semver> strings
$tools = '["git>=2.20.0","jq>=1.6"]'
scafctl run solution dev-bootstrap -r "tools=$tools"
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

```shell
# Preview .env updates without writing files
scafctl run solution dev-bootstrap --dry-run
```

```shell
# Prompt interactively for parameters before running
scafctl run solution dev-bootstrap --interactive-params
```

```shell
# Surface missing-tool remediation commands without failing the workflow
scafctl run solution dev-bootstrap -r strict=false
```

### `repo-drift-audit` -- Cross-File Version Drift Audit

```shell
# Audit go.mod, Dockerfile, .devcontainer, and .github/workflows in one pass
scafctl run solution repo-drift-audit
```

```shell
# Preview automated version alignment without modifying files
scafctl run solution repo-drift-audit -a fix --dry-run
```

```shell
# Align drifted version pins in place with .bak backups
scafctl run solution repo-drift-audit -a fix -r backup=true
```

```shell
# Compare at patch granularity or target an explicit Go version
scafctl run solution repo-drift-audit -r compareLevel=patch
```

### `ai-harness-sync` -- Team MCP & Agent Config Sync

```shell
# Preview team MCP merge into the host OS Claude Desktop config
scafctl run solution ai-harness-sync --dry-run
```

```shell
# Prompt interactively for harness, scope, and server entries
scafctl run solution ai-harness-sync --interactive-params
```

```shell
# Roll out team MCP servers into workspace .vscode/mcp.json
scafctl run solution ai-harness-sync -r harness=vscode -r scope=workspace
```

### `scafctl-tutorials` -- Hands-On Lab Workspace

```shell
# Inspect usage, parameters, and available actions
scafctl get solution scafctl-tutorials --usage
```

```shell
# Materialize all tutorial tracks into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials
```

```shell
# Materialize a single tutorial track
scafctl run solution scafctl-tutorials track=getting-started/01-getting-started
```

## Pull, Extract, or Compare Versions

```shell
# Pull a remote catalog solution into your local catalog
scafctl catalog pull dev-bootstrap@0.1.0
```

```shell
# Extract a bundled solution's files to inspect or customize locally
scafctl extract bundle dev-bootstrap@0.1.0 --output-dir ./dev-bootstrap
```

```shell
# Compare two catalog versions side by side
scafctl diff bundle dev-bootstrap@0.1.0 dev-bootstrap@0.2.0 -i
```

## Next Steps

- [Starter Examples (`get examples`)](starter-examples.md) -- Single-file YAML examples embedded in the CLI
- [Catalog Tutorial](../getting-started/catalog-tutorial.md) -- Package, push, pull, and share your own solutions
- [Authoring & Publishing Catalog Solutions](../guides/packaging/publishing-solutions-tutorial.md) -- Production packaging, testing, and Cosign signing
