# Exec Provider

This lab folder contains runnable examples for the `exec` provider's embedded POSIX shell, environment inheritance, safe arguments, and error handling.

## Files

- `simple-exec.yaml`: Minimal `exec` action running a single shell command.
- `shell-features.yaml`: Pipes, workflow `env`, `args` quoting, `stdin`, and timeouts.
- `error-handling.yaml`: Inspecting non-zero exit codes with `failOnError: false`.

## Validate and Run

~~~{{ .shell }}
# Goal: Run simple shell commands, pipes/env/args quoting, and structured non-zero error inspection.
{{ .bin }} validate -f simple-exec.yaml
{{ .bin }} run solution -f simple-exec.yaml

{{ .bin }} validate -f shell-features.yaml
{{ .bin }} run solution -f shell-features.yaml

{{ .bin }} validate -f error-handling.yaml
{{ .bin }} run solution -f error-handling.yaml
~~~

Takeaway: `exec` combines a portable embedded POSIX shell with structured `args` quoting and `failOnError: false` exit inspection.
