---
title: "Implementation Gaps"
weight: 99
aliases:
  - "/docs/design/implementation-gaps/"
---

# Implementation Gaps

> This document tracks design features that are **deferred or partially diverging** from design specs. Implemented items belong directly in their domain specs and user guides.

---

## Deferred (Planned for Future)

### Conditional Retry (`retryIf`)

**Source:** [actions.md](actions.md)

Retry policies with a `retryIf` condition to retry only on specific error types. Requires an `__error` namespace with `message`, `statusCode`, `code`, `retryable`, and `attempt` fields.

### Matrix Strategy

**Source:** [actions.md](actions.md)

Parallel expansion across multiple dimensions (for example, `region x environment`). Supports `exclude` and `include` modifiers. Only available in `workflow.actions`.

### Action Alias

**Source:** [actions.md](actions.md)

Short alias for action references in expressions (for example, `config.results.endpoint` instead of `__actions.fetchConfiguration.results.endpoint`).

### Future Catalog Artifact Types

**Source:** [catalog.md](catalog.md)

Additional artifact types beyond solutions, providers, and auth handlers as the catalog evolves.

### Extended Plugin Capabilities

**Source:** [plugins.md](plugins.md)

Plugins expose providers and auth handlers. Future capability types may include provider sets, schemas, and validation helpers.

### Future Provider Capabilities

**Source:** [providers.md](providers.md)

The capability model is designed for extension. Future capabilities may include: `caching`, `streaming`, `batch`, `webhook`.

### Catalog Regression Testing (`scafctl pipeline`)

**Source:** [functional-testing.md](functional-testing.md)

A command that executes functional tests across solutions in a remote catalog, enabling validation that changes do not break published solutions.

---

## Divergences & Remaining Gaps

### CLI Command Structure vs Design Tree

**Source:** [cli-contributing.md](cli-contributing.md)

All catalog operations (`push`, `pull`, `tag`, `save`, `load`, `inspect`, `list`, `delete`, `prune`) live under `scafctl catalog <verb>` rather than top-level verbs shown in early sketches.
