---
title: "MCP Server Tutorial"
weight: 40
aliases:
  - "/docs/tutorials/mcp-server-tutorial/"
---

# MCP Server Tutorial

This tutorial walks you through setting up scafctl's Model Context Protocol (MCP) server so that AI agents -- GitHub Copilot, Claude, Cursor, Windsurf, and others -- can discover and invoke scafctl tools programmatically.

## Prerequisites

- scafctl installed and on your `$PATH` (`scafctl version` should work)
- An MCP-compatible AI client (VS Code with Copilot, Claude Desktop, Cursor, or Windsurf)

## What Is the MCP Server?

The MCP server is a **local process** that translates between the AI agent's JSON-RPC protocol and scafctl's Go library functions. When an AI agent decides to use a tool (e.g., "lint this solution"), it sends a structured request to the MCP server, which calls the same code that the CLI commands use and returns structured JSON results.

Most tools exposed by the MCP server are **read-only** -- they inspect, validate, evaluate, and list. A few tools (`preview_resolvers`, `run_solution_tests`, `render_solution`) execute solution code which may have side effects depending on the providers used (e.g., exec, http).

```
AI Agent (Copilot, Claude, etc.)
    |
    |  JSON-RPC 2.0 over stdio
    v
scafctl mcp serve
    |
    |  Direct Go function calls
    v
scafctl libraries (solution, provider, CEL, catalog, auth)
```

## 1. Getting Started

> [!TIP]
> **Ready-made lab files:** Materialize editor MCP configs (`vscode-mcp.json`, `claude-desktop-config.json`, `cursor-mcp.json`, `windsurf-mcp.json`) and the sample `solution.yaml` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=operations/mcp-server
> cd scafctl-tutorials/operations/mcp-server
> ~~~

### Verify the MCP Server

Run the `--info` flag to confirm the server is built and can list its tools:

```shell
scafctl mcp serve --info
```

You should see JSON output listing all available tools:

```json
{
  "name": "scafctl",
  "version": "dev",
  "tools": [
    { "name": "auth_status", "description": "Report which auth handlers (e.g. entra, gcp, github) are configured..." },
    { "name": "catalog_inspect", "description": "Get detailed metadata for a specific catalog artifact..." },
    { "name": "catalog_list", "description": "List entries in the local catalog..." },
    { "name": "diff_solution", "description": "Compare two solution files structurally..." },
    { "name": "diff_snapshots", "description": "Diff two resolver snapshots..." },
    { "name": "evaluate_cel", "description": "Evaluate a CEL expression..." },
    { "name": "evaluate_go_template", "description": "Evaluate a Go template against provided data..." },
    { "name": "explain_concepts", "description": "Look up and explain scafctl concepts..." },
    { "name": "extract_resolver_refs", "description": "Find all resolver cross-references in a solution..." },
    { "name": "generate_test_scaffold", "description": "Generate functional test cases for a solution..." },
    { "name": "get_config_paths", "description": "List all XDG-compliant paths used by scafctl..." },
    { "name": "get_version", "description": "Return scafctl version, commit, and build time..." },
    { "name": "inspect_solution", "description": "Get full solution metadata..." },
    { "name": "lint_solution", "description": "Validate a solution file..." },
    { "name": "list_auth_handlers", "description": "List all registered auth handlers..." },
    { "name": "auth_list_tokens", "description": "List all cached access tokens across auth handlers..." },
    { "name": "auth_purge_expired", "description": "Remove expired access tokens from the cache..." },
    { "name": "list_cel_functions", "description": "List all available CEL functions..." },
    { "name": "list_context_variables", "description": "List the context variables injected into CEL/Go-template evaluation and the phase each is available in..." },
    { "name": "list_go_template_functions", "description": "List all available Go template extension functions..." },
    { "name": "list_examples", "description": "List available scafctl example files..." },
    { "name": "list_providers", "description": "List all available providers..." },
    { "name": "list_solutions", "description": "List available solutions from the local catalog..." },
    { "name": "list_tests", "description": "List functional tests defined in a solution..." },
    { "name": "render_solution", "description": "Render a solution's action graph..." },
    { "name": "show_snapshot", "description": "Show the contents of a resolver snapshot..." },
    { "name": "validate_expressions", "description": "Validate CEL expressions or Go templates..." }
  ]
}
```

If this works, the MCP server is ready.

### Start the Server Manually (Optional)

You can start the server interactively for testing:

```shell
scafctl mcp serve
```

The server listens on stdin/stdout for JSON-RPC 2.0 messages. Press `Ctrl+C` to stop. Normally, your AI client starts and stops the server automatically.

## 2. VS Code / GitHub Copilot Setup

### Option A: Project-Level Configuration (Recommended)

Create `.vscode/mcp.json` in your project root (or copy `vscode-mcp.json` from `operations/mcp-server`):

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

### Option B: User-Level Configuration

Add to your VS Code `settings.json` (`Cmd+Shift+P` -> "Preferences: Open User Settings (JSON)"):

```json
{
  "mcp": {
    "servers": {
      "scafctl": {
        "type": "stdio",
        "command": "scafctl",
        "args": ["mcp", "serve"]
      }
    }
  }
}
```

### Verify in VS Code

1. Reload the VS Code window (`Cmd+Shift+P` -> "Developer: Reload Window")
2. Open the Copilot chat panel
3. The scafctl tools should appear in the tool picker (click the tool icon in the chat input)
4. Try asking Copilot: *"List my available providers"*

## 3. Claude Desktop Setup

Add to your Claude Desktop configuration file (same contents as `claude-desktop-config.json`):

- **macOS:** `~/Library/Application Support/Claude/claude_desktop_config.json`
- **Windows:** `%APPDATA%\Claude\claude_desktop_config.json`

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

Restart Claude Desktop. The scafctl tools will appear in the tool menu (hammer icon).

## 4. Cursor Setup

Create `.cursor/mcp.json` in your project root (or copy `cursor-mcp.json`):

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

Restart Cursor. The tools will be available in the AI chat.

## 5. Windsurf Setup

Create `.windsurf/mcp.json` in your project root (or copy `windsurf-mcp.json`):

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

Restart Windsurf to pick up the configuration.

## 6. Using the Tools

Once connected, your AI agent can use scafctl tools through natural conversation. This section walks through each tool with a concrete example you can follow along with.

### Setup: Use the Sample Solution

Most examples below reference `solution.yaml` from the materialized `operations/mcp-server` lab folder (`scafctl run solution scafctl-tutorials track=operations/mcp-server`):

> [!IMPORTANT]
> **MCP working directory:** An editor-launched MCP server uses the editor's open workspace root as its working directory -- running `cd scafctl-tutorials/operations/mcp-server` in a terminal does not move it. Because the examples below pass a relative `"solution.yaml"` path (`inspect_solution`, `lint_solution`, `render_solution`, `package_solution`, `run_solution`), open `./scafctl-tutorials/operations/mcp-server` as your editor workspace (with `.vscode/mcp.json`, `.cursor/mcp.json`, or `.windsurf/mcp.json` inside that folder), or pass the lab folder's absolute path as the `cwd` parameter on tool calls (see [Working Directory (`cwd`) Parameter](#working-directory-cwd-parameter)). Without one of those, relative `"solution.yaml"` calls target the wrong file or fail to load.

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

### List Available Providers

No files needed -- this tool lists both built-in and official providers.

> [!NOTE]
> **You:** "What solution providers are available?"

The AI calls `list_providers` and returns something like:

~~~
Here are the available solution providers:

| Name        | Source   | Category    | Capabilities       |
|-------------|----------|-------------|--------------------|
| cel         | builtin  | transform   | from, transform    |
| debug       | builtin  | utility     | action             |
| file        | builtin  | data        | from               |
| go-template | builtin  | transform   | from, transform    |
| http        | builtin  | data        | from, action       |
| message     | builtin  | utility     | action             |
| parameter   | builtin  | data        | from               |
| solution    | builtin  | data        | from               |
| state       | builtin  | data        | from               |
| static      | builtin  | data        | from, action       |
| validation  | builtin  | validation  | validation         |
| directory   | builtin  | filesystem  | from, action       |
| env         | builtin  | system      | from               |
| exec        | builtin  | core        | from, transform, action |
| git         | builtin  | vcs         | from, action       |
| github      | official |             |                    |
| hcl         | official |             |                    |
| identity    | builtin  | security    | from               |
| kubeconfig  | official |             |                    |
| metadata    | builtin  | core        | from               |
| oci         | builtin  | container   | from, action       |
| secret      | builtin  | security    | from               |
| sleep       | builtin  | control     | from, transform, validation, authentication, action |

24 providers available (20 built-in, 4 official). Use `get_provider_schema`
with a specific provider name to see its full input schema and examples.
Official providers are auto-fetched from the OCI catalog on first use.
~~~

### Inspect a Solution

Uses the `solution.yaml` file in the `operations/mcp-server` lab folder.

> [!NOTE]
> **You:** "Explain what the greeting-service solution does"

The AI calls `inspect_solution` with `path: "solution.yaml"` and returns something like:

~~~
## greeting-service v1.0.0

**Description:** A simple greeting service that demonstrates resolvers,
validation, and actions.

**Maintainers:** Tutorial User <tutorial@example.com>
**Tags:** tutorial, demo

### Resolvers (3)

| Resolver | Type   | Description                  | Providers              |
|----------|--------|------------------------------|------------------------|
| username | string | Name of the person to greet  | parameter              |
| style    | string | Greeting style               | parameter              |
| message  | string | Composed greeting message    | cel                    |

- `message` depends on: username, style (inferred from CEL)
- `username` validates via regex: `^[A-Za-z ]{1,50}$`
- `style` validates via CEL: `__self in ["friendly", "formal", "casual"]`

### Actions (2)

| Action | Provider | Description                      | Depends On |
|--------|----------|----------------------------------|------------|
| greet  | exec     | Print the greeting to the console|            |
| log    | static   | Log the greeting event           | greet      |
~~~

### Validate a Solution

Uses the `solution.yaml` file in the `operations/mcp-server` lab folder.

> [!NOTE]
> **You:** "Validate my solution.yaml file"

The AI calls `lint_solution` with `file: "solution.yaml"` and returns something like:

```
[ok] Validation passed -- no errors or warnings found in solution.yaml.

The solution "greeting-service" (v1.0.0) is well-formed with 3 resolvers
and 2 actions.
```

To see what lint findings look like, try removing `description` from `username` or adding an unused resolver in a copy of `solution.yaml` and asking the AI to lint it again, or check a broken CEL expression with `validate_expression`:

> [!NOTE]
> **You:** "Validate the CEL expression `_.missing +` against solution.yaml"

The AI calls `validate_expression` (or `lint_solution` on the edited copy) and returns structured findings with severity, location, and descriptions for each issue.

### Evaluate a CEL Expression

No files needed -- you provide the expression and data inline.

> [!NOTE]
> **You:** "Evaluate this CEL expression with sample data: `_.items.filter(i, i.enabled).map(i, i.name)`"
>
> Use this data: `{"items": [{"name": "alpha", "enabled": true}, {"name": "beta", "enabled": false}, {"name": "gamma", "enabled": true}]}`

The AI calls `evaluate_cel` with the expression and data, and returns something like:

```
Expression: _.items.filter(i, i.enabled).map(i, i.name)

Result: ["alpha", "gamma"]
Type:   list(string)
```

You can also test expressions used in your solution:

> [!NOTE]
> **You:** "Evaluate this: `_.style == "formal" ? "Good day, " + _.username + "." : "Hello, " + _.username + "!"` with data `{"style": "formal", "username": "Alice"}`"

```
Result: "Good day, Alice."
Type:   string
```

### Discover CEL Functions

No files needed.

> [!NOTE]
> **You:** "What custom CEL functions can I use for string manipulation?"

The AI calls `list_cel_functions` with `custom_only: true` and returns something like:

~~~
Here are the custom scafctl CEL functions for string manipulation:

- **lowerAscii(string) -> string** -- Convert to lowercase
- **upperAscii(string) -> string** -- Convert to uppercase
- **trim(string) -> string** -- Remove leading/trailing whitespace
- **contains(string, string) -> bool** -- Check substring
- **replace(string, string, string) -> string** -- Replace occurrences
- **split(string, string) -> list(string)** -- Split by delimiter
- **join(list(string), string) -> string** -- Join with delimiter
...

Use `evaluate_cel` to test any of these interactively.
~~~

### Discover Context Variables

No files needed.

> [!NOTE]
> **You:** "What variables can I use inside an action's `when` condition?"

Beyond functions, scafctl injects *context variables* into CEL and Go-template
evaluation, and which ones exist depends on the phase. The AI calls
`list_context_variables` with `phase: "action"` and returns something like:

~~~
In an action's when/inputs you can use:

- **_** -- resolved resolver values (_.region)
- **__execution** -- resolver execution metadata (__execution.resolvers.build.status)
- **__actions** -- results of completed actions (__actions.build.results.exitCode)
- **__cwd** -- the caller's original invoking working directory (available in resolvers and actions)
- **__request** -- sanitized inbound API caller metadata (`authenticated: false` in CLI mode)

Note: __self, __item/__index, and __plan are NOT available in actions -- they
belong to resolver phases. Call list_context_variables with no phase to see the
full matrix, or explain_concepts name='context-variables' for guidance.
~~~

For narrative guidance on the runtime evaluation environment -- context
variables, phase execution order, the CEL cost model, template dependency
inference, snapshot masking, and the authoring workflow -- use the `context`
category: `explain_concepts` with `category: "context"`.

### Discover Go Template Functions

No files needed.

> [!NOTE]
> **You:** "What Go template functions are available for string manipulation?"

The AI calls `list_go_template_functions` and returns something like:

~~~
Here are some Go template functions for string manipulation:

**Sprig Functions:**
- **upper** -- Convert to uppercase
- **lower** -- Convert to lowercase
- **title** -- Convert to title case
- **trim** / **trimAll** / **trimPrefix** / **trimSuffix** -- Trim whitespace or characters
- **replace** -- Replace occurrences of a substring
- **camelcase** / **snakecase** / **kebabcase** -- Case conversions
- **contains** / **hasPrefix** / **hasSuffix** -- String tests

**Custom Functions:**
- **toHcl** -- Convert a Go object to HCL format
- **toYaml** -- Encode a Go value as a YAML string
- **fromYaml** -- Decode a YAML string into a map
- **mustToYaml** -- Same as toYaml (errors propagate in Go templates)
- **mustFromYaml** -- Same as fromYaml (errors propagate in Go templates)

Use `evaluate_go_template` to test any of these interactively.
~~~

You can also filter to specific categories:

> [!NOTE]
> **You:** "List only the custom Go template functions"

The AI calls `list_go_template_functions` with `custom_only: true` and returns the custom scafctl functions.

### Browse the Catalog

This tool queries your local catalog. If you haven't added solutions to the catalog yet, the result will be empty.

> [!NOTE]
> **You:** "What solutions are in my local catalog?"

The AI calls `catalog_list` with `kind: "solution"` and returns something like:

```
Your local catalog contains 0 solutions.

To add solutions to the catalog, see the Catalog Tutorial.
```

Or, if you have entries:

```
Found 2 solutions in your local catalog:

| Name             | Version | Description                     |
|------------------|---------|---------------------------------|
| greeting-service | 1.0.0   | A simple greeting service       |
| deploy-gcp       | 2.1.0   | Deploy services to GCP          |
```

### Check Authentication

No files needed -- this inspects your current auth state.

> [!NOTE]
> **You:** "Am I authenticated for any services?"

The AI calls `auth_status` and returns something like:

~~~
You have 2 authenticated auth handlers:

[ok] gcp (Google Cloud Platform)
   Identity: user | Expires: May 18, 2026
   Flows: interactive, service_principal, workload_identity, metadata

[ok] github (GitHub)
   Identity: user | Username: octocat
   Flows: device_code, pat

[not-authenticated] entra (Microsoft Entra ID)
   Not authenticated
   Flows: interactive, device_code, service_principal, workload_identity

Run `scafctl auth login <handler>` to authenticate.
~~~

### Render a Solution Graph

Uses the `solution.yaml` file in the `operations/mcp-server` lab folder.

> [!NOTE]
> **You:** "Show me the action graph for solution.yaml"

The AI calls `render_solution` with `path: "solution.yaml"` and `graph_type: "action"` and returns something like:

```
Action execution graph for greeting-service:

  greet
    +-- log

Execution order:
  1. greet (exec) -- Print the greeting to the console
  2. log (static) -- Log the greeting event [depends on: greet]
```

You can also request the resolver dependency graph:

> [!NOTE]
> **You:** "Show me the resolver dependency graph for solution.yaml"

```
Resolver dependency graph:

  username --+
             +--> message
  style -----+

Resolution order:
  Phase 1: username, style (parallel -- no dependencies)
  Phase 2: message (depends on: username, style)
```

### Get Provider Schema

No files needed -- you specify the provider by name. If the provider is not found in the built-in registry, scafctl falls back to the official provider registry and returns catalog metadata (name, source, catalog reference, version).

> [!NOTE]
> **You:** "What inputs does the `exec` provider accept?"

The AI calls `get_provider_schema` with `name: "exec"` and returns structured JSON with:

- **Input schema** -- each property has `type`, `description`, `required` (true/false), `default`, `example`, and `enum` where applicable
- **Output schemas** -- per capability (action, from, transform)
- **Examples** -- YAML usage examples for common patterns
- **CLI usage** -- auto-generated `scafctl run provider` commands

```json
{
  "name": "exec",
  "description": "Executes shell commands using an embedded cross-platform POSIX shell interpreter...",
  "capabilities": ["action", "from", "transform"],
  "schema": {
    "properties": {
      "command": { "type": "string", "required": true, "description": "Command to execute...", "example": "echo hello | tr a-z A-Z" },
      "shell":   { "type": "string", "default": "auto", "enum": ["auto", "sh", "bash", "pwsh", "cmd"] },
      "timeout": { "type": "integer", "description": "Timeout in seconds (0 or omit for no timeout)" },
      "workingDir": { "type": "string", "description": "Working directory for command execution" },
      "env":     { "type": "", "description": "Environment variables to set (key-value pairs)" },
      "args":    { "type": "array", "description": "Additional arguments appended to the command" },
      "stdin":   { "type": "string", "description": "Standard input to provide to the command" }
    }
  },
  "outputSchemas": { "action": { "properties": { "stdout": {...}, "stderr": {...}, "exitCode": {...}, "success": {...} } } },
  "examples": [{ "name": "Simple command execution", "yaml": "..." }],
  "cliUsage": ["scafctl run provider exec --input command=echo hello | tr a-z A-Z"]
}
```

The `required: true` field on each property makes it immediately clear which inputs are mandatory -- the AI doesn't need to cross-reference a separate `required` array. The `provider://reference` resource also provides a compact overview of all providers' required inputs at once.

### Example: Schema and Examples (AI-Assisted Authoring)

These tools help AI agents write correct solution YAML by giving them access to the full schema and real examples.

#### Get the Solution Schema

> [!NOTE]
> **You:** "What fields are valid in a solution YAML file?"

The AI calls `get_solution_schema` and receives the full JSON Schema for the solution format -- every field, type, validation rule, and description. This prevents the AI from inventing fields that don't exist.

You can also ask about a specific section:

> [!NOTE]
> **You:** "What goes in the metadata section of a solution?"

The AI calls `get_solution_schema` with `field: "metadata"` and returns just the metadata schema, showing fields like `name`, `version`, `description`, `tags`, etc. with their validation constraints.

#### Explain a Kind

> [!NOTE]
> **You:** "What fields does a resolver have?"

The AI calls `explain_kind` with `kind: "resolver"` and returns a structured breakdown of all resolver fields, including nested types, documentation, and validation tags.

#### Browse Examples

> [!NOTE]
> **You:** "Show me example action configurations"

The AI calls `list_examples` with `category: "actions"` to see all available action examples, then calls `get_example` with a specific path to read the example content. This gives it real, tested patterns to reference when writing new YAML.

> [!NOTE]
> **You:** "Show me how to set up a solution with parameters and validation"

The AI calls `get_example` with `path: "solutions/email-notifier/solution.yaml"` to get a practical reference, then uses `get_solution_schema` to verify the structure.

#### Explain a Concept

> [!NOTE]
> **You:** "What is a resolver and how does it work?"

The AI calls `explain_concepts` with `name: "resolver"` and returns a detailed explanation including the concept summary, category, examples, and related concepts.

> [!NOTE]
> **You:** "What testing concepts does scafctl support?"

The AI calls `explain_concepts` with `category: "testing"` and gets summaries for all testing-related concepts -- functional testing, test sandbox, test scaffold, and test assertions.

#### Inspect Solution File Dependencies and Verify Bundles

> [!NOTE]
> **You:** "What files does my solution depend on, and will its bundle build cleanly?"

The AI calls `inspect_solution` with `path: "solution.yaml"` to see the `fileDependencies` array, then calls `package_solution` with `path: "solution.yaml"` (which defaults to `dry_run: true`) to compose partials, expand `bundle.include` globs, check that no `../` parent-relative paths escape the bundle root, and surface any unmatched glob or dynamic path warnings without modifying the local catalog.

To run opt-in (`explicit: true`) workflow actions directly through MCP, pass the `actions` array to `run_solution` (for example, `{"path": "solution.yaml", "actions": ["teardown"]}`).

## 7. Available Tools Reference

All 78 registered MCP tools across solution authoring, catalog discovery, provider inspection, expression evaluation, state management, secrets, auth, plugins, and REST API introspection (`auth_*` and `list_auth_handlers` are exposed when auth handlers are registered; `get_command_help` is exposed when started with CLI root command introspection):

| Tool | Description |
|------|-------------|
| `auth_list_tokens` | List all cached access tokens across registered auth handlers -- shows metadata (handler, scope, flow, expiry) without revealing token values |
| `auth_purge_expired` | Remove expired access tokens from the cache across all (or a specific) auth handler. Keeps valid tokens and refresh tokens |
| `auth_set_profile` | Set the active authentication profile for the current MCP session so subsequent tool calls resolve credentials under that profile |
| `auth_status` | Check auth handler status (configured, token validity, expiry). Auth handlers manage authentication identity -- they are not solution providers |
| `build_plugin` | Deprecated alias for `package_plugin` -- packages a multi-platform plugin artifact into the local catalog as an OCI image index |
| `catalog_inspect` | Get detailed metadata for a specific catalog artifact -- version, kind, digest, created timestamp, and dependency list |
| `catalog_list` | List local catalog entries filtered by kind (`solution`, `provider`, `auth-handler`) and name |
| `catalog_list_platforms` | List available OS/architecture platforms for a multi-platform plugin OCI image index in the local catalog |
| `catalog_list_plugins` | List provider and auth-handler plugin artifacts across local and remote OCI catalogs, with optional name and semver filtering |
| `catalog_list_registered` | List all configured catalogs with their type, registry URL, supported artifact kinds, and default status |
| `catalog_list_solutions` | List solutions across default, named, or local catalogs with rich metadata (description, category, tags, parameters, providers, maintainers) |
| `catalog_search` | Search solutions across default, named, or all registered catalogs by free-text query, category, provider, and tags |
| `diff_snapshots` | Compare two resolver snapshots and return structured diffs -- added, removed, modified, and unchanged resolvers |
| `diff_solution` | Compare two solution files structurally -- shows added, removed, and changed resolvers, actions, metadata, and tests |
| `dry_run_solution` | Dry-run a solution without executing action providers. Resolvers run normally; each action gets a provider-generated WhatIf description of what it would do |
| `evaluate_cel` | Evaluate a CEL expression with inline data, variables, or file-based context |
| `evaluate_go_template` | Evaluate a Go template against provided data, returning rendered output and referenced fields |
| `explain_concepts` | Look up and explain scafctl concepts (resolvers, providers, testing, CEL, context variables, etc.). Use without arguments to list all, or provide a name/query/category |
| `explain_error` | Explain a scafctl error message -- root cause, resolution steps, related tools, and example fixes |
| `explain_kind` | Explain any registered kind (`solution`, `resolver`, `action`, `workflow`, `spec`, `provider`, `schema`, `retry`, `function`) -- shows all fields, types, descriptions, and validation tags |
| `explain_lint_rule` | Get a detailed explanation of a lint rule -- description, severity, category, why it matters, how to fix it, and examples |
| `extract_resolver_refs` | Find all resolver cross-references (`_.resolverName`) in a CEL expression or Go template |
| `find_action_references` | Find a workflow action's definition and every reference to it in a solution (`dependsOn`, CEL `__actions.name`, template `.__actions.name`) with source locations |
| `find_call_references` | Find a reusable call's definition and every `call:` reference to it (in resolver `with`/`transform`/`validate` steps and workflow actions) with source locations |
| `find_function_references` | Find an author-defined function's definition and every `{{ name ... }}` invocation across templates (including other function bodies). Built-in/extension functions sharing the name are not reported |
| `find_resolver_references` | Find a resolver's definition and every reference to it in a solution (`dependsOn`, `rslvr`, CEL, template) with source locations -- use before editing to see impact |
| `generate_test_scaffold` | Generate functional test case scaffolding for a solution -- creates test YAML with assertions, tags, auto-populated file dependencies, and sandbox guidance |
| `get_command_help` | Get structured CLI help: omit `command` to list all commands, or pass a command path (e.g., `"run solution"`) for usage, flags, examples, and subcommands |
| `get_config` | Return the effective scafctl configuration (catalogs, settings, logging, HTTP client, CEL, build, and telemetry settings) |
| `get_config_paths` | List all XDG-compliant paths used by scafctl -- config, data, cache, state, secrets, plugins, provider-schemas, and runtime directories |
| `get_example` | Read the contents of a scafctl example file. Use `list_examples` first to find available examples |
| `get_openapi_spec` | Generate and return the complete OpenAPI specification for the scafctl REST API without starting the server |
| `get_plugin_cache_path` | Return the filesystem path to the local plugin binary cache directory |
| `get_provider_output_shape` | Get the output schema for a provider. Optionally filter by capability (`from`, `transform`, `validation`, `authentication`, `action`). Falls back to cached descriptor when the plugin binary is unavailable |
| `get_provider_schema` | Get comprehensive provider info: input schema (with per-property required), output schemas, per-operation metadata, examples, CLI usage. Auto-fetches and caches official plugin schemas |
| `get_run_command` | Get the exact CLI command to run a solution (determines `run solution` vs `run resolver`, omits optional fallback-defaulted parameters from `-r` flags, and includes `catalogCommand` and `explicitActions` when applicable) |
| `get_signature_policy` | Return the effective plugin signature verification policy (`off`, `warn`, `enforce`), trusted OIDC issuers/identities, and cosign availability |
| `get_solution_schema` | Get the full JSON Schema for the solution YAML file format. Optionally drill into a specific field (e.g., `metadata`, `spec`) |
| `get_solution_usage` | Get the user-facing usage synopsis for a solution: parameters (types, defaults, allowed values) and runnable actions with exact invocation commands and scoped parameters (`action` drills into one action; `all: true` includes internal steps and parameters) |
| `get_version` | Return scafctl version, commit SHA, and build timestamp |
| `inspect_solution` | Full solution metadata -- resolvers, actions, tags, links, maintainers, and file dependencies |
| `lint_solution` | Validate a solution YAML file and return structured findings |
| `list_api_endpoints` | List all available REST API endpoints with their HTTP method, path, summary, and tags |
| `list_auth_handlers` | List all registered authentication handlers with their supported flows and capabilities |
| `list_cel_functions` | List CEL functions -- custom scafctl functions, built-in, or by name. Use `category` to filter (e.g., `strings`, `collections`, `encoding`) |
| `list_context_variables` | List special context variables injected into CEL and Go-template evaluation (`_`, `__self`, `__item`, `__plan`, `__execution`, `__actions`, `__cwd`, `__request`, `__params`, `__error`, `__file*`) by phase |
| `list_examples` | List available scafctl example files with category filtering (`solutions`, `resolvers`, `actions`, `providers`, etc.) |
| `list_go_template_functions` | List Go template extension functions -- Sprig, custom, or by name |
| `list_lint_rules` | List all lint rules with severity, category, fixability, and short descriptions (filterable by `severity` and `category`) |
| `list_official_providers` | List official first-party providers distributed as auto-fetched external plugins with their catalog references and default versions |
| `list_plugins` | List cached plugin binaries in the local plugin cache (latest per platform by default, or all versions with `all_versions: true`) |
| `list_providers` | List all providers with capability and category filtering |
| `list_solutions` | List solutions discovered in the workspace and local catalog with name filtering |
| `list_tests` | List functional tests defined in a solution's `spec.testing.cases` -- shows test names, descriptions, assertions, and tags |
| `package_plugin` | Package cross-compiled multi-platform plugin binaries (`os/arch` map) into the local catalog as an OCI image index |
| `package_solution` | Verify bundle file discovery, `bundle.include` globs, and bundle root boundaries (`dry_run: true` by default), or package and store a solution artifact into the local catalog (`dry_run: false`) |
| `preview_action` | Preview what each action in a workflow would do WITHOUT executing -- shows materialized inputs, deferred values, phases, dependencies, and cross-section references (`crossSectionRefs`) |
| `preview_resolvers` | Execute a solution's resolver chain and return each resolver's resolved value, output schema, and source positions. Validation failures are non-fatal by default (`strict: true` returns an error result) |
| `rename_action` | Rename a workflow action and every reference to it, returning the rewritten solution content (comments/formatting preserved; `alias` unchanged) |
| `rename_call` | Rename a reusable call (`spec.calls`) and every `call:` reference to it, returning the rewritten solution content (comments/formatting preserved) |
| `rename_function` | Rename an author-defined function (`spec.functions`) and every `{{ name ... }}` invocation of it, returning the rewritten solution content |
| `rename_resolver` | Rename a resolver and every reference to it, returning the rewritten solution content (comments/formatting preserved) |
| `render_effective_solution` | Render the post-compose effective solution document (`all`, `workflow`, or `resolvers`) as deterministic YAML or JSON without executing resolvers |
| `render_solution` | Render action, resolver, or action-deps graphs as structured JSON |
| `run_provider` | Execute a single provider directly (or preview with `dry_run: true`) and return structured JSON output |
| `run_solution` | Execute a solution end-to-end with optional `params`, `actions` (selective execution of named or `explicit: true` actions and their dependencies), `output_dir`, `on_conflict`, and `backup` |
| `run_solution_tests` | Execute functional tests defined in a solution and return structured results. Use `verbose=true` for full assertion details |
| `scaffold_solution` | Generate a complete skeleton solution YAML from parameters -- name, description, features, and providers |
| `secrets_list` | List stored secret names, types, and optional plaintext metadata (`description`, `tags`, `createdAt`, `updatedAt`) with optional `tag` filtering -- never decrypts values or touches the OS keychain |
| `show_snapshot` | Display the contents of a resolver execution snapshot file -- resolver values, timing, status, and errors |
| `state_delete` | Delete a single entry by key from a state file, or clear all entries when `key` is omitted |
| `state_get` | Retrieve a single entry's value, type, and metadata from a state file by key |
| `state_list` | List persisted resolver values in a state file (`resolvers` map with value, type, `immutable` flag, and timestamps) |
| `state_set` | Set or update a mutable entry in a state file with optional type coercion (`string`, `int`, `float`, `bool`) |
| `state_show` | Show the complete on-disk state document (`schemaVersion`, `metadata`, `command`, `parameters`, `resolvers`, `fingerprints`) |
| `validate_expression` | Syntax-check a CEL expression or Go template without executing it -- returns validity, errors, and referenced fields |
| `validate_expressions` | Batch-validate multiple CEL expressions or Go templates -- returns validity, errors, and referenced fields for each |
| `validate_schema` | Validate arbitrary JSON or YAML data against a JSON Schema and return any path-annotated conformance violations |

## 8. Available Resources

MCP resources are read-only data endpoints that AI agents can fetch on demand:

| Resource URI | Description |
|-------------|-------------|
| `solution://{name}` | Raw YAML content of a solution |
| `solution://{name}/schema` | JSON Schema for a solution's input parameters |
| `solution://{name}/graph` | Resolver dependency graph with execution tiers, ASCII diagram, and Mermaid diagram |
| `provider://{name}` | Detailed provider info: input schema (with required/optional per property), output schemas, examples, CLI usage |
| `provider://reference` | Compact reference of all providers with required/optional inputs, capabilities, and descriptions |
| `solution://{name}/tests` | Functional test cases defined in a solution's `spec.testing.cases` -- test names, descriptions, assertions, tags, and configuration |

### Subscribing to Resource Updates

The server advertises resource subscriptions, so clients that support them can call `resources/subscribe` on a `solution://` URI and receive a live `resources/updated` notification whenever the backing solution file changes on disk. This lets an AI agent keep its view of a solution -- its graph, schema, or tests -- fresh without re-fetching on a timer.

Key behaviors:

- **Sub-resources share the file.** Subscribing to any solution sub-resource (`solution://{name}/schema`, `solution://{name}/graph`, or `solution://{name}/tests`) watches the same underlying solution file, so an edit notifies every subscription for that solution.
- **Debounced.** Rapid successive writes (such as an editor save-all) are collapsed into a single notification after a short quiet period (300ms).
- **Atomic-save safe.** The server watches the parent directory of the solution file, so editors that save via rename are handled correctly.
- **Local files only.** Solutions referenced by catalog name or URL have no watchable local file, so the subscription is acknowledged but no updates are emitted.
- **Automatic cleanup.** Subscriptions are released on `resources/unsubscribe` and when the client session ends.

## 9. Available Prompts

MCP prompts are predefined templates that guide AI agents through common workflows:

| Prompt | Description | Required Arguments |
|--------|-------------|-------------------|
| `create_solution` | Step-by-step guide for creating a new solution YAML file. Instructs the AI to fetch the schema and examples before writing any YAML. | `name`, `description` |
| `debug_solution` | Systematic debugging workflow that inspects, lints, checks schema, and renders dependency graphs. | `path` |
| `add_resolver` | Guide for adding a resolver using a specific provider. Fetches provider schema and resolver examples. | `provider` |
| `add_action` | Guide for adding an action to a solution's workflow. Shows all action features (retry, forEach, when, etc.). | `provider` |
| `update_solution` | Guide for modifying an existing solution. Follows inspect -> edit -> lint -> preview -> test workflow. | `path`, `change` |
| `add_tests` | Guide for writing functional tests for a solution. Covers test schema, assertions, and test patterns. | `path` |
| `compose_solution` | Guide for designing a multi-file composed solution with partial YAML files that get merged at build time. | `path`, `goal` |
| `analyze_execution` | Analyze solution execution results -- diagnose failures, performance bottlenecks, and unexpected values. | `path` |
| `migrate_solution` | Guide for migrating a solution -- add composition, extract templates, split into multiple files, add tests, or upgrade patterns. | `path`, `migration` |
| `optimize_solution` | Analyze a solution for optimization opportunities -- performance, readability, testing coverage, or all areas. | `path` |

### Using Prompts

In most AI clients, prompts appear as suggested conversation starters or can be invoked explicitly. For example, in VS Code with Copilot, you might see a prompt suggestion like "Create a new scafctl solution" that fills in the context automatically.

The prompts instruct the AI to:

1. **Fetch the schema first** -- ensuring it uses correct field names and structure
2. **Check available providers** -- so it picks real providers, not invented ones
3. **Reference examples** -- for practical patterns and best practices
4. **Follow validation rules** -- respecting field constraints like `maxLength`, `pattern`, etc.

## 10. Debugging

### Check Server Capabilities

Print the full tool list and verify the server starts correctly:

```shell
scafctl mcp serve --info
```

### Enable File Logging

When the MCP server runs over stdio, application logs go to stderr by default. For persistent logs, use `--log-file`:

```shell
scafctl mcp serve --log-file /tmp/scafctl-mcp.log
```

Then tail the log in another terminal:

```shell
tail -f /tmp/scafctl-mcp.log
```

### Test with Raw JSON-RPC

You can test the server manually by sending JSON-RPC messages:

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

### Debug Logging

Enable verbose logging to see tool calls and responses:

```shell
scafctl mcp serve --log-level debug --log-file /tmp/scafctl-mcp-debug.log
```

## 11. Troubleshooting

### "scafctl: command not found"

The AI client cannot find the `scafctl` binary. Ensure it's on your `$PATH`:

```shell
which scafctl
```

If using a non-standard install location, use the full path in your MCP configuration:

```json
{
  "servers": {
    "scafctl": {
      "type": "stdio",
      "command": "/usr/local/bin/scafctl",
      "args": ["mcp", "serve"]
    }
  }
}
```

### Tools Not Appearing in AI Client

1. Verify the server starts correctly: `scafctl mcp serve --info`
2. Check your MCP config file syntax (valid JSON, correct file location)
3. Reload/restart the AI client after configuration changes
4. Check the AI client's output panel for MCP connection errors

### "solution has no workflow defined"

If you see this error when running `scafctl run solution`:

```
Error: solution "my-solution" has no workflow defined; use 'scafctl run resolver' to execute resolvers without actions
```

This means the solution contains only resolvers and no `spec.workflow` section. Use `scafctl run resolver` instead:

```shell
# For solutions with ONLY resolvers (no spec.workflow):
scafctl run resolver -f ./my-solution.yaml -r key=value

# For solutions WITH actions (spec.workflow.actions):
scafctl run solution -f ./my-solution.yaml -r key=value
```

The `create_solution` MCP prompt instructs the AI to suggest the correct command based on whether the generated solution includes a workflow.

### Authentication Errors

If a tool returns an auth error, set up authentication before starting the server:

```shell
# Authenticate first
scafctl auth login <provider>

# Then start the server (or let the AI client start it)
scafctl mcp serve
```

The MCP server inherits the same auth context as the CLI. If `scafctl run solution` works with your credentials, the MCP server will too.

### Config Not Found

The MCP server uses the same config file as the CLI (`~/.scafctl/config.yaml` by default). If you use a custom config location:

```json
{
  "servers": {
    "scafctl": {
      "type": "stdio",
      "command": "scafctl",
      "args": ["mcp", "serve", "--config", "/path/to/config.yaml"]
    }
  }
}
```

### Proxy Configuration

If you are behind a corporate proxy, ensure proxy environment variables are available to the MCP server process. In VS Code, you can pass environment variables in the MCP configuration:

```json
{
  "servers": {
    "scafctl": {
      "type": "stdio",
      "command": "scafctl",
      "args": ["mcp", "serve"],
      "env": {
        "HTTP_PROXY": "http://proxy.example.com:8080",
        "HTTPS_PROXY": "http://proxy.example.com:8080",
        "NO_PROXY": "localhost,127.0.0.1,.local"
      }
    }
  }
}
```

## Advanced Features

### Transport Protocols

The MCP server supports three transport protocols:

```shell
# Default: stdio (JSON-RPC 2.0 over stdin/stdout)
scafctl mcp serve

# SSE: Server-Sent Events over HTTP (loopback default)
scafctl mcp serve --transport sse --addr 127.0.0.1:8080

# HTTP: Streamable HTTP transport (loopback default)
scafctl mcp serve --transport http --addr 127.0.0.1:8080

# Non-loopback bind requires bearer token authentication
SCAFCTL_MCP_AUTH_TOKEN=<secret> scafctl mcp serve --transport http --addr 0.0.0.0:8080

# Allow specific browser origins for HTTP/SSE transport
scafctl mcp serve --transport http --addr 127.0.0.1:8080 --allowed-origins https://app.example.com
```

SSE and HTTP transports default to loopback (`127.0.0.1:8080`) with Origin validation, wildcard CORS disabled, and Host DNS-rebinding protection enabled. Non-loopback binds require `SCAFCTL_MCP_AUTH_TOKEN` (clients send `Authorization: Bearer <token>`), and cross-origin browser access requires explicitly listing origins via `--allowed-origins`.

### Protocol Versions and Result Caching

The server speaks both protocol eras, negotiated transparently per client:

- **Legacy clients** (protocol versions before 2026-07-28) use the classic
  `initialize` handshake and get byte-identical responses to earlier releases.
- **Modern clients** (protocol version 2026-07-28 or later) may serve requests
  statelessly, carrying the protocol version in request `_meta`.

For modern clients the server advertises **SEP-2549 cache hints** on
`tools/list`, `prompts/list`, `resources/list`, and `resources/templates/list`
results: tool, prompt, and resource-template registrations are effectively
static for the lifetime of the server process, so clients may reuse a cached
list for 5 minutes instead of re-fetching the full tool catalog on every
turn. Resource *contents* (`resources/read`) are always hinted with
`ttlMs: 0` (revalidate every time) and private scope, because solution files
change on disk.

The hints are advisory metadata; no client configuration is needed.

### Structured Error Responses

All tool errors return structured JSON with machine-readable context:

```json
{
  "code": "INVALID_INPUT",
  "message": "'path' is required",
  "field": "path",
  "suggestion": "Provide the path to a solution file",
  "related": ["list_solutions", "scaffold_solution"]
}
```

Error codes include:

- `INVALID_INPUT` -- Bad or missing input arguments
- `NOT_FOUND` -- Requested resource doesn't exist
- `VALIDATION_ERROR` -- Content failed validation
- `LOAD_FAILED` -- Could not load or parse a file
- `EXECUTION_FAILED` -- Runtime execution error
- `AUTH_REQUIRED` -- Authentication needed
- `CONFIG_ERROR` -- Configuration issue

### Observability Hooks

The server includes built-in observability via hooks and middleware:

- **Request timing**: Every tool and resource call is timed and logged
- **Session tracking**: Client connections and disconnections are logged
- **Error tracking**: Failures include timing and context information

Enable detailed logging with:

```shell
scafctl mcp serve --log-file /tmp/scafctl-mcp.log
```

### Auto-Completion

MCP clients that support argument completion will receive suggestions for:

- **Provider names**: When a prompt or resource expects a provider name
- **Migration types**: composition, templates, split, tests, upgrade
- **Solution features**: resolvers, actions, transforms, validation, etc.
- **Solution names**: From the local catalog for resource template URIs
- **Lint rule names**: Available lint rules for the explain_lint_rule tool

### Contextual Tool Filtering

The server dynamically filters tools based on available capabilities:

- **Auth tools** (e.g., `auth_status`) are hidden when no auth handlers are configured
- **Catalog tools** (e.g., `catalog_list`) are hidden when no catalogs are configured
- **Provider tools** (e.g., `list_providers`) are hidden when no registry is available

This reduces noise and prevents AI agents from invoking tools that will always fail.

### Log Streaming

The server can stream structured log messages to connected clients in real-time during tool execution. This uses the MCP logging notification protocol, respecting the client's configured log level.

### Workspace Roots

For clients that support the MCP roots capability, the server can discover workspace root directories, enabling workspace-aware file operations.

### Working Directory (`cwd`) Parameter

All tools that accept file paths support an optional `cwd` parameter. This sets the working directory for path resolution without changing the server process's CWD:

```json
{
  "tool": "render_solution",
  "arguments": {
    "path": "solution.yaml",
    "cwd": "/Users/me/projects/my-app"
  }
}
```

This is the MCP equivalent of the CLI `--cwd` (`-C`) flag. It allows AI agents to specify the project context when the MCP server runs from a different directory. See the [cwd design doc](../../contributing/design/cwd.md) for which tools support it and design details.

### Sampling and Elicitation

The server supports two client interaction capabilities:

- **Sampling**: Request the client's LLM to generate text (e.g., for intelligent defaults)
- **Elicitation**: Request structured input from the user during tool execution

### Stdio Tuning

For high-throughput scenarios, you can tune the stdio transport:

```shell
scafctl mcp serve --worker-pool-size 4 --queue-size 200
```

## 10. Protocol Features

The MCP server leverages advanced protocol features from the MCP spec (2025-06-18) for a richer experience.

### Progress Notifications

Long-running tools (`preview_resolvers`, `run_solution_tests`, `dry_run_solution`) send real-time progress notifications. Clients that pass a `progressToken` in the request metadata will receive `notifications/progress` messages with step count, total, and human-readable descriptions.

### Icons

All tools, prompts, and resources include SVG icons via data URIs. MCP clients that support the `icons` field (VS Code, Claude Desktop, Cursor) display these alongside tool names for quick visual identification.

### Output Schemas

Key tools declare their output JSON Schema via `outputSchema`, enabling clients to validate and render structured output. This applies to `list_solutions`, `inspect_solution`, `preview_resolvers`, `get_version`, `evaluate_cel`, `auth_status`, `get_config`, `get_config_paths`, `lint_solution`, `render_solution`, and `dry_run_solution`.

### ResourceLink in Results

Tool results include `ResourceLink` items that point to related MCP resources:

- `inspect_solution` -> links to the solution's YAML, schema, and dependency graph resources
- `list_providers` -> link to the provider quick reference resource
- `preview_resolvers` -> links to the solution and its dependency graph

### Content Annotations

Some tool results annotate content items with audience hints (`user` vs `assistant`) and priority values. For example, `get_run_command` marks the command text for the assistant and the explanation for the user.

### Deferred Loading

Rarely-used tools (`show_snapshot`, `diff_snapshots`, `diff_solution`, `extract_resolver_refs`, `explain_lint_rule`) use deferred loading to reduce initial tool list size. They are still discoverable but load lazily.

### Elicitation

When `preview_resolvers` encounters parameter-type resolvers without provided values, it uses MCP elicitation to prompt the user for input interactively. This works with clients that support the `elicitation` capability.

### Roots Discovery

The `list_solutions` tool uses MCP roots to discover solution files in workspace directories when the catalog returns no results, enabling workspace-aware behavior.

### Resource Recovery

All resource handlers have automatic panic recovery (`WithResourceRecovery`), ensuring a panic in one resource handler doesn't crash the server.

## Next Steps

- [Provider Reference](../../reference/provider-reference.md) -- Complete documentation for all built-in providers
- [CEL Expressions Tutorial](../authoring/cel-tutorial.md) -- Master CEL expressions used in solutions
- [Catalog Tutorial](../../getting-started/catalog-tutorial.md) -- Manage your local solution catalog
- [Authentication Tutorial](../auth/auth-tutorial.md) -- Set up auth for cloud providers
