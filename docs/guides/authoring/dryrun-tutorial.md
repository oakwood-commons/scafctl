---
title: "Dry-Run"
weight: 65
aliases:
  - "/docs/tutorials/dryrun-tutorial/"
---

# Dry-Run

This tutorial covers using `--dry-run` to preview what a solution execution would do without performing any side effects.

## Overview

Dry-run mode resolves all values and builds an action execution plan, but never executes actions. This gives you a complete picture of what *would* happen:

```mermaid
flowchart LR
  A["<b>Solution</b><br/>(.yaml)"] --> B["<b>Dry-Run Generator</b><br/>Zero side effects"] --> C["<b>Plan Report</b><br/>Resolvers, actions, phases"]

  classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
  classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
  classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
  class A subtle
  class B primary
  class C accent
```

## When to Use Dry-Run

| Use Case | Scenario |
|----------|----------|
| **Pre-flight check** | Verify all resolvers produce expected values before executing actions |
| **Action plan review** | See the execution order, phases, and dependencies before running |
| **CI validation** | Assert resolver outputs in a pipeline without side effects |
| **Debugging** | Understand why a solution behaves unexpectedly by inspecting resolved values |
| **Documentation** | Generate a report of what a solution does for review or audit |

## CLI Usage

### Dry-Run a Full Solution

```shell
scafctl run solution -f solution.yaml --dry-run
```

This resolves all values and shows the action plan without executing any actions.

### Dry-Run with JSON Output

```shell
scafctl run solution -f solution.yaml --dry-run -o json
```

Returns a structured JSON report with resolver values, action plan, phases, and warnings.

### Dry-Run with Verbose Output

```shell
scafctl run solution -f solution.yaml --dry-run --verbose
```

Adds materialized inputs to each action in the report, showing exactly what values were resolved for each provider.

## Example Walkthrough

> [!TIP]
> **Ready-to-run lab files:** Materialize `basic-dryrun.yaml`, `conditional-dryrun.yaml`, and an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=core/dryrun
> cd scafctl-tutorials/core/dryrun
> ~~~

### Step 1: Inspect the Example Solution

<!-- tutorial-file: core/dryrun/basic-dryrun.yaml -->
```yaml
# Run: scafctl run solution -f basic-dryrun.yaml --dry-run
# Run: scafctl run solution -f basic-dryrun.yaml --dry-run -o json
# Run: scafctl run solution -f basic-dryrun.yaml --dry-run --verbose

apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-demo
  displayName: Dryrun Demo
  category: developer-tools
  tags:
    - dry-run
    - preview
  description: |
    Dry-run WhatIf report showing what a solution would do without performing
    side effects. Resolvers execute normally (side-effect-free) to provide
    real data for accurate WhatIf messages.

bundle:
  plugins:
    - name: exec
      kind: provider
      version: latest

spec:
  resolvers:
    greeting:
      description: Greeting message
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Hello, World!"

    target:
      description: Deployment target
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "staging"

    port:
      description: Service port
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 8080

    endpoint:
      description: Computed service endpoint
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'https://' + _.target + '.example.com:' + string(_.port)"

  workflow:
    actions:
      greet:
        description: Print greeting
        provider: exec
        inputs:
          command: echo
          args:
            - tmpl: "{{ .greeting }}"

      deploy:
        description: Deploy service to target
        dependsOn:
          - greet
        provider: exec
        inputs:
          command: echo
          args:
            - tmpl: "Deploying to {{ .endpoint }}"
```
<!-- /tutorial-file -->

This solution has four resolvers (`greeting`, `target`, `port`, `endpoint`) and two actions (`greet`, `deploy`).

### Step 2: Run Dry-Run

```shell
scafctl run solution -f basic-dryrun.yaml --dry-run
```

The output shows:
- **WhatIf messages** -- Each action's provider-generated description of what it would do (e.g., `Would execute via auto shell: echo 'Hello, World!'`)
- **Action Plan** -- Execution order (`greet` in phase 1, `deploy` in phase 2 after `greet`)
- **No side effects** -- The `echo` commands are never executed

### Step 3: JSON Output for Automation

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl run solution -f basic-dryrun.yaml --dry-run -o json | jq .
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
scafctl run solution -f basic-dryrun.yaml --dry-run -o json | ConvertFrom-Json
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

The JSON report contains:

```json
{
  "dryRun": true,
  "solution": "dryrun-demo",
  "version": "0.0.0-dev",
  "hasWorkflow": true,
  "actionPlan": [
    {
      "name": "greet",
      "provider": "exec",
      "description": "Print greeting",
      "wouldDo": "Would execute via auto shell: echo 'Hello, World!'",
      "phase": 1,
      "section": "actions"
    },
    {
      "name": "deploy",
      "provider": "exec",
      "description": "Deploy service to target",
      "wouldDo": "Would execute via auto shell: echo 'Deploying to https://staging.example.com:8080'",
      "phase": 2,
      "section": "actions",
      "dependencies": ["greet"]
    }
  ],
  "totalActions": 2,
  "totalPhases": 2
}
```

### Step 4: Conditional Actions

```shell
scafctl run solution -f conditional-dryrun.yaml --dry-run -o json
```

This example shows how dry-run reports conditional (`when`) actions and `finally` blocks. The action plan includes the `when` expression so you can see which conditions will be evaluated at runtime.

## Dry-Run Report Structure

| Field | Description |
|-------|-------------|
| `dryRun` | Always `true` |
| `solution` | Solution name from metadata |
| `version` | Solution version |
| `hasWorkflow` | Whether the solution defines a workflow |
| `actionPlan` | Ordered list of WhatIf actions with phase, provider, whatIf message, dependencies |
| `totalActions` | Total number of actions |
| `totalPhases` | Total execution phases |
| `warnings` | Issues like graph build failures |

### WhatIf Action Fields

| Field | Description |
|-------|-------------|
| `name` | Action name |
| `provider` | Provider name |
| `wouldDo` | Provider-generated description of what this action would do |
| `phase` | Execution phase number |
| `section` | Workflow section (`actions` or `finally`) |
| `description` | Action description (if set) |
| `dependencies` | Actions this depends on |
| `when` | Conditional expression (if set) |
| `materializedInputs` | Resolved inputs (only with `--verbose`) |
| `deferredInputs` | Inputs deferred until runtime |

## Using with Snapshots

Dry-run shows what *would* happen; snapshots capture what *did* happen. Combine them:

```shell
# Preview what will happen
scafctl run solution -f solution.yaml --dry-run -o json > plan.json

# Execute and capture the result
scafctl run resolver -f solution.yaml --snapshot --snapshot-file=actual.json

# Compare plan vs actual if needed
```

## CI Pipeline Integration

Use dry-run in CI to validate solutions without side effects:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Verify all resolvers resolve successfully
output=$(scafctl run solution -f solution.yaml --dry-run -o json)
warnings=$(echo "$output" | jq '.warnings | length')

if [ "$warnings" -gt 0 ]; then
  echo "Dry-run reported warnings:"
  echo "$output" | jq '.warnings[]'
  exit 1
fi
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Verify all resolvers resolve successfully
$output = scafctl run solution -f solution.yaml --dry-run -o json
$parsed = $output | ConvertFrom-Json
$warnings = $parsed.warnings.Count

if ($warnings -gt 0) {
  Write-Output "Dry-run reported warnings:"
  $parsed.warnings
  exit 1
}
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Working Directory Override

Use `--cwd` (`-C`) to run a dry-run against a solution in a different directory:

```shell
# Dry-run a solution from another directory
scafctl --cwd /path/to/project run solution -f solution.yaml --dry-run

# Short form
scafctl -C /path/to/project run solution -f solution.yaml --dry-run -o json
```

All relative paths in the solution (file references, templates, etc.) resolve against the `--cwd` directory.

## See Also

- [Mental Model & Execution Lifecycle](../../concepts/mental-model-and-lifecycle.md#--dry-run-execution-semantics) -- How `--dry-run` evaluates resolvers while deferring actions and credentials
- [Glossary](../../concepts/glossary.md) -- Terms and definitions
- [Snapshots](../state-and-snapshots/snapshots-tutorial.md) -- Capture and compare runtime execution state
- [Solution Diff](../state-and-snapshots/soldiff-tutorial.md) -- Structural comparison of solution files
- [examples/dryrun/](https://github.com/oakwood-commons/scafctl/tree/main/examples/dryrun) -- Example solution files for dry-run
