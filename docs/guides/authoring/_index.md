---
title: "Authoring, Testing & Validation"
weight: 10
bookCollapseSection: true
---

# Authoring, Testing & Validation

Guides for scaffolding solutions, iterating quickly on expressions, validating rules, testing deterministically, and integrating editor tooling.

- [Solution Scaffolding](scaffolding-tutorial.md) -- Create new solutions with `scafctl new solution`
- [Auto-Discovery](auto-discovery-tutorial.md) -- How `scafctl` locates solution and action files without `-f`
- [CEL Expressions](cel-tutorial.md) -- Filter, transform, and validate data with CEL
- [CLI Output Formats & Filtering](output-formats-and-filtering.md) -- Shape-aware `-o auto`, output formats, `-e`/`-w` filtering, and `-i` TUI views
- [Run Resolver](run-resolver-tutorial.md) -- Debug and inspect resolver execution
- [Running Providers](run-provider-tutorial.md) -- Test providers in isolation
- [Parameterized Calls](calls-tutorial.md) -- Define reusable, argument-driven provider requests with `spec.calls`
- [Reference-Data Lookups](reference-data-lookups.md) -- Look up taxonomy values from inline, file, or HTTP datasets
- [Parameter UI Schema](ui-schema-tutorial.md) -- Generate JSON Schemas and UI widget overrides with `scafctl get schema`
- [Expression Evaluation](eval-tutorial.md) -- Test CEL expressions and Go templates from the CLI
- [Validation Patterns](validation-patterns-tutorial.md) -- Input constraints, runtime validation, and common CEL/regex patterns
- [Solution Validation & Rules](linting-tutorial.md) -- Validate solutions, explore rules, and auto-fix findings
- [Functional Testing](functional-testing.md) -- Write and run automated sandbox tests for your solutions
- [Dry-Run](dryrun-tutorial.md) -- Preview a solution's action plan without executing side effects
- [Refactoring](refactor-tutorial.md) -- Source-preserving symbol renames with `scafctl refactor rename`
- [Language Server (LSP)](lsp-tutorial.md) -- Run `scafctl lsp` for in-editor diagnostics and completion
