# MCP Server

This lab folder contains client configuration snippets for VS Code, Claude Desktop, Cursor, and Windsurf plus a sample solution (`solution.yaml`) for exercising `{{ .bin }} mcp serve` tools.

## Files

- `vscode-mcp.json`: VS Code workspace configuration (`.vscode/mcp.json`).
- `claude-desktop-config.json`: Claude Desktop configuration snippet.
- `cursor-mcp.json`: Cursor workspace configuration (`.cursor/mcp.json`).
- `windsurf-mcp.json`: Windsurf workspace configuration (`.windsurf/mcp.json`).
- `solution.yaml`: Sample `greeting-service` solution for `inspect_solution`, `lint_solution`, `render_solution`, and `preview_resolvers`.

## Verify MCP Server and Sample Solution

~~~{{ .shell }}
# Goal: Inspect MCP server capabilities and verify the sample `greeting-service` solution locally.
{{ .bin }} mcp serve --info
{{ .bin }} validate -f solution.yaml
{{ .bin }} render solution -f solution.yaml
{{ .bin }} run solution -f solution.yaml -r username=Alice -r style=formal
~~~

Takeaway: The exact inspection and rendering operations exposed to AI clients work identically via the CLI.

## Send a Raw JSON-RPC Initialize Request

~~~{{ .shell }}
# Goal: Verify stdio MCP framing by sending an `initialize` JSON-RPC handshake directly to `mcp serve`.
{{ if .isWindows }}Write-Output '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}' | {{ .bin }} mcp serve{{ else }}echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}' | {{ .bin }} mcp serve{{ end }}
~~~

Takeaway: Piped JSON-RPC input lets you smoke-test MCP protocol initialization without an external IDE client.
