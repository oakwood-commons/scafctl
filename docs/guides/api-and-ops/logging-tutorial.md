---
title: "Logging & Debugging"
weight: 80
aliases:
  - "/docs/tutorials/logging-tutorial/"
---

# Logging & Debugging

This tutorial covers controlling scafctl's log output — verbosity, format, destination, and environment variable overrides.

## Overview

By default, scafctl produces **no structured log output**. Only styled user messages (errors, warnings, success indicators) are shown. This keeps the CLI clean for human users and pipe-friendly for scripts.

When you need to see what's happening under the hood — debugging a solution, reporting a bug, or feeding structured logs to a log aggregation system — scafctl gives you full control over log verbosity, format, and destination.

| Flag | Description |
|------|-------------|
| *(default)* | No logs, just styled output |
| `--debug`, `-D` | Console-format debug logs |
| `--log-level` | Named or numeric verbosity |
| `--log-format` | `console` (default) or `json` |
| `--log-file` | Write logs to a file |
| Env vars | Override from CI/CD or scripts |

## Quick Start

### Default Behavior

Run any command — you'll see only styled user-facing messages:

```shell
scafctl run solution -f solution.yaml
# Output: styled results, errors show as ✗ messages

scafctl run solution -f invalid.yaml
# Output: ✗ failed to load solution from 'invalid.yaml': ...
# No JSON log noise on stderr
```

### Enable Debug Logging

The quickest way to see what scafctl is doing:

```shell
scafctl run solution -f solution.yaml --debug

# or equivalently:
scafctl run solution -f solution.yaml --log-level debug
```

This shows structured logs on stderr alongside normal output:

```
timestamp=2026-01-15T10:30:00.000-05:00 level=DEBUG+3 source=run/solution.go:326 message="running solution" file=solution.yaml ...
timestamp=2026-01-15T10:30:00.001-05:00 level=DEBUG+3 source=get/get.go:347 message="Reading solution from local filesystem" path=solution.yaml
```

## Log Levels

scafctl supports both **named levels** (recommended) and **numeric V-levels** for fine-grained control.

### Named Levels

| Level | Description | Use Case |
|-------|-------------|----------|
| `none` | Suppress all structured log output | Default; normal CLI usage |
| `error` | Errors only | Production monitoring |
| `warn` | Warnings and errors | Catch potential issues |
| `info` | Informational messages | See what's happening |
| `debug` | Verbose debugging | Troubleshooting solutions |
| `trace` | Very verbose | Deep debugging |

```shell
# Show only errors
scafctl run solution -f solution.yaml --log-level error

# Show info and above
scafctl run solution -f solution.yaml --log-level info

# Maximum verbosity
scafctl run solution -f solution.yaml --log-level trace
```

### Numeric V-Levels

For fine-grained control matching the internal `V()` levels used in the code:

| V-Level | Equivalent Named Level | What It Shows |
|---------|----------------------|---------------|
| `1` | `debug` | Provider execution, resolver lifecycle |
| `2` | `trace` | Internal data flow, template rendering |
| `3` | _(no alias)_ | Ultra-verbose internals |

```shell
# Same as --log-level debug
scafctl run solution -f solution.yaml --log-level 1

# Same as --log-level trace
scafctl run solution -f solution.yaml --log-level 2

# Ultra-verbose (no named alias)
scafctl run solution -f solution.yaml --log-level 3
```

## Log Formats

### Console Format (Default)

Human-readable, colored output. Best for terminal use:

```shell
scafctl run solution -f solution.yaml --debug
# or explicitly:
scafctl run solution -f solution.yaml --log-level debug --log-format console
```

Output:

```
timestamp=2026-01-15T10:30:00.000-05:00 level=DEBUG+3 source=run/solution.go:326 message="running solution" file=solution.yaml ...
timestamp=2026-01-15T10:30:00.001-05:00 level=ERROR source=get/get.go:360 message="Failed to unmarshal" error=...
```

### JSON Format

Structured JSON, ideal for log aggregation (Splunk, Datadog, ELK), piping to `jq`, or machine parsing:

```shell
scafctl run solution -f solution.yaml --log-level info --log-format json
```

Output:

```json
{"level":"info","timestamp":"2026-01-15T10:30:00.000-0500","caller":"run/solution.go:326","message":"running solution","file":"solution.yaml"}
{"level":"error","timestamp":"2026-01-15T10:30:00.001-0500","caller":"get/get.go:360","message":"Failed to unmarshal","error":"..."}
```

Filter with `jq`:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl run solution -f solution.yaml --log-level debug --log-format json 2>&1 | jq 'select(.level == "error")'
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
scafctl run solution -f solution.yaml --log-level debug --log-format json 2>&1 |
  ForEach-Object { $_ | ConvertFrom-Json } |
  Where-Object { $_.level -eq 'error' }
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

> [!NOTE]
> **Note:** The Bash command above uses [jq](https://jqlang.github.io/jq/), a command-line JSON processor. Install it separately if not already available.

## Log File Output

Write logs to a file instead of (or in addition to) stderr:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Logs go to file only; stderr shows just styled output
scafctl run solution -f solution.yaml --log-level debug --log-file ./scafctl.log

# Logs go to BOTH file and stderr (combine with --debug)
scafctl run solution -f solution.yaml --debug --log-file ./scafctl.log
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Logs go to file only; stderr shows just styled output
scafctl run solution -f solution.yaml --log-level debug --log-file ./scafctl.log

# Logs go to BOTH file and stderr (combine with --debug)
scafctl run solution -f solution.yaml --debug --log-file ./scafctl.log
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

When `--debug` and `--log-file` are used together, logs are written to both destinations. Without `--debug`, the file receives the logs and stderr stays clean.

View the log file:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
tail -f ./scafctl.log
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
Get-Content -Path ./scafctl.log -Wait
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Environment Variables

Environment variables are useful for CI/CD pipelines, container environments, and scripts where you can't pass flags.

| Variable | Description | Example |
|----------|-------------|---------|
| `SCAFCTL_DEBUG` | Enable debug logging (set to `1`, `true`, or any non-empty non-`0` value) | `SCAFCTL_DEBUG=1` |
| `SCAFCTL_LOG_LEVEL` | Set log level | `SCAFCTL_LOG_LEVEL=info` |
| `SCAFCTL_LOG_FORMAT` | Set log format | `SCAFCTL_LOG_FORMAT=json` |
| `SCAFCTL_LOG_PATH` | Write logs to a file | `SCAFCTL_LOG_PATH=/var/log/scafctl.log` |
| `NO_COLOR` | Disable ANSI colors and emoji/unicode status icons when set to any non-empty value | `NO_COLOR=1` |
| `SCAFCTL_ACTION_CIOUTPUT` | Control CI log groups and error annotations (`auto`, `none`, `github-actions`) | `SCAFCTL_ACTION_CIOUTPUT=none` |

### Examples

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# CI/CD: structured JSON logs for log aggregation
export SCAFCTL_LOG_LEVEL=info
export SCAFCTL_LOG_FORMAT=json
scafctl run solution -f solution.yaml

# Container: debug to a file
export SCAFCTL_DEBUG=1
export SCAFCTL_LOG_PATH=/var/log/scafctl.log
scafctl run solution -f solution.yaml

# Quick debug in shell
SCAFCTL_DEBUG=1 scafctl run solution -f solution.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# CI/CD: structured JSON logs for log aggregation
$env:SCAFCTL_LOG_LEVEL = "info"
$env:SCAFCTL_LOG_FORMAT = "json"
scafctl run solution -f solution.yaml

# Container: debug to a file
$env:SCAFCTL_DEBUG = "1"
$env:SCAFCTL_LOG_PATH = "/var/log/scafctl.log"
scafctl run solution -f solution.yaml

# Quick debug in shell
SCAFCTL_DEBUG=1 scafctl run solution -f solution.yaml
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Precedence

When multiple sources set the log level, scafctl applies them in this order (highest priority first):

```
1. --log-level flag          (explicit flag always wins)
2. --debug / -D flag         (shorthand for --log-level debug)
3. SCAFCTL_LOG_LEVEL env     (environment variable)
4. SCAFCTL_DEBUG env         (debug shortcut)
5. config file logging.level (persistent preference)
6. default: "none"           (no logs)
```

The same pattern applies to format and file path:
- `--log-format` flag > `SCAFCTL_LOG_FORMAT` env > config `logging.format` > default `"console"`
- `--log-file` flag > `SCAFCTL_LOG_PATH` env > default (no file)

## Disabling Colors and Status Icons (`NO_COLOR` and `TERM=dumb`)

scafctl honors the [no-color.org](https://no-color.org/) convention and dumb
terminals: setting `NO_COLOR` to any non-empty value, running under `TERM=dumb`,
or passing `--no-color` / `settings.noColor: true` disables ANSI escape
sequences and replaces emoji/unicode status glyphs with plain ASCII text across
CLI messages, tables, and `--verbose` action summaries (`[ok]`, `[skip]`,
`[fail]`, `[cancel]`).

Precedence for color control (highest priority first):

1. `--no-color` CLI flag (`--no-color=false` forces color on)
2. `settings.noColor` in `config.yaml`, any non-empty `NO_COLOR` environment variable, or `TERM=dumb`
3. Default: color enabled when connected to a terminal (unset `NO_COLOR` in your shell to restore full terminal color)

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Disable color and emoji for a single invocation via NO_COLOR
NO_COLOR=1 scafctl run action test --verbose

# Re-run with full terminal color when NO_COLOR is set in your shell
env -u NO_COLOR scafctl run action test --verbose
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Disable color and emoji for a single invocation via NO_COLOR
$env:NO_COLOR = "1"
try { scafctl run action test --verbose } finally { Remove-Item Env:NO_COLOR -ErrorAction SilentlyContinue }
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Configuration File

You can set logging defaults in your config file so you don't need flags every time:

```yaml
# ~/.config/scafctl/config.yaml (Linux)
# ~/.config/scafctl/config.yaml (macOS)
logging:
  level: "info"       # Always show info-level logs
  format: "console"   # Human-readable (default)
  timestamps: true    # Include timestamps (default)
```

Manage via CLI:

```shell
# Set persistent log level
scafctl config set logging.level info

# Set persistent format
scafctl config set logging.format json

# Reset to defaults
scafctl config unset logging.level
scafctl config unset logging.format
```

## Common Workflows

### Debugging a Failing Solution

```shell
# Step 1: Run with debug to see what's happening
scafctl run solution -f solution.yaml --debug

# Step 2: If you need even more detail
scafctl run solution -f solution.yaml --log-level trace

# Step 3: Capture logs for a bug report
scafctl run solution -f solution.yaml --log-level trace --log-format json --log-file debug.log 2>&1
```

### CI/CD Pipeline

```shell
# Fail-fast with only error logs in JSON for log aggregation
scafctl run solution -f solution.yaml --log-level error --log-format json
```

Or set via environment:

```yaml
# GitHub Actions example
env:
  SCAFCTL_LOG_LEVEL: error
  SCAFCTL_LOG_FORMAT: json
steps:
  - run: scafctl run solution -f solution.yaml
```

### Separating Logs from Output

Use `--log-file` to keep stderr clean while still capturing logs:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Logs to file, styled output to stderr, data to stdout
scafctl run solution -f solution.yaml --log-level debug --log-file ./run.log -o json > results.json

# Review logs separately
cat ./run.log
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Logs to file, styled output to stderr, data to stdout
scafctl run solution -f solution.yaml --log-level debug --log-file ./run.log -o json | Out-File -FilePath results.json -Encoding utf8

# Review logs separately
Get-Content ./run.log
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Temporary Debug Session

Set and unset config for a debugging session:

```shell
# Enable debug temporarily via config
scafctl config set logging.level debug

# Run your commands...
scafctl run solution -f solution.yaml

# Reset when done
scafctl config unset logging.level
```

Or use the environment variable (no config changes needed):

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
SCAFCTL_DEBUG=1 scafctl run solution -f solution.yaml
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
$env:SCAFCTL_DEBUG = "1"
try { scafctl run solution -f solution.yaml } finally { Remove-Item Env:SCAFCTL_DEBUG -ErrorAction SilentlyContinue }
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

## OpenTelemetry Integration

scafctl uses an OpenTelemetry logging bridge so that structured log records are
forwarded to an OTLP-compatible backend when `--otel-endpoint` is set. When an
active trace span is in progress, the OTel bridge automatically attaches the
current **trace ID** and **span ID** to every log record. This appears as extra
fields in JSON-format log output:

```json
{"time":"2026-02-24T10:00:00Z","level":"DEBUG","msg":"executing resolver","resolver":"env-name","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","span_id":"00f067aa0ba902b7"}
```

### What the IDs mean

| Field | Description |
|-------|-------------|
| `trace_id` | 128-bit W3C trace ID — same value across all spans in one CLI invocation |
| `span_id` | 64-bit span ID of the currently active operation (resolver, action, etc.) |

These IDs let you correlate log records with spans in Jaeger or another trace
backend:

1. Note the `trace_id` from a log record.
2. Search for that trace in Jaeger: `http://localhost:16686/trace/<trace_id>`.
3. Every span in the waterfall appears with its own log records alongside.

### Enabling trace context in logs

Trace IDs only appear when **both** conditions are true:

1. `--otel-endpoint` is set (or `OTEL_EXPORTER_OTLP_ENDPOINT` env var).
2. A trace span is active at the time the log record is emitted.

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 \
  scafctl run solution -f solution.yaml --log-level debug --log-format json
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 `
  scafctl run solution -f solution.yaml --log-level debug --log-format json
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

Local console-format logs (without `--log-format json`) do **not** include the
trace/span IDs — they only appear in the OTLP log stream and in JSON format.

See the [Telemetry (Traces, Metrics, Logs)](telemetry-tutorial.md) for a complete walkthrough.

## Summary

| What You Want | Command |
|---|---|
| Clean output (default) | `scafctl run solution -f s.yaml` |
| Quick debug | `scafctl ... --debug` |
| Specific level | `scafctl ... --log-level warn` |
| JSON for tooling | `scafctl ... --log-level info --log-format json` |
| Logs to file | `scafctl ... --debug --log-file debug.log` |
| CI/CD env vars | `SCAFCTL_LOG_LEVEL=error SCAFCTL_LOG_FORMAT=json` |
| Logs + traces to OTLP | `OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 scafctl ... --log-level debug` |

## Next Steps

- [Telemetry (Traces, Metrics, Logs)](telemetry-tutorial.md) — Ship traces and metrics to Jaeger / Prometheus
- [Cache](cache-tutorial.md) — Manage cached data and reclaim disk space
- [Provider Reference](../../reference/provider-reference.md) — Complete provider documentation
- [Configuration](config-tutorial.md) — Manage all application settings
- [Getting Started](../../getting-started/getting-started.md) — Run your first solution
