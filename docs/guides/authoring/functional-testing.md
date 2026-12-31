---
title: "Functional Testing"
weight: 60
aliases:
  - "/docs/tutorials/functional-testing/"
---

# Functional Testing

Functional testing lets you define automated tests for your solutions directly in `spec.testing`. Tests run `scafctl` commands in isolated sandboxes and validate output with assertions, snapshots, and CEL expressions.

> [!TIP]
> **Schema & Flag Reference:** See [Functional Testing Reference](../../reference/testing-reference.md) for the complete `spec.testing` schema, `__output`/`__files` CEL variables, inheritance merge rules, snapshot presets, mock server fields, and exit codes.

## Materialize the Lab Workspace

~~~shell
scafctl run solution scafctl-tutorials track=core/functional-testing
cd scafctl-tutorials/core/functional-testing
~~~

## 1. Writing and Running Your First Test (`solution.yaml`)

Add a `testing.cases` block to your solution's `spec`:

<!-- tutorial-file: core/functional-testing/solution.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-solution
  version: 1.0.0
  description: Minimal solution demonstrating inline functional testing
spec:
  resolvers:
    greeting:
      description: A greeting message
      resolve:
        with:
          - provider: static
            inputs:
              value: Hello, World!

  testing:
    cases:
      run-basic:
        description: Verify resolvers run successfully
        command: [run, resolver]
        assertions:
          - expression: __exitCode == 0
          - contains: greeting
```
<!-- /tutorial-file -->

Run all tests (including automatic `builtin:parse`, `builtin:lint`, and `builtin:resolve-defaults` checks) or run against a published catalog reference:

```shell
scafctl test functional -f solution.yaml
scafctl test functional my-solution@1.0.0
```

~~~output
SOLUTION       TEST                      STATUS   DURATION
my-solution    builtin:parse             PASS     0us
my-solution    builtin:lint              PASS     12ms
my-solution    builtin:resolve-defaults  PASS     10ms
my-solution    run-basic                 PASS     8ms

4 passed, 0 failed, 0 errors, 0 skipped (30ms)
~~~

The runner copies the solution and declared files into an isolated sandbox and injects `-f <sandbox-solution>` automatically (disable with `injectFile: false` for commands like `config get`).

## 2. Assertions, Expected Failures & Sandboxes

Each assertion sets one matcher (`expression`, `contains`, `notContains`, `regex`, or `notRegex`) plus optional `target` (`stdout`, `stderr`, `combined`) and `message`. All assertions execute even when an earlier assertion fails.

```yaml
cases:
  render-and-write:
    description: Verify JSON output and generated sandbox files
    command: [run, solution]
    args: ["-o", "json"]
    assertions:
      - expression: __exitCode == 0
      - expression: '__output.status == "succeeded"'
      - expression: '__files["output/main.tf"].exists'
      - expression: '__files["output/main.tf"].content.contains("resource")'
        message: "Rendered main.tf must declare a resource block"

  rejects-bad-input:
    description: Invalid parameter fails with diagnostic on stderr
    command: [render, solution]
    args: ["-r", "env=invalid"]
    expectFailure: true
    assertions:
      - contains: "Invalid environment"
        target: stderr
      - notRegex: "panic|fatal"
        target: combined
```

Key workflow patterns:

- **Structured JSON (`__output`)**: Include `"-o", "json"` in `args` whenever a CEL assertion inspects `__output`.
- **Exact exit codes**: Set `exitCode: 3` instead of `expectFailure: true` when asserting a specific non-zero code (the two fields are mutually exclusive).
- **Bundle & extra files**: Declare non-bundled fixtures in `files` (and cover them in `bundle.include` so `unbundled-test-file` passes). For solutions whose resolvers read repo-root-relative paths from a subdirectory, set `baseDir` on the test case rather than passing `--base-dir` in `args`.
- **Setup, teardown & env**: Use `init` and `cleanup` steps (plus suite-level `testing.config.setup` / `env` / `skipBuiltins`). `SCAFCTL_SANDBOX_DIR` is always injected.
- **Retries & conditional skips**: Set `retries: 3` (fresh sandbox per attempt) or `skip: 'os != "linux"'` / `skip: '!("CI" in env)'`.

See [Functional Testing Reference](../../reference/testing-reference.md) for the full field and precedence tables.

## 3. Reusable Templates (`extends`) and Composed Test Suites

Prefix template cases with `_` and inherit them left to right via `extends` (max depth 10):

```yaml
cases:
  _render-base:
    command: [render, solution]
    tags: [render]
    assertions:
      - expression: __exitCode == 0

  render-prod:
    extends: [_render-base]
    args: ["-r", "env=prod", "-o", "json"]
    assertions:
      - expression: '__output.actions["render-main"].inputs.output == "prod/main.tf"'
```

For larger solutions, split tests across `compose` files (`compose-demo/` in `core/functional-testing`):

<!-- tutorial-file: core/functional-testing/compose-demo/solution.yaml -->
```yaml
# solution.yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: compose-testing-demo
  version: 1.0.0
  description: Solution demonstrating composed functional test files
compose:
  - resolvers/environment.yaml
  - tests/smoke.yaml
  - tests/validation.yaml
spec:
  workflow:
    actions:
      announce:
        description: Print the resolved environment
        provider: message
        inputs:
          message:
            tmpl: "Deploying to {{ .environment }}"
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/functional-testing/compose-demo/resolvers/environment.yaml -->
```yaml
# resolvers/environment.yaml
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
              default: dev
      validate:
        with:
          - provider: validation
            inputs:
              expression: '__self in ["dev", "staging", "prod"]'
              message: "Invalid environment: must be dev, staging, or prod"
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/functional-testing/compose-demo/tests/smoke.yaml -->
```yaml
# tests/smoke.yaml
spec:
  testing:
    cases:
      smoke-render:
        description: Smoke test for rendering
        command: [render, solution]
        tags: [smoke]
        assertions:
          - expression: __exitCode == 0
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/functional-testing/compose-demo/tests/validation.yaml -->
```yaml
# tests/validation.yaml
spec:
  testing:
    cases:
      rejects-invalid:
        description: Invalid input fails
        command: [run, resolver]
        args: ["-r", "env=invalid", "--on-validation-error", "error"]
        expectFailure: true
        tags: [validation]
        assertions:
          - contains: "Invalid"
            target: stderr
```
<!-- /tutorial-file -->

Composed test cases merge by name (duplicates fail validation) and execute alphabetically.

## 4. Golden Snapshots & Volatile Value Masks

Compare normalized command stdout (`snapshot`) or all written sandbox files (`snapshotSource: files`) against golden files:

```yaml
cases:
  golden-render:
    command: [run, resolver]
    args: ["-o", "json"]
    snapshot: testdata/snapshots/resolver-masked.json
    masks:
      - name: greeting
        pattern: 'Hello from [^"]+'
        placeholder: "<GREETING>"
      - use: email
```

```shell
# Create or refresh golden files
scafctl test functional -f solution.yaml --update-snapshots
scafctl test functional -f solution.yaml --update-snapshots --filter "golden-*"
```

Snapshots automatically normalize JSON key order, sandbox paths (`<SANDBOX>`), timestamps (`<TIMESTAMP>`), and UUIDs (`<UUID>`). Tests declaring custom `masks` report `PASS*` so relaxed assertions remain visible in CI logs.

## 5. Mock Services (`http` & `exec`)

Test solutions that call external APIs or CLIs deterministically offline with `testing.config.services`:

```yaml
spec:
  testing:
    config:
      services:
        - name: mock-api
          type: http
          portEnv: MOCK_API_PORT
          baseUrlEnv: MOCK_API_URL
          routes:
            - path: /graphql
              method: POST
              bodyContains: "repository("
              body: '{"data":{"repository":{"name":"test-repo"}}}'
            - path: /api/echo
              method: POST
              status: 201
              echo: true
        - name: mock-cli
          type: exec
          passthrough: false
          execRules:
            - pattern: "^kubectl rollout status.*"
              stdout: "deployment rolled out"
              exitCode: 0
```

HTTP mocks bind to an ephemeral local port, expose `/__health`, and export their port and base URL into the configured environment variables (`portEnv` and `baseUrlEnv`). Exec mocks match exact commands or regex `pattern` entries in `execRules` and fail unmatched calls unless `passthrough: true` is set.

## 6. Filtering, Watch Mode & CI Execution

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
# List tests without running
scafctl test list -f solution.yaml --include-builtins

# Combine solution, tag, and name filters (ANDed)
scafctl test functional --tests-path ./solutions/ \
  --solution "terraform-*" --tag smoke --filter "render-*"

# Run concurrently, write JUnit XML, and stop on first failure per solution
scafctl test functional -f solution.yaml -j 4 --fail-fast --report-file results.xml
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# List tests without running
scafctl test list -f solution.yaml --include-builtins

# Combine solution, tag, and name filters (ANDed)
scafctl test functional --tests-path ./solutions/ `
  --solution "terraform-*" --tag smoke --filter "render-*"

# Run concurrently, write JUnit XML, and stop on first failure per solution
scafctl test functional -f solution.yaml -j 4 --fail-fast --report-file results.xml
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

For tight edit-test loops, `--watch` monitors the solution file and any `compose` files (300ms debounce):

```shell
scafctl test functional -f solution.yaml --watch --tag smoke
```

~~~output
$ scafctl test functional -f solution.yaml --watch --tag smoke
[watch] watching solution.yaml for changes...
[watch] (initial run) -- running tests...
SOLUTION            TEST              STATUS   DURATION
tested-solution     builtin:parse     PASS     2ms
tested-solution     render-basic      PASS     9ms

2 passed, 0 failed, 0 errors, 0 skipped (11ms)
[watch] waiting for file changes... (Ctrl-C to exit)
~~~

For debugging failures, pass `--verbose`, `--keep-sandbox`, `--dry-run`, or `-C /path/to/project`.

## 7. Generating Tests (`scafctl test init` vs `-o test`)

| Feature | `scafctl test init` | `-o test` |
|---------|---------------------|-----------|
| **Execution** | Structural analysis only (no runs) | Runs command and captures real output |
| **Output** | Skeleton `lint`, resolver, validation, and action cases | Output-derived CEL assertions (depth 2, max 20) + golden `testdata/*.json` snapshot |
| **Best for** | Bootstrapping a new test suite | Locking in known-good outputs |

### Scaffold a Starter Suite (`scafctl test init`)

Given `init-demo.yaml` in `core/functional-testing`:

<!-- tutorial-file: core/functional-testing/init-demo.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-app
  version: 1.0.0
  description: Sample application solution for test init scaffolding
spec:
  resolvers:
    repo:
      description: Repository name
      resolve:
        with:
          - provider: static
            inputs:
              value: my-app

    version:
      description: Version to build
      resolve:
        with:
          - provider: parameter
            inputs:
              key: version
              default: dev
      validate:
        with:
          - provider: validation
            inputs:
              match: '^(dev|\d+\.\d+\.\d+.*)$'
              message: "Invalid version format"
```
<!-- /tutorial-file -->

```shell
scafctl test init -f init-demo.yaml
```

Customize the generated skeleton by replacing generic `__output.X != null` checks with exact assertions and realistic negative inputs.

### Capture Live Output (`-o test`)

Using `my-app.yaml` in `core/functional-testing`:

<!-- tutorial-file: core/functional-testing/my-app.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-app
  version: 1.0.0
  description: Application workflow used to demonstrate -o test generation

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
              default: dev

    region:
      description: Target cloud region
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: us-east-1

  workflow:
    actions:
      deploy:
        description: Deploy to the selected environment and region
        provider: exec
        inputs:
          command:
            expr: '"echo deploying to " + _.environment + " in " + _.region'
      notify:
        description: Notify stakeholders after deployment
        dependsOn: [deploy]
        provider: exec
        inputs:
          command:
            expr: '"echo notifying stakeholders for " + _.environment'
```
<!-- /tutorial-file -->

Generate tests for `render solution`, `run resolver`, or `run solution` (optionally setting `--test-name`):

```shell
scafctl render solution -f my-app.yaml -r env=prod -o test
scafctl run resolver -f my-app.yaml -r env=staging -o test
scafctl run solution -f my-app.yaml -r env=prod -o test --test-name deploy-prod
```

Each invocation prints ready-to-paste YAML under `spec.testing.cases` and writes its normalized snapshot to `testdata/<name>.json`. Curate volatile assertions (timestamps, versions) with regex `matches()` checks before committing.

## Next Steps

- [Functional Testing Reference](../../reference/testing-reference.md) -- Complete schema, assertions, masks, mock services, and flags
- [Configuration Management](../api-and-ops/config-tutorial.md) -- Configure defaults and catalogs
- [Execution Snapshots](../state-and-snapshots/snapshots-tutorial.md) -- Capture and diff resolver snapshots
- [Provider Reference](../../reference/provider-reference.md) -- Provider documentation
