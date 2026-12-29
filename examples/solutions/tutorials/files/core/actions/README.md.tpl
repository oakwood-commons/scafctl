# Actions Tutorial

This lab folder contains runnable workflow solutions for the Actions Tutorial.

## Files

- `hello-actions.yaml`: Minimal resolver + `exec` action workflow.
- `build-pipeline.yaml`: Linear `dependsOn` chain (`build -> test -> deploy`).
- `parallel.yaml`: Diamond execution graph with parallel `build` and `test`.
- `conditional-demo.yaml`: Conditional actions using `when`.
- `foreach-demo.yaml`: Concurrent `forEach` expansion with `concurrency: 2`.
- `error-handling-demo.yaml`: Recoverable failures with `continueOnError` and `--detailed-exit-code`.
- `results-demo.yaml`: Passing results between actions via `__actions`.
- `alias-demo.yaml`: Shorter expression references with `alias`.
- `repo-tasks.yaml`: Opt-in tasks (`explicit: true`) listed via `run action --list`.
- `execution-aware-demo.yaml`: Reading resolver `__execution` metadata from actions.
- `retry-demo.yaml`: Fixed, linear, and exponential retry backoff strategies.
- `exclusive-demo.yaml`: Mutual exclusion between actions via `exclusive`.
- `finally-demo.yaml`: Guaranteed cleanup actions in `workflow.finally`.

## Run and Inspect

~~~{{ .shell }}
{{ .bin }} run solution -f hello-actions.yaml
{{ .bin }} run solution -f build-pipeline.yaml
{{ .bin }} run solution -f parallel.yaml
{{ .bin }} run solution -f conditional-demo.yaml -r environment=prod
{{ .bin }} run solution -f foreach-demo.yaml
{{ .bin }} run solution -f results-demo.yaml
{{ .bin }} run solution -f alias-demo.yaml
{{ .bin }} run action --list -f repo-tasks.yaml
{{ .bin }} run solution -f execution-aware-demo.yaml
{{ .bin }} run solution -f exclusive-demo.yaml
{{ .bin }} run solution -f finally-demo.yaml
~~~

## Inspect and Watch Graphs Interactively

~~~{{ .shell }}
{{ .bin }} run solution -f parallel.yaml -o graph -i
{{ .bin }} run action deploy -f parallel.yaml -o graph -i
{{ .bin }} render solution -f foreach-demo.yaml --action-graph -i
{{ .bin }} run action --list -f repo-tasks.yaml -i
~~~
