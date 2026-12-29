---
title: "Actions Tutorial"
weight: 30
aliases:
  - "/docs/tutorials/actions-tutorial/"
---

# Actions Tutorial

This tutorial introduces the Actions feature in scafctl, which enables executing side-effect operations as a declarative action graph.

## Overview

Actions are the execution phase of a scafctl solution. While **resolvers** compute and gather data, **actions** perform work based on that data.

```mermaid
flowchart LR
  A["Resolvers<br/>(compute)"] --> B["Actions<br/>(execute)"] --> C["Results<br/>(outputs)"]
```

**Key Principles:**

- Resolvers compute data, actions perform work
- All resolvers evaluate before any action executes
- Actions can depend on other actions
- Actions can access results from completed actions

## Quick Start

> [!TIP]
> **Skip manual copy-pasting:** Materialize all ready-to-run workflow lab files plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution tutorials track=core/actions
> cd scafctl-tutorials/core/actions
> ~~~

### 1. Hello World

The simplest action workflow. Create a file called `hello-actions.yaml` (or use the one materialized above):

<!-- tutorial-file: core/actions/hello-actions.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: hello-actions
  version: 1.0.0
  description: My first action workflow

spec:
  # Resolvers provide data for actions
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Hello, World!"

  # Workflow defines action execution
  workflow:
    actions:
      greet:
        provider: exec
        inputs:
          command:
            expr: "'echo ' + _.greeting"
```
<!-- /tutorial-file -->

Run it:
```shell
scafctl run solution -f hello-actions.yaml
```

Output:

```
Hello, World!
```

### 2. Dependencies

Actions can depend on other actions. Create a file called `build-pipeline.yaml`:

<!-- tutorial-file: core/actions/build-pipeline.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: build-pipeline
  version: 1.0.0

spec:
  resolvers: {}
  workflow:
    actions:
      build:
        provider: exec
        inputs:
          command: "echo Building..."

      test:
        provider: exec
        dependsOn: [build]  # test runs AFTER build
        inputs:
          command: "echo Testing..."

      deploy:
        provider: exec
        dependsOn: [test]   # deploy runs AFTER test
        inputs:
          command: "echo Deploying..."
```
<!-- /tutorial-file -->

This creates a linear chain: `build -> test -> deploy`

Run it:

```shell
scafctl run solution -f build-pipeline.yaml
```

Output:

```
Building...
Testing...
Deploying...
```

### 3. Parallel Execution

Actions without dependencies (or with the same dependencies) run in parallel. Create a file called `parallel.yaml`:

<!-- tutorial-file: core/actions/parallel.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parallel-example
  version: 1.0.0

spec:
  resolvers: {}
  workflow:
    actions:
      init:
        provider: exec
        inputs:
          command: "echo Initializing..."

      build:
        provider: exec
        dependsOn: [init]
        inputs:
          command: "echo Building..."

      test:
        provider: exec
        dependsOn: [init]    # Same dependency as build
        inputs:
          command: "echo Testing..."  # Runs in PARALLEL with build

      deploy:
        provider: exec
        dependsOn: [build, test]  # Waits for BOTH
        inputs:
          command: "echo Deploying..."
```
<!-- /tutorial-file -->

This creates a diamond pattern:

```
    init
    /  \
 build  test  <- run in parallel
    \  /
   deploy
```

Run it:

```shell
scafctl run solution -f parallel.yaml
```

To watch `init`, parallel `build` / `test`, and `deploy` transition through phases in real time (or print the static phased DAG), add `-o graph -i` (or `-o graph`):

```shell
scafctl run solution -f parallel.yaml -o graph -i
scafctl run solution -f parallel.yaml -o graph
```

Output (build and test may appear in either order since they run in parallel):

```
Initializing...
Building...
Testing...
Deploying...
```

## Conditions (`when`)

Actions can be conditional -- they only execute when a CEL expression evaluates to `true`. If the condition is `false`, the action is skipped.

Create a file called `conditional-demo.yaml`:

<!-- tutorial-file: core/actions/conditional-demo.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: conditional-demo
  version: 1.0.0

spec:
  resolvers:
    environment:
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
        provider: exec
        inputs:
          command: echo
          args:
            - expr: "'Setting up for ' + _.environment"

      staging-deploy:
        provider: exec
        dependsOn: [setup]
        when:
          expr: "_.environment == 'staging'"
        inputs:
          command: "echo Deploying to staging..."

      prod-deploy:
        provider: exec
        dependsOn: [setup]
        when:
          expr: "_.environment == 'prod'"
        inputs:
          command: "echo Deploying to production..."

      notify:
        provider: exec
        dependsOn: [staging-deploy, prod-deploy]
        inputs:
          command: echo
          args:
            - expr: "'Deployment to ' + _.environment + ' complete'"
```
<!-- /tutorial-file -->

### Run with Default (staging)

```shell
scafctl run solution -f conditional-demo.yaml
```

Output:

```
Setting up for staging
Deploying to staging...
Deployment to staging complete
```

The `prod-deploy` action is skipped because the condition `_.environment == 'prod'` is `false`.

### Run with Production

```shell
scafctl run solution -f conditional-demo.yaml -r environment=prod
```

Output:

```
Setting up for prod
Deploying to production...
Deployment to prod complete
```

Now `staging-deploy` is skipped and `prod-deploy` runs instead.

---

## ForEach

ForEach expands a single action into multiple iterations -- one for each item in an array. Each iteration can access the current element via `__item` and its index via `__index`.

Create a file called `foreach-demo.yaml`:

<!-- tutorial-file: core/actions/foreach-demo.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: foreach-demo
  version: 1.0.0

spec:
  resolvers:
    targets:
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
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: v1.2.3

  workflow:
    actions:
      build:
        provider: exec
        inputs:
          command:
            expr: "'echo Building version ' + _.version + '...'"

      deploy:
        provider: exec
        dependsOn: [build]
        forEach:
          in:
            expr: "_.targets"
          concurrency: 2
          continueOnError: true
        inputs:
          command:
            expr: "'echo Deploying ' + _.version + ' to ' + __item"

      verify:
        provider: exec
        dependsOn: [deploy]
        inputs:
          command:
            expr: "'echo Verifying ' + string(size(_.targets)) + ' deployments...'"
```
<!-- /tutorial-file -->

```shell
scafctl run solution -f foreach-demo.yaml
```

Output:

```
Building version v1.2.3...
Deploying v1.2.3 to server1.example.com
Deploying v1.2.3 to server2.example.com
Deploying v1.2.3 to server3.example.com
Verifying 3 deployments...
```

The `deploy` action expands into three iterations -- one per target. With `concurrency: 2`, at most two deploy iterations run in parallel. The `verify` action waits for all iterations to complete. Note that servers may appear in a different order due to parallel execution.

### ForEach Options

| Option | Description |
|--------|-------------|
| `in` | CEL expression returning an array to iterate over |
| `item` | Alias for `__item` (e.g., `item: server` lets you use `server` instead) |
| `index` | Alias for `__index` |
| `concurrency` | Max parallel iterations (default: unlimited) |
| `continueOnError` | bool or CEL condition -- truthy continues when an iteration fails, falsy fails (replaces deprecated `onError`) |

---

## Error Handling

By default, if an action fails the entire workflow stops. Use
`continueOnError: true` to allow the workflow to proceed past failures. The
field also accepts a CEL condition (evaluated with the error bound as
`__error`) to recover only for specific errors.

> The legacy `onError` enum (`continue`/`fail`) is **deprecated** but still
> works. Migrate `onError: continue` to `continueOnError: true` and
> `onError: fail` to `continueOnError: false`. When both are set,
> `continueOnError` wins and the linter reports an error.

Create a file called `error-handling-demo.yaml`:

<!-- tutorial-file: core/actions/error-handling-demo.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: error-handling-demo
  version: 1.0.0

spec:
  resolvers: {}

  workflow:
    actions:
      optional-cleanup:
        description: Optional cleanup that might fail
        provider: exec
        continueOnError: true
        inputs:
          command: "echo 'Attempting optional cleanup...' && exit 1"

      required-setup:
        provider: exec
        inputs:
          command: "echo 'Running required setup...'"

      main-work:
        provider: exec
        dependsOn: [optional-cleanup, required-setup]
        inputs:
          command: "echo 'Doing main work...'"
```
<!-- /tutorial-file -->

```shell
scafctl run solution -f error-handling-demo.yaml
```

Output:

```
Attempting optional cleanup...
Running required setup...
Doing main work...
```

The `optional-cleanup` action fails (`exit 1`), but because `continueOnError: true` is set, the workflow continues. The `main-work` action still runs.

Without `continueOnError: true`, the workflow would stop at `optional-cleanup` and `main-work` would be skipped.

### Detecting partial success in CI

When a `continueOnError` action fails but the run otherwise completes, the run
ends in **partial success**: no action failed hard, but not everything
succeeded. By default this exits `0` -- identical to a clean run -- because the
solution author explicitly chose to tolerate the failure.

CI pipelines sometimes need to tell "everything worked" apart from "we tolerated
some failures" without parsing the JSON envelope. Pass `--detailed-exit-code`
(opt-in) to make partial success return a distinct exit code instead:

| Outcome | Default exit | With `--detailed-exit-code` |
|---------|--------------|-----------------------------|
| Clean success (all actions succeeded) | `0` | `0` |
| Partial success (a `continueOnError` action failed) | `0` | `12` |
| Hard failure (an action failed with `continueOnError: false`) | `6` | `6` |

The flag is off by default, so existing scripts that gate on `$?` are
unaffected. It is available on both `run solution` and `run action`:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
scafctl run solution -f error-handling-demo.yaml --detailed-exit-code
case $? in
  0)  echo "clean success" ;;
  12) echo "partial success -- some tolerated failures" ;;
  *)  echo "run failed" ;;
esac
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
scafctl run solution -f error-handling-demo.yaml --detailed-exit-code
switch ($LASTEXITCODE) {
  0       { "clean success" }
  12      { "partial success -- some tolerated failures" }
  default { "run failed" }
}
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

Structured output is unaffected: the full action envelope (with
`status: partial-success` and per-action detail) is still written to stdout
before the process exits, so `-o json`/`-o yaml` remain parseable regardless of
the exit code.

Embedders that wrap scafctl as a library can set the same default for their
callers via `RootOptions.DetailedExitCode` (the per-invocation
`--detailed-exit-code` flag still overrides it).

### CI-Aware Output and Failure Diagnostics

Both `run action` and `run solution` automatically adapt their stderr banners
when running inside GitHub Actions (`GITHUB_ACTIONS=true`):

- Each sequential action opens a collapsible `::group::<name>: <description>`
  block and closes it with `::endgroup::` when the action completes, fails,
  times out, or is cancelled (concurrent parallel actions share a single active
  group so log groups never nest).
- Failed or timed-out actions emit `::error title=<name>::<message>` after
  `::endgroup::` so failures surface directly in GitHub pull request checks and
  job summaries.
- Buffered `stdout` and `stderr` produced by a failing action are always
  preserved -- flushed before the failure banner in default terminal output and
  retained under `actions.<name>.results` in `-o json` and `-o yaml` envelopes.
- Action failure diagnostics are emitted once without duplicate wrapper lines.

Control CI formatting explicitly with `--ci-output`, `action.ciOutput` in
`config.yaml`, or `SCAFCTL_ACTION_CIOUTPUT`:

| Mode | Behavior |
|------|----------|
| `auto` (default) | Emits GitHub Actions groups and `::error` annotations when `GITHUB_ACTIONS=true`; plain banners otherwise |
| `github-actions` | Always emits GitHub Actions workflow commands (useful when testing locally) |
| `none` | Suppresses CI workflow commands even when `GITHUB_ACTIONS=true` |

~~~shell
# Preview GitHub Actions groups and annotations locally
scafctl run action test --ci-output=github-actions

# Disable CI workflow commands inside a GitHub Actions step
scafctl run action test --ci-output=none
~~~

Set `NO_COLOR=1` (or `--no-color`) in plain-log environments to strip ANSI
escape sequences and replace status icons with ASCII text markers (`[ok]`,
`[skip]`, `[fail]`, `[cancel]`).

---

## Action Results

Actions can access results from previously completed actions using `__actions`. This enables data flow between actions.

Create a file called `results-demo.yaml`:

<!-- tutorial-file: core/actions/results-demo.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: results-demo
  version: 1.0.0

spec:
  resolvers:
    user_id:
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 42

  workflow:
    actions:
      fetch-user:
        provider: cel
        inputs:
          expression: |
            {"id": 42, "name": "John Doe", "email": "john@example.com"}

      greet:
        provider: exec
        dependsOn: [fetch-user]
        inputs:
          command:
            expr: "'echo Hello, ' + __actions['fetch-user'].results.name + '!'"
```
<!-- /tutorial-file -->

```shell
scafctl run solution -f results-demo.yaml
```

Output:

```
Hello, John Doe!
```

The `fetch-user` action uses the `cel` provider to return structured data. The `greet` action accesses that data via `__actions['fetch-user'].results.name`.

### Available Fields in `__actions.<name>`

| Field | Description |
|-------|-------------|
| `results` | The action's output data |
| `status` | Execution status (`succeeded`, `failed`, `skipped`) |
| `provider` | Executed provider name |
| `providerVersion` | Resolved provider version (e.g. `"1.0.0"`) |
| `providerSource` | Provider origin (`"builtin"`, `"local"`, `"plugin"`, or catalog name) |
| `inputs` | Resolved input values |
| `error` | Error message (if failed) |

### Action Aliases

Referencing actions via `__actions['my-long-action-name'].results.field` can be verbose. You can declare an `alias` on an action to create a shorter top-level variable in CEL expressions (`alias-demo.yaml`):

<!-- tutorial-file: core/actions/alias-demo.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: alias-demo
  version: 1.0.0

spec:
  resolvers: {}
  workflow:
    actions:
      fetch-configuration:
        alias: config
        provider: cel
        inputs:
          expression: |
            {"region": "us-east-1", "env": "production"}

      deploy:
        provider: exec
        dependsOn: [fetch-configuration]
        inputs:
          command:
            expr: "'echo Deploying to ' + config.results.region"
```
<!-- /tutorial-file -->

With the alias `config`, you can write `config.results.region` instead of `__actions['fetch-configuration'].results.region`. The `__actions` form still works alongside aliases.

**Alias Rules:**

- Must match `^[a-zA-Z_][a-zA-Z0-9_-]*$`
- Cannot start with `__` (reserved prefix)
- Cannot conflict with action names or reserved names (`true`, `false`, `null`, etc.)
- Must be unique across all actions in the workflow
- Aliases can also be passed as target names to `scafctl run action <alias>` and appear alongside action names in `scafctl run action --list` and `scafctl get solution --usage`.

### Opt-In Actions (`explicit: true`) and Listing Actions (`--list`)

Task-runner files (`actions.yaml`) typically define independent tasks such as `build`, `lint`, `test`, and `release` that should only execute when explicitly named on the CLI. Set `explicit: true` on an action to exclude it from bare `scafctl run action` and `scafctl run solution` invocations (included in the lab folder as `repo-tasks.yaml`):

<!-- tutorial-file: core/actions/repo-tasks.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: repo-tasks
  version: 1.0.0

bundle:
  plugins:
    - name: exec
      kind: provider
      version: latest

spec:
  workflow:
    actions:
      build:
        alias: b
        description: Compile the binary
        explicit: true
        provider: exec
        inputs:
          command: "go build ./..."

      lint:
        alias: l
        description: Run linters
        explicit: true
        provider: exec
        inputs:
          command: "golangci-lint run"

      test:
        alias: t
        description: Run unit tests
        explicit: true
        provider: exec
        inputs:
          command: "go test ./..."
~~~
<!-- /tutorial-file -->

Use `scafctl run action --list` (or `-l`) to inspect available actions without running resolvers, fetching plugins, or executing commands:

~~~shell
# List available actions in the discovered actions.yaml or solution.yaml
scafctl run action --list
scafctl run action --list -f repo-tasks.yaml

# Output as JSON for scripts or CI
scafctl run action -l -f repo-tasks.yaml -o json

# Filter to default (non-explicit, un-gated) actions with CEL
scafctl run action -l -f repo-tasks.yaml -w '_.default'

# Browse actions in the interactive TUI
scafctl run action -l -f repo-tasks.yaml -i
~~~

When **every** regular action in a workflow is marked `explicit: true`, running bare `scafctl run action` with no target names prints the available actions to stderr and exits with code `3` (`InvalidInput`) rather than silently doing nothing.

### Internal Helper Actions (`internal: true`) and Scoped Usage (`--usage -a`)

Multi-stage workflows often break work into internal DAG helper steps (`prepare-stage`, `write-checksum`, `fetch-metadata`) that consumers should not see as top-level commands in `scafctl get solution --usage` or `scafctl run action --list`. Set `internal: true` on helper steps in `spec.workflow.actions`:

- **DAG execution unchanged**: `internal: true` actions execute normally when part of the default workflow (`explicit: false`) or when pulled in via `dependsOn` / `__actions` by a selected entrypoint (`explicit: true` + `internal: true`). Direct CLI invocation (`scafctl run action <internal-step>`) also remains available for debugging and testing.
- **Hidden from consumer listings by default**: `scafctl get solution --usage`, `scafctl run action --list`, `get_run_command` (`explicitActions`), and CLI `available:` error hints omit `internal: true` actions by default. Pass `--all` to `scafctl get solution` (`scafctl get solution --usage --all` or `scafctl get solution --all`) or `all: true` on MCP `get_solution_usage` to include internal actions and internal parameters; raw structure inspection (`scafctl get solution <target>` and `inspect_solution`) always includes all actions with their `internal` and `explicit` flags.
- **Action-scoped parameter drill-down**: `scafctl get solution <target> --usage` summarizes the parameters consumed by each public entrypoint, omits empty `""` / `[]` / `{}` default badges, and accepts `-a <action>` (or `--action <action>`) to show full parameter descriptions scoped to that action and its transitive dependencies.
- **Lint checks**: Setting `internal: true` on `workflow.finally` triggers `internal-on-finally` (`WARNING`), and setting both `internal: true` and `explicit: true` on an action never referenced via `dependsOn` or `__actions` triggers `unused-internal-action` (`WARNING`).

---

## Resolver Execution Metadata (`__execution`)

After resolvers run and before any action executes, the full resolver execution metadata is available in every action's CEL context as `__execution`. This lets actions gate on resolver outcomes, surface timing data, or adapt behavior based on how the resolver phase completed.

### Shape of `__execution`

`__execution` mirrors the `--show-execution` output structure:

| Field | Description |
|---|---|
| `__execution["resolvers"]["name"].status` | Resolver outcome: `"success"`, `"failed"`, or `"skipped"` |
| `__execution["resolvers"]["name"].phase` | Execution phase number (int) |
| `__execution["resolvers"]["name"].duration` | Duration string, e.g. `"3ms"` |
| `__execution["resolvers"]["name"].provider` | Executed provider name |
| `__execution["resolvers"]["name"].providerVersion` | Resolved provider version |
| `__execution["resolvers"]["name"].providerSource` | Provider origin (`"builtin"`, `"local"`, or catalog name) |
| `__execution["resolvers"]["name"].dependencyCount` | Number of dependencies |
| `__execution["providerSummary"]["provider"].version` | Resolved version for a provider used during resolution |
| `__execution["providerSummary"]["provider"].source` | Origin (`"builtin"` or catalog) for a provider used during resolution |
| `__execution["summary"].phaseCount` | Total number of resolver phases |
| `__execution["summary"].resolverCount` | Number of resolvers that executed |
| `__execution["summary"].totalDuration` | Total resolver execution duration |

### Gate an Action on Resolver Success

Create `execution-aware-demo.yaml`:

<!-- tutorial-file: core/actions/execution-aware-demo.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: execution-aware-demo
  version: 1.0.0
spec:
  resolvers:
    environment:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: staging

    deploy_target:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.environment + '-cluster'"

  workflow:
    actions:
      print-summary:
        provider: message
        inputs:
          message:
            expr: >
              'Deploying to ' + _.environment +
              ' -- resolver phases: ' + string(__execution['summary']['phaseCount'])
          type: info

      non-prod-deploy:
        provider: message
        dependsOn: [print-summary]
        when:
          expr: "_.environment != 'production'"
        inputs:
          message:
            expr: >
              'Deploying to ' + _.deploy_target +
              ' (phase 1 resolver: environment, phase 2: deploy_target)'
          type: success
~~~
<!-- /tutorial-file -->

Run it:

```shell
scafctl run solution -f execution-aware-demo.yaml
```

Output (staging environment, non-production path):

```
[i] Deploying to staging -- resolver phases: 2
[+] Deploying to staging-cluster (phase 1 resolver: environment, phase 2: deploy_target)
```

The prefixes come from the `message` provider's `type` field (`info` and `success`).

### `__execution` vs `__actions`

| Variable | Available | Contents |
|---|---|---|
| `__execution` | All actions (always) | Resolver execution metadata |
| `__actions["name"]` | Downstream actions only | Results from previously completed actions |

> [!NOTE]
> Fetch the broader catalog example anytime with `scafctl get examples solutions/execution-aware-actions/solution.yaml`.

---

## Retry

Actions can automatically retry on failure with configurable backoff strategies.

Create a file called `retry-demo.yaml`:

<!-- tutorial-file: core/actions/retry-demo.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: retry-demo
  version: 1.0.0

spec:
  resolvers: {}

  workflow:
    actions:
      fixed-retry:
        description: Fixed delay between retries (always 2s)
        provider: exec
        retry:
          maxAttempts: 3
          backoff: fixed
          initialDelay: 2s
        inputs:
          command: "echo 'Fixed retry attempt succeeded'"

      linear-retry:
        description: Linearly increasing delay (1s, 2s, 3s, ...)
        provider: exec
        dependsOn: [fixed-retry]
        retry:
          maxAttempts: 4
          backoff: linear
          initialDelay: 1s
          maxDelay: 10s
        inputs:
          command: "echo 'Linear retry attempt succeeded'"

      exponential-retry:
        description: Exponentially increasing delay (500ms, 1s, 2s, 4s, ...)
        provider: exec
        dependsOn: [linear-retry]
        retry:
          maxAttempts: 5
          backoff: exponential
          initialDelay: 500ms
          maxDelay: 30s
        inputs:
          command: "echo 'Exponential retry attempt succeeded'"

      retry-with-timeout:
        description: Retry combined with a per-action timeout
        provider: exec
        dependsOn: [exponential-retry]
        timeout: 30s
        retry:
          maxAttempts: 3
          backoff: exponential
          initialDelay: 1s
          maxDelay: 5s
        inputs:
          command: "echo 'Retry + timeout succeeded'"
```
<!-- /tutorial-file -->

```shell
scafctl run solution -f retry-demo.yaml
```

Output:

```
Fixed retry attempt succeeded
Linear retry attempt succeeded
Exponential retry attempt succeeded
Retry + timeout succeeded
```

Since all commands succeed on the first try and no `until` condition is set, no retries occur. Retries trigger on failures or while `retry.until` evaluates to `false`.

### Backoff Strategies

| Strategy | Delay pattern | Best for |
|----------|--------------|----------|
| `fixed` | Constant (e.g., always 2s) | Known recovery time |
| `linear` | Increases linearly (1s, 2s, 3s, ...) | Gradually increasing wait |
| `exponential` | Doubles each time (1s, 2s, 4s, 8s, ...) | External API calls, rate limits |

### Conditional Retry (retryIf)

Use a CEL expression to retry only on specific error types:

```yaml
retry:
  maxAttempts: 5
  backoff: exponential
  initialDelay: 1s
  retryIf: "__error.statusCode == 429 || __error.statusCode >= 500"
```

The `__error` variable is a structured map providing context about the failure (use `__error.message.contains(...)` in actions, rather than `__error.contains(...)`):

| Field | Type | Description |
|-------|------|-------------|
| `__error.message` | string | The error message |
| `__error.type` | string | Error category: `http`, `exec`, `timeout`, `validation`, `unknown` |
| `__error.statusCode` | int | HTTP status code (0 for non-HTTP errors) |
| `__error.exitCode` | int | Process exit code (0 for non-exec errors) |
| `__error.attempt` | int | Current attempt number (1-based) |
| `__error.maxAttempts` | int | Maximum retry attempts configured |

Common patterns:

```yaml
# Only retry on timeouts
retryIf: "__error.type == 'timeout'"

# Retry on rate-limit messages or HTTP 429/5xx status codes
retryIf: "__error.message.contains('rate limit') || __error.statusCode == 429 || __error.statusCode >= 500"

# Limit effective retries regardless of maxAttempts
retryIf: "__error.attempt < 3"

# Disable retry entirely (even with retry config present)
retryIf: "false"
```

### Polling Asynchronous State (until)

Use `retry.until` to poll an external endpoint or status command without forcing non-zero errors on intermediate attempts. After each non-error execution, `until` evaluates against the candidate provider output bound as both `__result` and `__self` (alongside `_`, `__actions`, `__execution`, and `__cwd`):

```yaml
actions:
  wait-checks:
    description: Poll check runs until all checks finish
    provider: http
    retry:
      maxAttempts: 10
      backoff: fixed
      initialDelay: 5s
      retryIf: "__error.type == 'timeout' || __error.message.contains('connection')"
      until: "__result.success && type(__result.body) == map && has(__result.body.check_runs) && __result.body.check_runs.all(c, c.status == 'completed')"
    inputs:
      url: "https://api.example.com/repos/acme/service/commits/main/check-runs"
      method: GET
      autoParseJson: true
```

While `until` evaluates to `false` and `attempt < maxAttempts`, the executor waits according to `backoff`, `initialDelay`, and `maxDelay` before polling again. Because `http` returns non-2xx responses with `__result.success == false` unless `acceptableStatusCodes` is set, guarding `__result.success`, `type(__result.body) == map`, and `has(__result.body.check_runs)` keeps polling across 429/5xx error payloads while `retryIf` handles transport and timeout errors. If `maxAttempts` is reached with `until` still `false`, the action fails with `condition 'until' not met after N attempt(s)` and preserves the final candidate output in the action result envelope.

---

## Timeout

Limit how long an action can run before being terminated:

```yaml
actions:
  quick-check:
    provider: exec
    timeout: 30s
    inputs:
      command: "echo 'Must finish in 30 seconds'"
```

If the action exceeds its timeout, it fails with a timeout error. You can combine `timeout` with `retry` to automatically retry timed-out operations.

---

## Exclusive Actions

When two actions share a resource (a database, a file, an external API), they cannot safely run at the same time -- even if the DAG would otherwise schedule them concurrently. Use `exclusive` to declare mutual exclusion without forcing a specific order.

### Basic Example

Create `exclusive-demo.yaml`:

<!-- tutorial-file: core/actions/exclusive-demo.yaml -->
```yaml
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

Both database actions are eligible to run at the same time (neither depends on the other), but `exclusive: [migrateDatabase]` on `updateDatabase` forces the executor to run one and then the other.

Run it:

```shell
scafctl run solution -f exclusive-demo.yaml
```

### Key Rules

| Rule | Detail |
|------|--------|
| **One-way** | Only the declaring action needs `exclusive`. The listed action does not need a reciprocal declaration. |
| **No ordering** | `exclusive` does not imply `dependsOn`. The actions may execute in any order, just not simultaneously. |
| **ForEach expansion** | If `deploy` declares `exclusive: [migrate]`, all expanded instances (`deploy[0]`, `deploy[1]`, ...) individually exclude `migrate`. |
| **Same section only** | Referenced actions must be in the same section (`workflow.actions`). Cross-section exclusion (e.g., `workflow.finally`) is not supported. |
| **No self-reference** | Listing an action's own name is a validation error. |

### When to Use `exclusive`

- **Database access**: Two actions that write to the same table or run migrations
- **Rate-limited APIs**: Prevent overwhelming an external service with concurrent requests
- **File operations**: Two actions that read/write the same file or directory

> [!NOTE]
> **Tip:** Prefer `dependsOn` when there is a true data dependency (one action needs the output of another). Use `exclusive` when the dependency is only about shared resource access and the execution order does not matter.

---

## Finally Section

Finally actions **always run**, even if main actions fail. This is essential for cleanup operations like removing temporary resources.

Create a file called `finally-demo.yaml`:

<!-- tutorial-file: core/actions/finally-demo.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: finally-demo
  version: 1.0.0

spec:
  resolvers:
    test_db:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: test_db_12345

  workflow:
    actions:
      create-test-db:
        provider: exec
        inputs:
          command:
            expr: "'echo Creating test database: ' + _.test_db"

      run-tests:
        provider: exec
        dependsOn: [create-test-db]
        inputs:
          command: "echo Running tests against test database..."

      generate-reports:
        provider: exec
        dependsOn: [run-tests]
        inputs:
          command: "echo Generating test reports..."

    finally:
      cleanup-db:
        provider: exec
        inputs:
          command:
            expr: "'echo Dropping test database: ' + _.test_db"

      notify:
        provider: exec
        dependsOn: [cleanup-db]
        inputs:
          command: "echo Workflow complete, cleanup finished"
```
<!-- /tutorial-file -->

```shell
scafctl run solution -f finally-demo.yaml
```

Output:

```
Creating test database: test_db_12345
Running tests against test database...
Generating test reports...
Dropping test database: test_db_12345
Workflow complete, cleanup finished
```

The finally actions run after all main actions complete. If `run-tests` failed, the cleanup would still execute.

### Finally Rules

- Finally actions run **after all main actions** (whether they succeeded or failed)
- Finally actions can only use `dependsOn` to reference **other finally actions** -- not main actions. Using `dependsOn: [main-action]` inside `finally` is a validation error.
- To **read results from a main action** inside a finally action, use `__actions.<name>` in `inputs` or `when`. The scheduler does not need a dependency entry because structural ordering already guarantees all main actions finish first. The reference appears in `crossSectionRefs` on the rendered graph for traceability.
- ForEach is **not allowed** in the finally section

```yaml
# [ok] Valid: read a main action result from finally via __actions
finally:
  upload-logs:
    provider: exec
    inputs:
      command:
        expr: "'echo upload: test outcome=' + string(__actions.run-tests.status)"

# [ok] Valid: order two finally actions with dependsOn
  notify:
    provider: exec
    dependsOn: [upload-logs]
    inputs:
      command: "echo done"

# [fail] Invalid: dependsOn cannot cross sections
  bad-action:
    provider: exec
    dependsOn: [run-tests]   # validation error: run-tests is in workflow.actions
```

---

## Workflow Outputs

Use `spec.workflow.outputs` to expose named values evaluated once after all regular and `finally` actions complete. Outputs have access to resolver values (`_`), action results (`__actions` and action aliases), `__execution`, `__cwd`, and `__request`.

Outputs serve two purposes:

1. **Public contract for reusable workflows**: When a parent workflow invokes a child solution via the `solution` provider, the child's evaluated outputs are returned under `__actions.<step>.results.outputs.<name>`.
2. **Standalone run results**: When running a solution directly (`scafctl run solution`), outputs appear in a Terraform-style `Outputs:` section in human output and under the top-level `outputs` key in `-o json` / `-o yaml`.

```yaml
spec:
  workflow:
    actions:
      create-app:
        provider: exec
        inputs:
          command: ./create.sh
    outputs:
      appId:
        description: ID of the created application
        value:
          expr: "__actions['create-app'].results.stdout.trim()"
      url:
        value:
          tmpl: "https://{{ .host }}/apps"
      apiToken:
        description: Generated API token
        sensitive: true
        value:
          expr: "__actions['create-app'].results.token"
```

### Output Fields

| Field | Required | Description |
|-------|----------|-------------|
| `value` | Yes | A `ValueRef` (literal, `rslvr`, `expr`, or `tmpl`) evaluated after all actions including `finally`. |
| `description` | No | Human-readable documentation for the output (surfaced by `inspect_solution`). |
| `sensitive` | No | When `true`, masks the value in human output (`<sensitive>`), structured CLI/MCP/API output (`[REDACTED]`), and logs. |

### Parent Consumption

Parent workflows read a child workflow's outputs from `__actions.<step>.results.outputs`:

```yaml
spec:
  workflow:
    actions:
      deploy:
        provider: solution
        inputs:
          source: ./deploy-app.yaml
      verify:
        provider: exec
        dependsOn: [deploy]
        inputs:
          command:
            expr: "'curl ' + __actions.deploy.results.outputs.url"
```

For `sensitive: true` child outputs, the real evaluated value is passed in memory into `__actions.<step>.results.outputs` so downstream parent steps can consume minted secrets or tokens, while the value is simultaneously tracked for redaction across terminal streams, logs, errors, and structured CLI/MCP/API output.

### Failure and Skipped-Action Semantics

- Outputs are evaluated even when the workflow fails, so partial results from actions that did succeed remain available in CLI structured failure envelopes and `propagateErrors: false` parent envelopes.
- If an output references an action that did not succeed (`failed`, `timeout`, `skipped`, `cancelled`, or filtered out), the output evaluates to `null` with a warning on `stderr` rather than failing the run.
- Genuine expression or template evaluation errors (such as division by zero or invalid template access) fail the run with a diagnostic.

---

## Inputs Reference

Inputs are passed to the provider and support several value types:

**Literal values:**

```yaml
inputs:
  command: "echo hello"
  count: 42
  enabled: true
```

**Resolver references:**

```yaml
inputs:
  environment:
    rslvr: environment
```

**CEL expressions:**

```yaml
inputs:
  url:
    expr: "'https://api.example.com/' + _.endpoint"
```

**Go templates:**

```yaml
inputs:
  message:
    tmpl: "Deploying {{ .project }} to {{ .environment }}"
```

---

## Providers Reference

Actions use providers to execute operations. Providers must have the `action` capability.

Built-in providers with action capability:

| Provider | Description |
|----------|-------------|
| `exec` | Execute shell commands |
| `cel` | Evaluate CEL expressions and return structured data |
| `http` | Make HTTP requests |
| `file` | File operations |
| `git` | Git operations |
| `sleep` | Delay execution |

See [Provider Reference](../reference/provider-reference.md) for complete provider documentation.

---

## Running Solutions

### Execute Mode

Run a solution (resolvers + actions):

```shell
# Basic execution
scafctl run solution -f hello-actions.yaml

# Control progress display (auto|tty|plain|none; bare --progress forces tty)
scafctl run solution -f hello-actions.yaml --progress
scafctl run solution -f hello-actions.yaml --progress=plain
scafctl run solution -f hello-actions.yaml --progress=none

# Show full sequential action transcript (==>, done:, skipped:)
scafctl run solution -f hello-actions.yaml --verbose

# JSON output (for scripts/pipelines)
scafctl run solution -f hello-actions.yaml -o json

# Override resolver values
scafctl run solution -f conditional-demo.yaml -r environment=prod

# Limit parallel actions
scafctl run solution -f foreach-demo.yaml --max-action-concurrency=2

# Dry-run (show plan without executing)
scafctl run solution -f hello-actions.yaml --dry-run

# Run resolvers only (skip actions, for debugging)
scafctl run resolver -f conditional-demo.yaml -r environment=staging

# Run specific resolvers for inspection
scafctl run resolver config -f conditional-demo.yaml -r environment=staging

# Run specific action(s); executes only the resolvers those actions need
scafctl run action setup -f conditional-demo.yaml

# Watch live execution as an interactive phased DAG (full run or targeted action)
scafctl run solution -f parallel.yaml -o graph -i
scafctl run action deploy -f parallel.yaml -o graph -i

# List available actions without executing resolvers or actions (add -i to browse)
scafctl run action --list -f repo-tasks.yaml
scafctl run action --list -f repo-tasks.yaml -i

# Force all resolvers to execute even when scoping to specific actions
scafctl run action setup --resolve-all -f conditional-demo.yaml
```

When you select specific actions with `scafctl run action <name...>` or `scafctl run solution -a <name>` (`--action`), scafctl automatically scopes the resolver phase to only the resolvers referenced by the selected actions, their transitive `dependsOn` actions, `finally` actions, and active state configuration (including transitive resolver and cross-resolver validation dependencies). Unrelated slow, failing, or side-effecting resolvers do not execute. Pass `--resolve-all` to execute every resolver in the solution regardless of action selection. To run an action from a catalog or remote solution, pass `-s/--solution <name[@version]>` to `run action` (e.g. `scafctl run action setup -s conditional-demo env=prod`) or `-a/--action` to `run solution` (e.g. `scafctl run solution conditional-demo -a setup env=prod`).

### Render Mode

Generate an executor-ready artifact or inspect the action dependency graph before running side effects:

```shell
# Render to JSON (default)
scafctl render -f hello-actions.yaml

# Render to YAML
scafctl render -f hello-actions.yaml -o yaml

# Inspect the action dependency graph (static or interactive explorer)
scafctl render solution -f foreach-demo.yaml --action-graph
scafctl render solution -f foreach-demo.yaml --action-graph -i

# Export graph in Mermaid or DOT format for external diagrams
scafctl render solution -f foreach-demo.yaml --action-graph --graph-format=mermaid

# Write to file
scafctl render -f hello-actions.yaml -o json > graph.json
```

Use `--action-graph -i` (or `-o graph -i`) when you want to inspect expanded `forEach` iterations, dependencies, and materialized inputs in a split-pane TUI before running the workflow:

![Interactive action dependency graph explorer](/images/tutorials/actions-graph-explorer.svg)

### Working Directory Override

Use `--cwd` (`-C`) to run solutions from a different directory. All file paths in actions (reads, writes, exec commands) resolve against the specified directory:

```shell
# Run a solution in a different project directory
scafctl --cwd /path/to/project run solution -f solution.yaml

# Combine with --output-dir: resolvers read from --cwd, actions write to --output-dir
scafctl -C /path/to/project run solution -f solution.yaml --output-dir /tmp/output
```

### Shared Workflow Environment (`spec.workflow.env`)

When several actions share environment variables (such as `CGO_ENABLED` or `GOWORK`), declare them once under `spec.workflow.env`:

~~~yaml
spec:
  workflow:
    env:
      CGO_ENABLED: "0"
      GOWORK: "off"
    actions:
      build:
        provider: exec
        sources:
          - "cmd/**/*.go"
          - "pkg/**/*.go"
        generates:
          - "dist/app"
        inputs:
          command: "go build -o dist/app ./cmd/app"

      test-race:
        provider: exec
        inputs:
          command: "go test -race ./..."
          env:
            CGO_ENABLED: "1"  # Overrides workflow.env for this action only
~~~

- Only actions whose target provider schema accepts an `env` map (such as `exec`) inherit `workflow.env`; providers like `file` or `message` do not receive an `env` input.
- Precedence is `workflow.env` < `call.inputs.env` < `action.inputs.env`.
- Actions that declare `sources` / `generates` without a top-level `state:` block automatically cache up-to-date fingerprints under `$XDG_CACHE_HOME/scafctl/fingerprints/` (inspectable via `scafctl cache info` and clearable with `scafctl cache clear --kind fingerprints --yes`), keeping the git working tree clean. Pass `--no-state` to force re-execution.

The rendered output includes:

- Expanded actions (ForEach iterations)
- Materialized inputs
- Execution phases
- Dependency graph

## Best Practices

### 1. Keep Actions Focused

Each action should do one thing well:

```yaml
# Good: separate concerns
actions:
  build:
    provider: exec
    inputs:
      command: "go build"
  
  test:
    provider: exec
    inputs:
      command: "go test"

# Avoid: combining unrelated operations
actions:
  build-and-test:
    provider: exec
    inputs:
      command: "go build && go test && other-stuff"
```

### 2. Use Meaningful Names

```yaml
# Good
actions:
  deploy-to-staging:
    ...
  run-integration-tests:
    ...

# Avoid
actions:
  step1:
    ...
  step2:
    ...
```

### 3. Set Appropriate Timeouts

```yaml
actions:
  quick-check:
    timeout: 30s
  
  build:
    timeout: 15m
  
  e2e-tests:
    timeout: 1h
```

### 4. Use ContinueOnError Wisely

```yaml
actions:
  # Critical operations should fail fast
  database-migration:
    continueOnError: false

  # Optional operations can continue
  send-notification:
    continueOnError: true
```

### 5. Leverage ForEach for Parallelism

```yaml
actions:
  deploy:
    forEach:
      in:
        expr: "_.targets"
      concurrency: 3  # Deploy to 3 targets at once
```

### 6. Use Finally for Cleanup

```yaml
workflow:
  actions:
    create-test-env:
      ...
  
  finally:
    destroy-test-env:
      ...  # Always clean up
```

## Examples

Run the lab files in `scafctl-tutorials/core/actions/`, or browse additional embedded examples with `scafctl get examples --category actions`:

- `hello-actions.yaml` - Simplest action workflow
- `build-pipeline.yaml` - Linear dependencies
- `parallel.yaml` - Diamond pattern
- `foreach-demo.yaml` - Multi-target deployment
- `error-handling-demo.yaml` - `continueOnError` error handling
- `retry-demo.yaml` - Retry strategies
- `conditional-demo.yaml` - `when` conditions
- `finally-demo.yaml` - Cleanup actions
- `alias-demo.yaml` - Action aliases for shorter expression references

## Troubleshooting

### Action Skipped

Check:

1. `when` condition evaluated to false
2. A dependency failed (see `SkipReasonDependencyFailed`)

### Timeout Exceeded

The action took longer than its timeout. Consider:

1. Increasing the timeout
2. Breaking into smaller actions
3. Checking for hanging processes

### Retry Exhausted

All retry attempts failed. Check:

1. The underlying service availability
2. Network connectivity
3. Consider increasing `maxAttempts`

### Cycle Detected

Actions have circular dependencies. Check `dependsOn` references:

```yaml
# Invalid: circular dependency
actions:
  a:
    dependsOn: [b]
  b:
    dependsOn: [a]  # Cycle!
```

## Next Steps

- [Mental Model & Execution Lifecycle](../concepts/mental-model-and-lifecycle.md) -- How resolvers, action DAGs, `finally`, and outputs execute
- [Glossary](../concepts/glossary.md) -- Terms and definitions
- [Authentication Tutorial](../guides/auth/auth-tutorial.md) -- Set up authentication for your workflows
- [CEL Expressions Tutorial](cel-tutorial.md) -- Master CEL expressions and extension functions
- [Resolver Tutorial](resolver-tutorial.md) -- Deep dive into resolvers
- [Provider Reference](../reference/provider-reference.md) -- Complete provider documentation
