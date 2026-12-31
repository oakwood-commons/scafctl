---
title: "MCP Server"
weight: 40
aliases:
  - "/docs/tutorials/mcp-server-tutorial/"
---

# MCP Server

Set up `scafctl`'s Model Context Protocol (MCP) server so AI agents -- GitHub Copilot, Claude Desktop, Cursor, Windsurf, and others -- can discover and invoke `scafctl` tools, resources, and prompts directly.

## Prerequisites

- `scafctl` installed and on your `PATH` (`scafctl version`)
- An MCP-compatible AI client (VS Code with Copilot, Claude Desktop, Cursor, or Windsurf)

## How the MCP Server Works

`scafctl mcp serve` runs locally (default `stdio` JSON-RPC 2.0, or loopback `sse`/`http`) and calls `scafctl`'s Go packages directly. Most tools are read-only inspection, validation, and evaluation helpers; execution tools (`preview_resolvers`, `run_solution_tests`, `render_solution`, `run_solution`, `run_provider`) run solution code inside your workspace.

```mermaid
flowchart LR
  Agent["<b>AI Agent</b><br/>Copilot, Claude, Cursor"] <-->|"JSON-RPC 2.0<br/>(stdio / HTTP / SSE)"| Server["<b>scafctl mcp serve</b><br/>Tools, Resources, Prompts"]
  Server --> Core["<b>scafctl Core</b><br/>Solution, Provider, CEL, Auth"]

  classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
  classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
  class Agent,Server primary
  class Core accent
```

## 1. Quick Setup with `scafctl mcp init` (Recommended)

The fastest way to register `scafctl` in your AI client is `scafctl mcp init`, which detects and updates client config files safely without overwriting existing servers:

```shell
# Auto-detect and configure harnesses in the current repository
scafctl mcp init

# Or target specific harnesses explicitly (vscode, claude, cursor, opencode, agy, all)
scafctl mcp init --target vscode --target claude
```

See [MCP Harness Setup (mcp init)](mcp-init-tutorial.md) for `--scope`, `--dry-run`, `--print` (for Windsurf and other editors), and supported harness flags.

Confirm the MCP server binary and inspect the live registered tool list at any time:

```shell
scafctl mcp serve --info
```

Truncated example output shape (run `scafctl mcp serve --info` to list every live tool and description):

```json
{
  "name": "scafctl",
  "version": "dev",
  "tools": [
    { "name": "auth_status", "description": "Check auth handler status..." },
    { "name": "evaluate_cel", "description": "Evaluate a CEL expression..." },
    { "name": "lint_solution", "description": "Validate a solution YAML file..." }
  ]
}
```

{{< details "Manual editor JSON snippets (reference)" >}}

Materialize the lab files (`vscode-mcp.json`, `claude-desktop-config.json`, `cursor-mcp.json`, `windsurf-mcp.json`, `solution.yaml`) into `./scafctl-tutorials/` with:

~~~shell
scafctl run solution scafctl-tutorials track=operations/mcp-server
cd scafctl-tutorials/operations/mcp-server
~~~

- **VS Code (`.vscode/mcp.json`)**:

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

- **Claude Desktop** (`~/Library/Application Support/Claude/claude_desktop_config.json` on macOS, `%APPDATA%\Claude\claude_desktop_config.json` on Windows):

<!-- tutorial-file: operations/mcp-server/claude-desktop-config.json -->
```json
{
  "mcpServers": {
    "scafctl": {
      "command": "scafctl",
      "args": ["mcp", "serve"]
    }
  }
}
```
<!-- /tutorial-file -->

- **Cursor (`.cursor/mcp.json`)**:

<!-- tutorial-file: operations/mcp-server/cursor-mcp.json -->
```json
{
  "mcpServers": {
    "scafctl": {
      "command": "scafctl",
      "args": ["mcp", "serve"]
    }
  }
}
```
<!-- /tutorial-file -->

- **Windsurf (`.windsurf/mcp.json`)**:

<!-- tutorial-file: operations/mcp-server/windsurf-mcp.json -->
```json
{
  "mcpServers": {
    "scafctl": {
      "command": "scafctl",
      "args": ["mcp", "serve"]
    }
  }
}
```
<!-- /tutorial-file -->

{{< /details >}}

## 2. Using the Tools with a Sample Solution

Most examples below target `solution.yaml` from the `operations/mcp-server` lab folder:

> [!IMPORTANT]
> **MCP working directory:** An editor-launched MCP server uses the editor's open workspace root -- running `cd` in a terminal does not move it. Open `./scafctl-tutorials/operations/mcp-server` as your editor workspace or pass its absolute path in the `cwd` argument on tool calls.

<!-- tutorial-file: operations/mcp-server/solution.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution

metadata:
  name: greeting-service
  version: 1.0.0
  description: A simple greeting service that demonstrates resolvers, validation, and actions.
  maintainers:
    - name: Tutorial User
      email: tutorial@example.com
  tags:
    - tutorial
    - demo

spec:
  resolvers:
    username:
      description: Name of the person to greet
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: username
              default: World
      validate:
        with:
          - provider: validation
            inputs:
              match: '^[A-Za-z ]{1,50}$'
            message: "Username must be 1-50 alphabetic characters"

    style:
      description: Greeting style
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: style
              default: friendly
      transform:
        with:
          - provider: cel
            inputs:
              expression: '__self.lowerAscii()'
      validate:
        with:
          - provider: validation
            inputs:
              expression: '__self in ["friendly", "formal", "casual"]'
            message: "Style must be friendly, formal, or casual"

    message:
      description: Composed greeting message
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: |
                _.style == "formal" ? "Good day, " + _.username + "."
                : _.style == "casual" ? "Hey " + _.username + "!"
                : "Hello, " + _.username + "! Welcome!"

  workflow:
    actions:
      greet:
        description: Print the greeting to the console
        provider: exec
        inputs:
          command:
            expr: '"echo " + _.message'

      log:
        description: Log the greeting event
        provider: static
        dependsOn:
          - greet
        inputs:
          value:
            event: greeting_sent
            user:
              rslvr: username
            style:
              rslvr: style

  testing:
    cases:
      greet-default:
        description: Verify default greeting resolvers resolve cleanly
        command: [run, resolver]
        args: ["-o", "json"]
        assertions:
          - expression: __exitCode == 0
          - expression: __output.message == "Hello, World! Welcome!"

      greet-formal:
        description: Verify formal greeting style transformation and message composition
        command: [run, resolver]
        args: ["-o", "json", "-r", "username=Alice", "-r", "style=FORMAL"]
        assertions:
          - expression: __exitCode == 0
          - expression: __output.message == "Good day, Alice."
```
<!-- /tutorial-file -->

### Representative Workflows

- **Discover providers & schemas:** Ask *"What solution providers are available?"* (`list_providers` reports 24 providers: 20 built-in + 4 official plugins) or *"What inputs does `exec` accept?"* (`get_provider_schema`, returning per-property `required` flags, output schemas, examples, and CLI usage).
- **Author & validate solutions:** Ask *"Explain `solution.yaml`"* (`inspect_solution`), *"Validate `solution.yaml`"* (`lint_solution`), or *"What fields does a resolver have?"* (`get_solution_schema`, `explain_kind`, `explain_concepts`, `list_examples`, `get_example`).
- **Evaluate expressions & context:** Ask *"Evaluate `_.items.filter(i, i.enabled).map(i, i.name)`"* (`evaluate_cel`), *"What custom Go-template functions exist?"* (`list_go_template_functions`, `evaluate_go_template`), or *"What variables work in an action `when` clause?"* (`list_context_variables` with `phase: "action"`).
- **Render graphs, bundle checks & execution:** Ask *"Show the action graph for `solution.yaml`"* (`render_solution`), *"Preview resolvers"* (`preview_resolvers`), *"Dry-run `solution.yaml`"* (`dry_run_solution`), or *"Will its bundle build cleanly?"* (`package_solution` with `dry_run: true` default). Pass `actions: ["teardown"]` to `run_solution` for explicit actions.
- **Refactoring & reference analysis:** Use `find_resolver_references`, `find_action_references`, `find_call_references`, `find_function_references` and their `rename_*` siblings to rename symbols across YAML, CEL, and Go templates while preserving comments.

```mermaid
flowchart LR
  D["<b>Inspect &amp; Schema</b><br/>get_solution_schema<br/>get_provider_schema"] --> E["<b>Evaluate &amp; Lint</b><br/>evaluate_cel / lint_solution<br/>validate_expression"] --> P["<b>Preview &amp; Test</b><br/>preview_resolvers<br/>dry_run_solution / run_solution_tests"]

  classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
  classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
  class D,E primary
  class P accent
```

## 3. Tool Catalog Summary

Run `scafctl mcp serve --info` to inspect all registered tools in your installed build (`auth_*` and `list_auth_handlers` appear when auth handlers are registered; `get_command_help` appears when CLI introspection is enabled):

| Area | Key Tools |
|------|-----------|
| **Schema & Concepts** | `get_solution_schema`, `get_solution_usage`, `get_run_command`, `explain_kind`, `explain_concepts`, `explain_error`, `get_command_help` |
| **Providers & Functions** | `list_providers`, `list_official_providers`, `get_provider_schema`, `get_provider_output_shape`, `run_provider`, `list_cel_functions`, `list_go_template_functions`, `list_context_variables` |
| **Authoring & Refactoring** | `scaffold_solution`, `inspect_solution`, `render_effective_solution`, `extract_resolver_refs`, `find_*_references`, `rename_*` (`resolver`, `action`, `call`, `function`), `list_examples`, `get_example` |
| **Validation, Testing & Preview** | `lint_solution`, `list_lint_rules`, `explain_lint_rule`, `validate_expression`, `validate_expressions`, `validate_schema`, `evaluate_cel`, `evaluate_go_template`, `preview_resolvers`, `preview_action`, `dry_run_solution`, `render_solution`, `run_solution`, `list_tests`, `run_solution_tests`, `generate_test_scaffold`, `diff_solution` |
| **Catalogs, Plugins & Config** | `list_solutions`, `catalog_list`, `catalog_list_solutions`, `catalog_search`, `catalog_inspect`, `catalog_list_registered`, `catalog_list_plugins`, `catalog_list_platforms`, `list_plugins`, `package_solution`, `package_plugin`, `get_config`, `get_config_paths`, `get_plugin_cache_path`, `get_signature_policy`, `get_version`, `list_api_endpoints`, `get_openapi_spec` |
| **State, Snapshots, Secrets & Auth** | `state_list`, `state_get`, `state_set`, `state_delete`, `state_show`, `show_snapshot`, `diff_snapshots`, `secrets_list`, `auth_status`, `auth_list_tokens`, `auth_purge_expired`, `auth_set_profile`, `list_auth_handlers` |

## 4. Resources & Prompts

### Resources

| Resource URI | Description |
|--------------|-------------|
| `solution://{name}` | Raw YAML content of a solution |
| `solution://{name}/schema` | JSON Schema for a solution's input parameters |
| `solution://{name}/graph` | Resolver dependency graph with execution tiers, ASCII diagram, and Mermaid diagram |
| `solution://{name}/tests` | Functional test cases defined in `spec.testing.cases` |
| `provider://{name}` | Detailed provider schema, output shapes, examples, and CLI usage |
| `provider://reference` | Compact overview of all providers and required inputs |

Clients supporting `resources/subscribe` receive debounced (300ms) `resources/updated` notifications whenever local solution files change on disk.

### Prompts

Built-in prompts guide AI agents through structured workflows: `create_solution`, `debug_solution`, `add_resolver`, `add_action`, `update_solution`, `add_tests`, `compose_solution`, `analyze_execution`, `migrate_solution`, and `optimize_solution`.

## 5. Transports, Protocol Features & `cwd`

### Transport Protocols

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Default: stdio (JSON-RPC 2.0 over stdin/stdout)
scafctl mcp serve

# SSE or Streamable HTTP (defaults to loopback 127.0.0.1:8080)
scafctl mcp serve --transport sse --addr 127.0.0.1:8080
scafctl mcp serve --transport http --addr 127.0.0.1:8080

# Non-loopback binds require bearer token authentication
export SCAFCTL_MCP_AUTH_TOKEN="<secret>"
scafctl mcp serve --transport http --addr 0.0.0.0:8080 --allowed-origins https://app.example.com
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Default: stdio (JSON-RPC 2.0 over stdin/stdout)
scafctl mcp serve

# SSE or Streamable HTTP (defaults to loopback 127.0.0.1:8080)
scafctl mcp serve --transport sse --addr 127.0.0.1:8080
scafctl mcp serve --transport http --addr 127.0.0.1:8080

# Non-loopback binds require bearer token authentication
$env:SCAFCTL_MCP_AUTH_TOKEN = "<secret>"
scafctl mcp serve --transport http --addr 0.0.0.0:8080 --allowed-origins https://app.example.com
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Working Directory (`cwd`) & Protocol Capabilities

- **`cwd` parameter**: File-accepting tools take an optional `cwd` argument (equivalent to CLI `-C`/`--cwd`) without mutating the server process CWD. See the [cwd design doc](../../contributing/design/cwd.md).
- **Capabilities**: Negotiates SEP-2549 cache hints on modern clients (`tools/list`, `prompts/list`, `resources/list` 5-minute TTL; `resources/read` `ttlMs: 0`), contextual tool filtering, progress notifications, `outputSchema`, `ResourceLink`s, deferred loading for niche tools, elicitation/sampling, workspace roots discovery, and structured JSON errors (`INVALID_INPUT`, `NOT_FOUND`, `VALIDATION_ERROR`, `LOAD_FAILED`, `EXECUTION_FAILED`, `AUTH_REQUIRED`, `CONFIG_ERROR`).
- **Stdio tuning**: Tune queue/pool sizing with `scafctl mcp serve --worker-pool-size 4 --queue-size 200`.

## 6. Debugging & Troubleshooting

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Inspect registered tools and capabilities
scafctl mcp serve --info

# Verify scafctl binary resolution
which scafctl

# Enable debug file logging and tail output
scafctl mcp serve --log-level debug --log-file /tmp/scafctl-mcp.log
tail -f /tmp/scafctl-mcp.log
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Inspect registered tools and capabilities
scafctl mcp serve --info

# Verify scafctl binary resolution
Get-Command scafctl

# Enable debug file logging and tail output
scafctl mcp serve --log-level debug --log-file "$env:TEMP\scafctl-mcp.log"
Get-Content "$env:TEMP\scafctl-mcp.log" -Wait
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

Test raw stdio JSON-RPC framing directly:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}' | scafctl mcp serve
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
Write-Output '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}' | scafctl mcp serve
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

Common fixes:

- **"scafctl: command not found"**: Put the absolute binary path in `"command"` inside your client's MCP config.
- **"solution has no workflow defined"**: The solution defines resolvers without `spec.workflow.actions` -- run `scafctl run resolver -f ./my-solution.yaml` (or use `preview_resolvers`).
- **Auth errors**: Run `scafctl auth login <handler>` in your terminal first; the MCP server shares the local credential store.
- **Corporate proxy**: Pass `HTTP_PROXY`, `HTTPS_PROXY`, and `NO_PROXY` in the MCP server `"env"` block.

## Next Steps

- [MCP Harness Setup (mcp init)](mcp-init-tutorial.md) -- Automate editor MCP configuration
- [Provider Reference](../../reference/provider-reference.md) -- Unified directory of all 24 providers
- [CEL Expressions](../authoring/cel-tutorial.md) -- Expression language used across resolvers and tools
- [Authentication](../auth/auth-tutorial.md) -- Configure cloud and registry credentials
