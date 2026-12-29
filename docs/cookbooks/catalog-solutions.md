---
title: "Catalog Solutions"
weight: 20
---

# Out-of-the-Box Catalog Solutions

Catalog solutions package multi-file YAML, templates, plugin dependencies, and functional tests into versioned OCI artifacts (`name@version`) you can inspect and run directly by name.

## Discover Available Solutions

```shell
# List solutions across local, default, and official catalogs
scafctl get solutions

# Browse catalog solutions interactively
scafctl get solutions -i

# Limit discovery to your local catalog or a specific remote catalog
scafctl get solutions -c local
scafctl catalog list --origin built --kind solution
scafctl catalog list --catalog official
scafctl catalog search tutorials
```

## Inspect Usage Before Running

Use `--usage` to see a solution's consumer-facing synopsis, parameters, defaults, allowed values, and runnable entrypoint actions without inspecting raw YAML:

```shell
# Show usage summary for a catalog solution
scafctl get solution tutorials --usage

# Scope usage to a single workflow action, or include internal steps
scafctl get solution my-solution --usage -a deploy
scafctl get solution my-solution --usage --all

# Inspect full metadata, resolvers, and file dependencies
scafctl get solution my-solution@1.0.0 -o json
```

## Run Official & Local Solutions

Reference a catalog solution by bare name (resolves latest) or pinned version (`name@version`):

```shell
# Run the interactive tutorials workspace generator
scafctl run solution tutorials track=getting-started/01-getting-started

# Preview what a catalog solution will do before executing side effects
scafctl run solution my-solution@1.0.0 --dry-run

# Prompt interactively for parameters and preview the command
scafctl run solution my-solution@1.0.0 --interactive-params
```

## Pull, Extract, or Compare Versions

```shell
# Pull a remote catalog solution into your local catalog
scafctl catalog pull my-solution@1.0.0

# Extract a bundled solution's files to inspect or customize locally
scafctl extract bundle my-solution@1.0.0 --output-dir ./my-solution

# Compare two catalog versions side by side
scafctl diff bundle my-solution@1.0.0 my-solution@2.0.0 -i
```

## Next Steps

- [Starter Recipes (`get examples`)](starter-recipes.md) -- Single-file YAML recipes embedded in the CLI
- [Catalog Tutorial](../getting-started/catalog-tutorial.md) -- Package, push, pull, and share your own solutions
- [Authoring & Publishing Catalog Solutions](../guides/packaging/publishing-solutions-tutorial.md) -- Production packaging, testing, and Cosign signing
