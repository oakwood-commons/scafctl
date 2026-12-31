---
title: "Actions"
weight: 30
aliases:
  - "/docs/tutorials/actions-tutorial/"
---

# Actions

- **Estimated time:** 20 minutes
- **What you will build / learn:** Orchestrate multi-step workflows with `dependsOn` and parallel DAG execution, branch with `when` and opt-in `explicit: true` actions, scale out with `forEach`, pass outputs via `__actions` and `alias`, handle errors with `continueOnError` and `retry`, and guarantee cleanup in `workflow.finally`.

## Overview

In `scafctl`, **actions** execute side effects after all resolvers finish. Actions form a DAG ordered by `dependsOn` and implicit `__actions.<name>` references, run independent steps in parallel, and support guaranteed `finally` teardown.

### Why `scafctl` Splits Resolvers and Actions

| Dimension | `spec.resolvers` | `spec.workflow.actions` |
| --- | --- | --- |
| **Purpose & side effects** | Read-only data discovery, shaping, and validation | Mutations, writes, deploys, commands, and API side effects |
| **`--dry-run` behavior** | Executes for real so plans use live read-only state | Never executes mutations; prints planned `WhatIf` summaries |
| **Validation barrier** | `validate` checks all rules before any action runs | Never starts if any required resolver fails validation |
| **Standalone CLI inspection** | `scafctl run resolver` / `scafctl validate resolver` | `scafctl run action` / `scafctl render solution --action-graph` |
| **Flow & error recovery** | `resolve.with` fallback chains, `transform`, `when` | `dependsOn`, `exclusive`, `forEach`, `retry`, `continueOnError`, `finally` |

Materialize the 8 progressive workflow labs into `./scafctl-tutorials/`:

~~~shell
# Goal: materialize core/actions lab files and OS-native README into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=core/actions
cd scafctl-tutorials/core/actions
~~~

## 1. Your First Action (`hello-actions.yaml`)

<!-- tutorial-file: core/actions/hello-actions.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: hello-actions
  version: 1.0.0
  description: Minimal resolver and workflow action example

spec:
  resolvers:
    greeting:
      description: Greeting message passed to the workflow
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Hello, World!"

  workflow:
    actions:
      greet:
        description: Print the resolved greeting
        provider: exec
        inputs:
          command: echo
          args:
            - rslvr: greeting
```
<!-- /tutorial-file -->

~~~shell
# Goal: run a minimal resolver-to-action workflow
scafctl run solution -f hello-actions.yaml
~~~

```output
Hello, World!
```

Resolvers run first to produce `_.greeting`, and `greet` passes that value safely via `args` to `exec`.

## 2. Parallel Execution & Dependencies (`parallel-pipeline.yaml`)

Actions sharing the same `dependsOn` prerequisite run concurrently, and downstream actions wait for all declared parents:

<!-- tutorial-file: core/actions/parallel-pipeline.yaml hl="dependsOn:" -->
```yaml {hl_lines=[22,30,38]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parallel-pipeline
  version: 1.0.0
  description: Diamond execution DAG with parallel build and test steps

spec:
  resolvers: {}
  workflow:
    actions:
      init:
        description: Prepare workspace before building
        provider: exec
        inputs:
          command: echo
          args: ["Initializing..."]

      build:
        description: Build artifacts in parallel with tests
        provider: exec
        dependsOn: [init]
        inputs:
          command: echo
          args: ["Building..."]

      test:
        description: Run tests in parallel with build
        provider: exec
        dependsOn: [init]
        inputs:
          command: echo
          args: ["Testing..."]

      deploy:
        description: Deploy only after both build and test succeed
        provider: exec
        dependsOn: [build, test]
        inputs:
          command: echo
          args: ["Deploying..."]
```
<!-- /tutorial-file -->

Run `parallel-pipeline.yaml` normally, then render the phased execution graph statically (`-o graph`) for CI logs or inspect it live with `-o graph -i`:

~~~shell
# Goal: run the diamond DAG so build and test execute in parallel
scafctl run solution -f parallel-pipeline.yaml
~~~

```output
Initializing...
Building...
Testing...
Deploying...
```

~~~shell
# Goal: render the completed phased execution DAG statically
scafctl run solution -f parallel-pipeline.yaml -o graph
~~~

```output
   Action Phase 1     ->     Action Phase 2     ->        Action Phase 3
╭───────────────────╮     ╭───────────────────╮     ╭────────────────────────╮
│ ✓ init            │ ──▶ │ ✓ build           │ ──▶ │ ✓ deploy               │
│ succeeded · 228µs │     │ succeeded · 175µs │     │ succeeded · 116µs      │
╰───────────────────╯     │ dependsOn: init   │     │ dependsOn: build, test │
                          ╰───────────────────╯     ╰────────────────────────╯
                          ╭───────────────────╮
                          │ ✓ test            │
                          │ succeeded · 124µs │
                          │ dependsOn: init   │
                          ╰───────────────────╯
```

~~~shell
# Goal: watch live phased execution in the interactive graph TUI (requires a terminal)
scafctl run solution -f parallel-pipeline.yaml -o graph -i
~~~

`build` and `test` executed in the same parallel phase after `init`, and `deploy` waited until both finished.

## 3. Conditions (`when`) and Opt-In Tasks (`conditional-demo.yaml`)

Use `when` to gate actions by resolver state, and mark manual/operational actions `explicit: true` so they only run when named via `scafctl run action <name>` (`conditional-demo.yaml`):

<!-- tutorial-file: core/actions/conditional-demo.yaml hl="block:when:" hl="explicit: true" -->
```yaml {hl_lines=[34,35,44,45,62]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: conditional-demo
  version: 1.0.0
  description: Conditional actions with when and opt-in explicit actions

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

  workflow:
    actions:
      setup:
        description: Prepare environment configuration
        provider: exec
        inputs:
          command: echo
          args:
            - expr: "'Setting up for ' + _.environment"

      staging-deploy:
        description: Deploy to staging when environment is staging
        provider: exec
        dependsOn: [setup]
        when:
          expr: "_.environment == 'staging'"
        inputs:
          command: echo
          args: ["Deploying to staging..."]

      prod-deploy:
        description: Deploy to production when environment is prod
        provider: exec
        dependsOn: [setup]
        when:
          expr: "_.environment == 'prod'"
        inputs:
          command: echo
          args: ["Deploying to production..."]

      notify:
        description: Report completion after active deployment path finishes
        provider: exec
        dependsOn: [staging-deploy, prod-deploy]
        inputs:
          command: echo
          args:
            - expr: "'Deployment to ' + _.environment + ' complete'"

      rollback:
        alias: rb
        description: Opt-in manual rollback action (run via scafctl run action rollback)
        explicit: true
        provider: exec
        inputs:
          command: echo
          args:
            - expr: "'Rolling back ' + _.environment"
```
<!-- /tutorial-file -->

~~~shell
# Goal: run with environment=prod so prod-deploy runs and staging-deploy skips
scafctl run solution -f conditional-demo.yaml -r environment=prod
~~~

```output
Setting up for prod
Deploying to production...
Deployment to prod complete
```

~~~shell
# Goal: list default and explicit actions without executing anything
scafctl run action --list -f conditional-demo.yaml
~~~

~~~shell
# Goal: run the opt-in rollback action by name or alias
scafctl run action rollback -f conditional-demo.yaml -r environment=prod
~~~

`rollback` stayed dormant during `run solution` because `explicit: true` reserves it for targeted `scafctl run action` calls.

## 4. Iterating with `forEach` (`foreach-demo.yaml`)

Expand one action across an array with bounded concurrency (`concurrency`) and per-item failure tolerance (`continueOnError`):

<!-- tutorial-file: core/actions/foreach-demo.yaml hl="block:forEach:" -->
```yaml {hl_lines=[44,45,46,47,48]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: foreach-demo
  version: 1.0.0
  description: Bounded concurrent action expansion with forEach

spec:
  resolvers:
    targets:
      description: Target hosts to deploy to
      type: array
      resolve:
        with:
          - provider: static
            inputs:
              value:
                - server1.example.com
                - server2.example.com
                - server3.example.com
    version:
      description: Artifact version tag
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: v1.2.3

  workflow:
    actions:
      build:
        description: Build release artifact
        provider: exec
        inputs:
          command: echo
          args:
            - expr: "'Building version ' + _.version + '...'"

      deploy:
        description: Deploy concurrently across targets (max 2 at a time)
        provider: exec
        dependsOn: [build]
        forEach:
          in:
            expr: "_.targets"
          concurrency: 2
          continueOnError: true
        inputs:
          command: echo
          args:
            - expr: "'Deploying ' + _.version + ' to ' + __item"

      verify:
        description: Summarize completed target count
        provider: exec
        dependsOn: [deploy]
        inputs:
          command: echo
          args:
            - expr: "'Verifying ' + string(size(_.targets)) + ' deployments...'"
```
<!-- /tutorial-file -->

Run `foreach-demo.yaml` or inspect its expanded action topology statically with `--action-graph`:

~~~shell
# Goal: execute bounded concurrent deployments across all targets
scafctl run solution -f foreach-demo.yaml
~~~

~~~shell
# Goal: preview the static expanded action dependency graph without running actions
scafctl render solution -f foreach-demo.yaml --action-graph
~~~

```output
  Action Phase 1   ->     Action Phase 2    ->              Action Phase 3
╭────────────────╮     ╭──────────────────╮     ╭────────────────────────────────────╮
│ build          │ ──▶ │ deploy[0]        │ ──▶ │ verify                             │
│ exec           │     │ exec · forEach   │     │ exec                               │
╰────────────────╯     │ dependsOn: build │     │ dependsOn: deploy[0], deploy[1]... │
                       ╰──────────────────╯     ╰────────────────────────────────────╯
                       ╭──────────────────╮
                       │ deploy[1]        │
                       │ exec · forEach   │
                       │ dependsOn: build │
                       ╰──────────────────╯
                       ╭──────────────────╮
                       │ deploy[2]        │
                       │ exec · forEach   │
                       │ dependsOn: build │
                       ╰──────────────────╯
```

In a terminal, launch the interactive graph explorer (`--action-graph -i`) and press `s` to open the split detail pane and inspect expanded `deploy[0]`..`deploy[2]` `Materialized Inputs`:

~~~shell
# Goal: explore expanded forEach nodes and materialized inputs interactively (requires a terminal)
scafctl render solution -f foreach-demo.yaml --action-graph -i
~~~

```output
╭─────────────── Execution Graph ────────────────╮╭────────────────── deploy[0] ───────────────────╮
│Action Phase 1                                  ││Overview                                        │
│╭────────────────────────────────────────────╮  ││ID        deploy[0]                             │
││   build                                    │  ││Kind      action                                │
││ exec                                       │  ││Phase     2                                     │
│╰────────────────────────────────────────────╯  ││Provider  exec                                  │
│                      │                         ││Section   actions                               │
│                      ▼                         ││                                                │
│Action Phase 2                                  ││Dependencies                                    │
│╭────────────────────────────────────────────╮  ││ build                                          │
││ ▸ deploy[0]                                │  ││                                                │
││ exec · forEach                             │  ││Execution                                       │
││ dependsOn: build                           │  ││ForEach Source  deploy                          │
│╰────────────────────────────────────────────╯  ││                                                │
│╭────────────────────────────────────────────╮  ││Inputs                                          │
││   deploy[1]                                │  ││Materialized Inputs                             │
││ exec · forEach                             │  ││  args     [Deploying v1.2.3 to server1.exa...  │
││ dependsOn: build                           │  ││  command  echo                                 │
│╰────────────────────────────────────────────╯  ││                                                │
│╭────────────────────────────────────────────╮  ││                                                │
││   deploy[2]                                │  ││                                                │
││ exec · forEach                             │  ││                                                │
╰──────────────────────────────────── graph: 2/5 ╯╰──────────────────────────────────────── detail ╯
? help ←/→ phase  ↑/↓ node / search f filter v view s split q quit
```

`deploy` runs up to two target iterations in parallel using `__item`, and `verify` waits until all targets finish.

## 5. Passing Action Results & Execution Metadata (`results-demo.yaml`)

Downstream actions read prior outputs via `__actions.<name>.results` (or an action's short `alias`), as well as resolver wave timing/status via `__execution`:

<!-- tutorial-file: core/actions/results-demo.yaml hl="alias: config" hl="config.results.cluster" hl="__actions['fetch-configuration']" hl="__execution" -->
```yaml {hl_lines=[6,31,39,46,47,48]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: results-demo
  version: 1.0.0
  description: Passing action results via __actions, alias, and __execution metadata

spec:
  resolvers:
    environment:
      description: Target deployment environment
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: staging

    deploy_target:
      description: Resolved cluster target derived from environment
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.environment + '-cluster'"

  workflow:
    actions:
      fetch-configuration:
        alias: config
        description: Compute deployment configuration payload
        provider: cel
        inputs:
          expression: |
            {"region": "us-east-1", "cluster": _.deploy_target}

      greet:
        description: Consume prior action output via __actions, alias, and __execution
        provider: message
        dependsOn: [fetch-configuration]
        inputs:
          type: info
          message:
            expr: >
              'Deploying to ' + config.results.cluster +
              ' in ' + __actions['fetch-configuration'].results.region +
              ' (resolver phases: ' + string(__execution['summary']['phaseCount']) + ')'
```
<!-- /tutorial-file -->

~~~shell
# Goal: pass action results and resolver execution metadata to a downstream message action
scafctl run solution -f results-demo.yaml
~~~

```output
Deploying to staging-cluster in us-east-1 (resolver phases: 2)
```

`alias: config` lets CEL expressions write `config.results.cluster` instead of `__actions['fetch-configuration'].results.cluster`.

## 6. Retries, Timeouts, and Error Handling (`retry-error-demo.yaml`)

Combine `continueOnError` (for non-fatal steps), `retry` (`fixed`, `linear`, or `exponential` backoff with optional `retryIf` / `until`), and `timeout`:

<!-- tutorial-file: core/actions/retry-error-demo.yaml hl="continueOnError: true" hl="timeout: 30s" hl="block:retry:" -->
```yaml {hl_lines=[16,20,21,22,23,24,25,26,27,28,29,30,31]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: retry-error-demo
  version: 1.0.0
  description: Recoverable failures with continueOnError, retries, and timeouts

spec:
  resolvers: {}

  workflow:
    actions:
      optional-cleanup:
        description: Optional cleanup allowed to fail without aborting downstream steps
        provider: exec
        continueOnError: true
        inputs:
          command: "echo 'Attempting optional cleanup...' && exit 1"

      fetch-with-retry:
        description: Exponential backoff retry combined with a per-action timeout
        provider: exec
        timeout: 30s
        retry:
          maxAttempts: 3
          backoff: exponential
          initialDelay: 250ms
          maxDelay: 2s
        inputs:
          command: echo
          args: ["Retry-protected step succeeded"]

      main-work:
        description: Final step executed after cleanup recovery and retried fetch
        provider: exec
        dependsOn: [fetch-with-retry]
        inputs:
          command: echo
          args: ["Main workflow finished"]
```
<!-- /tutorial-file -->

~~~shell
# Goal: run with --detailed-exit-code to distinguish full success (0) from partial success (12)
scafctl run solution -f retry-error-demo.yaml --detailed-exit-code
~~~

Even though `optional-cleanup` exited `1`, `continueOnError: true` allowed `fetch-with-retry` and `main-work` to finish (`--detailed-exit-code` exits `12` to signal partial success in CI).

## 7. Exclusive Actions (`exclusive-demo.yaml`)

Prevent two actions that touch shared state from running concurrently using `exclusive`:

<!-- tutorial-file: core/actions/exclusive-demo.yaml hl="block:exclusive:" -->
```yaml {hl_lines=[12,13]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exclusive-demo
  version: 1.0.0

spec:
  workflow:
    actions:
      updateDatabase:
        provider: exec
        exclusive:
          - migrateDatabase   # Cannot run at the same time as migrateDatabase
        inputs:
          command: "echo 'Updating users table...'"

      migrateDatabase:
        provider: exec
        inputs:
          command: "echo 'Running migrations...'"

      sendNotification:
        provider: exec
        dependsOn:
          - updateDatabase
          - migrateDatabase
        inputs:
          command: "echo 'Done -- notifying team'"
```
<!-- /tutorial-file -->

~~~shell
# Goal: observe mutually exclusive actions serialize without imposing a fixed order
scafctl run solution -f exclusive-demo.yaml
~~~

`updateDatabase` and `migrateDatabase` never overlap in flight, unlike `dependsOn` which forces one to run strictly before the other.

## 8. Cleanup (`workflow.finally`) and `workflow.outputs` (`finally-demo.yaml`)

Actions under `spec.workflow.finally` always execute after regular actions finish -- even on failure -- and `spec.workflow.outputs` exposes a clean return contract to parent solutions or callers:

<!-- tutorial-file: core/actions/finally-demo.yaml hl="block:finally:" hl="block:outputs:" -->
```yaml {hl_lines=[37,38,39,40,41,42,43,44,46,47,48,49,50,51,52,54,55,56,57,58,59,60]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: finally-demo
  version: 1.0.0
  description: Guaranteed cleanup in workflow.finally and named workflow.outputs

spec:
  resolvers:
    test_db:
      description: Ephemeral test database identifier
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: test_db_12345

  workflow:
    actions:
      create-test-db:
        description: Provision temporary test database
        provider: exec
        inputs:
          command: echo
          args:
            - expr: "'Creating test database: ' + _.test_db"

      run-tests:
        description: Run integration tests against the temporary database
        provider: exec
        dependsOn: [create-test-db]
        inputs:
          command: echo
          args: ["Running tests against test database..."]

    finally:
      cleanup-db:
        description: Drop temporary database regardless of test outcome
        provider: exec
        inputs:
          command: echo
          args:
            - expr: "'Dropping test database: ' + _.test_db"

      notify:
        description: Confirm cleanup completed
        provider: exec
        dependsOn: [cleanup-db]
        inputs:
          command: echo
          args: ["Workflow complete, cleanup finished"]

    outputs:
      database:
        value:
          rslvr: test_db
      cleanupStatus:
        value:
          expr: "__actions['cleanup-db'].status"
```
<!-- /tutorial-file -->

~~~shell
# Goal: run finally-demo.yaml and inspect structured workflow outputs as JSON
scafctl run solution -f finally-demo.yaml -o json
~~~

`finally` actions may read regular action results via `__actions`, order among themselves with `dependsOn`, and cannot use `forEach`.

## Reference Lookups

- [Solution YAML Schema Reference -- `action`](../reference/solution-schema-reference.md#action) -- Full `action`, `workflow`, and `retry` field definitions
- [Built-In Provider & Official Catalog Reference](../reference/builtin-providers-reference.md) -- Complete schemas for all compiled-in providers (`cel`, `exec`, `file`, `git`, `go-template`, `http`, `message`, `oci`, `solution`, ...) and official plugin manifests (`github`, `cosign`, ...)

## Next Step

- **STEP 04 OF 06:** [Scaffold, Lint & Test](scaffold-lint-test.md) -- Generate new solutions, catch and auto-fix issues, and test deterministically in isolated sandboxes.
