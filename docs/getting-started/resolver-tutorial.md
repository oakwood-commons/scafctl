---
title: "Resolvers"
weight: 20
aliases:
  - "/docs/tutorials/resolver-tutorial/"
---

# Resolvers

- **Estimated time:** 20 minutes
- **What you will build / learn:** Master the 3-stage resolver pipeline (`resolve -> transform -> validate`), pass CLI parameters, build auto-inferred DAG dependencies, handle fallbacks and read-only HTTP lookups, iterate with `forEach`, and observe shape-aware `-o auto` output.

## The 3-Stage Resolver Pipeline

Every resolver runs up to three ordered **stages** before its value is finalized:

```mermaid
flowchart LR
  R["Stage 1: resolve<br/>Gather value from provider chain"] --> T["Stage 2: transform<br/>Shape __self in-place"] --> V["Stage 3: validate<br/>Enforce rules against __self"]
```

- **Resolver stages vs. DAG phases:** `resolve`, `transform`, and `validate` are the stages *inside* a single resolver; **DAG phases** (waves) are the parallel execution batches *across* resolvers computed from dependencies.
- **`transform:` vs. a downstream resolver:** Use `transform:` (referencing `__self`) when cleaning, enriching, or filtering the value owned by the same resolver. Create a separate downstream resolver when combining multiple upstream resolvers (`_.a` + `_.b`) or when callers need both the raw and derived values independently.

Inspect the `transform` schema and list providers that support it right from the CLI:

~~~shell
# Goal: inspect the schema for a resolver's transform stage
scafctl explain resolver.transform
~~~

~~~shell
# Goal: list built-in and official providers supporting the transform capability
scafctl get provider --capability=transform
~~~

Takeaway: `resolve` gathers raw data, `transform` shapes `__self` in place, and `validate` checks constraints on the final value.

## Table of Contents

1. [Your First Resolver (`-o auto` Table)](#your-first-resolver)
2. [Using Parameters](#using-parameters)
3. [Resolver Dependencies (`-o auto` Tree)](#resolver-dependencies)
4. [Transformations (`transform` & `__self`)](#transformations)
5. [Validation (`validate` & Exit Policies)](#validation)
6. [Conditional Execution (`when`)](#conditional-execution)
7. [Error Handling & Fallbacks](#error-handling)
8. [Working with Read-Only HTTP APIs](#working-with-http-apis)
9. [Pipelines, `forEach`, and Redaction](#pipelines-and-foreach)
10. [Troubleshooting](#troubleshooting)

---

## Your First Resolver

Materialize all 9 progressive resolver labs into `./scafctl-tutorials/`:

~~~shell
# Goal: drop all core/resolvers lab files and an OS-native README into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=core/resolvers
cd scafctl-tutorials/core/resolvers
~~~

Inspect `hello.yaml`:

<!-- tutorial-file: core/resolvers/hello.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: hello-world
  version: 1.0.0

spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Hello, World!"
```
<!-- /tutorial-file -->

Run it with default `-o auto` output:

~~~shell
# Goal: evaluate hello.yaml and observe -o auto select a KEY / VALUE table for a flat map
scafctl run resolver -f hello.yaml
~~~

```output
╭─ scafctl run resolver ─╮
│KEY       VALUE         │
│─────────────────────── │
│greeting  Hello, World! │
╰ _ ─────────── map: 1/1 ╯
```

`-o auto` renders a flat scalar map as a compact `KEY / VALUE` table without requiring `-o json`.

---

## Using Parameters

Parameters let callers supply inputs from CLI flags, parameter files, stdin, or interactive forms (`greet.yaml`):

<!-- tutorial-file: core/resolvers/greet.yaml hl="provider: parameter" hl="key: user_name" hl='default: "World"' -->
```yaml {hl_lines=[13,15,16]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parameterized-greeting
  version: 1.0.0

spec:
  resolvers:
    name:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: user_name
              default: "World"

    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello, ' + _.name + '!'"
```
<!-- /tutorial-file -->

Run with the default parameter, then pass `-r user_name=Alice`:

~~~shell
# Goal: run greet.yaml using its inline default parameter value
scafctl run resolver -f greet.yaml
~~~

~~~shell
# Goal: override user_name from the CLI
scafctl run resolver -f greet.yaml -r user_name=Alice
~~~

```output
╭─ scafctl run resolver ─╮
│KEY       VALUE         │
│─────────────────────── │
│greeting  Hello, Alice! │
│name      Alice         │
╰ _ ─────────── map: 1/2 ╯
```

### Loading Parameter Files and Stdin

Create or use `params.yaml`:

<!-- tutorial-file: core/resolvers/params.yaml -->
```yaml
user_name: Charlie
```
<!-- /tutorial-file -->

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# Goal: load parameters from params.yaml (or pipe JSON/YAML with @-)
scafctl run resolver -f greet.yaml -r @params.yaml
echo '{"user_name": "Charlie"}' | scafctl run resolver -f greet.yaml -r @-
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
# Goal: wrap @file in single quotes to avoid PowerShell's splatting operator
scafctl run resolver -f greet.yaml -r '@params.yaml'
'{"user_name": "Charlie"}' | scafctl run resolver -f greet.yaml -r '@-'
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Interactive Parameter Prompts (`--interactive-params`)

~~~shell
# Goal: fill parameters interactively using a schema-driven terminal form
scafctl run resolver -f greet.yaml --interactive-params
~~~

`--interactive-params` displays each parameter's description, constraints, and defaults so callers can preview or run without memorizing flag keys.

---

## Resolver Dependencies

Resolvers infer DAG edges automatically whenever one resolver references another via `_.name`, `rslvr:`, or `tmpl:` (`config.yaml`):

<!-- tutorial-file: core/resolvers/config.yaml hl="_.environment" hl="_.port" hl="_.base_url" -->
```yaml {hl_lines=[34,36,46,47,48,49]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: config-builder
  version: 1.0.0

spec:
  resolvers:
    environment:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: development

    port:
      type: int
      resolve:
        with:
          - provider: parameter
            inputs:
              key: port
              default: 8080

    base_url:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: |
                _.environment == 'production'
                  ? 'https://api.example.com'
                  : 'http://localhost:' + string(_.port)

    config:
      type: any
      resolve:
        with:
          - provider: cel
            inputs:
              expression: |
                {
                  'environment': _.environment,
                  'port': _.port,
                  'baseUrl': _.base_url,
                  'debug': _.environment != 'production'
                }
```
<!-- /tutorial-file -->

Run `config.yaml` and notice how `-o auto` automatically switches from a flat table to a hierarchical tree because `config` is a nested map:

~~~shell
# Goal: run config.yaml with stderr wave progress and observe -o auto render a tree
scafctl run resolver -f config.yaml --progress=plain
~~~

```output
.
├── base_url: http://localhost:8080
├── config
│   ├── baseUrl: http://localhost:8080
│   ├── debug: true
│   ├── environment: development
│   └── port: 8080
├── environment: development
└── port: 8080
```

~~~shell
# Goal: render the resolver dependency DAG statically or interactively with -i
scafctl run resolver -f config.yaml -o graph -i
~~~

`environment` and `port` ran in Phase 1, `base_url` ran in Phase 2, and `config` assembled them in Phase 3 without any manual `dependsOn` boilerplate.

---

## Transformations

The `transform` stage shapes a resolver's value in place after `resolve` succeeds. Inside `transform`, `__self` holds the current value, and each step receives the output of the step before it (`transform.yaml`):

<!-- tutorial-file: core/resolvers/transform.yaml hl="block:transform:" -->
```yaml {hl_lines=[18,19,20,21,22,23,24,25,37,38,39,40,41,42,43,44]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: transform-example
  version: 1.0.0

spec:
  resolvers:
    raw_input:
      description: Normalize a user-supplied string through chained transform steps
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: input
              default: "  Hello World  "
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.trim()"
          - provider: cel
            inputs:
              expression: "__self.lowerAscii()"

    base_config:
      description: Enrich a base configuration map with defaults
      type: any
      resolve:
        with:
          - provider: static
            inputs:
              value:
                name: my-app
                version: "1.0.0"
      transform:
        with:
          - provider: cel
            inputs:
              expression: "map.merge(__self, {'environment': 'development'})"
          - provider: cel
            inputs:
              expression: "map.merge(__self, {'debug': true, 'logLevel': 'info'})"
```
<!-- /tutorial-file -->

Run `transform.yaml` with `-o auto`, or request `-o json` when piping exact JSON types:

~~~shell
# Goal: observe chained __self string trimming and map.merge enrichment in -o auto tree output
scafctl run resolver -f transform.yaml
~~~

```output
.
├── base_config
│   ├── debug: true
│   ├── environment: development
│   ├── logLevel: info
│   ├── name: my-app
│   └── version: 1.0.0
└── raw_input: hello world
```

~~~shell
# Goal: emit exact JSON types for downstream machine consumption
scafctl run resolver -f transform.yaml -o json
~~~

Each `transform.with` step refined `__self` in place without introducing intermediate helper resolvers.

---

## Validation

The `validate` stage runs after `transform` and checks all rules on `__self`, aggregating every failure rather than stopping at the first error. Individual rules inside `validate.with` can also carry their own `when` condition (`validation.yaml`):

<!-- tutorial-file: core/resolvers/validation.yaml hl="block:validate:" -->
```yaml {hl_lines=[28,29,30,31,32,33,44,45,46,47,48,49,50,51,52,53,64,65,66,67,68,69,70,71,72,73,74,75]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-validation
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
              key: env
              default: development

    port:
      description: Service port validated against non-privileged range
      type: int
      resolve:
        with:
          - provider: parameter
            inputs:
              key: port
              default: 8080
      validate:
        with:
          - provider: validation
            inputs:
              expression: "__self >= 1024 && __self <= 65535"
              message: "Port must be between 1024 and 65535"

    email:
      description: Contact email validated with multiple aggregated rules
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: email
              default: "user@example.com"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\\.[a-zA-Z]{2,}$"
              message: "Invalid email format"
          - provider: validation
            inputs:
              expression: "!__self.endsWith('.test')"
              message: "Test emails not allowed"

    appName:
      description: Application name with environment-gated production prefix check
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: appName
              default: my-app
      validate:
        with:
          - provider: validation
            inputs:
              match: "^[a-z0-9-]+$"
              message: "Name must be lowercase alphanumeric with hyphens"
          - provider: validation
            when:
              expr: "_.environment == 'production'"
            inputs:
              match: "^prod-"
              message: "Production app names must start with 'prod-'"
```
<!-- /tutorial-file -->

By default, `scafctl run resolver` uses `--on-validation-error=warn`: it prints all aggregated failures to stderr, still emits the resolved values for debugging, and exits `0`. To fail non-zero (`exit 2`), use `scafctl validate resolver` or pass `--on-validation-error=error`:

~~~shell
# Goal: observe aggregated multi-rule validation warnings under default --on-validation-error=warn
scafctl run resolver -f validation.yaml -r email=not-an-email.test
~~~

```output
[warn] 1 resolver(s) failed validation:
  - email:
    - Invalid email format
    - Test emails not allowed
  Hint: run 'scafctl validate resolver' or pass --on-validation-error=error to exit non-zero
╭──── scafctl run resolver ────╮
│KEY          VALUE            │
│──────────────────────────────│
│appName      my-app           │
│email        not-an-email.test│
│environment  development      │
│port         8080             │
╰ _ ───────────────── map: 1/4 ╯
```

~~~shell
# Goal: enforce validation strictly (exits with code 2 on failure)
scafctl validate resolver -f validation.yaml -r env=production -r appName=my-app
~~~

`run resolver` lets you inspect bad values safely, while `validate resolver` enforces validation gates in CI.

---

## Conditional Execution

Attach `when` at the resolver level to skip an entire resolver, or on an individual `transform.with` / `resolve.with` step to gate one step (`conditional.yaml`):

<!-- tutorial-file: core/resolvers/conditional.yaml hl="block:when:" -->
```yaml {hl_lines=[22,23,44,45]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: conditional-example
  version: 1.0.0

spec:
  resolvers:
    environment:
      description: Active environment name
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: development

    # Resolver-level condition: skips the entire resolver outside production
    prod_config:
      description: Production-only tuning values
      when:
        expr: "_.environment == 'production'"
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "strict-tls-enabled"

    # Step-level condition: transform runs only when enabled
    feature_flags:
      description: Feature flag map with conditional transform enrichment
      type: any
      resolve:
        with:
          - provider: static
            inputs:
              value:
                enable_transform: true
      transform:
        with:
          - provider: cel
            when:
              expr: "__self.enable_transform == true"
            inputs:
              expression: "map.merge(__self, {'transformed': true})"
```
<!-- /tutorial-file -->

Compare default (`development`) vs. `production`:

~~~shell
# Goal: run with default development env (prod_config is skipped)
scafctl run resolver -f conditional.yaml
~~~

```output
.
├── environment: development
└── feature_flags
    ├── enable_transform: true
    └── transformed: true
```

~~~shell
# Goal: switch to production to include prod_config
scafctl run resolver -f conditional.yaml -r env=production
~~~

Skipped resolvers are omitted from the resolved output map, while `-r env=production` includes `prod_config`.

---

## Error Handling

`resolve.with` acts as a fallback chain: sources are tried top-to-bottom until one succeeds. Set `continueOnError` to a boolean or a CEL expression inspecting `__error` to recover selectively, and use `messages.error` to format user-friendly errors (`fallback.yaml`):

<!-- tutorial-file: core/resolvers/fallback.yaml hl="block:continueOnError:" hl="block:messages:" -->
```yaml {hl_lines=[16,17,31,32,33]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fallback-example
  version: 1.0.0

spec:
  resolvers:
    config:
      description: Configuration loaded from local override file with static fallback
      type: any
      resolve:
        with:
          # Try local override file first; recover only when file is missing
          - provider: file
            continueOnError:
              expr: '__error.contains("does not exist") || __error.contains("no such file") || __error.contains("cannot find")'
            inputs:
              operation: read
              path: ./missing-config.json
          # Unconditional default fallback
          - provider: static
            inputs:
              value:
                debug: false
                timeout: 30

    port:
      description: Application port with a custom formatted validation error message
      type: int
      messages:
        error:
          tmpl: "Port must be between 1024 and 65535 (details: {{ .__error }})"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: port
              default: 8080
      validate:
        with:
          - provider: validation
            inputs:
              expression: "__self >= 1024 && __self <= 65535"
              message: "invalid port range"
```
<!-- /tutorial-file -->

Run `fallback.yaml` to see conditional recovery fall through to static defaults, then trigger the custom error template:

~~~shell
# Goal: verify file-not-found recovery falls back to static defaults
scafctl run resolver -f fallback.yaml
~~~

```output
.
├── config
│   ├── debug: false
│   └── timeout: 30
└── port: 8080
```

~~~shell
# Goal: trigger the custom messages.error template on port validation failure
scafctl validate resolver -f fallback.yaml -r port=80
~~~

Conditional `continueOnError` recovers only on expected missing-file errors rather than masking unexpected parse or permission failures.

---

## Working with HTTP APIs

Resolvers support read-only HTTP calls via the `http` provider, including `acceptableStatusCodes` (to treat `404` as a normal non-error outcome) and `sensitive: true` token headers (`http-lookup.yaml`):

> [!IMPORTANT]
> **Resolvers run during `--dry-run`:** Because `scafctl run solution --dry-run` and `scafctl render solution` execute all resolvers to build the action plan, keep `spec.resolvers` strictly **read-only** (`GET` or GraphQL `query` lookups). Place mutating HTTP requests (`POST`/`PUT`/`PATCH`/`DELETE`) in `spec.workflow.actions` -- enforced by the `http-mutating-in-resolver` and `write-operation-in-resolver` lint rules.

<!-- tutorial-file: core/resolvers/http-lookup.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: http-lookup
  version: 1.0.0

spec:
  resolvers:
    api_token:
      description: Fixed demo API token, redacted in table output
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: demo-token

    api_data:
      description: Read-only HTTP GET request returning projected status metadata
      type: any
      resolve:
        with:
          - provider: http
            inputs:
              url: https://httpbin.org/get
              method: GET
              autoParseJson: true
              headers:
                Accept: application/json
                Authorization:
                  tmpl: "Bearer {{ .api_token }}"
              timeout: 10
      transform:
        with:
          - provider: cel
            inputs:
              expression: '{"statusCode": __self.statusCode, "success": __self.success}'

    optional_resource:
      description: Read-only lookup treating 404 Not Found as a normal result
      type: any
      resolve:
        with:
          - provider: http
            inputs:
              url: https://httpbin.org/status/404
              method: GET
              acceptableStatusCodes: [200, 404]
              timeout: 10
      transform:
        with:
          - provider: cel
            inputs:
              expression: '{"statusCode": __self.statusCode, "success": __self.success}'
```
<!-- /tutorial-file -->

Run `http-lookup.yaml` directly with no filter flags:

~~~shell
# Goal: execute read-only HTTP lookups and observe transformed status alongside [REDACTED] api_token
scafctl run resolver -f http-lookup.yaml
~~~

```output
.
├── api_data
│   ├── statusCode: 200
│   └── success: true
├── api_token: [REDACTED]
└── optional_resource
    ├── statusCode: 404
    └── success: true
```

Both `200` and `404` succeeded (`success: true`) while `api_token` stayed `[REDACTED]` in human output.

---

## Pipelines and `forEach`

Combine `resolve -> transform -> validate` with `forEach` iteration and `sensitive: true` redaction in one pipeline (`pipeline.yaml`):

<!-- tutorial-file: core/resolvers/pipeline.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: data-pipeline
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
              key: env
              default: development

    database_url:
      description: Environment-aware database connection string (redacted in table output)
      type: string
      sensitive: true
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: DATABASE_URL
              raw: true
              default:
                expr: >-
                  _.environment == 'production'
                    ? 'postgres://prod-db.internal:5432/app'
                    : 'postgres://localhost:5432/app_dev'

    raw_users:
      description: Source user inventory
      type: array
      resolve:
        with:
          - provider: static
            inputs:
              value:
                - id: 1
                  name: "Alice"
                  active: true
                - id: 2
                  name: "Bob"
                  active: false
                - id: 3
                  name: "Carol"
                  active: true

    # Multi-step transform + validate + forEach iteration
    active_user_labels:
      description: Filtered and formatted labels for active users via forEach
      type: array
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.raw_users"
      transform:
        with:
          - provider: cel
            forEach:
              item: user
              index: idx
            when:
              expr: "user.active == true"
            inputs:
              expression: "string(idx) + ':' + user.name"
      validate:
        with:
          - provider: validation
            inputs:
              expression: "size(__self) > 0"
              message: "At least one active user is required"
```
<!-- /tutorial-file -->

Items where `when` evaluates to `false` are removed from the output array by default (add `keepSkipped: true` inside `forEach` to preserve `nil` slots for index alignment).

~~~shell
# Goal: run pipeline.yaml and observe forEach filtering alongside [REDACTED] sensitive values
scafctl run resolver -f pipeline.yaml
~~~

```output
.
├── active_user_labels: [0:Alice, 2:Carol]
├── database_url: [REDACTED]
├── environment: development
└── raw_users
    ├── [0]
    │   ├── active: true
    │   ├── id: 1
    │   └── name: Alice
    ├── [1]
    │   ├── active: false
    │   ├── id: 2
    │   └── name: Bob
    └── [2]
        ├── active: true
        ├── id: 3
        └── name: Carol
```

Pass `--show-sensitive` when you explicitly want to inspect redacted values locally:

~~~shell
# Goal: reveal sensitive values in human output when explicitly needed
scafctl run resolver -f pipeline.yaml --show-sensitive
~~~

```output
.
├── active_user_labels: [0:Alice, 2:Carol]
├── database_url: postgres://localhost:5432/app_dev
...
```

~~~shell
# Goal: extract only active_user_labels as JSON for downstream scripting
scafctl run resolver active_user_labels -f pipeline.yaml -o json
~~~

`sensitive: true` keeps `database_url` redacted in human table/tree output unless `--show-sensitive` or `-o json`/`-o yaml` is requested, while `forEach` filtered out inactive user `Bob` before `validate` checked `size(__self) > 0`.

---

## Troubleshooting

- **Circular dependency (`resolver-cycle`)**: Two resolvers reference each other in `resolve`, `transform`, or `when` (or use `_.self` instead of `__self`). Fix by breaking the cycle or switching self-references to `__self`.
- **Type coercion failure**: Returned value cannot be coerced to declared `type`. Inspect raw values without transforms using `scafctl run resolver --skip-transform -f <file>`.
- **Unexpected validation exit code**: Remember `run resolver` defaults to `--on-validation-error=warn` (`exit 0`); use `scafctl validate resolver` when validation must fail the command.

## Next Step

- **STEP 03 OF 06:** [Actions](actions-tutorial.md) -- Orchestrate parallel workflows, `forEach`, retries, and guaranteed `finally` cleanup.
- **Related:** [Multi-Auth & Keyless Workflows](../guides/auth/multi-auth-keyless-workflows.md), [CLI Output Formats & Filtering](../guides/authoring/output-formats-and-filtering.md), [Solution YAML Schema Reference](../reference/solution-schema-reference.md#resolver), [Built-In Provider Reference](../reference/builtin-providers-reference.md)
