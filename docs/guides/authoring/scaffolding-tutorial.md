---
title: "Solution Scaffolding"
weight: 10
aliases:
  - "/docs/tutorials/scaffolding-tutorial/"
---

# Solution Scaffolding

This tutorial covers using `scafctl new solution` to quickly scaffold new solution files with the correct structure, providers, and best practices.

## Overview

The `new solution` command generates a complete, valid solution YAML file based on your inputs. Instead of writing YAML from scratch (and getting field names wrong), scaffolding gives you a working starting point.

```mermaid
flowchart LR
  A["<b>Parameters</b><br/>name, features"] --> B["<b>Generator</b><br/>scafctl new solution"] --> C["<b>Scaffold</b><br/>Solution YAML file"]

  classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
  classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
  classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
  class A subtle
  class B primary
  class C accent
```

## 1. Quick Start

> [!TIP]
> **Ready-made lab files:** Materialize the sample scaffold (`my-app.yaml`) and customized generator (`project-generator.yaml`) into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=getting-started/02-scaffolding
> cd scafctl-tutorials/getting-started/02-scaffolding
> ~~~

### Interactive Wizard (`-i`)

Prefer guided prompts over memorizing flags? Launch the interactive scaffolding wizard:

```shell
# Open the interactive scaffold form
scafctl new solution -i
```

```shell
# Or pre-fill a name and customize the rest interactively
scafctl new solution my-app -i
```

Inside the form, pick features and provider examples, press `Alt+D` to preview the generated YAML live, `Tab` to `[ Copy Command ]` (or press `y` when focus is outside a text input) to copy the equivalent CLI command, and press `Ctrl+S` to emit or save the file.

![Interactive solution scaffolding wizard with live YAML preview](/images/tutorials/scaffolding-wizard.svg)

### Generate a Basic Solution

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl new solution my-app \
  -d "My application configuration" \
  --output-file my-app.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl new solution my-app `
  -d "My application configuration" `
  --output-file my-app.yaml
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

This generates a valid solution file (`my-app.yaml`) with:
- Correct `apiVersion` and `kind`
- Metadata with name and description
- A validated `inputName` parameter resolver and a `processed` CEL transform resolver
- An example `hello` message action
- A starter `spec.testing.cases` test suite

<!-- tutorial-file: getting-started/02-scaffolding/my-app.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-app
  description: My application configuration
  tags:
    - scaffold

spec:
  resolvers:
    # User-provided input (override with -r inputName=your-value)
    inputName:
      type: string
      description: "A user-provided input value"
      example: "my-value"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: inputName
              default: "my-value"
      validate:
        with:
          - provider: validation
            inputs:
              expression: 'size(__self) >= 1 && size(__self) <= 100'
            message: "Input must be between 1 and 100 characters"
    # Transformed value
    processed:
      type: string
      description: "A value processed through a transform"
      dependsOn:
        - inputName
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'raw-data'"
      transform:
        with:
          - provider: cel
            inputs:
              expression: '__self.upperAscii()'

  workflow:
    actions:
      # Example action
      hello:
        provider: message
        description: "A simple action"
        inputs:
          message:
            expr: "'Hello, ' + _.inputName + ' - processed: ' + _.processed"

  testing:
    cases:
      # Verify resolvers produce expected values
      basic-resolve:
        description: "Verify resolvers resolve successfully"
        command: [run, resolver]
        args: ["-o", "json", "-r", "inputName=test-value"]
        assertions:
          - expression: __exitCode == 0
          - expression: __output.inputName == "test-value"
```
<!-- /tutorial-file -->

### Verify the Output

Immediately validate, test, and run the generated file:

```shell
scafctl validate -f my-app.yaml
scafctl test -f my-app.yaml
scafctl run solution -f my-app.yaml
```

## 2. Choosing Providers

Specify which providers to include in the scaffolded solution:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Include specific providers
scafctl new solution api-collector \
  -d "Collect data from APIs" \
  --providers http,exec,go-template \
  --output-file api-collector.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Include specific providers
scafctl new solution api-collector `
  -d "Collect data from APIs" `
  --providers http,exec,go-template `
  --output-file api-collector.yaml
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

The generator creates resolver examples using each specified provider with correct input schemas.

### Available Providers

Not sure which providers to use? List them in a table or browse interactively with `/` search and detail drill-down (`Right`):

```shell
scafctl get provider
scafctl get provider http
```

Browse providers interactively with `/` search and detail drill-down (`Right`):

```shell
scafctl get provider -i
```

## 3. Starting from Examples

Instead of scaffolding from scratch, you can also start from an existing example:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Browse available solution examples
scafctl get examples --category solutions

# Download one as a starting point
scafctl get examples solutions/email-notifier/solution.yaml > my-solution.yaml

# Modify and validate
scafctl validate -f my-solution.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
scafctl get examples --category solutions
scafctl get examples solutions/email-notifier/solution.yaml | Out-File -FilePath my-solution.yaml -Encoding utf8
scafctl validate -f my-solution.yaml
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

Or browse available solution examples interactively:

```shell
scafctl get examples --category solutions -i
```

This is useful when you want a more complete starting point with real patterns (parameters, validation, actions, composition).

## 4. Common Scaffolding Patterns

### Resolver-Only Solution

For solutions that just gather and transform data without side-effect actions:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl new solution data-collector \
  -d "Gather configuration from multiple sources" \
  --providers static,env,http,cel \
  --output-file data-collector.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl new solution data-collector `
  -d "Gather configuration from multiple sources" `
  --providers static,env,http,cel `
  --output-file data-collector.yaml
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

Then run with the resolver command:

```shell
scafctl run resolver -f data-collector.yaml -o yaml
```

### Full Workflow Solution

For solutions with actions:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl new solution deploy-pipeline \
  -d "Deployment automation pipeline" \
  --providers static,exec,cel \
  --output-file deploy-pipeline.yaml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
scafctl new solution deploy-pipeline `
  -d "Deployment automation pipeline" `
  --providers static,exec,cel `
  --output-file deploy-pipeline.yaml
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Adding Tests After Scaffolding

Once your solution works, add functional tests. For multi-file or file-writing scaffolds, combine `spec.workflow.defaultOutputDir` with `file` actions and inline `spec.testing.cases` (see `project-generator.yaml` in the lab folder):

<!-- tutorial-file: getting-started/02-scaffolding/project-generator.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: project-generator
  version: "0.1.0"
  description: Customized scaffolded solution that generates an environment config file
  tags:
    - scaffold

spec:
  resolvers:
    appName:
      type: string
      description: "Application name"
      example: "billing-api"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: appName
              default: "my-app"
      validate:
        with:
          - provider: validation
            inputs:
              expression: 'size(__self) >= 1 && size(__self) <= 64'
              message: "appName must be between 1 and 64 characters"

    environment:
      type: string
      description: "Target environment"
      example: "dev"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
              default: "dev"
      validate:
        with:
          - provider: validation
            inputs:
              expression: '__self in ["dev", "staging", "prod"]'
              message: "environment must be dev, staging, or prod"

    renderedConfig:
      type: string
      description: "Rendered YAML configuration payload"
      resolve:
        with:
          - provider: go-template
            inputs:
              name: app-config
              template: |
                app: {{ .appName }}
                environment: {{ .environment }}

  workflow:
    defaultOutputDir: ./output
    actions:
      writeConfig:
        provider: file
        description: "Write the rendered application configuration file"
        inputs:
          operation: write
          path: config.yaml
          content:
            rslvr: renderedConfig

      summary:
        provider: message
        description: "Report where the generated config was written"
        dependsOn:
          - writeConfig
        inputs:
          type: success
          message:
            expr: '"Generated config.yaml for " + _.appName + " in " + __outputDir'

  testing:
    cases:
      default-generate:
        description: "Verify default generation writes config.yaml"
        command: [run, solution]
        assertions:
          - expression: __exitCode == 0
          - contains: "Generated config.yaml for my-app"
          - expression: '"output/config.yaml" in __files && __files["output/config.yaml"].exists'

      prod-resolvers:
        description: "Verify resolvers render prod parameters"
        command: [run, resolver]
        args: ["-o", "json", "appName=billing-api", "environment=prod"]
        assertions:
          - expression: __exitCode == 0
          - expression: __output.appName == "billing-api"
          - expression: __output.environment == "prod"
```
<!-- /tutorial-file -->

Validate, test, and run the customized scaffold:

```shell
scafctl validate -f project-generator.yaml
scafctl test -f project-generator.yaml
scafctl run solution -f project-generator.yaml appName=billing-api environment=prod
```

## 5. Workflow

The recommended scaffolding workflow:

1. **Scaffold** -- `scafctl new solution my-app -d "My application" --output-file my-app.yaml` (or `scafctl new solution -i` interactively)
2. **Validate** -- `scafctl validate -f my-app.yaml`
3. **Edit** -- Modify resolvers and actions for your needs
4. **Validate again** -- `scafctl validate -f my-app.yaml`
5. **Test** -- `scafctl run resolver -f my-app.yaml` to verify resolvers
6. **Run** -- `scafctl run solution -f my-app.yaml` for the full workflow

## Next Steps

- [Getting Started](../../getting-started/getting-started.md) -- Full getting started guide
- [Resolver Tutorial](../../getting-started/resolver-tutorial.md) -- Deep dive into resolvers
- [Actions Tutorial](../../getting-started/actions-tutorial.md) -- Build workflow actions
- [Provider Reference](../../reference/provider-reference.md) -- All available providers
- [Functional Testing](functional-testing.md) -- Add automated tests
- [Expression Evaluation](eval-tutorial.md) -- Test expressions before adding to solutions
