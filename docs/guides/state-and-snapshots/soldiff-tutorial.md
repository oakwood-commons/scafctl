---
title: "Solution Diff"
weight: 30
aliases:
  - "/docs/tutorials/soldiff-tutorial/"
---

This tutorial covers comparing two solution files structurally to understand what changed between versions. The `soldiff` package detects additions, removals, and modifications across metadata, resolvers, actions, and testing sections.

## Overview

Solution diffing answers the question: **"What structurally changed between two versions of a solution?"** Unlike `git diff` which shows text changes, `soldiff` understands the solution schema and reports meaningful structural differences.

```mermaid
flowchart LR
    V1["<b>Version 1</b><br/>solution-v1.yaml"] --> C["<b>Structural Diff</b><br/>soldiff.Compare()"]
    V2["<b>Version 2</b><br/>solution-v2.yaml"] --> C
    C --> R["<b>Diff Output</b><br/>changes, summary"]

    classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
    classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
    classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
    class V1,V2 subtle
    class C primary
    class R accent
```

## When to Use Solution Diff

| Use Case | Scenario |
|----------|----------|
| **Code review** | Review structural impact of solution YAML changes before merging |
| **Configuration drift** | Detect when a deployed solution has drifted from the expected baseline |
| **Refactoring validation** | Confirm a refactor didn't accidentally add/remove resolvers or actions |
| **Version comparison** | Compare v1 and v2 of a solution to document what changed |

## CLI Usage

### Basic Comparison

```shell
scafctl diff solution -f solution-v1.yaml -f solution-v2.yaml
```

Output:
```
Diff (solution): solution-v1.yaml -> solution-v2.yaml

~ metadata.description: "Baseline solution..." -> "Updated version..."
~ metadata.name: "soldiff-demo-v1" -> "soldiff-demo-v2"
~ metadata.version: "1.0.0" -> "2.0.0"
+ spec.resolvers.health_check_url: null
~ spec.resolvers.replicas.description: "Number of replicas" -> "Number of replicas (scaled up)"
~ spec.workflow.actions.deploy.description: "Deploy the application" -> "Deploy the application with health check"
+ spec.workflow.actions.verify: null

Summary: 7 changes (+2 added, ~5 modified, -0 removed)
```

### Interactive Side-by-Side Diff (`-i`)

Pass `-i` to explore differences in a side-by-side `Before / After` terminal viewer with `/` search and change-kind cycling (`c`), or pass `-w` / `-e` to filter the flattened change list with CEL:

```shell
scafctl diff solution -f solution-v1.yaml -f solution-v2.yaml -i
```

![Interactive side-by-side solution diff viewer](/images/tutorials/soldiff-side-by-side.svg)

### JSON Output

```shell
scafctl diff solution -f solution-v1.yaml -f solution-v2.yaml -o json
```

Returns structured JSON with `changes` array and `summary` object -- useful for CI pipelines and programmatic processing.

## Example Walkthrough

> [!TIP]
> **Ready-to-run lab files:** Materialize `solution-v1.yaml`, `solution-v2.yaml`, and an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=core/soldiff
> cd scafctl-tutorials/core/soldiff
> ~~~

### Step 1: Inspect the Two Solution Versions

`solution-v1.yaml`:

<!-- tutorial-file: core/soldiff/solution-v1.yaml -->
```yaml
# Run: scafctl diff solution -f solution-v1.yaml -f solution-v2.yaml
# Run: scafctl diff solution -f solution-v1.yaml -f solution-v2.yaml -o json

apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: soldiff-demo-v1
  version: "1.0.0"
  displayName: Soldiff Demo (v1)
  category: developer-tools
  tags:
    - diff
  description: |
    Baseline solution for diff demonstration. Compare structurally against
    solution-v2.yaml to review changes before deploying.

spec:
  resolvers:
    app_name:
      description: Application name
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "my-service"

    replicas:
      description: Number of replicas
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 2

    environment:
      description: Target environment
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "staging"

  workflow:
    actions:
      deploy:
        description: Deploy the application
        provider: exec
        inputs:
          command:
            expr: "'echo Deploying ' + _.app_name + ' with ' + string(_.replicas) + ' replicas to ' + _.environment"
```
<!-- /tutorial-file -->

`solution-v2.yaml`:

<!-- tutorial-file: core/soldiff/solution-v2.yaml -->
```yaml
# Run: scafctl diff solution -f solution-v1.yaml -f solution-v2.yaml

apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: soldiff-demo-v2
  version: "2.0.0"
  displayName: Soldiff Demo (v2)
  category: developer-tools
  tags:
    - diff
  description: |
    Updated version with scaling and monitoring changes. Compare against
    solution-v1.yaml to see a modified resolver, a new resolver, and an
    updated action.

spec:
  resolvers:
    app_name:
      description: Application name
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "my-service"

    replicas:
      description: Number of replicas (scaled up)
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 5

    environment:
      description: Target environment
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "production"

    # New resolver added in v2
    health_check_url:
      description: Health check endpoint
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'https://' + _.app_name + '.example.com/healthz'"

  workflow:
    actions:
      deploy:
        description: Deploy the application with health check
        provider: exec
        inputs:
          command:
            expr: "'echo Deploying ' + _.app_name + ' with ' + string(_.replicas) + ' replicas to ' + _.environment"

      # New action added in v2
      verify:
        description: Verify deployment health
        dependsOn:
          - deploy
        provider: exec
        inputs:
          command:
            expr: "'echo Checking health at ' + _.health_check_url"
```
<!-- /tutorial-file -->

### Step 2: Compare Them

```shell
scafctl diff solution -f solution-v1.yaml -f solution-v2.yaml
```

The diff shows all 7 changes:
- `metadata.name` changed from `soldiff-demo-v1` to `soldiff-demo-v2`
- `metadata.version` changed from `1.0.0` to `2.0.0`
- `metadata.description` changed
- `spec.resolvers.replicas.description` changed
- `spec.resolvers.health_check_url` was added (new resolver)
- `spec.workflow.actions.deploy.description` changed
- `spec.workflow.actions.verify` was added (new action)

### Step 3: Use in CI

In a CI pipeline, use JSON output to assert no unexpected changes:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Fail if any resolvers were removed
diff_output=$(scafctl diff solution -f baseline.yaml -f current.yaml -o json)
removed=$(echo "$diff_output" | jq '.summary.removed')
if [ "$removed" -gt 0 ]; then
  echo "ERROR: Resolvers were removed!"
  exit 1
fi
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Fail if any resolvers were removed
$diff_output = scafctl diff solution -f baseline.yaml -f current.yaml -o json
$parsed = $diff_output | ConvertFrom-Json
if ($parsed.summary.removed -gt 0) {
  Write-Output "ERROR: Resolvers were removed!"
  exit 1
}
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## What Gets Compared

The diff compares these structural elements:

| Section | What's Compared |
|---------|----------------|
| `metadata` | `name`, `description`, `version` |
| `spec.resolvers` | Resolver existence, `type`, `description`, primary provider |
| `spec.workflow.actions` | Action existence, `provider`, `description` |
| `spec.workflow.finally` | Action existence |
| `spec.workflow` | Added/removed as a whole |
| `spec.testing.cases` | Test case existence |
| `spec.testing` | Added/removed as a whole |

## Programmatic Usage

```go
import "github.com/oakwood-commons/scafctl/pkg/soldiff"

// Compare from files
result, err := soldiff.CompareFiles(ctx, "v1.yaml", "v2.yaml")
if err != nil {
    return err
}

// Or compare in-memory solutions
result := soldiff.Compare(solutionA, solutionB)

// Inspect results
fmt.Printf("Changes: %d\n", result.Summary.Total)
for _, c := range result.Changes {
    fmt.Printf("  %s %s\n", c.Type, c.Field)
}
```

## Combining with Bundles and Snapshots

All three `diff` subcommands (`solution`, `bundle`, and `snapshot`) share the same `-i` side-by-side `Before / After` viewer:

```shell
# 1. Compare solution structure in static view or side-by-side Before / After TUI
scafctl diff solution -f v1.yaml -f v2.yaml
```

```shell
scafctl diff solution -f v1.yaml -f v2.yaml -i
```

```shell
# 2. Compare bundled catalog versions interactively
scafctl diff bundle my-app@1.0.0 my-app@2.0.0 -i
```

```shell
# 3. Capture and compare runtime resolver snapshots
scafctl run resolver -f v1.yaml --snapshot --snapshot-file=before.json
scafctl run resolver -f v2.yaml --snapshot --snapshot-file=after.json
scafctl diff snapshot before.json after.json
```

```shell
scafctl diff snapshot before.json after.json -i
```

## See Also

- [Snapshots](snapshots-tutorial.md) -- Runtime snapshot capture and comparison
- [Dry-Run](../authoring/dryrun-tutorial.md) -- Preview execution without side effects
- [examples/soldiff/](https://github.com/oakwood-commons/scafctl/tree/main/examples/soldiff) -- Example solution files for diffing
