---
title: "Catalog Solutions"
weight: 20
---

# Out-of-the-Box Catalog Solutions

Catalog solutions package multi-file YAML, templates, plugin dependencies, and functional tests into versioned OCI artifacts (`name@version`) you can inspect and run directly by name.

## Curated Official Cookbooks

The official catalog ships ready-to-run Cookbooks you can run without authoring YAML:

| Solution | Purpose | Source |
| --- | --- | --- |
| `dev-bootstrap` | Verify required CLI tools and minimum semver versions in parallel, then non-destructively merge missing `.env.example` keys into `.env` | [dev-bootstrap](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/cookbooks/dev-bootstrap/solution.yaml) |
| `repo-drift-audit` | Scan `go.mod`, `Dockerfile`, `.devcontainer`, and `.github/workflows` for Go version drift in one pass, and align pins with `-a fix` | [repo-drift-audit](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/cookbooks/repo-drift-audit/solution.yaml) |
| `ai-harness-sync` | Resolve OS-appropriate config paths across macOS, Linux, and Windows and deep-merge team MCP server entries with `.bak` backups | [ai-harness-sync](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/cookbooks/ai-harness-sync/solution.yaml) |
| `scafctl-tutorials` | Materialize runnable, OS-native tutorial lab workspaces synced with the Getting Started and How-To tracks | [scafctl-tutorials](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/tutorials/solution.yaml) |

> **First-publish GHCR visibility:** Newly created GitHub Container Registry packages default to private. After the first publish workflow pushes a new Cookbook package to `ghcr.io/oakwood-commons/solutions/<name>`, set its package visibility to **Public** in GitHub Packages settings before unauthenticated users can list or pull it.

## Discover Available Solutions

```shell
# List solutions across local, default, and official catalogs
scafctl get solutions

# Browse catalog solutions interactively
scafctl get solutions -i

# List or search artifacts in the official catalog or your local catalog
scafctl catalog list --catalog official --kind solution
scafctl catalog list --origin built --kind solution
scafctl catalog search dev-bootstrap
```

## Inspect Usage Before Running

Use `--usage` to inspect a Cookbook's synopsis, parameters, defaults, allowed values, and runnable actions before executing anything:

```shell
# Show consumer-facing usage summary for a catalog Cookbook
scafctl get solution dev-bootstrap --usage
scafctl get solution repo-drift-audit --usage
scafctl get solution ai-harness-sync --usage

# Scope usage to a single workflow action, or include internal steps
scafctl get solution repo-drift-audit --usage -a fix
scafctl get solution dev-bootstrap --usage --all

# Inspect full metadata, resolvers, and plugin dependencies as JSON
scafctl get solution dev-bootstrap -o json
```

## Run Official Cookbooks

Every Cookbook supports `--dry-run` to preview changes safely and `--interactive-params` to edit parameters in an interactive form before running:

### `dev-bootstrap` -- Developer Environment Onboarding

```shell
# Check default CLI tools (git, go) and merge missing .env.example keys into .env
scafctl run solution dev-bootstrap

# Preview .env updates without writing files
scafctl run solution dev-bootstrap --dry-run

# Prompt interactively for parameters before running
scafctl run solution dev-bootstrap --interactive-params

# Surface missing-tool remediation commands without failing the workflow
scafctl run solution dev-bootstrap -r strict=false
```

### `repo-drift-audit` -- Cross-File Version Drift Audit

```shell
# Audit go.mod, Dockerfile, .devcontainer, and .github/workflows in one pass
scafctl run solution repo-drift-audit

# Preview automated version alignment without modifying files
scafctl run solution repo-drift-audit -a fix --dry-run

# Align drifted version pins in place (with optional .bak backups)
scafctl run solution repo-drift-audit -a fix -r backup=true

# Compare at patch granularity or target an explicit Go version
scafctl run solution repo-drift-audit -r compareLevel=patch
scafctl run solution repo-drift-audit -a fix -r targetVersion=1.25
```

### `ai-harness-sync` -- Team MCP & Agent Config Sync

```shell
# Preview team MCP merge into the host OS Claude Desktop config
scafctl run solution ai-harness-sync --dry-run

# Prompt interactively for harness, scope, and server entries
scafctl run solution ai-harness-sync --interactive-params

# Roll out team MCP servers into workspace .vscode/mcp.json
scafctl run solution ai-harness-sync -r harness=vscode -r scope=workspace

# Sync into Claude Code user config with .bak backup
scafctl run solution ai-harness-sync -r harness=claude-code -r backup=true
```

### `scafctl-tutorials` -- Hands-On Lab Workspace

```shell
# Inspect usage, parameters, and available actions
scafctl get solution scafctl-tutorials --usage

# Materialize all tutorial tracks into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials

# Materialize a single tutorial track
scafctl run solution scafctl-tutorials track=getting-started/01-getting-started
```

## Pull, Extract, or Compare Versions

```shell
# Pull a remote catalog solution into your local catalog
scafctl catalog pull dev-bootstrap@0.1.0

# Extract a bundled solution's files to inspect or customize locally
scafctl extract bundle dev-bootstrap@0.1.0 --output-dir ./dev-bootstrap

# Compare two catalog versions side by side
scafctl diff bundle dev-bootstrap@0.1.0 dev-bootstrap@0.2.0 -i
```

## Next Steps

- [Starter Recipes (`get examples`)](starter-recipes.md) -- Single-file YAML recipes embedded in the CLI
- [Catalog Tutorial](../getting-started/catalog-tutorial.md) -- Package, push, pull, and share your own solutions
- [Authoring & Publishing Catalog Solutions](../guides/packaging/publishing-solutions-tutorial.md) -- Production packaging, testing, and Cosign signing
