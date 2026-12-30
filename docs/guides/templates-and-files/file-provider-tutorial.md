---
title: "File Provider Tutorial"
weight: 30
aliases:
  - "/docs/tutorials/file-provider-tutorial/"
---

# File Provider Tutorial

This tutorial walks you through using the `file` provider to read, write, check existence, delete files, and write multiple files at once with `write-tree`. You'll learn how to use conflict strategies, backups, append with deduplication, and dry-run mode.

## Prerequisites

- scafctl installed and available in your PATH
- Basic familiarity with YAML syntax and solution files

## Table of Contents

1. [Reading Files](#reading-files)
2. [Writing Files](#writing-files)
3. [Checking File Existence](#checking-file-existence)
4. [Deleting Files](#deleting-files)
5. [Writing Multiple Files (write-tree)](#writing-multiple-files-write-tree)
6. [Conflict Strategies](#conflict-strategies)
7. [Append with Deduplication](#append-with-deduplication)
8. [Backups](#backups)
9. [Per-Entry Overrides in write-tree](#per-entry-overrides-in-write-tree)
10. [CLI Flags](#cli-flags)
11. [Dry-Run Mode](#dry-run-mode)
12. [Common Patterns](#common-patterns)

---

## Reading Files

> [!TIP]
> **Skip manual copy-pasting:** Materialize the ready-to-run lab files (`config.yaml`, `read-file.yaml`, `write-file.yaml`, and `write-tree.yaml`) plus an OS-native `README.md` into `./scafctl-tutorials/` with:
>
> ~~~shell
> scafctl run solution scafctl-tutorials track=providers/file-provider
> cd scafctl-tutorials/providers/file-provider
> ~~~

The `read` operation reads the contents of a file. Create a file called `read-file.yaml` (the lab folder includes `config.yaml` with `name: my-project` and `version: 1.0.0`):

<!-- tutorial-file: providers/file-provider/read-file.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: read-file-example
  version: 1.0.0

spec:
  resolvers:
    config:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: config.yaml
              parse: auto
```
<!-- /tutorial-file -->

Run it:

```shell
scafctl run resolver -f read-file.yaml -o json
```

Output:

```json
{
  "config": {
    "content": "name: my-project\nversion: 1.0.0\n",
    "object": {
      "name": "my-project",
      "version": "1.0.0"
    },
    "path": "/abs/path/to/config.yaml",
    "size": 32
  }
}
```

### Parsing Structured Content

By default `read` returns the file body as a raw string in `content`. To work with
the data as a structured object, set the `parse` input. The parsed value is
returned in an additional `object` field, so you do not need a separate CEL
`json.unmarshal` / `yaml.unmarshal` resolver.

Reach for `parse: auto` in most cases -- it picks the decoder from the file
extension (`.json`, `.yaml`, `.yml`), so you never hand-pick the format:

```yaml
spec:
  resolvers:
    config:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: config.yaml
              parse: auto   # decoder chosen from the .yaml extension
```

Output (raw `content` is still present alongside the parsed `object`):

```json
{
  "config": {
    "content": "name: my-project\nversion: 1.0.0\n",
    "object": { "name": "my-project", "version": "1.0.0" },
    "path": "/abs/path/to/config.yaml"
  }
}
```

Downstream resolvers then read fields directly, e.g. `_.config.object.version`.

#### Forcing a decoder

Use an explicit `parse: yaml` (or `parse: json`) when the extension cannot be
trusted -- for example a file with no data extension, or one named `.conf`,
`.txt`, or similar that actually holds YAML:

```yaml
spec:
  resolvers:
    settings:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: settings.conf   # holds YAML, but the extension won't reveal it
              parse: yaml
```

Accepted `parse` values:

| Value | Behavior |
|-------|----------|
| `json` | Parse content as JSON. |
| `yaml` | Parse content as YAML. |
| `auto` | Pick the decoder from the file extension (`.json`, `.yaml`, `.yml`); fall back to content sniffing (YAML then JSON) for other extensions. |
| (omitted) | Return raw string `content` only (default). |

Parsing fails loudly: malformed content returns an error rather than a silent
`nil`. `parse` is ignored when `encoding` is `binary`. Note that `json` decodes
numbers as floating point while `yaml` decodes integers as integers; in `auto`
mode the winning decoder (chosen by extension) determines the numeric type --
relevant for exact numeric comparisons in CEL.

---

## Writing Files

The `write` operation creates or updates a file. Create a file called `write-file.yaml` (using `defaultOutputDir: ./output` so files write cleanly into `./output` by default):

<!-- tutorial-file: providers/file-provider/write-file.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: write-file-example
  version: 1.0.0

spec:
  workflow:
    defaultOutputDir: ./output
    actions:
      createReadme:
        provider: file
        inputs:
          operation: write
          path: README.md
          content: |
            # My Project
            Generated by scafctl.
          createDirs: true
```
<!-- /tutorial-file -->

Run it (writing to `./output/README.md`, or pass `--output-dir ./demo` to target a custom directory):

```shell
scafctl run solution -f write-file.yaml
```

The output includes a `status` field showing what happened:

```json
{
  "success": true,
  "path": "/abs/path/to/output/README.md",
  "status": "created"
}
```

### Permissions

Control file permissions with the `permissions` field (octal string):

```yaml
inputs:
  operation: write
  path: deploy.sh
  content: "#!/bin/bash\necho 'deploying...'"
  permissions: "0755"
```

---

## Checking File Existence

The `exists` operation checks whether a file exists:

```yaml
spec:
  resolvers:
    has-config:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: exists
              path: .env
```

Output:

```json
{
  "has-config": {
    "exists": true,
    "path": "/abs/path/to/.env"
  }
}
```

---

## Deleting Files

The `delete` operation removes a file:

```yaml
workflow:
  actions:
    cleanup:
      provider: file
      inputs:
        operation: delete
        path: tmp/build.log
```

---

## Writing Multiple Files (write-tree)

The `write-tree` operation writes an array of file entries under a base path. This is the primary operation for scaffolding projects:

```yaml
workflow:
  actions:
    scaffold:
      provider: file
      inputs:
        operation: write-tree
        basePath: .
        entries:
          - path: src/main.go
            content: "package main\n\nfunc main() {}\n"
          - path: go.mod
            content: "module example.com/myapp\n\ngo 1.22\n"
          - path: README.md
            content: "# My App\n"
```

Output includes per-file status and summary counts:

```json
{
  "success": true,
  "operation": "write-tree",
  "basePath": "/abs/output",
  "filesWritten": 3,
  "paths": ["src/main.go", "go.mod", "README.md"],
  "filesStatus": [
    { "path": "src/main.go", "status": "created" },
    { "path": "go.mod", "status": "created" },
    { "path": "README.md", "status": "created" }
  ],
  "created": 3,
  "overwritten": 0,
  "skipped": 0,
  "unchanged": 0,
  "appended": 0
}
```

> [!NOTE]
> **Note:** `filesWritten` counts files actually written to disk (`created + overwritten + appended`), not the total number of entries.

---

## Conflict Strategies

The `onConflict` input controls what happens when a target file already exists. Five strategies are available:

| Strategy | Behavior | Use Case |
|----------|----------|----------|
| `skip-unchanged` | SHA256 compare; skip if identical, overwrite if different | **Default.** Idempotent re-generation |
| `overwrite` | Always replace the file | Forced regeneration, CI pipelines |
| `skip` | Never write if file exists | One-time scaffolding (initial setup) |
| `error` | Return an error if file exists | Strict safety |
| `append` | Append content to end of file; create if missing | Log files, `.gitignore` management |

When the file does **not** exist, all strategies create it.

### Example: Skip Unchanged (default)

```yaml
workflow:
  actions:
    generate:
      provider: file
      inputs:
        operation: write
        path: config.yaml
        content: "name: my-project\nversion: 1.0.0\n"
        # onConflict defaults to skip-unchanged
```

Running this twice:
- First run: `status: "created"`
- Second run (same content): `status: "unchanged"` -- no disk write
- After editing content in YAML: `status: "overwritten"`

### Example: Error on Existing

```yaml
workflow:
  actions:
    safe-write:
      provider: file
      inputs:
        operation: write
        path: important.txt
        content: "do not overwrite"
        onConflict: error
```

If `important.txt` already exists, the action fails with: `file already exists: /abs/path/to/important.txt`

### Example: Overwrite

```yaml
workflow:
  actions:
    force-write:
      provider: file
      inputs:
        operation: write
        path: generated.go
        content: { rslvr: rendered-go }
        onConflict: overwrite
```

---

## Append with Deduplication

The `append` strategy concatenates content to an existing file. Combined with `dedupe: true`, it performs line-level deduplication -- only lines not already present in the file are appended.

### Raw Append

```yaml
workflow:
  actions:
    append-log:
      provider: file
      inputs:
        operation: write
        path: build.log
        content: "Build completed at 2026-03-16\n"
        onConflict: append
```

### Append with Dedupe (.gitignore pattern)

This is the recommended pattern for managing line-oriented config files like `.gitignore`:

```yaml
workflow:
  actions:
    update-gitignore:
      provider: file
      inputs:
        operation: write
        path: .gitignore
        content: |
          dist/
          build/
          node_modules/
          .env
        onConflict: append
        dedupe: true
```

If `.gitignore` already contains `dist/` and `.env`, only `build/` and `node_modules/` are appended. If all lines are already present, the status is `unchanged`.

**Empty content** is a no-op -- the file is not modified and not created if missing. Status: `unchanged`.

> [!CAUTION]
> **Note:** `dedupe: true` is only valid with `onConflict: append`. Using it with any other strategy returns a validation error.

---

## Backups

Set `backup: true` to create a `.bak` copy of existing files before mutating them. Backups apply to:

- `overwrite` -- always backs up before replacing
- `skip-unchanged` -- backs up before overwriting when content differs
- `append` -- backs up before appending (not when unchanged)

```yaml
workflow:
  actions:
    safe-overwrite:
      provider: file
      inputs:
        operation: write
        path: config.yaml
        content: { rslvr: new-config }
        onConflict: overwrite
        backup: true
```

Output includes the backup path:

```json
{
  "success": true,
  "path": "/abs/output/config.yaml",
  "status": "overwritten",
  "backupPath": "/abs/output/config.yaml.bak"
}
```

Backups use numbered naming: `.bak`, `.bak.1`, `.bak.2`, etc. The cap is defined by `DefaultMaxBackups` in settings (default: 5). Exceeding the cap returns an error.

Backup copies preserve the original file's permissions.

---

## Per-Entry Overrides in write-tree

In `write-tree`, each entry can override the invocation-level `onConflict`, `backup`, and `dedupe` settings. See `write-tree.yaml` in the lab folder:

<!-- tutorial-file: providers/file-provider/write-tree.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: write-tree-example
  version: 1.0.0

spec:
  workflow:
    defaultOutputDir: ./output
    actions:
      writeProject:
        provider: file
        inputs:
          operation: write-tree
          basePath: .
          onConflict: skip-unchanged
          entries:
            - path: src/main.go
              content: "package main\n\nfunc main() {}\n"
            - path: .gitignore
              content: "dist/\nbuild/\n.env\n"
              onConflict: append
              dedupe: true
            - path: LICENSE
              content: "Apache-2.0\n"
              onConflict: skip
            - path: generated/config.json
              content: "{\n  \"version\": \"1.0.0\"\n}\n"
              onConflict: overwrite
              backup: true
```
<!-- /tutorial-file -->

Run it:

```shell
scafctl run solution -f write-tree.yaml
```

### Strategy Precedence

The conflict strategy resolves from most specific to least specific:

```
per-entry  >  per-invocation  >  CLI flag (--on-conflict)  >  default (skip-unchanged)
```

---

## CLI Flags

Two CLI flags control conflict behavior across an entire solution run:

### `--on-conflict`

Sets the default conflict strategy for all file provider actions:

```shell
# Error if any generated file already exists
scafctl run solution -f write-file.yaml --output-dir ./out --on-conflict error

# Force overwrite everything
scafctl run solution -f write-file.yaml --output-dir ./out --on-conflict overwrite

# Skip all existing files (one-time scaffolding)
scafctl run solution -f write-file.yaml --output-dir ./out --on-conflict skip
```

The `--on-conflict` flag is the **lowest-priority** override. Provider-level and entry-level `onConflict` settings always take precedence.

### `--backup`

Creates `.bak` backups for all mutating file operations:

```shell
scafctl run solution -f write-file.yaml --output-dir ./out --backup
```

Both flags work with `run solution` and `run provider`:

```shell
scafctl run provider file operation=write path=config.yaml content="new" --on-conflict overwrite --backup
```

---

## Dry-Run Mode

Use `--dry-run` to see what would happen without writing any files:

```shell
scafctl run solution -f write-tree.yaml --output-dir ./out --dry-run -o json
```

Dry-run output includes planned statuses:

```json
{
  "_dryRun": true,
  "_plannedStatus": "overwritten",
  "_strategy": "skip-unchanged",
  "path": "/abs/output/config.yaml"
}
```

For `write-tree`, each entry reports its planned status based on the current filesystem state and effective strategy. The `skip-unchanged` strategy performs a full SHA256 comparison during dry-run to give accurate predictions.

---

## Common Patterns

### Idempotent Project Generation

Run a solution repeatedly during development -- unchanged files are skipped, modified templates are overwritten:

```yaml
workflow:
  actions:
    generate:
      provider: file
      inputs:
        operation: write-tree
        basePath: .
        entries: { rslvr: rendered-templates }
        # Default skip-unchanged: safe to re-run
```

### CI Pipeline with Force Overwrite and Backup

```yaml
workflow:
  actions:
    ci-generate:
      provider: file
      inputs:
        operation: write-tree
        basePath: ./generated
        entries: { rslvr: rendered }
        onConflict: overwrite
        backup: true
```

Or via CLI flags (using `write-file.yaml`, which leaves `onConflict` unset so CLI flags take effect):

```shell
scafctl run solution -f write-file.yaml --output-dir ./generated --on-conflict overwrite --backup
```

### One-Time Scaffolding (Never Overwrite)

Initial project setup that respects user edits:

```yaml
workflow:
  actions:
    scaffold:
      provider: file
      inputs:
        operation: write-tree
        basePath: .
        entries: { rslvr: scaffold-files }
        onConflict: skip
```

### Mixed Config File Management

Combine strategies for different file types in one action:

```yaml
workflow:
  actions:
    setup-project:
      provider: file
      inputs:
        operation: write-tree
        basePath: .
        entries:
          - path: src/main.go
            content: { rslvr: main-go }
            # Default: skip-unchanged

          - path: .gitignore
            content: "dist/\nbuild/\n.env\n"
            onConflict: append
            dedupe: true

          - path: .editorconfig
            content: { rslvr: editorconfig }
            onConflict: skip
            # Keep user's editorconfig if they have one

          - path: Makefile
            content: { rslvr: makefile }
            onConflict: overwrite
            backup: true
            # Always update Makefile but keep backup
```

### Strict Safety Check

Fail the solution if any output file would be overwritten:

```shell
scafctl run solution -f write-file.yaml --output-dir ./out --on-conflict error
```

For `write-tree`, the `error` strategy collects all conflicts and reports them in a single error. Use `failFast: true` to stop at the first conflict:

```yaml
inputs:
  operation: write-tree
  basePath: .
  entries: { rslvr: files }
  onConflict: error
  failFast: true
```

---

## Next Steps

- [Directory Provider Tutorial](directory-provider-tutorial.md) -- List, create, copy, and remove directories
- [Reference-Data Lookups](../authoring/reference-data-lookups.md) -- Read a dataset file and query it with CEL
- [Dry-Run Tutorial](../authoring/dryrun-tutorial.md) -- Preview solution changes without side effects
- [Provider Reference](../../reference/provider-reference.md) -- Complete file provider input/output schema
- [File Conflict Strategies Design](../../contributing/design/file-conflict-strategies.md) -- Detailed design rationale
