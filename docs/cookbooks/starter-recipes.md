---
title: "Starter Recipes (get examples)"
weight: 10
---

# Starter Recipes (`scafctl get examples`)

`scafctl` embeds a curated library of starter YAML solutions directly inside the CLI binary, so you can browse, inspect, and extract working examples offline without cloning the repository.

## List and Filter Recipes

```shell
# List all embedded examples
scafctl get examples

# Browse interactively with search and detail preview
scafctl get examples -i

# Filter by category (for example solutions, resolvers, actions)
scafctl get examples --category solutions
scafctl get examples --category resolvers

# Emit structured JSON for tooling or CEL filtering
scafctl get examples -o json
```

## Inspect or Extract a Recipe

Pass an exact path, `metadata.name`, directory slug, or unique partial match to print an example to stdout:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# View an example by path or slug
scafctl get examples resolvers/hello-world.yaml
scafctl get examples cel-basics

# Save a local copy to run and customize
scafctl get examples resolvers/hello-world.yaml > hello.yaml
scafctl run resolver -f hello.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# View an example by path or slug
scafctl get examples resolvers/hello-world.yaml
scafctl get examples cel-basics

# Save a local copy to run and customize
scafctl get examples resolvers/hello-world.yaml | Set-Content -Path hello.yaml
scafctl run resolver -f hello.yaml
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

When a query matches multiple recipes (such as `hello-world`), `scafctl` prints the matching candidate paths so you can pick the exact one you want.

## Hands-On Lab Tracks vs. Starter Recipes

- **`scafctl get examples`** extracts single-file starter YAML snippets embedded in the binary.
- **`scafctl run solution tutorials`** materializes complete multi-file hands-on lab workspaces (`README.md`, fixtures, templates, and functional tests) synced with the [Getting Started](../getting-started/_index.md) and [How-To Guides](../guides/_index.md) tracks.

## Next Steps

- [Catalog Solutions](catalog-solutions.md) -- Discover and run packaged multi-file solutions from OCI catalogs
- [Getting Started](../getting-started/getting-started.md) -- Walk through your first solution and action DAG
- [Mental Model & Execution Lifecycle](../concepts/mental-model-and-lifecycle.md) -- Understand resolvers, actions, and `ValueRef` forms
