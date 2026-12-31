---
title: "CLI, Schema, Functions & Rules Reference"
weight: 10
---

# CLI, Schema, Functions & Rules Reference

`scafctl` exposes live, compiled-in reference views for its CLI command tree, Solution YAML schema, CEL functions, Go-template functions, and validation rules so documentation never drifts from your installed binary.

## CLI Command Grammar

Commands follow a `<verb> <noun> [target] [flags]` structure:

| Group | Primary Commands | Purpose |
|-------|------------------|---------|
| **Author & Run** | `new`, `run`, `render`, `validate`, `test`, `refactor` | Scaffold, evaluate, validate, test, and refactor solutions |
| **Inspect & Explore** | `get`, `explain`, `diff`, `eval`, `explore` | Query schemas, providers, functions, examples, and diffs |
| **Package & Distribute** | `package`, `catalog`, `lock`, `extract` | Build OCI bundles, manage catalogs, lock plugins, extract files |
| **Config & Security** | `auth`, `secrets`, `state`, `config`, `cache`, `kube`, `credential-helper`, `git-credential` | Manage credentials, encrypted secrets, state, configuration, and caches |
| **Server & Plugins** | `serve`, `mcp`, `lsp`, `plugins`, `doctor`, `version` | Run REST API, MCP server, LSP server, plugin tools, and diagnostics |

Use `scafctl explore` for an interactive command-tree tour, or `scafctl options` for global flags.

### Reserved Flag Shorthands

These shorthands keep uniform meaning across the entire command tree:

| Shorthand | Long Flag | Meaning |
|-----------|-----------|---------|
| `-f` | `--file` | Input solution or data file (`-` for stdin) |
| `-o` | `--output` | Output format (`auto`, `table`, `list`, `card`, `tree`, `graph`, `mermaid`, `json`, `yaml`, `csv`, `toml`, `quiet`) |
| `-i` | `--interactive` | Launch interactive TUI viewer or form |
| `-e` | `--expression` | CEL expression applied over the full result (`_`) |
| `-w` | `--where` | Per-item CEL boolean filter for list results |
| `-c` | `--catalog` | Target catalog name or OCI registry |
| `-k` | `--kind` | Resource/artifact kind (`provider`, `auth-handler`, `solution`, `plugins`) |
| `-y` | `--yes` | Confirm destructive prompts non-interactively |

## Live Schema Lookups (`explain` and `get schema`)

Inspect any `scafctl.io/v1` YAML kind directly from the CLI:

```shell
# Explain top-level and nested solution kinds
scafctl explain solution
scafctl explain resolver
scafctl explain action --recursive
scafctl explain valueref
scafctl explain provider.schema

# Machine-readable schema output and CEL projection
scafctl explain solution -o json
scafctl explain action.retry -e '_.fields.map(f, f.name)'

# Export a solution's parameter UI JSON Schema (full Solution format schema is exposed by MCP tool get_solution_schema)
scafctl get schema -f solution.yaml -o json
```

## Live Function & Rule Lookups

```shell
# List or search CEL functions (built-in cel-go + scafctl extensions)
scafctl get cel functions
scafctl get cel functions --custom
scafctl get cel functions map.merge

# List or search Go-template functions (Sprig + scafctl extensions)
scafctl get template functions
scafctl get template functions --custom
scafctl get template functions toHcl

# Inspect solution validation rules
scafctl validate rules
scafctl validate rules --severity error
scafctl validate rules missing-description
```

Open any lookup in the interactive `kvx` TUI:

```shell
scafctl get cel functions -i
```

```shell
scafctl get template functions -i
```

```shell
scafctl validate rules -i
```

## AI Assistant Reference (MCP)

When `scafctl mcp serve` is connected to your editor or agent harness, the same compiled-in catalogs are exposed as structured MCP tools:

- **Spec & concepts**: `get_solution_schema`, `explain_kind`, `explain_concepts`, `list_context_variables`
- **Providers & functions**: `list_providers`, `get_provider_schema`, `list_cel_functions`, `list_go_template_functions`
- **Validation & preview**: `lint_solution`, `list_lint_rules`, `explain_lint_rule`, `validate_expression`, `evaluate_cel`, `evaluate_go_template`, `preview_resolvers`, `dry_run_solution`

## Next Steps

- [CLI Command Reference](cli-reference.md) -- Full auto-generated command tree and flags
- [Solution YAML Schema Reference](solution-schema-reference.md) -- Full auto-generated `scafctl.io/v1` YAML kind and field tables
- [Provider Reference](provider-reference.md) -- Unified 24-provider directory, guides for official plugin providers, and advanced built-in usage
- [Built-In Provider & Official Catalog Reference](builtin-providers-reference.md) -- Auto-generated built-in schemas and official plugin manifests
- [Provider Output Shapes](provider-output-shapes.md) -- Output schemas per provider and capability
- [CEL Functions & Context Variables Reference](cel-reference.md) -- Injected phase variables and CEL function signatures
- [Go Template Functions Reference](go-template-reference.md) -- Custom `scafctl` and Sprig v3 Go-template functions
- [Validation & Lint Rules Reference](lint-rules-reference.md) -- Complete lint rule catalog with fixes and examples
- [Functional Testing Reference](testing-reference.md) -- Complete `spec.testing` schema, assertions, masks, and mock services
- [REST API Reference](api-reference.md) -- HTTP endpoints, OpenAPI spec export, and middleware stack
- [Stability & Versioning](../concepts/stability.md) -- Compatibility guarantees across CLI, YAML, and APIs
