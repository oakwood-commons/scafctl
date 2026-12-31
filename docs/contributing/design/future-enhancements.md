---
title: "Future Enhancements"
weight: 13
aliases:
  - "/docs/design/future-enhancements/"
---

# Future Enhancements

Consolidated index of unbuilt planned enhancements across design docs. Each entry links back to its source design doc for context.

---

## Actions

Source: [actions.md](actions.md)

### Conditional Retry (`retryIf`)

Retry policies could support a `retryIf` condition to retry only on specific error types (rate limits, server errors). Introduces an `__error` namespace with `message`, `statusCode`, `code`, `retryable`, and `attempt` fields.

### Matrix Strategy

Parallel expansion across multiple dimensions (for example, `region x environment`). Supports `exclude` and `include` modifiers for fine-grained control. Only available in `workflow.actions`.

### Action Alias

Actions could declare a short alias for readable expression references (for example, `config.results.endpoint` instead of `__actions.fetchConfiguration.results.endpoint`).

---

## Catalog

Source: [catalog.md](catalog.md)

### Future Artifact Types

Additional artifact types beyond solutions, providers, and auth handlers.

---

## Plugins

Source: [plugins.md](plugins.md)

### Extended Plugin Capabilities

Plugins currently expose providers and auth handlers. Future capability types may include provider sets, schemas, and validation helpers.

---

## Providers

Source: [providers.md](providers.md)

### Future Provider Capabilities

The capability model is designed for extension. Future capabilities may include:

- `caching` -- Provider supports result caching
- `streaming` -- Provider supports streaming data
- `batch` -- Provider supports batch operations
- `webhook` -- Provider can receive webhook notifications

---

## Functional Testing

Source: [functional-testing.md](functional-testing.md)

### Catalog Regression Testing (`scafctl pipeline`)

A future command that executes functional tests across solutions in a remote catalog, fetching matching solutions, extracting bundled test files, and reporting aggregate results.
