---
title: "Reference"
weight: 5
bookCollapseSection: true
---

# Reference

Authoritative lookup documentation for CLI commands, YAML schemas, providers, expressions, validation rules, and REST API endpoints.

- [CLI, Schema, Functions & Rules Overview](cli-and-lookups.md) -- Command grammar, reserved flags, exit codes, and live CLI/MCP lookup commands
- [CLI Command Reference](cli-reference.md) -- Auto-generated reference for every `scafctl` command, subcommand, flag, and example
- [Solution YAML Schema Reference](solution-schema-reference.md) -- Auto-generated field tables for `solution`, `spec`, `resolver`, `workflow`, `action`, `valueref`, and `function`
- [Built-In Provider & Official Catalog Reference](builtin-providers-reference.md) -- Auto-generated input/output schemas for all 11 built-in providers plus the official plugin provider and auth handler catalog manifests
- [Provider Reference](provider-reference.md) -- Narrative usage guides and examples for the 13 official plugin providers alongside deep-dive usage notes (`http` pagination/polling, `go-template` ignored blocks, `parameter` read modes, and `forEach`)
- [Provider Output Shapes](provider-output-shapes.md) -- Quick reference for provider output data shapes
- [CEL Functions & Context Variables Reference](cel-reference.md) -- Auto-generated phase matrix for injected context variables (`_`, `__self`, `__actions`, etc.) and all CEL functions
- [Go Template Functions Reference](go-template-reference.md) -- Auto-generated custom `scafctl` and Sprig v3 Go-template functions
- [Validation & Lint Rules Reference](lint-rules-reference.md) -- Auto-generated catalog of every validation and lint rule with rationale and fixes
- [REST API Reference](api-reference.md) -- Endpoints, OpenAPI export, server configuration schema, and middleware stack
