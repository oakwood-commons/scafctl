---
title: "Expression Evaluation"
weight: 45
aliases:
  - "/docs/tutorials/eval-tutorial/"
---

# Expression Evaluation

This tutorial covers using the `scafctl eval` command group to test CEL expressions, render Go templates, and validate solution files -- all without running a full solution.

## Overview

The `eval` commands are developer tools for quick iteration:

- **`eval cel`** -- Evaluate CEL expressions with inline or file-based data
- **`eval template`** -- Render Go templates against JSON/YAML data

For solution file validation, use the separate **`scafctl validate`** command (covered in [Section 3](#3-validating-solution-files-with-scafctl-validate) below).

```mermaid
flowchart LR
    A["<b>Input</b><br/>Expression or Template"] --> B["<b>Evaluator</b><br/>scafctl eval"] --> C["<b>Result</b><br/>stdout output"]

    classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
    classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
    classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
    class A subtle
    class B primary
    class C accent
```

These commands are especially useful when writing or debugging resolver expressions, action templates, and solution configurations.

## 1. Evaluating CEL Expressions

> [!TIP]
> **Skip manual copy-pasting:** Materialize the file-backed fixtures (`data.json`, `greeting.tmpl`, `config.tmpl`, `values.json`, and `sample-solution.yaml`) plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=core/eval
> cd scafctl-tutorials/core/eval
> ~~~

### Basic Usage

Evaluate a simple expression:

```shell
scafctl eval cel --expression "1 + 2"
# 3
```

String operations:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl eval cel --expression '"hello".upperAscii()'
# HELLO
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl eval cel --expression '"hello".upperAscii()'
# HELLO
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

> **PowerShell note:** Single-quoted examples on this page target PowerShell 7.3+ (`Standard` native argument passing). On PowerShell 5.1 or `Legacy` mode, escape inner double quotes as `\"` or pass inputs via `--data-file` / `-f`.

### Using Inline Data

Pass JSON data to the expression via `--data`:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl eval cel --expression '_.name + " is " + string(_.age)' \
  --data '{"name": "Alice", "age": 30}'
# Alice is 30
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl eval cel --expression '_.name + " is " + string(_.age)' `
  --data '{"name": "Alice", "age": 30}'
# Alice is 30
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

The data is available under `_`, just like in solution resolvers.

### Using Data Files

For larger datasets, use `-f` / `--file` with `data.json`:

<!-- tutorial-file: core/eval/data.json -->
```json
{
  "items": [
    {"name": "item-a", "active": true},
    {"name": "item-b", "active": false},
    {"name": "item-c", "active": true}
  ]
}
```
<!-- /tutorial-file -->

```shell
# Filter active items
scafctl eval cel --expression '_.items.filter(i, i.active).map(i, i.name)' --file data.json
# item-a
# item-c
```

### Output Formats

Use `-o` to control output format:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# JSON output
scafctl eval cel --expression '{"greeting": "hello", "count": 42}' -o json

# YAML output
scafctl eval cel --expression '{"greeting": "hello", "count": 42}' -o yaml
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# JSON output
scafctl eval cel --expression '{"greeting": "hello", "count": 42}' -o json

# YAML output
scafctl eval cel --expression '{"greeting": "hello", "count": 42}' -o yaml
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Built-in Functions

Test scafctl's custom CEL extension functions:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# String functions
scafctl eval cel --expression '"hello".upperAscii()'
# HELLO

scafctl eval cel --expression '"HELLO".lowerAscii()'
# hello

scafctl eval cel --expression '"hello-world".replace("-", " ")'
# hello world
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# String functions
scafctl eval cel --expression '"hello".upperAscii()'
# HELLO

scafctl eval cel --expression '"HELLO".lowerAscii()'
# hello

scafctl eval cel --expression '"hello-world".replace("-", " ")'
# hello world
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

> [!NOTE]
> **Tip:** Use `eval cel` to prototype resolver expressions before adding them to a solution. This is much faster than running the entire solution each time.

## 2. Evaluating Go Templates

### Basic Usage

Render a template with inline data:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl eval template --template '{{.name}} has {{.count}} items' \
  --data '{"name": "project", "count": 5}'
# project has 5 items
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl eval template --template '{{.name}} has {{.count}} items' `
  --data '{"name": "project", "count": 5}'
# project has 5 items
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Template Files

For multi-line templates, use `--template-file` with `greeting.tmpl`:

<!-- tutorial-file: core/eval/greeting.tmpl -->
```gotmpl
Hello, {{.name}}!
You have {{len .items}} items:
{{range .items}}- {{.}}
{{end}}
```
<!-- /tutorial-file -->

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
scafctl eval template --template-file greeting.tmpl \
  --data '{"name": "Alice", "items": ["task-1", "task-2", "task-3"]}'
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl eval template --template-file greeting.tmpl `
  --data '{"name": "Alice", "items": ["task-1", "task-2", "task-3"]}'
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Data Files

Combine template files (`config.tmpl`) with data files (`values.json`):

<!-- tutorial-file: core/eval/config.tmpl -->
```gotmpl
service: {{ .service }}
environment: {{ .environment }}
port: {{ .port }}
replicas: {{ .replicas }}
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/eval/values.json -->
```json
{
  "service": "billing-api",
  "environment": "staging",
  "port": 8080,
  "replicas": 3
}
```
<!-- /tutorial-file -->

```shell
scafctl eval template --template-file config.tmpl --file values.json
```

### Writing Output to File

Save rendered output to a file:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl eval template --template-file config.tmpl \
  --file values.json > generated-config.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl eval template --template-file config.tmpl `
  --file values.json > generated-config.yaml
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

> [!NOTE]
> **Tip:** Use `eval template` to preview scaffold/render actions before running the full solution workflow.

## 3. Validating Solution Files with `scafctl validate`

While `eval cel` and `eval template` test individual expressions and templates, use the **`scafctl validate`** command to validate entire solution files against the schema and authoring rules.

> [!WARNING]
> **Note:** `scafctl validate` is a separate top-level command, not part of `eval`. It is included here because validation is a natural part of the expression development workflow.

### Basic Validation

Check a solution file (`sample-solution.yaml`) for schema errors and validation findings:

<!-- tutorial-file: core/eval/sample-solution.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: eval-sample
  version: 1.0.0
  description: Sample solution for practicing scafctl validate

spec:
  resolvers:
    environment:
      description: Target deployment environment
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: staging
      validate:
        with:
          - provider: validation
            inputs:
              expression: '__self in ["dev", "staging", "prod"]'
              message: "environment must be dev, staging, or prod"

    endpoint:
      description: Computed service endpoint
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'https://' + _.environment + '.api.example.com'"
```
<!-- /tutorial-file -->

```shell
scafctl validate -f sample-solution.yaml
```

Get structured validation results:

```shell
scafctl validate -f sample-solution.yaml -o json
```

### Filter by Severity

Only show findings at or above a minimum severity level:

```shell
# Show only warnings and errors (skip info)
scafctl validate -f sample-solution.yaml --severity warning
```

### Quick Validation in Scripts

Use quiet mode for CI/CD pipelines -- returns exit code only (0 = clean, non-zero = errors):

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
if scafctl validate -f sample-solution.yaml -o quiet; then
  echo "Valid!"
else
  echo "Validation failed"
  exit 1
fi
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
scafctl validate -f sample-solution.yaml -o quiet
if ($LASTEXITCODE -eq 0) { Write-Host "Valid!" } else { Write-Host "Validation failed"; exit 1 }
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Exploring Validation Rules

List all available validation rules:

```shell
scafctl validate rules
```

Get a detailed explanation of a specific rule:

```shell
scafctl validate rules <rule-id>
```

See the [Solution Validation & Rules](linting-tutorial.md) for a deep dive into validation rules and auto-fix workflows.

## 4. Common Workflows

### Prototyping Resolver Expressions

When building a new resolver, iterate quickly with `eval cel`:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# 1. Start with simple expression
scafctl eval cel --expression '"Hello, " + _.name' --data '{"name": "World"}'

# 2. Add complexity
scafctl eval cel --expression '_.items.filter(i, i.active).map(i, i.name).join(", ")' \
  --file data.json

# 3. Once working, copy to solution YAML
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# 1. Start with simple expression
scafctl eval cel --expression '"Hello, " + _.name' --data '{"name": "World"}'

# 2. Add complexity
scafctl eval cel --expression '_.items.filter(i, i.active).map(i, i.name).join(", ")' `
  --file data.json

# 3. Once working, copy to solution YAML
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Testing Template Rendering

Preview template output before integrating into actions:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Test with known data
scafctl eval template --template-file greeting.tmpl --data '{"name": "Alice", "items": ["task-1", "task-2"]}'

# Test with a JSON data file
scafctl eval template --template-file config.tmpl --file values.json
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Test with known data
$data = @{ name = "Alice"; items = @("task-1", "task-2") } | ConvertTo-Json -Compress
scafctl eval template --template-file greeting.tmpl --data $data

# Test with a JSON data file
scafctl eval template --template-file config.tmpl --file values.json
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Pre-commit Validation

Add to your pre-commit hooks or CI pipeline:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Validate all solution files in a directory
scafctl validate -f . -o quiet
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
scafctl validate -f . -o quiet
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Next Steps

- [CEL Expressions](cel-tutorial.md) -- Deep dive into CEL expression syntax and custom functions
- [Go Templates](../templates-and-files/go-templates-tutorial.md) -- Go template syntax and scafctl template functions
- [Resolver Tutorial](../../getting-started/resolver-tutorial.md) -- Use expressions in resolvers
- [Functional Testing](functional-testing.md) -- Automated solution testing
