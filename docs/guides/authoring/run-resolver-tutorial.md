---
title: "Running & Debugging Resolvers"
weight: 20
aliases:
  - "/docs/tutorials/run-resolver-tutorial/"
---

# Running & Debugging Resolvers

Run resolvers standalone during authoring, inspect dependency graphs and execution timing, preview the pre-execution `__plan`, and validate resolver inputs and types without executing workflow actions.

> **New to resolvers?** Start with [Resolver Basics](../../getting-started/resolver-tutorial.md). See [CLI Reference: `run resolver`](../../reference/cli-reference.md#scafctl-run-resolver) for the complete flag list.

---

## 1. Running Resolvers Without Actions

Execute all resolvers in a solution with `scafctl run resolver`:

<!-- tutorial-file: core/run-resolver/demo.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-demo
  version: 1.0.0
spec:
  resolvers:
    environment:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: production
    region:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: us-west-2
    app_name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: my-app
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f demo.yaml
~~~

Pass one or more resolver names positionally to run a targeted subset:

<!-- tutorial-file: core/run-resolver/dep-demo.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dep-demo
  version: 1.0.0
spec:
  resolvers:
    base_url:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: https://api.example.com
    endpoint:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: base_url
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self + '/v2/data'"
    unrelated:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: not-needed
~~~
<!-- /tutorial-file -->

~~~shell
# Run only the requested resolver
scafctl run resolver endpoint -f dep-demo.yaml

# Include transitive dependencies alongside requested resolvers
scafctl run resolver endpoint -f dep-demo.yaml --include-deps
~~~

Use `-a` / `--action` (repeatable) to scope resolver evaluation to only the resolvers referenced by a specific workflow action.

---

## 2. Inspecting Execution, `__plan`, and Phases

### Timing and Provider Metadata (`--show-execution`)

Pass `--show-execution` to attach `__execution` (phase numbers, duration per resolver, dependencies, and providers used):

~~~shell
scafctl run resolver -f dep-demo.yaml --show-execution -o json
~~~

### Pre-Execution Plan (`__plan`)

Resolvers can inspect `__plan` to see topology, phase assignments, and dependencies before downstream steps execute:

<!-- tutorial-file: core/run-resolver/plan-aware.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plan-aware
  version: 1.0.0
spec:
  resolvers:
    base_url:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: https://api.example.com

    endpoint:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.base_url + '/v2/data'"

    # Only resolve if endpoint actually has dependencies
    # (guards against misconfiguration where endpoint was made standalone)
    endpoint_info:
      type: string
      when:
        expr: "__plan['endpoint'].dependencyCount > 0"
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >-
                'endpoint runs in phase ' + string(__plan['endpoint'].phase) +
                ' and depends on: ' + __plan['endpoint'].dependsOn[0]
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f plan-aware.yaml -o json
~~~

### Skipping Transform & Validation Phases

Use `--skip-transform` to inspect raw `resolve` values before `transform` or `validate` runs:

<!-- tutorial-file: core/run-resolver/phases-demo.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: phases-demo
  version: 1.0.0
spec:
  resolvers:
    port:
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 60000
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self + 8000"
      validate:
        with:
          - provider: validation
            inputs:
              expression: "__self >= 1024 && __self <= 65535"
              message: "Port must be between 1024 and 65535"
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f phases-demo.yaml --skip-transform
~~~

---

## 3. Enforcing Resolver Validation Gates

Run `scafctl validate resolver` in CI or pre-commit checks to execute resolvers (`resolve`, `transform`, and `validate` phases), run static solution checks, and exit non-zero (code `2`) if any validation rule fails. Because resolver execution runs providers (including HTTP requests or `exec` commands), use `scafctl validate solution` when you want static schema and lint checks without executing providers:

~~~shell
scafctl validate resolver -f demo.yaml
~~~

---

## 4. Dependency Graphs & Execution Snapshots

### Rendering Dependency Graphs

Inspect resolver DAG phases without running any providers:

~~~shell
# ASCII tree (default)
scafctl run resolver -f dep-demo.yaml --graph

# Mermaid, Graphviz DOT, or JSON graph output
scafctl run resolver -f dep-demo.yaml --graph --graph-format mermaid
scafctl run resolver -f dep-demo.yaml --graph --graph-format dot
~~~

### Capturing Redacted Snapshots

Save resolver outputs and execution metadata to a snapshot file for offline diffing (`scafctl diff snapshot`):

~~~shell
scafctl run resolver -f dep-demo.yaml --snapshot --snapshot-file ./resolver-snapshot.json --redact
~~~

---

## 5. Passing Parameters

Provide parameter inputs via `-r key=value`, `-r @file.yaml`, piped stdin (`-r @-`), or `--interactive-params`. Repeat `-r` to build arrays or merge files:

<!-- tutorial-file: core/run-resolver/params.yaml -->
~~~yaml
environment: staging
~~~
<!-- /tutorial-file -->

<!-- tutorial-file: core/run-resolver/param-demo.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-demo
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
    config_url:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: env
      transform:
        with:
          - provider: cel
            inputs:
              expression: "'https://config.' + __self + '.example.com'"
~~~
<!-- /tutorial-file -->

~~~shell
# Inline scalar parameter override
scafctl run resolver -f param-demo.yaml environment=staging

# Load structured parameters from a YAML or JSON file (quoted for PowerShell parity)
scafctl run resolver -f param-demo.yaml -r '@params.yaml'
~~~

Default values and string coercion:

<!-- tutorial-file: core/run-resolver/param-default-demo.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-default-demo
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
              default: development
~~~
<!-- /tutorial-file -->

<!-- tutorial-file: core/run-resolver/param-string-demo.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: param-string-demo
  version: 1.0.0
spec:
  resolvers:
    # Inferred: "00042" would become the number 42
    billingId:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: billingId
    # Verbatim: stays the string "00042"
    billingIdString:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: billingId
              type: string
    # Opt-in list: "a,b,c" becomes ["a", "b", "c"]
    regions:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: regions
              type: csv
              default: us-east-1
~~~
<!-- /tutorial-file -->

~~~shell
# Exercise default parameter fallback or explicit string and csv coercion
scafctl run resolver -f param-default-demo.yaml
scafctl run resolver -f param-string-demo.yaml billingId=00042 regions=us-east-1,us-west-2 -o json
~~~

Use `--cwd <dir>` to evaluate relative file paths from another directory, and combine `-o json`, `-o yaml`, `-e`, and `-w` (see [CLI Output Formats & Filtering](output-formats-and-filtering.md)).

## Next Steps

- [CLI Reference: `run resolver`](../../reference/cli-reference.md#scafctl-run-resolver)
- [Execution Snapshots](../state-and-snapshots/snapshots-tutorial.md)
- [Dry-Run Mode](dryrun-tutorial.md)
