# Actions Tutorial

This lab folder contains 8 progressive workflow solutions covering dependencies, parallel DAG execution, `when` conditions, explicit actions, `forEach`, `__actions` / `__execution`, `continueOnError` / `retry` / `timeout`, `exclusive`, and `finally` cleanup.

## Files

- `hello-actions.yaml`: Minimal resolver + `exec` action workflow.
- `parallel-pipeline.yaml`: Diamond execution DAG with parallel `build` and `test` steps.
- `conditional-demo.yaml`: Environment-gated `when` actions plus an opt-in `explicit: true` `rollback` action.
- `foreach-demo.yaml`: Concurrent `forEach` expansion with `concurrency: 2`.
- `results-demo.yaml`: Passing results via `__actions`, `alias`, and `__execution` resolver metadata.
- `retry-error-demo.yaml`: Recoverable failures with `continueOnError`, exponential `retry`, and `timeout`.
- `exclusive-demo.yaml`: Mutual exclusion between actions via `exclusive`.
- `finally-demo.yaml`: Guaranteed cleanup actions in `workflow.finally` and named `workflow.outputs`.

## Run and Inspect

~~~{{ .shell }}
# Goal: run a minimal resolver-to-action workflow
{{ .bin }} run solution -f hello-actions.yaml

# Goal: run the diamond DAG and observe parallel build/test waves
{{ .bin }} run solution -f parallel-pipeline.yaml

# Goal: switch conditional branches and list opt-in explicit actions
{{ .bin }} run solution -f conditional-demo.yaml -r environment=prod
{{ .bin }} run action --list -f conditional-demo.yaml

# Goal: run bounded concurrent forEach actions across targets
{{ .bin }} run solution -f foreach-demo.yaml

# Goal: inspect __actions, alias, and __execution metadata passing
{{ .bin }} run solution -f results-demo.yaml

# Goal: verify continueOnError recovery and retry/timeout handling
{{ .bin }} run solution -f retry-error-demo.yaml

# Goal: verify mutually exclusive actions serialize safely
{{ .bin }} run solution -f exclusive-demo.yaml

# Goal: run workflow.finally cleanup and inspect workflow.outputs
{{ .bin }} run solution -f finally-demo.yaml

# Goal: render the completed diamond DAG statically
{{ .bin }} run solution -f parallel-pipeline.yaml -o graph

# Goal: preview the expanded action dependency graph statically
{{ .bin }} render solution -f foreach-demo.yaml --action-graph
~~~

Takeaway: `spec.workflow.actions` orders work by `dependsOn` and `__actions` references while `finally` guarantees teardown even when main actions fail.

## Interactive Graph & Task Exploration

~~~{{ .shell }}
# Goal: watch live phased DAG execution in an interactive terminal
{{ .bin }} run solution -f parallel-pipeline.yaml -o graph -i

# Goal: explore expanded forEach nodes and materialized inputs interactively
{{ .bin }} render solution -f foreach-demo.yaml --action-graph -i

# Goal: browse declared actions interactively
{{ .bin }} run action --list -f conditional-demo.yaml -i
~~~

Takeaway: `-o graph -i` streams live execution phases while `--action-graph -i` inspects static topology before running side effects.
