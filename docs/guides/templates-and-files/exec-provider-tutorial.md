---
title: "Exec Provider Tutorial"
weight: 60
aliases:
  - "/docs/tutorials/exec-provider-tutorial/"
---

# Exec Provider Tutorial

This tutorial walks you through using the `exec` provider to run shell commands cross-platform. You'll learn how the embedded POSIX shell works, how to use pipes, environment variables, timeouts, and when to use external shells like bash or PowerShell.

## Prerequisites

- scafctl installed and available in your PATH
- Basic familiarity with YAML syntax and solution files
- (Optional) `bash` and/or `pwsh` installed for external shell examples

## Table of Contents

1. [How It Works](#how-it-works)
2. [Running Simple Commands](#running-simple-commands)
3. [Pipes and Shell Features](#pipes-and-shell-features)
4. [Arguments](#arguments)
5. [Environment Variables](#environment-variables)
6. [Working Directory](#working-directory)
7. [Standard Input](#standard-input)
8. [Timeouts](#timeouts)
9. [Shell Types](#shell-types)
10. [Cross-Platform Patterns](#cross-platform-patterns)
11. [Error Handling](#error-handling)
12. [Common Patterns](#common-patterns)

---

## How It Works

The exec provider uses an **embedded POSIX shell** (powered by [mvdan.cc/sh](https://github.com/mvdan/sh)) as its default execution engine. This means:

- **No external shell required** -- commands run in a pure-Go shell interpreter
- **Cross-platform** -- the same command works on Linux, macOS, and Windows
- **Shell features by default** -- pipes, redirections, variable expansion, command substitution, conditionals, and loops all work out of the box
- **Go-native coreutils on Windows** -- common commands like `cat`, `cp`, `mkdir`, `rm`, `ls` are provided as Go builtins, so they work on Windows without requiring WSL or Git Bash

You can optionally switch to an **external shell** (bash, pwsh, cmd) when you need platform-specific features.

> **When to use `exec`:** Follow the provider selection hierarchy -- (1) prefer deterministic built-in and official providers (`http`, `git`, `github`, `directory`, `file`, `env`, `metadata`, `parameter`, `cel`, `validation`, `oci`, `cosign`) for typed schemas, cross-platform behavior, and API-server compatibility; (2) use native workflow control flow (`when`, `forEach`, `dependsOn`) instead of shell `if`/`for` loops or `uname`/`GOHOSTOS` OS branching; (3) reserve `exec` strictly as a fallback escape hatch for external CLI toolchains (`go`, `npm`, `golangci-lint`, `goreleaser`, `terraform`) that do not have a dedicated provider. Note that `exec` is disabled by default on the API server, and `scafctl validate` emits `prefer-provider-over-exec` warnings on standalone shell stand-ins.

---

## Running Simple Commands

> [!TIP]
> **Skip manual copy-pasting:** Materialize the ready-to-run lab files (`simple-exec.yaml`, `shell-features.yaml`, and `error-handling.yaml`) plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=providers/exec-provider
> cd scafctl-tutorials/providers/exec-provider
> ~~~

The simplest usage is a single command. Create a file called `simple-exec.yaml` (or use the one materialized above):

<!-- tutorial-file: providers/exec-provider/simple-exec.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: simple-exec
  version: 1.0.0

spec:
  workflow:
    actions:
      hello:
        provider: exec
        inputs:
          command: "echo 'Hello, World!'"
```
<!-- /tutorial-file -->

Run it:

```shell
scafctl run solution -f simple-exec.yaml
```

Output:

```
Hello, World!
```

### Output Fields

Every exec action produces these output fields:

| Field | Type | Description |
|-------|------|-------------|
| `stdout` | string | Standard output from the command |
| `stderr` | string | Standard error output |
| `exitCode` | int | The command's exit code (0 = success) |
| `success` | bool | `true` if exitCode is 0 (action capability only; set `failOnError: false` to inspect non-zero exits) |
| `command` | string | The full command that was executed |
| `shell` | string | Which shell interpreter was used |

You can reference these in downstream actions:

```yaml
# Add these to your solution's workflow.actions section:
actions:
  run-cmd:
    provider: exec
    inputs:
      command: "echo 'hello'"

  use-output:
    provider: exec
    dependsOn: [run-cmd]
    inputs:
      command:
        expr: "'echo Got: ' + __actions['run-cmd'].results.stdout"
```

---

## Pipes and Shell Features

Unlike traditional exec implementations that require a special flag for shell features, the embedded shell handles all POSIX syntax by default.

> [!TIP]
> **Note:** The YAML snippets in the remaining sections show only the `actions:` block. To run them, place each snippet inside a complete solution file with `apiVersion`, `kind`, `metadata`, and `spec.workflow` sections -- like `simple-exec.yaml` above -- or run the bundled `shell-features.yaml` lab file directly.

```yaml
actions:
  # Pipes
  pipeline:
    provider: exec
    inputs:
      command: "echo 'hello world' | tr a-z A-Z"

  # Redirections
  redirect:
    provider: exec
    inputs:
      command: "echo 'log entry' >> /tmp/app.log"

  # Command substitution
  substitution:
    provider: exec
    inputs:
      command: 'echo "Today is $(date +%Y-%m-%d)"'

  # Conditionals
  conditional:
    provider: exec
    inputs:
      command: |
        if [ -d /tmp ]; then
          echo "temp dir exists"
        fi

  # Loops
  loop:
    provider: exec
    inputs:
      command: |
        for item in alpha beta gamma; do
          echo "Processing: $item"
        done
```

### Multi-line Scripts

Use YAML block scalars (`|`) for multi-line scripts:

```yaml
actions:
  setup:
    provider: exec
    inputs:
      command: |
        echo "=== Step 1: Create structure ==="
        mkdir -p /tmp/myapp/src
        mkdir -p /tmp/myapp/docs

        echo "=== Step 2: Write config ==="
        echo '{"version": "1.0.0"}' > /tmp/myapp/config.json

        echo "=== Step 3: Verify ==="
        cat /tmp/myapp/config.json
        echo "Done!"
```

---

## Arguments

Use the `args` field to pass arguments separately. Arguments are automatically shell-quoted to prevent injection:

```yaml
actions:
  safe-echo:
    provider: exec
    inputs:
      command: echo
      args:
        - "Hello"
        - "World"
        - "with special chars: $HOME ; rm -rf /"
```

The `args` values are appended to the command after being single-quoted for safety (e.g., `echo 'Hello' 'World' 'with special chars: $HOME ; rm -rf /'`).

> [!NOTE]
> **Tip**: Use `args` when the values come from user input or resolved values to prevent shell injection. Use inline command strings when you want shell expansion.

---

## Environment Variables

Custom environment variables are merged with the parent process environment:

```yaml
actions:
  deploy:
    provider: exec
    inputs:
      command: |
        echo "Deploying $APP_NAME to $REGION"
        echo "Home: $HOME"
      env:
        APP_NAME: "my-service"
        REGION: "us-east-1"
```

The command has access to both the custom variables (`APP_NAME`, `REGION`) and the inherited environment variables (`HOME`, `PATH`, etc.).

### Using Resolved Values in Environment

```yaml
spec:
  resolvers:
    deployEnv:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "production"

  workflow:
    actions:
      deploy:
        provider: exec
        inputs:
          command: "echo Deploying to $ENVIRONMENT"
          env:
            ENVIRONMENT:
              expr: "_.deployEnv"
```

The materialized `shell-features.yaml` lab file combines `spec.workflow.env`, `args`, `stdin`, `timeout`, and resolved environment values in one runnable workflow:

<!-- tutorial-file: providers/exec-provider/shell-features.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-shell-features
  version: 1.0.0

spec:
  resolvers:
    deployEnv:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "production"

  workflow:
    env:
      APP_NAME: "my-service"
    actions:
      pipeline:
        provider: exec
        inputs:
          command: "echo 'hello world' | tr a-z A-Z"

      safeArgs:
        provider: exec
        dependsOn: [pipeline]
        inputs:
          command: echo
          args:
            - "Hello"
            - "World"
            - "literal: $HOME ; echo safe"

      withEnvAndStdin:
        provider: exec
        dependsOn: [safeArgs]
        inputs:
          command: "echo Deploying $APP_NAME to $ENVIRONMENT && tr a-z A-Z"
          stdin: "ready\n"
          env:
            ENVIRONMENT:
              expr: "_.deployEnv"
          timeout: 10
```
<!-- /tutorial-file -->

Run it:

```shell
scafctl run solution -f shell-features.yaml
```

### Shared Workflow Environment (`spec.workflow.env`)

When multiple actions in a workflow share common environment variables (such as `CGO_ENABLED` or `GOWORK`), declare them once under `spec.workflow.env`. Actions whose target provider schema accepts an `env` map (such as `exec`) inherit those defaults automatically, and per-action `inputs.env` entries override matching keys:

```yaml
spec:
  workflow:
    env:
      CGO_ENABLED: "0"
      GOWORK: "off"
    actions:
      build:
        provider: exec
        inputs:
          command: "go build ./..."
      test-race:
        provider: exec
        inputs:
          env:
            CGO_ENABLED: "1"
          command: "go test -race ./..."
```

---

## Working Directory

Set the `workingDir` field to run commands in a specific directory:

```yaml
actions:
  build:
    provider: exec
    inputs:
      command: "ls -la && pwd"
      workingDir: /path/to/project
```

---

## Standard Input

Provide stdin content to commands:

```yaml
actions:
  # Pipe text to a command
  uppercase:
    provider: exec
    inputs:
      command: "tr a-z A-Z"
      stdin: "this text will be uppercased"

  # Multi-line stdin
  count-lines:
    provider: exec
    inputs:
      command: "wc -l"
      stdin: |
        line one
        line two
        line three
```

---

## Timeouts

Set a timeout in seconds. The command is killed if it exceeds the limit:

```yaml
actions:
  # Will complete normally (command finishes in ~1 second, timeout is 10)
  fast-command:
    provider: exec
    inputs:
      command: "echo 'quick' && sleep 1 && echo 'done'"
      timeout: 10

  # Will be killed (command would take 60 seconds, timeout is 5)
  slow-command:
    provider: exec
    inputs:
      command: "sleep 60"
      timeout: 5
```

When a command is killed by timeout, it exits with a non-zero exit code -- failing the action immediately by default (`failOnError: true`), or setting `success: false` when `failOnError: false` is configured.

---

## Shell Types

The `shell` field controls which interpreter runs your command:

| Value | Engine | Requires | Best For |
|-------|--------|----------|----------|
| `auto` | Embedded POSIX shell | Nothing | Cross-platform commands (default) |
| `sh` | Embedded POSIX shell | Nothing | Same as `auto` (alias) |
| `bash` | External `/usr/bin/env bash` | bash in PATH | Bash-specific features (arrays, globstar) |
| `pwsh` | External `pwsh` | pwsh in PATH | PowerShell cmdlets, Windows admin |
| `cmd` | External `cmd.exe` | Windows | Windows batch commands |

### Default: Embedded Shell (`auto`)

The default is the embedded POSIX shell. You never need to specify `shell: auto` -- it's the default:

```yaml
actions:
  # These two are identical:
  implicit:
    provider: exec
    inputs:
      command: "echo hello | tr a-z A-Z"

  explicit:
    provider: exec
    inputs:
      command: "echo hello | tr a-z A-Z"
      shell: auto
```

### External Bash

Use `shell: bash` when you need bash-specific features that POSIX doesn't support:

```yaml
actions:
  bash-arrays:
    provider: exec
    inputs:
      command: |
        # Bash arrays and parameter expansion
        declare -a services=("api" "web" "worker")
        for svc in "${services[@]}"; do
          echo "Checking $svc..."
        done

        # Globstar
        shopt -s globstar
        echo "Go files: $(ls **/*.go 2>/dev/null | wc -l)"
      shell: bash
```

### PowerShell Core

Use `shell: pwsh` for PowerShell cmdlets:

```yaml
actions:
  # List files with PowerShell
  ps-list:
    provider: exec
    inputs:
      command: "Get-ChildItem -Path /tmp | Select-Object Name, Length"
      shell: pwsh

  # PowerShell scripting
  ps-script:
    provider: exec
    inputs:
      command: |
        $info = @{
          Shell = "PowerShell Core"
          Version = $PSVersionTable.PSVersion.ToString()
          Platform = $PSVersionTable.OS
        }
        $info | ConvertTo-Json
      shell: pwsh
```

### Windows cmd.exe

Use `shell: cmd` for Windows batch commands (Windows only):

```yaml
actions:
  batch:
    provider: exec
    inputs:
      command: "dir /b C:\\Users"
      shell: cmd
```

### Choosing the Right Shell

| Scenario | Shell |
|----------|-------|
| Simple commands, scripts, pipelines | `auto` (default) |
| Need to work on all platforms | `auto` (default) |
| Bash arrays, associative arrays, regex matching | `bash` |
| PowerShell cmdlets, .NET integration | `pwsh` |
| Legacy Windows batch scripts | `cmd` |

---

## Cross-Platform Patterns

The embedded shell provides Go-native implementations of common coreutils on Windows, so these commands work on all platforms:

```yaml
actions:
  # File operations -- work on Linux, macOS, AND Windows
  setup:
    provider: exec
    inputs:
      command: |
        mkdir -p /tmp/myapp/config
        echo '{"port": 8080}' > /tmp/myapp/config/app.json
        cat /tmp/myapp/config/app.json
        cp /tmp/myapp/config/app.json /tmp/myapp/config/backup.json
        ls /tmp/myapp/config/

  cleanup:
    provider: exec
    dependsOn: [setup]
    inputs:
      command: "rm -rf /tmp/myapp"
```

> [!NOTE]
> **Note**: On Windows, the Go-native coreutils are enabled by default. Set the `SCAFCTL_CORE_UTILS=false` environment variable (or `<BINARY>_CORE_UTILS=false` for embedded CLIs) to disable them if needed. On Linux and macOS, commands delegate directly to native system utilities in `PATH` without linking Go-native coreutils.

---

## Error Handling

The `failOnError` input controls whether a non-zero exit code returns an error to the engine, and its default depends on the capability:

- **Actions (`action` capability)**: `failOnError` defaults to `true` (fail-fast). A non-zero exit code fails the action immediately unless you set `failOnError: false`.
- **Resolvers (`from` and `transform` capabilities)**: `failOnError` defaults to `false` so single-step resolvers can inspect `exitCode` and `stderr`.

To inspect non-zero exit codes in downstream workflow actions without aborting the workflow, set `failOnError: false` and check `exitCode` or `success` via `__actions` in downstream expressions or `when` conditions (note: action `retry` / `retryIf` requires an error return, so keep the default `failOnError: true` when using `retry` and inspect `__error` in `retryIf`, pairing with `continueOnError: true` if exhausted retries should not abort the workflow). See `error-handling.yaml` in the lab folder:

<!-- tutorial-file: providers/exec-provider/error-handling.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-error-handling
  version: 1.0.0

spec:
  workflow:
    actions:
      mightFail:
        provider: exec
        inputs:
          command: "false"
          failOnError: false

      checkResult:
        provider: exec
        dependsOn: [mightFail]
        inputs:
          command:
            expr: >-
              __actions.mightFail.results.success
                ? "echo Command succeeded"
                : "echo Command failed with exit code " + string(__actions.mightFail.results.exitCode)
```
<!-- /tutorial-file -->

Run it:

```shell
scafctl run solution -f error-handling.yaml
```

### Resolver Fallback Chains

While built-in `exec` v3.0.0 defaults `failOnError` to `true`, older plugins or explicit `failOnError: false` settings allow a failing `exec` source in a multi-step `resolve.with` chain to succeed with empty output and prevent subsequent fallback sources from running. Always set `failOnError: true` explicitly on non-final `exec` sources in a fallback chain (`scafctl validate` warns with `exec-source-without-fail-on-error` if omitted):

```yaml
spec:
  resolvers:
    token:
      resolve:
        with:
          - provider: exec
            inputs:
              command: some-cli create token
              raw: true
              failOnError: true
          - provider: env
            inputs:
              operation: get
              name: FEDERATED_TOKEN
```

### Command Not Found

If a command doesn't exist, the embedded shell returns exit code 127 (standard POSIX behavior). In an action, set `failOnError: false` if you want to inspect the exit code instead of failing immediately:

```yaml
actions:
  missing:
    provider: exec
    inputs:
      command: "nonexistent-command"
      failOnError: false
      # exitCode will be 127
      # success will be false
```

---

## Common Patterns

### Build and Test Pipeline

```yaml
actions:
  build:
    provider: exec
    inputs:
      command: "go build -o dist/app ./cmd/app"
      workingDir: /path/to/project
      timeout: 120

  test:
    provider: exec
    dependsOn: [build]
    inputs:
      command: "go test ./... -count=1"
      workingDir: /path/to/project
      timeout: 300
      failOnError: false

  report:
    provider: exec
    dependsOn: [test]
    inputs:
      command:
        expr: |
          __actions.test.results.success
            ? "'echo All tests passed'"
            : "'echo Tests failed with exit code ' + string(__actions.test.results.exitCode)"
```

### Generate and Verify Files

```yaml
actions:
  generate:
    provider: exec
    inputs:
      command: |
        mkdir -p /tmp/output
        echo '<!DOCTYPE html><html><body>Hello</body></html>' > /tmp/output/index.html

  verify:
    provider: exec
    dependsOn: [generate]
    inputs:
      command: |
        if [ -f /tmp/output/index.html ]; then
          echo "File exists, size: $(wc -c < /tmp/output/index.html) bytes"
        else
          echo "ERROR: File not found" >&2
          exit 1
        fi
```

### Platform-Adaptive Commands

```yaml
# Use the embedded shell for the common case, PowerShell for Windows-specific tasks
actions:
  # Works everywhere
  common-task:
    provider: exec
    inputs:
      command: "echo 'This runs on any OS'"

  # Use pwsh when you need Windows-specific cmdlets
  windows-admin:
    provider: exec
    dependsOn: [common-task]
    inputs:
      command: "Get-Service | Where-Object {$_.Status -eq 'Running'} | Select-Object -First 5"
      shell: pwsh
```

---

## Example Files

Runnable lab files are included in the `providers/exec-provider` track:

- `simple-exec.yaml` -- Basic `exec` command action
- `shell-features.yaml` -- Pipes, `args` quoting, workflow `env`, `stdin`, and timeouts
- `error-handling.yaml` -- Inspecting non-zero exit codes with `failOnError: false`

Additional reference examples are available in the repository:

| Example | Description |
|---------|-------------|
| [simple.yaml](https://github.com/oakwood-commons/scafctl/blob/main/examples/exec/simple.yaml) | Basic commands, arguments, working directory |
| [shell-features.yaml](https://github.com/oakwood-commons/scafctl/blob/main/examples/exec/shell-features.yaml) | Pipes, variables, conditionals, loops |
| [shell-types.yaml](https://github.com/oakwood-commons/scafctl/blob/main/examples/exec/shell-types.yaml) | Using auto, bash, and PowerShell shells |
| [environment-and-io.yaml](https://github.com/oakwood-commons/scafctl/blob/main/examples/exec/environment-and-io.yaml) | Environment variables, stdin, timeouts |
| [cross-platform.yaml](https://github.com/oakwood-commons/scafctl/blob/main/examples/exec/cross-platform.yaml) | Patterns that work on all operating systems |

## Next Steps

- [Directory Provider Tutorial](directory-provider-tutorial.md) -- Listing, scanning, and managing directories
- [Logging & Debugging Tutorial](../api-and-ops/logging-tutorial.md) -- Control log verbosity, format, and output
- [Provider Reference](../../reference/provider-reference.md) -- Complete provider documentation
- [Actions Tutorial](../../getting-started/actions-tutorial.md) -- Use exec providers in workflows
