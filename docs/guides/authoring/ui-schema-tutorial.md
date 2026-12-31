---
title: "Parameter UI Schema"
weight: 40
aliases:
  - "/docs/tutorials/ui-schema-tutorial/"
---

# Parameter UI Schema

`scafctl get schema` generates a deterministic JSON Schema (Draft 2020-12) from a solution's user-facing parameter resolvers (`provider: parameter`). Use it to drive dynamic workflow forms in Red Hat Developer Hub (RHDH) Orchestrator, Backstage Scaffolder, `react-jsonschema-form` (RJSF), or custom self-service portals without maintaining duplicate form definitions by hand.

## What Gets Extracted Automatically

From any solution file, directory, stdin (`-f -`), or catalog reference, `scafctl get schema` inspects parameter resolvers and extracts:

- **Types**: `string`, `int`/`integer` -> `integer`, `float`/`number` -> `number`, `bool`/`boolean` -> `boolean`, `array` (with inferred `items`), `object`/`map` -> `object`, and `time`/`timestamp`/`datetime` -> `string` (`format: "date-time"`). Unset or `any` types default to `string`.
- **Metadata**: `displayName` -> `title`, `description` -> `description`, `example` -> `examples`, and `inputs.default` (or static fallback) -> `default`.
- **Required fields**: Parameters without a default or guaranteed fallback are listed in a sorted `required` array.
- **Sensitive fields**: Parameters marked `sensitive: true` (or sharing parameter keys with a sensitive resolver) emit `"format": "password"` and `"writeOnly": true`, and never include `default`, `examples`, `enum`, `pattern`, or numeric value bounds in the exported schema.
- **Enums & Validation Constraints**: Static constraints from unconditional `validation` provider steps (`match` -> `pattern`, `notMatch` -> `not.pattern`, numeric bounds -> `minimum`/`maximum`/`exclusiveMinimum`/`exclusiveMaximum`, `size(__self)` -> `minLength`/`maxLength`/`minItems`/`maxItems`/`minProperties`/`maxProperties`, and `__self in [...]` / equality disjunctions -> `enum`). Workflow action `when`-clauses remain advisory usage metadata and do not restrict schema enums.

## Basic Usage

> [!TIP]
> **Ready-to-run lab files:** Materialize `ui-schema.yaml`, `ui-schema-overrides.yaml`, `params.yaml`, and an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=core/ui-schema
> cd scafctl-tutorials/core/ui-schema
> ~~~

~~~bash
# Emit YAML schema (default for human reading) from a local solution
scafctl get schema -f ui-schema.yaml

# Emit pretty-printed JSON Schema
scafctl get schema -f ui-schema.yaml -o json

# Write JSON Schema directly to a file (0600 permissions)
scafctl get schema -f ui-schema.yaml --output-file params.schema.json

# Inspect a packaged catalog solution
scafctl get schema service-provisioner@1.0.0 -o json
~~~

## Scoping to a Workflow Action (`--action`)

Multi-entrypoint solutions often declare explicit actions (`explicit: true`) that consume only a subset of parameters. Pass `-a` / `--action` (by action name or alias) to generate a schema containing only the parameters transitively referenced by that entrypoint:

~~~bash
# Default workflow entrypoint parameters
scafctl get schema -f ui-schema.yaml -o json

# Scoped to the 'deploy' action (or its alias '-a d')
scafctl get schema -f ui-schema.yaml --action deploy -o json
~~~

## Applying UI Overrides (`--override-file`)

Orchestrator portals support inline UI keywords (`ui:widget`, `ui:order`, `ui:hidden`, `ui:description`, `ui:props`, `ui:options`). Pass `--override-file` with a JSON or YAML document to deep-merge UI hints or property-level schema refinements on top of the generated schema:

<!-- tutorial-file: core/ui-schema/ui-schema-overrides.yaml -->
~~~yaml
# UI customization overrides for ui-schema.yaml:
#   scafctl get schema -f ui-schema.yaml --override-file ui-schema-overrides.yaml -o json
ui:order:
  - serviceName
  - environment
  - replicas
  - registryToken
properties:
  environment:
    ui:widget: radio
    ui:description: Choose the target deployment tier
    ui:props:
      inline: true
  registryToken:
    ui:widget: password
    ui:description: Token is masked and never echoed in logs or snapshots
~~~
<!-- /tutorial-file -->

~~~shell
scafctl get schema -f ui-schema.yaml --override-file ui-schema-overrides.yaml -o json
~~~

Merge semantics:

- Nested objects (`properties`, individual property schemas, `ui:props`, `ui:options`) merge recursively so generated `type`, `pattern`, `enum`, and bounds are preserved.
- Arrays (`ui:order`, `enum`, `required`) replace existing arrays.
- Explicit `null` values delete the corresponding key from the target object.
- Override files are confined to regular files up to 1 MiB (`MaxOverrideFileSize`) and validated before mutation.

## Validating Parameter Payloads

Because `scafctl get schema` emits standard Draft 2020-12 JSON Schema, you can validate parameter payloads directly with `scafctl validate schema`:

~~~bash
scafctl get schema -f ui-schema.yaml --output-file ./params.schema.json
scafctl validate schema --schema ./params.schema.json --data ./params.yaml
~~~

## Querying with CEL (`-e`) and Interactive Mode (`-i`)

All `kvx` output flags are supported:

~~~shell
# Project required parameter names as bare plain-text lines
scafctl get schema -f ui-schema.yaml -e '_.required'

# Project a single scalar field
scafctl get schema -f ui-schema.yaml -e '_.properties.registryToken.format'
~~~

Explore the generated schema in the interactive `kvx` TUI:

~~~shell
scafctl get schema -f ui-schema.yaml -i
~~~

## Running Interactively in the Terminal (`--interactive-params`)

`scafctl` uses the same parameter schema engine inside the terminal. On an interactive TTY, omitting required parameters (`serviceName` and `registryToken` in `ui-schema.yaml`) opens a form automatically, or you can request it explicitly at any time with `--interactive-params`:

~~~shell
# Prompt for all workflow parameters (masked password input for sensitive fields)
scafctl run solution -f ui-schema.yaml --interactive-params
~~~

Scope the interactive form to parameters consumed by an explicit `deploy` action:

~~~shell
scafctl run action deploy -f ui-schema.yaml --interactive-params
~~~

~~~shell
scafctl run solution -f ui-schema.yaml -a deploy --interactive-params
~~~

Fields marked `sensitive: true` render as masked password inputs (`*` placeholders in the generated command preview), enum validations render as inline selectors, and `Ctrl+S` submits the values straight into execution (`[ Copy Command ]`, or `y` outside text inputs, copies the equivalent CLI command).

![Interactive parameter form driven by solution schema](/images/tutorials/interactive-params-form.svg)
