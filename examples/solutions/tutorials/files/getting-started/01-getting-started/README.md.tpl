# Getting Started

This lab folder contains the runnable solutions for Lesson 01 (`hello.yaml` and `action-deps.yaml`).

## Files

- `hello.yaml`: Minimal resolver + action solution (`static` + `exec`).
- `action-deps.yaml`: Parallel fan-out (`lint`, `test`) and fan-in (`package`) with `__actions` inference and `dependsOn`.

## Run the Solutions

~~~{{ .shell }}
# Goal: run the minimal hello-world solution workflow
{{ .bin }} run solution -f hello.yaml

# Goal: run parallel fan-out/fan-in workflow actions
{{ .bin }} run solution -f action-deps.yaml

# Goal: render the completed phased DAG statically or stream it live in a terminal
{{ .bin }} run solution -f action-deps.yaml -o graph
{{ .bin }} run solution -f action-deps.yaml -o graph -i
~~~

Takeaway: Resolvers compute data first, then `workflow.actions` execute in dependency-ordered parallel waves.

## Inspect and Validate

~~~{{ .shell }}
# Goal: validate hello.yaml offline before executing
{{ .bin }} validate -f hello.yaml

# Goal: inspect resolver output with shape-aware -o auto or interactively with -i
{{ .bin }} run resolver -f hello.yaml
{{ .bin }} run resolver -f hello.yaml -i

# Goal: preview action WhatIf plans without executing side effects
{{ .bin }} run solution -f action-deps.yaml --dry-run
~~~

Takeaway: Use `validate`, `run resolver`, and `--dry-run` to check schemas, data, and planned actions safely.
