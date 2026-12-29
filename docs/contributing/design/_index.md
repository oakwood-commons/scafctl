---
title: "Design"
weight: 20
bookCollapseSection: true
aliases:
  - "/docs/design/"
---

# Design Documentation

Architecture and design documentation for scafctl.

## Core Architecture

- [Solutions](solutions.md) -- Solutions architecture
- [Resolvers](resolvers.md) -- Resolver system design
- [Providers](providers.md) -- Provider framework design
- [Parameterized Provider Calls](parameterized-calls.md) -- Reusable, argument-driven call definitions (`spec.calls`)
- [Actions](actions.md) -- Actions system design
- [Effective Solution Rendering](effective-solution-render.md) -- Deterministic post-compose document rendering for fidelity diffing
- [Authentication](auth.md) -- Authentication architecture
- [Custom Browser Authentication Pages](auth-callback-pages.md) -- Customizing or replacing OAuth callback pages from an embedder
- [Embedding Guide](embedding.md) -- White-label root and subcommand embedding, air-gapped toggles, and OTLP/HTTP telemetry
- [Embedder Catalog Defaults](embedder-catalog-defaults.md) -- Reserved catalog enforcement and organization catalog defaults
- [CEL Integration](cel.md) -- CEL expression language integration
- [Go-Template Embedder Functions](gotmpl-embedder-funcs.md) -- Registering custom Go-template functions from an embedder
- [Catalog](catalog.md) -- Catalog system design
- [CLI](cli.md) -- Command-line interface design
- [Plugins](plugins.md) -- Plugin system architecture and auto-fetch
- [Plugin Protocol Contract](plugin-protocol-contract.md) -- Version layers, compatibility of older and newer plugins, unknown-field policy, and rules for changing the protocol
- [Testing](testing.md) -- Testing strategy and patterns
- [Miscellaneous](misc.md) -- Cross-cutting design considerations

## Architecture Decision Records

- [Solution Provider](solution-provider.md) -- Solution provider design
- [Catalog Build Bundling](catalog-build-bundling.md) -- Solution file bundling
- [Catalog CLI Design Decision](catalog-cli-design-decision.md) -- ADR: push/pull reference patterns
- [JSON Schema Migration](jsonschema-migration-decision.md) -- ADR: provider schema approach
- [Future Enhancements](future-enhancements.md) -- Planned features and enhancements

## MCP & AI Integration

- [MCP Server](mcp-server.md) -- MCP server architecture and tool design
- [MCP Server Enhancements](mcp-server-enhancements.md) -- Enhanced tools, prompts, resources, and CLI parity
- [MCP Server Implementation Guide](mcp-server-implementation-guide.md) -- Implementation patterns and conventions

## REST API

- [API Surface](api-surface.md) -- REST API endpoint reference and design
- [Web API Implementation Plan](web-api-implementation-plan.md) -- Implementation plan and architecture

## Auth & Infrastructure

- [Entra Auth Implementation](entra-auth-implementation.md) -- Microsoft Entra ID authentication
- [GCP Auth Handler](gcp-auth-handler.md) -- Google Cloud Platform authentication
- [GitHub Auth Handler](github-auth-handler.md) -- GitHub authentication
- [Kubernetes / OpenShift Auth](kubernetes-auth.md) -- Exec-credential bridge and cluster-resolver hook
- [Kubeconfig Provider Implementation Plan](kubeconfig-provider-implementation-plan.md) -- Phase 2 plan for the kubeconfig provider plugin
- [State](state/_index.md) -- State management design

## Contributing

- [CLI Contributing](cli-contributing.md) -- How to implement CLI commands
- [Hugo Guide](../hugo-guide.md) -- How to work on the documentation site
