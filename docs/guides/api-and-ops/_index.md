---
title: "REST API, MCP & Operations"
weight: 60
bookCollapseSection: true
---

# REST API, MCP & Operations

Guides for running the REST API server, integrating AI coding tools via MCP, managing local configuration, diagnosing setup issues, caching, logging, and telemetry.

- [REST API Server Guide](serve-tutorial.md) -- Start, configure, and call the `scafctl serve` REST API
- [API Mode Authentication](api-authentication.md) -- Authenticate callers and acquire downstream tokens in API mode
- [MCP Harness Setup Tutorial](mcp-init-tutorial.md) -- Register the MCP server across AI coding harnesses with `scafctl mcp init`
- [MCP Server Tutorial](mcp-server-tutorial.md) -- Expose live schemas, validation, and dry-run previews via `scafctl mcp serve`
- [Configuration Tutorial](config-tutorial.md) -- Manage application configuration
- [Environment Diagnostics Tutorial](doctor-tutorial.md) -- Check local setup health with `scafctl doctor`
- [Cache Tutorial](cache-tutorial.md) -- Manage cached data and reclaim disk space
- [Logging & Debugging Tutorial](logging-tutorial.md) -- Control log verbosity, format, and output
- [Telemetry Tutorial](telemetry-tutorial.md) -- Ship traces and metrics to Jaeger / Prometheus
