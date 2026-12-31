---
title: "Functional Testing Reference"
weight: 35
---

# Functional Testing Reference

Complete YAML schema, assertion variables, inheritance merge rules, snapshot normalization, mock services, and CLI flags for `scafctl test`.

For a task-oriented walkthrough, see the [Functional Testing Guide](../guides/authoring/functional-testing.md).

## `spec.testing` Schema

`spec.testing` defines suite-level configuration and named test cases inside a Solution YAML (or composed test files):

| Field | Type | Description |
|-------|------|-------------|
| `config` | object | Suite-level configuration (`skipBuiltins`, `env`, `setup`, `cleanup`, `files`, `services`) |
| `cases` | map | Map of test case name to test definition (`_`-prefixed names define reusable templates) |

### `spec.testing.config`

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `skipBuiltins` | bool or []string | `false` | Skip all builtin tests (`true`) or specific ones (`parse`, `lint`, `resolve-defaults`) |
| `env` | map[string]string | `{}` | Suite-level environment variables applied to all tests |
| `setup` | []InitStep | `[]` | Commands run sequentially in the base sandbox before copying to per-test sandboxes |
| `cleanup` | []InitStep | `[]` | Teardown commands run after suite completion |
| `files` | []string | `[]` | Relative file paths or globs copied into every test sandbox |
| `services` | []Service | `[]` | Mock HTTP servers and `exec` command stubs started for the suite |

### `spec.testing.cases.<name>`

Test names must match `^[a-zA-Z0-9][a-zA-Z0-9_-]*$` (or start with `_` for non-executed inheritance templates).

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `description` | string | -- | Human-readable summary of what the test verifies |
| `extends` | []string | `[]` | Base template names (`_`-prefixed) merged left to right (max depth 10) |
| `command` | []string | *(required unless template)* | `scafctl` subcommand tokens (e.g., `[run, resolver]`) |
| `args` | []string | `[]` | Additional CLI flags/arguments appended after `command` (never pass `-f`/`--file`) |
| `injectFile` | bool | `true` | Auto-inject `-f <sandbox-solution>` into the command |
| `baseDir` | string | -- | Relative subdirectory inside the sandbox to nest the solution so repo-root-relative paths resolve |
| `files` | []string | `[]` | Relative file paths or globs copied into this test's sandbox (0 glob matches = test `error`) |
| `env` | map[string]string | `{}` | Per-test environment variables |
| `init` | []InitStep | `[]` | Pre-test commands run inside the per-test sandbox (`command`, `args`, `stdin`, `workingDir`, `env`, `timeout`, `shell`) |
| `cleanup` | []InitStep | `[]` | Post-test commands run even when the test fails |
| `assertions` | []Assertion | `[]` | Assertions evaluated against command output (all assertions run even if earlier ones fail) |
| `snapshot` | string | -- | Golden file path for normalized output or rendered-file comparison |
| `snapshotSource` | string | `stdout` | What `snapshot` captures: `stdout` or `files` (manifest of written files) |
| `masks` | []Mask | `[]` | Custom regex or preset masks applied before snapshot comparison (marks test `PASS*`) |
| `expectFailure` | bool | `false` | Expect non-zero exit code (mutually exclusive with `exitCode`) |
| `exitCode` | int | `0` | Exact expected exit code (mutually exclusive with `expectFailure`) |
| `timeout` | duration | `30s` | Per-test execution timeout (Go duration, e.g., `2m`) |
| `retries` | int | `0` | Retry count on failure using a fresh sandbox per attempt (max 10) |
| `skip` | bool or string | `false` | Static `true` or CEL expression using `os`, `arch`, `subprocess`, and `env` |
| `skipReason` | string | -- | Explanation displayed when `skip` evaluates true |
| `tags` | []string | `[]` | Tags for `--tag` filtering |

## Builtin Tests

Every solution automatically includes three builtin tests unless disabled via `testing.config.skipBuiltins` or `--skip-builtins`:

| Name | Description |
|------|-------------|
| `builtin:parse` | Validates Solution YAML unmarshaling |
| `builtin:lint` | Runs validation/lint rules (warnings allowed; errors fail) |
| `builtin:resolve-defaults` | Resolves all resolvers using default parameter values |

## Assertions

Each entry in `assertions` sets exactly one matcher field (`expression`, `contains`, `notContains`, `regex`, or `notRegex`) plus optional `target` and `message`:

| Field | Type | Description |
|-------|------|-------------|
| `expression` | string | CEL boolean expression evaluated with `__stdout`, `__stderr`, `__exitCode`, `__output`, `__files` |
| `contains` | string | Literal substring that must appear in `target` |
| `notContains` | string | Literal substring that must not appear in `target` |
| `regex` | string | Go regular expression that must match `target` |
| `notRegex` | string | Go regular expression that must not match `target` |
| `target` | string | Stream for string/regex assertions: `stdout` (default), `stderr`, or `combined` |
| `message` | string | Custom diagnostic message printed when the assertion fails |

### CEL Assertion Variables

| Variable | Type | Description |
|----------|------|-------------|
| `__stdout` | `string` | Raw standard output text |
| `__stderr` | `string` | Raw standard error text |
| `__exitCode` | `int` | Process exit code |
| `__output` | `map` / `any` | Parsed JSON from stdout (`nil` if stdout is not valid JSON; pass `"-o", "json"` in `args`) |
| `__files` | `map` | Files created or modified in the sandbox during execution, keyed by relative path (`{exists, content}`; `>10MB` = `"<file too large>"`, binary = `"<binary file>"`) |

#### Common `__output` Shapes (with `-o json`)

| Command | `__output` Structure |
|---------|---------------------|
| `render solution` | `__output.actions` -- map of action name to `{provider, inputs, dependsOn, when}` |
| `run resolver` | `__output.<resolverName>` -- resolved value for each resolver |
| `run solution` | `__output.status`, `__output.actions`, `__output.duration` |
| `validate` / `lint` | `__output.findings`, `__output.errorCount`, `__output.warnCount` |

## Inheritance & Compose Merge Rules

### `extends` Merge Strategy

When a case declares `extends: [_baseA, _baseB]`, templates apply left to right before the child:

| Field | Merge Behavior |
|-------|----------------|
| `command`, `description`, `timeout`, `expectFailure`, `exitCode`, `skip`, `injectFile`, `snapshot`, `snapshotSource`, `baseDir`, `retries` | Child wins if set |
| `args`, `assertions`, `services` | Appended (base first, then child) |
| `files`, `tags` | Appended (deduplicated) |
| `masks` | Child replaces base if set |
| `init`, `cleanup` | Appended (base first, then child) |
| `env`, `inputs`, `mocks` | Merged map (child wins on key conflict) |

### `compose` Merge for `testing.config`

Tests from all composed files merge by case name (duplicate case names fail validation) and execute alphabetically:

| Field | Merge Behavior |
|-------|----------------|
| `skipBuiltins` (bool) | `true` wins |
| `skipBuiltins` (list) | Unioned (deduplicated) |
| `setup` / `cleanup` | Appended in compose-file order |
| `env` | Merged map; last compose file wins on key conflict |
| `files` | Appended in compose-file order, deduplicated (first-seen wins) |
| `services` | Appended in compose-file order; duplicate names fail validation |

## Snapshot Normalization & Masks

Snapshots automatically sort JSON keys and apply three built-in normalizers:

| Preset | Default State | Replaces |
|--------|---------------|----------|
| `timestamp` | On (built-in) | ISO-8601 timestamps -> `<TIMESTAMP>` |
| `uuid` | On (built-in) | UUIDs -> `<UUID>` |
| `sandbox` | On (built-in) | Sandbox path -> `<SANDBOX>` |
| `email` | Opt-in (`use: email`) | Email addresses -> `<EMAIL>` |
| `ipv4` | Opt-in (`use: ipv4`) | IPv4 addresses -> `<IPV4>` |
| `mac` | Opt-in (`use: mac`) | MAC addresses -> `<MAC>` |

Custom masks set `name`, `pattern`, `placeholder`, and optional `path` glob (only valid when `snapshotSource: files`). Presets may be disabled with `use: <preset>` and `disabled: true`. Tests using custom or modified masks report `PASS*`.

## Environment Precedence

| Priority | Source | Description |
|----------|--------|-------------|
| 1 (lowest) | Process environment | Inherited from the parent process |
| 2 | `testing.config.env` | Suite-level environment applied to all tests |
| 3 | `TestCase.env` | Per-test overrides |
| 4 (highest) | `InitStep.env` | Per-step overrides |

`SCAFCTL_SANDBOX_DIR` (absolute sandbox path) is always injected and cannot be overridden.

## Mock Services (`testing.config.services`)

### HTTP Mock Service (`type: http`)

| Field | Type | Description |
|-------|------|-------------|
| `name` | string | Unique service identifier (`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`) |
| `type` | string | `http` |
| `portEnv` | string | Env var name (`^[A-Z][A-Z0-9_]*$`) populated with the ephemeral assigned port |
| `baseUrlEnv` | string | Optional env var name populated with the base URL (`http://127.0.0.1:PORT`) |
| `routes` | []Route | Route definitions (`path`, `method`, `status`, `body`, `headers`, `echo`, `bodyContains`, `delay`) |

Every HTTP mock server exposes `/__health` for readiness checks.

### Exec Mock Service (`type: exec`)

| Field | Type | Description |
|-------|------|-------------|
| `name` | string | Unique service identifier |
| `type` | string | `exec` |
| `passthrough` | bool | Allow unmatched commands to run normally (`false` errors on unmatched commands) |
| `execRules` | []Rule | Ordered match rules (`command` exact or `pattern` regex, plus `stdout`, `stderr`, `exitCode`) |

## CLI Commands, Flags & Exit Codes

See [CLI Command Reference -- `scafctl test`](cli-reference.md#scafctl-test) for the full flag definitions of:
- `scafctl test functional` (aliases: `func`, `fn`, or bare `scafctl test`)
- `scafctl test list` (aliases: `ls`, `l`)
- `scafctl test init`
- Any `render solution`, `run resolver`, or `run solution` command with `-o test` (`--test-name`)

| Exit Code | Constant | Meaning |
|-----------|----------|---------|
| `0` | `exitcode.Success` | All tests passed |
| `11` | `exitcode.TestFailed` | One or more tests failed |
| `3` | `exitcode.InvalidInput` | Configuration, discovery, or usage error |

## Next Steps

- [Functional Testing Guide](../guides/authoring/functional-testing.md) -- Task-focused walkthroughs and examples
- [CLI Command Reference -- `scafctl test`](cli-reference.md#scafctl-test) -- Full CLI flags
- [Validation & Lint Rules Reference](lint-rules-reference.md) -- Lint checks for test names and bundled test files
