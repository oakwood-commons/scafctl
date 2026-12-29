---
title: "Output Directory"
weight: 15
aliases:
  - "/docs/design/output-dir/"
---

# Output Directory

## Overview

The `--output-dir` flag and `spec.workflow.defaultOutputDir` scope the action/workflow phase to a target directory, creating a clear phase-based separation:

- **Resolvers** always operate in CWD (current working directory) -- they gather data
- **Actions** operate in the effective output directory -- they produce output

### Precedence Chain

The effective action output directory is resolved in shared domain helpers (`pkg/solution/execute` + `pkg/provider/path.go`) using the following precedence:

1. Explicit caller override: CLI `--output-dir` / MCP `output_dir` / API sandbox (`runmode.API`)
2. App configuration: `action.outputDir` (in config YAML or env override)
3. Solution default: `spec.workflow.defaultOutputDir` (relative subpath or `.`, evaluated after resolvers)
4. Caller working directory (CWD)

When neither `--output-dir`, `action.outputDir`, nor `spec.workflow.defaultOutputDir` is set, actions continue using CWD cleanly (backward compatible).

User-, config-, and MCP-supplied `OutputDir` inputs expand a leading `~`, `~/`, or `~\` via `os.UserHomeDir()`. Solution-supplied `spec.workflow.defaultOutputDir` never expands `~` and is validated via `filepath.IsLocal` plus `provider.ValidatePathContainment` so it can only resolve to `.` or a relative subpath inside CWD (rejecting `..`, `~`, and absolute paths).

---

## Mental Model

```
CWD (current working directory)
├── solution.yaml           <- parsed by scafctl
├── templates/              <- read by resolvers
│   └── app.yaml.tpl
└── data/                   <- read by resolvers
    └── config.json

--output-dir /path/to/output
├── app.yaml                <- written by actions
├── config/
│   └── settings.json       <- written by actions
└── scripts/
    └── deploy.sh           <- written by actions
```

### Phase Semantics

| Phase | Directory | Behavior |
|-------|-----------|----------|
| **Resolver** | CWD (always) | `file` provider reads from CWD, `directory` lists CWD, etc. |
| **Action** (with `--output-dir`) | Output directory | `file` write goes to output-dir, `directory` mkdir goes to output-dir |
| **Action** (without flag) | CWD | Same as today -- full backward compatibility |

---

## Usage

### CLI Flag

```bash
# Actions write to /tmp/output instead of CWD
scafctl run solution -f solution.yaml --output-dir /tmp/output

# Dry-run with output-dir shows target paths
scafctl run solution -f solution.yaml --output-dir /tmp/output --dry-run

# Run resolvers only (--output-dir accepted but has no effect)
scafctl run resolver -f solution.yaml --output-dir /tmp/output -o json

# Run a specific provider in action mode with output-dir
scafctl run provider file --capability action --output-dir /tmp/output \
  -i '{"operation": "write", "path": "hello.txt", "content": "world"}'
```

### Default Setting

A default output directory can be configured in the app config so you don't need to pass the flag every time:

```yaml
# In scafctl config
action:
  outputDir: /path/to/default/output
```

The CLI flag always overrides the configured default.

### Solution Default (`spec.workflow.defaultOutputDir`)

Multi-file generator solutions can declare `spec.workflow.defaultOutputDir` alongside `basePath: .` in `file` `write-tree` actions so a bare `scafctl run solution <name>` creates a clean subfolder instead of scattering files into CWD, while `--output-dir .` or `--output-dir ~/labs` writes directly to the requested path without double-nesting (`~/labs/output`):

```yaml
spec:
  workflow:
    defaultOutputDir: my-output
    actions:
      writeFiles:
        provider: file
        inputs:
          operation: write-tree
          basePath: .
          entries:
            rslvr: rendered
```

Set `defaultOutputDir: .` when a solution intentionally targets CWD directly by default. Dynamic `rslvr:`, `expr:`, and `tmpl:` values are evaluated after resolvers complete (and scoped into selective `--action` / `run action <name>` runs via `WorkflowResolverRefs`). Because output directory paths are visible on disk, `defaultOutputDir` cannot use `scrt:`/`tkn:` credentials or reference `sensitive: true` or credential-backed resolvers.

---

## The `__outputDir` and `__cwd` Context Variables

Two built-in path variables cover action-output vs source-directory needs:

- **`__outputDir`** (available in `action` and `workflow.outputs` phases in CEL and Go templates): holds the effective resolved output directory (`--output-dir` / `output_dir` > `action.outputDir` > `spec.workflow.defaultOutputDir` > caller CWD). Empty string (`""`) in `runmode.API`. Reflected in `--dry-run` reports (`report.outputDir` and resolved action inputs/conditions). Note: `file` and `directory` actions already resolve relative `path` / `basePath` inputs against the effective output directory automatically -- do not prepend `__outputDir` there (`redundant-output-dir-var`).
- **`__cwd`** (available across resolver phases, actions, and `workflow.outputs` in CEL and Go templates): holds the caller's original invoking working directory, captured before any bundle extraction or directory switch. Empty string (`""`) in `runmode.API`.

```yaml
workflow:
  actions:
    run-script:
      provider: exec
      inputs:
        command: bash
        args:
          expr: '[__cwd + "/scripts/deploy.sh"]'

    summary:
      provider: message
      inputs:
        message:
          expr: '"Generated files in " + __outputDir'
```

---

## Lint Rules

- `invalid-default-output-dir` (Error): rejects literal absolute paths, `~` paths, whitespace-only values, non-strings, `..` traversal, `scrt:`/`tkn:` credentials, and `sensitive: true` or credential-backed resolver references in `spec.workflow.defaultOutputDir`.
- `redundant-output-dir-var` (Warning): flags prepending `__outputDir` inside `file` or `directory` action `path` / `basePath` inputs.
- `missing-default-output-dir` (Warning): flags standalone/bundled `solution.yaml` using `file` `write-tree` without `spec.workflow.defaultOutputDir` (task files `actions.yaml` and `taskfile.yaml` are exempt).
- `__outputDir` is listed in `reserved-name`, rejected inside `spec.resolvers` (use `__cwd` there) and `spec.workflow.defaultOutputDir`, and `defaultOutputDir` resolver references participate in `unknown-resolver-reference` and `unused-resolver`.

---

## Implementation Details

### Path Resolution

All filesystem providers use `provider.ResolvePath(ctx, path)` to resolve paths:

```
IF path is absolute -> return filepath.Clean(path)
ELSE IF (execution mode == action) AND (output-dir is set) AND (path is relative)
    -> return filepath.Join(outputDir, path)
ELSE
    -> return filepath.Abs(path)  // CWD-based
```

This means:
- Absolute paths always resolve to themselves (no rewriting)
- Relative paths in action mode resolve against `--output-dir`
- Relative paths in resolver mode always resolve against CWD
- When `--output-dir` is not set, everything resolves against CWD

### Affected Providers

| Provider | Operations Affected |
|----------|-------------------|
| `file` | read, write, exists, delete, write-tree |
| `directory` | list, mkdir, rmdir, copy |
| `exec` | workingDir defaults to output-dir in action mode |
| `hcl` | parse, format, validate, list |

### Composite Solution Provider

| Provider | Reason |
|----------|--------|
| `solution` | When parent sets an explicit `OutputDir` (flag, config, or parent `defaultOutputDir`), child inherits and is confined to it; when parent `OutputDir` is unset, child's `defaultOutputDir` applies relative to child working directory |

### Exec Provider Special Handling

The `exec` provider has special behavior for `workingDir`:

- **Empty `workingDir`** in action mode with `--output-dir` -> defaults to output-dir
- **Relative `workingDir`** in action mode with `--output-dir` -> resolved via `ResolvePath`
- **Absolute `workingDir`** -> no change (always honored as-is)

---

## Auto-Creation

When an effective output directory is set (`--output-dir`, `action.outputDir`, or `spec.workflow.defaultOutputDir`), shared domain helpers create the directory automatically with mode `0o750` (including nested parents) before action execution begins, and skip directory creation during `--dry-run`. If resolution, containment validation, or directory creation fails, execution is aborted with an error.

---

## Design Decisions

| Decision | Rationale |
|----------|-----------|
| Phase-based model | Resolvers always CWD, actions always output-dir. No read/write distinction needed. |
| Single `ResolvePath` helper | Checks execution mode + output-dir context. Same function used by all providers. |
| `__cwd` escape hatch | Injected as built-in variable in resolver and action expressions needing the caller's original CWD (captured before bundle extraction or `--output-dir` redirection). |
| Exec default workingDir | Empty workingDir in action mode defaults to output-dir. |
| Backward compatible | No `--output-dir` -> all paths resolve via CWD, exactly as before. |
| Catalog CWD | Catalog solutions inject the caller's CWD into the action context so relative paths resolve against the caller's directory, not the temporary bundle extraction directory. |
| Auto-create | `os.MkdirAll` before execution starts. Fail-fast on error. |

---

## Migration

Existing solutions require **no changes**. The `--output-dir` flag is opt-in:

- Without the flag -> identical behavior to before
- With the flag -> actions write to the specified directory

If an existing solution uses absolute paths in actions, those paths are unaffected by `--output-dir` (absolute paths are never rewritten).

---

## Examples

See the [output-dir example](https://github.com/oakwood-commons/scafctl/tree/main/examples/solutions/output-dir) for a complete working solution demonstrating the phase-based directory model.
