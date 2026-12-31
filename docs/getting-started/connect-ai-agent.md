---
title: "Connect Your AI Agent"
weight: 60
---

# Connect Your AI Agent

- **Estimated time:** 10 minutes
- **What you will build / learn:** Register `scafctl mcp serve` in your editor or AI coding harness with one command (`scafctl mcp init`), run a starter AI prompt to author and verify a Solution end-to-end, and inspect exposed MCP tools and prompts.

## 1. One-Command Harness Setup (`scafctl mcp init`)

`scafctl mcp init` idempotently registers `scafctl mcp serve` in supported AI harnesses (`vscode`, `claude`, `cursor`, `opencode`, `agy`) and installs an authoring `SKILL.md` so your assistant knows how to query live schemas instead of guessing YAML fields.

Preview changes first with `--dry-run`, then write configuration for your chosen targets:

~~~shell
# Goal: preview which MCP config and SKILL.md files would be created without writing
scafctl mcp init --dry-run
~~~

~~~shell
# Goal: register scafctl MCP server and SKILL.md for VS Code and Claude Code
scafctl mcp init --target vscode --target claude
~~~

For VS Code, `mcp init` merges the following entry into `.vscode/mcp.json` while preserving existing comments and sibling servers:

<!-- tutorial-file: operations/mcp-server/vscode-mcp.json -->
```json
{
  "servers": {
    "scafctl": {
      "type": "stdio",
      "command": "scafctl",
      "args": ["mcp", "serve"]
    }
  }
}
```
<!-- /tutorial-file -->

If you use an editor without a dedicated target flag, print the generic config and skill to stdout:

~~~shell
# Goal: print the standard stdio MCP JSON snippet and SKILL.md to stdout
scafctl mcp init --print
~~~

### Try Your First Prompt

Once `scafctl mcp init` finishes, open your AI coding agent in an empty directory and paste this starter prompt to watch it discover live schemas, generate a human-reviewable Solution, lint it, test it, and preview its action plan:

```text
Use the scafctl MCP tools to build service-check.yaml -- a portable Solution
that reads a service name parameter, looks up an environment variable with a
default fallback, validates the name with CEL, and prints a summary message.
Include spec.testing.cases, verify it with lint_solution and dry_run_solution,
and run scafctl test -f service-check.yaml so I can review the YAML.
```

## 2. Inspect Exposed Tools and Prompts

Before connecting a client, inspect the live capabilities exposed by your installed `scafctl` binary:

~~~shell
# Goal: verify MCP server metadata and tool count without starting stdio transport
scafctl mcp serve --info
~~~

~~~shell
# Goal: list all callable tools and prompt templates exposed over MCP
scafctl mcp list
~~~

~~~shell
# Goal: filter to callable tools only in JSON format
scafctl mcp list --kind tool -o json
~~~

`scafctl mcp list` surfaces tools backed directly by your binary's compiled-in registries (`get_solution_schema`, `get_provider_schema`, `list_cel_functions`, `list_go_template_functions`, `list_lint_rules`, `lint_solution`, `preview_resolvers`, `dry_run_solution`, and `generate_test_scaffold`).

## 3. Recommended AI Authoring Loop

Once connected, your AI coding agent follows the same offline, deterministic workflow you learned in Lessons 01-05:

1. **Discover schemas & functions:** `get_solution_schema`, `explain_kind`, `get_provider_schema`, `list_cel_functions`, `list_go_template_functions`, and `list_context_variables`.
2. **Validate before running:** `validate_expressions` and `lint_solution` catch schema mistakes, unknown provider inputs, and resolver mutation anti-patterns before execution.
3. **Preview resolvers and action plans:** `preview_resolvers` executes the resolver chain (including real HTTP requests and other read-only resolver provider calls) to inspect resolved values, while `dry_run_solution` evaluates resolvers and builds the action graph to show `WhatIf` summaries without executing workflow actions.
4. **Add tests:** `generate_test_scaffold` builds starter `spec.testing.cases` for `scafctl test`.

## Deep-Dive Guides

- [MCP Harness Setup Tutorial](../guides/api-and-ops/mcp-init-tutorial.md) -- Target paths, `--scope user`, `--backup`, and `--no-skill` options
- [MCP Server Tutorial](../guides/api-and-ops/mcp-server-tutorial.md) -- Full tool/prompt catalog, HTTP/SSE mode, and custom prompts
- [Multi-Auth & Keyless Workflows](../guides/auth/multi-auth-keyless-workflows.md) -- Combine multi-cloud tokens, keyring secrets, and keyless Cosign signing
- [Reference Overview](../reference/_index.md) -- Auto-generated CLI, schema, provider, function, and lint rule lookups
