---
title: "Message Provider"
weight: 70
aliases:
  - "/docs/tutorials/message-provider-tutorial/"
---

# Message Provider

This tutorial covers using the **message** provider for rich terminal output during solution execution -- styled messages with icons, colors, and dynamic interpolation via `tmpl:`/`expr:` ValueRefs.

## Overview

The message provider replaces awkward `exec` + `echo` patterns with first-class terminal messaging that integrates with scafctl's `--quiet`, `--no-color`, and `--dry-run` flags.

```mermaid
flowchart LR
  A["<b>Resolver Data</b><br/>Structured values"] --> B["<b>Message Provider</b><br/>Style & route"]
  B -- "styled output" --> C["<b>Terminal</b><br/>stdout / stderr"]
  B -- "data" --> D["<b>Output</b><br/>{success, message}"]

  classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
  classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
  classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
  class A subtle
  class B primary
  class C,D accent
```

**Key features:**
- Built-in message types: `success`, `warning`, `error`, `info`, `debug`, `plain`
- Custom styling: colors (hex or named), bold, italic, custom icons/emoji
- Contextual labels: dimmed `[label]` prefixes for step tracking (e.g., `[step 2/5]`, `[deploy]`)
- Dynamic interpolation via framework `tmpl:` and `expr:` ValueRefs (with automatic dependency detection)
- Respects `--quiet` flag (messages suppressed in quiet mode)
- Trailing newline control via the `newline` field
- Dry-run awareness via `--dry-run`

## Quick Start

> [!TIP]
> **Skip manual copy-pasting:** Materialize all ready-to-run lab files (`message-basics.yaml`, `message-types.yaml`, `message-style.yaml`, `message-labels.yaml`, `message-template.yaml`, `message-cel.yaml`, `message-stderr.yaml`, `message-newline.yaml`, and `workflow-messages.yaml`) plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=providers/message-provider
> cd scafctl-tutorials/providers/message-provider
> ~~~

### Step 1: Create the Solution File

Create a file called `message-basics.yaml` (or use the one materialized above):

<!-- tutorial-file: providers/message-provider/message-basics.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-basics
  version: 1.0.0

spec:
  resolvers:
    hello:
      resolve:
        with:
          - provider: message
            inputs:
              message: "Hello from the message provider!"
              type: info
```
<!-- /tutorial-file -->

### Step 2: Run It

```shell
scafctl run resolver -f ./message-basics.yaml
```

The message provider outputs the styled message to the terminal and returns the result as resolver data. You should see the message displayed with the info icon and styling, along with a table showing the resolver output containing `{"message":"Hello from the message provider!","success":true}`.

### 3. Message Types

Each type has a default icon and color:

| Type | Color | Default Behavior |
|------|-------|------------------|
| `success` | Green | Completion status prefix |
| `warning` | Yellow | Non-fatal warning prefix |
| `error` | Red | Failure prefix |
| `info` | Cyan | Informational prefix |
| `debug` | Magenta | Debug prefix |
| `plain` | None | Unstyled plain text |

Create a file called `message-types.yaml` (included in the lab folder):

<!-- tutorial-file: providers/message-provider/message-types.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-types
  version: 1.0.0

spec:
  resolvers:
    step1:
      resolve:
        with:
          - provider: message
            inputs:
              message: "Build succeeded"
              type: success

    step2:
      dependsOn: [step1]
      resolve:
        with:
          - provider: message
            inputs:
              message: "3 deprecation warnings found"
              type: warning

    step3:
      dependsOn: [step2]
      resolve:
        with:
          - provider: message
            inputs:
              message: "Failed to connect to backup service"
              type: error
              destination: stderr

    step4:
      dependsOn: [step3]
      resolve:
        with:
          - provider: message
            inputs:
              message: "Processing 42 items in batch mode"
              type: info

    step5:
      dependsOn: [step4]
      resolve:
        with:
          - provider: message
            inputs:
              message: "Cache hit ratio: 0.95"
              type: debug

    step6:
      dependsOn: [step5]
      resolve:
        with:
          - provider: message
            inputs:
              message: "--- Process complete ---"
              type: plain
```
<!-- /tutorial-file -->

Run it:

```shell
scafctl run resolver -f ./message-types.yaml
```

You should see the styled messages (including `error` routed to `stderr`) followed by a tree showing resolver output data:

```text
Build succeeded
3 deprecation warnings found
Processing 42 items in batch mode
Cache hit ratio: 0.95
--- Process complete ---
```

## Custom Styling

Customize the appearance with the `style` object. Style fields **merge on top of** the `type` defaults -- only the fields you specify are overridden, and the rest are inherited from the type.

Create a file called `message-style.yaml` (use `\U0001F680` / `\U0001F4E6` escapes or ASCII symbols such as `>` / `*` for portable YAML):

<!-- tutorial-file: providers/message-provider/message-style.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-style
  version: 1.0.0

spec:
  resolvers:
    deployStart:
      resolve:
        with:
          - provider: message
            inputs:
              message: "Starting deployment pipeline"
              type: success
              style:
                icon: "\U0001F680"

    customBanner:
      dependsOn: [deployStart]
      resolve:
        with:
          - provider: message
            inputs:
              message: "Installing dependencies"
              type: plain
              style:
                color: "#FF5733"
                bold: true
                icon: "\U0001F4E6"
```
<!-- /tutorial-file -->

Run it:

```shell
scafctl run resolver -f ./message-style.yaml
```

### Style Options

| Field | Type | Description |
|-------|------|-------------|
| `color` | string | ANSI color name (`green`, `red`) or hex (`#FF5733`) |
| `bold` | bool | Bold text |
| `italic` | bool | Italic text |
| `icon` | string | Character or Unicode icon prefix (`>`, `*`, `\U0001F680`) |

When `style` is set and `--no-color` is **not** active, style fields merge on top of the type's defaults. Only the fields you specify are overridden -- unset fields keep their type defaults. Set `icon: ""` to explicitly disable the type's default icon.

## Labels

Add contextual prefix labels to messages with the `label` field. Labels are rendered as dimmed `[label]` text between the icon and the message (`message-labels.yaml` in the lab folder):

<!-- tutorial-file: providers/message-provider/message-labels.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-labels
  version: 1.0.0

spec:
  resolvers:
    step1:
      resolve:
        with:
          - provider: message
            inputs:
              message: "Installing dependencies"
              type: info
              label: "step 1/3"
```
<!-- /tutorial-file -->

Run it (`scafctl run resolver -f ./message-labels.yaml`):

Output: `[step 1/3] Installing dependencies` (preceded by the default `info` icon).

Labels support `tmpl:` and `expr:` ValueRef for dynamic content:

```yaml
label:
  tmpl: "{{ .config.appName }}"
```

## Dynamic Messages

The message provider accepts a plain `message` string. For dynamic interpolation, use the framework's standard `tmpl:` or `expr:` ValueRef on the `message` input. This is the same mechanism available to all providers, and the framework automatically detects resolver dependencies -- no `dependsOn` needed.

### Go Templates via `tmpl:`

Create a file called `message-template.yaml`:

<!-- tutorial-file: providers/message-provider/message-template.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-template
  version: 1.0.0

spec:
  resolvers:
    config:
      resolve:
        with:
          - provider: static
            inputs:
              value:
                appName: my-service
                version: 2.0.0

    deployMsg:
      resolve:
        with:
          - provider: message
            inputs:
              message:
                tmpl: "Deploying {{ .config.appName }} v{{ .config.version }}"
              type: info
```
<!-- /tutorial-file -->

Output: `Deploying my-service v2.0.0` (with the `info` icon).

> **Note:** Go templates access resolver data directly with `{{ .resolverName }}`. In CEL expressions, use the `_` prefix: `_.resolverName` (dot notation) or `_["resolver-name"]` (bracket notation, required for hyphenated names).

### CEL Expressions via `expr:`

Create a file called `message-cel.yaml`:

<!-- tutorial-file: providers/message-provider/message-cel.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-cel
  version: 1.0.0

spec:
  resolvers:
    items:
      resolve:
        with:
          - provider: static
            inputs:
              value: [a, b, c, d, e]

    status:
      resolve:
        with:
          - provider: message
            inputs:
              message:
                expr: "'Processed ' + string(size(_.items)) + ' items successfully'"
              type: success
```
<!-- /tutorial-file -->

Output: `Processed 5 items successfully` (with the `success` icon).

## Quiet Mode

The message provider respects the `--quiet` flag. When `--quiet` is passed, all messages are suppressed from terminal output. The rendered message text is still available in the resolver output data, so downstream resolvers can use it.

```shell
# Messages are displayed normally
scafctl run resolver -f ./message-basics.yaml

# Messages are suppressed with --quiet
scafctl run resolver -f ./message-basics.yaml --quiet
```

## Destination Control

Direct messages to `stdout` (default) or `stderr`. Create a file called `message-stderr.yaml`:

<!-- tutorial-file: providers/message-provider/message-stderr.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-stderr
  version: 1.0.0

spec:
  resolvers:
    errorLog:
      resolve:
        with:
          - provider: message
            inputs:
              message: "Connection failed: timeout after 30s"
              type: error
              destination: stderr
```
<!-- /tutorial-file -->

## Newline Control

The `newline` field (default: `true`) appends a trailing newline to the rendered output, so the terminal writer does a single `fmt.Fprint` unconditionally.

Create a file called `message-newline.yaml` (using `dependsOn` so `Status: READY` prints on one line in deterministic order):

<!-- tutorial-file: providers/message-provider/message-newline.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-newline
  version: 1.0.0

spec:
  resolvers:
    statusPrefix:
      resolve:
        with:
          - provider: message
            inputs:
              message: "Status: "
              type: plain
              newline: false

    statusValue:
      dependsOn: [statusPrefix]
      resolve:
        with:
          - provider: message
            inputs:
              message: "READY"
              type: plain
              style:
                color: green
                bold: true
```
<!-- /tutorial-file -->

## Output Data

The message provider returns its rendered text in the output, making it accessible to downstream resolvers:

```json
{
  "success": true,
  "message": "Deploying my-service v2.0.0"
}
```

## Dry-Run Support

With `--dry-run`, the message provider does not write to the terminal. Instead, it returns a description of what would happen (`--dry-run` works with `run provider` and `run solution`):

```shell
scafctl run provider message --input message="Hello from the message provider!" --input type=info --dry-run -o json
```

Output includes:
```json
{
  "data": {
    "message": "[dry-run] Would output info message to stdout: Hello from the message provider!",
    "success": true
  },
  "dryRun": true
}
```

You can also preview a solution workflow's message actions with `scafctl run solution -f ./workflow-messages.yaml --dry-run -o json`.

## Complete Example

The `workflow-messages.yaml` lab file demonstrates a complete solution workflow using the `message` provider with parameters, resolvers, templates, and chained actions:

<!-- tutorial-file: providers/message-provider/workflow-messages.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: message-workflow-demo
  version: 1.0.0

spec:
  resolvers:
    environment:
      description: Target deployment environment
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
              default: staging

    config:
      description: Application configuration
      resolve:
        with:
          - provider: static
            inputs:
              value:
                appName: demo-service
                version: 3.1.0
                port: 8080

  workflow:
    actions:
      startBanner:
        description: Display deployment start banner
        provider: message
        inputs:
          message:
            tmpl: "Starting deployment of {{ .config.appName }} v{{ .config.version }} to {{ .environment }}"
          label: "step 1/4"
          style:
            icon: "\U0001F680"
            color: cyan

      validateEnv:
        description: Validate environment and show status
        dependsOn: [startBanner]
        provider: message
        inputs:
          message:
            expr: |
              _.environment in ['staging', 'production']
                ? 'Environment validated: ' + _.environment
                : 'Invalid environment: ' + _.environment
          label: "step 2/4"
          type:
            expr: |
              _.environment in ['staging', 'production']
                ? 'success'
                : 'error'

      showConfig:
        description: Display deployment configuration
        dependsOn: [validateEnv]
        provider: message
        inputs:
          message:
            tmpl: "Deploying {{ .config.appName }} on port {{ .config.port }}"
          label: "step 3/4"
          style:
            color: "#87CEEB"
            icon: "\U0001F4E6"

      deployComplete:
        description: Show deployment completion
        dependsOn: [showConfig]
        provider: message
        inputs:
          message:
            tmpl: "Deployment of {{ .config.appName }} to {{ .environment }} completed successfully"
          label: "step 4/4"
          type: success
```
<!-- /tutorial-file -->

Run it:

```shell
scafctl run solution -f ./workflow-messages.yaml -r environment=production
```

## CLI Reference

```shell
# Run message provider directly
scafctl run provider message --input message="Hello" --input type=success

# Run with JSON output
scafctl run provider message --input message="Hello" -o json

# Dry-run
scafctl run provider message --input message="Hello" --dry-run
```

## Shell Eval / Piping

Solutions that produce shell-eval output work cleanly with `run solution` -- action
output is never prefixed with labels, so it's always pipe-safe:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
eval "$(scafctl run solution -f ./proxy.yaml)"
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl run solution -f ./proxy.yaml | Invoke-Expression
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

For debugging multi-action workflows, use `--verbose` to see full action
start/complete/skip transcripts, `--progress=auto|tty|plain|none` to control
live progress output, or `--show-execution` for full metadata.

> **Note:** When using structured output modes (`-o json`, `-o yaml`, `-o quiet`),
> terminal messages are redirected to stderr so they don't corrupt the structured
> envelope on stdout.
