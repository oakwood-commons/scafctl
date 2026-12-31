---
title: "Starter Examples (get examples)"
weight: 10
aliases:
  - "/docs/cookbooks/starter-recipes/"
---

# Starter Examples (`scafctl get examples` and `scafctl new solution --from-example`)

`scafctl` embeds a curated library of starter YAML solutions directly inside the CLI binary, so you can browse, inspect, and bootstrap working workflows offline without cloning the repository.

## List and Filter Starter Examples

```shell
# List all embedded examples
scafctl get examples
```

```shell
# Browse interactively with search and detail preview
scafctl get examples -i
```

```shell
# Filter by category (for example solutions, resolvers, actions)
scafctl get examples --category solutions
```

```shell
# Emit structured JSON for tooling or CEL filtering
scafctl get examples -o json
```

## Bootstrap or Inspect an Example

Bootstrap a local solution directly with `scafctl new solution --from-example`, or print any embedded example to stdout with `scafctl get examples`:

```shell
# Bootstrap a local file directly from a starter example
scafctl new solution my-config --from-example render-config --output-file my-config.yaml
```

```shell
# Validate the bootstrapped solution
scafctl validate -f my-config.yaml
```

```shell
# Run the bootstrapped solution
scafctl run solution -f my-config.yaml
```

```shell
# Print any embedded example to stdout
scafctl get examples resolvers/hello-world.yaml
```

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Save an embedded example to a local file via stdout redirection
scafctl get examples cel-basics > cel-basics.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Save an embedded example to a local file via stdout
scafctl get examples cel-basics | Set-Content -Path cel-basics.yaml
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

When a `scafctl get examples` query matches multiple examples (such as `child`), `scafctl` prints the matching candidate paths so you can pick the exact one you want. Passing `--name` / a positional name, `-d`/`--description`, or `--version` with `--from-example` updates `metadata` while preserving the example's inline copy-and-customize comments.

## Curated Starter Examples

These multi-concept starter examples replace common 30-80 line shell and scripting wrappers with declarative, testable YAML:

| Starter Example | Replaces | Key Features & Providers | Bootstrap Command |
| --- | --- | --- | --- |
| `render-config` | `envsubst`, `jq --arg`, cross-OS `sed -i` | Typed `parameter` + `env` fallbacks, `validation`, `go-template`, idempotent `file` write | `scafctl new solution my-config --from-example render-config --output-file my-config.yaml` |
| `deep-merge-config` | Recursive `jq` merges and `yq` scripts | `file` `operation: merge` (`json`, `yaml`, `lines`) with `.bak` backups and `onConflict: skip` | `scafctl new solution my-merge --from-example deep-merge-config --output-file my-merge.yaml` |
| `poll-until-healthy` | `curl` + `sleep` readiness loops | `http` `poll` (`until`, `failWhen`), exponential `retry`, `acceptableStatusCodes` | `scafctl new solution my-wait --from-example poll-until-healthy --output-file my-wait.yaml` |
| `paginated-api-export` | `curl` + `jq` + Python pagination glue | `http` `pagination` + CEL filter/map/`sort.objects` exported to YAML and JSON | `scafctl new solution my-export --from-example paginated-api-export --output-file my-export.yaml` |
| `layered-app-config` | Ad-hoc env overlay merge scripts | CEL `map.merge`, environment-gated `validation` (`when:`), `render solution --snapshot` diffing | `scafctl new solution my-layers --from-example layered-app-config --output-file my-layers.yaml` |
| `parallel-repo-checks` | Platform-specific `Makefile`/bash CI wrappers | `actions.yaml` parallel embedded-shell (`shell: auto`) DAG with `when:` and `finally` cleanup | `scafctl new solution --from-example parallel-repo-checks --output-file actions.yaml` |

## Hands-On Lab Tracks vs. Starter Examples

- **`scafctl get examples` / `scafctl new solution --from-example`** inspect and materialize curated single-file YAML examples embedded in the binary.
- **`scafctl run solution scafctl-tutorials`** materializes complete multi-file hands-on lab workspaces (`README.md`, fixtures, templates, and functional tests) synced with the [Getting Started](../getting-started/_index.md) and [How-To Guides](../guides/_index.md) tracks.

## Next Steps

- [Catalog Solutions](catalog-solutions.md) -- Discover and run packaged multi-file solutions from OCI catalogs
- [Getting Started](../getting-started/getting-started.md) -- Walk through your first solution and action DAG
- [Mental Model & Execution Lifecycle](../concepts/mental-model-and-lifecycle.md) -- Understand resolvers, actions, and `ValueRef` forms
