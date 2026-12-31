---
title: "Provider Reference"
weight: 25
aliases:
  - "/docs/tutorials/provider-reference/"
---

# Provider Reference

This guide covers detailed usage patterns and examples for the **4 official plugin providers** plus narrative patterns (`http` pagination/polling, `go-template` directory fan-out and ignored blocks, `parameter` read modes, and `forEach`) for the **20 built-in providers**.

> [!TIP]
> **Auto-Generated Schemas:** Full input/output schemas, defaults, constraints, and CLI flags for all 20 compiled-in providers -- plus the official plugin provider and auth handler catalog manifests -- live in [Built-In Provider & Official Catalog Reference](builtin-providers-reference.md).

## Overview

Providers are execution primitives used by resolvers and actions. Each provider declares **capabilities** that determine where it can be used:

| Capability | Used In | Description |
|------------|---------|-------------|
| `from` | Resolver `resolve.with` | Fetch or generate data |
| `transform` | Resolver `transform.with` | Transform data |
| `validation` | Resolver `validate.with` | Validate data |
| `action` | Action `provider` | Perform side effects |
| `authentication` | HTTP auth | Provide authentication |

## Built-in vs Official Plugin Providers

`scafctl` providers are split into two categories:

| Category | Description |
|----------|-------------|
| **Built-in (20)** | Compiled into the `scafctl` binary (`cel`, `debug`, `directory`, `env`, `exec`, `file`, `git`, `go-template`, `http`, `identity`, `message`, `metadata`, `oci`, `parameter`, `secret`, `sleep`, `solution`, `state`, `static`, `validation`). Always available offline with zero plugins. |
| **Official plugin (4)** | Distributed as external plugin binaries via `ghcr.io/oakwood-commons/providers/<name>` (`cosign`, `github`, `hcl`, `kubeconfig`). Resolved implicitly from the `official` catalog; declare in `bundle.plugins` to pin versions or satisfy `--strict`. |

Built-in providers are always available. Official plugin providers are external binaries fetched on first use: a solution that references one without a `bundle.plugins` entry resolves it from the `official` catalog at its default version. The `scafctl run provider <name>` command also fetches an official provider on demand. See [Plugin Auto-Fetching](../guides/packaging/plugin-auto-fetch-tutorial.md) for details and [Plugin Lock Modes](../guides/packaging/lock-modes-tutorial.md) for version pinning.

## Capabilities Matrix

| Provider | Type | from | transform | validation | action |
|----------|------|:----:|:---------:|:----------:|:------:|
| [cel](#cel) | built-in | -- | Yes | -- | Yes |
| [cosign](#cosign) | official | -- | -- | -- | Yes |
| [debug](#debug) | built-in | Yes | Yes | Yes | Yes |
| [directory](#directory) | built-in | Yes | -- | -- | Yes |
| [env](#env) | built-in | Yes | -- | -- | -- |
| [exec](#exec) | built-in | Yes | Yes | -- | Yes |
| [file](#file) | built-in | Yes | Yes | -- | Yes |
| [git](#git) | built-in | Yes | -- | -- | Yes |
| [github](#github) | official | Yes | Yes | Yes | Yes\* |
| [go-template](#go-template) | built-in | -- | Yes | -- | Yes |
| [hcl](#hcl) | official | Yes | Yes | -- | -- |
| [http](#http) | built-in | Yes | Yes | -- | Yes |
| [identity](#identity) | built-in | Yes | -- | -- | -- |
| [kubeconfig](#kubeconfig) | official | -- | -- | -- | --\* |
| [message](#message) | built-in | -- | -- | -- | Yes |
| [metadata](#metadata) | built-in | Yes | -- | -- | -- |
| [oci](#oci) | built-in | Yes | -- | -- | Yes |
| [parameter](#parameter) | built-in | Yes | -- | -- | -- |
| [secret](#secret) | built-in | Yes | -- | -- | -- |
| [sleep](#sleep) | built-in | Yes | Yes | Yes | Yes |
| [solution](#solution) | built-in | Yes | -- | -- | Yes |
| [state](#state) | built-in | Yes | -- | -- | -- |
| [static](#static) | built-in | Yes | Yes | -- | Yes |
| [validation](#validation) | built-in | -- | Yes | Yes | -- |

\* `github` also declares the `state` capability; `kubeconfig` declares its own dedicated `kubeconfig` capability (invoked via `scafctl kube`, not from `resolve.with` or `workflow.actions`).

---

## cel

Transform and evaluate data using CEL (Common Expression Language) expressions (`transform`, `action`).

See [Built-In Provider Reference -- `cel`](builtin-providers-reference.md#cel) for the full input/output schema, CLI usage, and examples, and [CEL Functions & Context Variables Reference](cel-reference.md) for all functions.

---

## cosign

Sign OCI artifacts by digest (`v0.1.0+`) and sign or verify detached blobs *(unreleased on `main`, post-`v0.1.0`)* in-process using embedded Sigstore/Cosign libraries, without requiring an external `cosign` binary or container runtime.

### Capabilities

`action`

### Operations

> [!NOTE]
> **Published release scope (`v0.1.0`):** The latest published catalog release (`v0.1.0`) supports the `sign` operation with file, `env://`, and `k8s://` keys or keyless OIDC. The `sign-blob` and `verify-blob` operations, their blob-specific inputs/outputs/examples, and in-process KMS URI registration (`gcpkms://`, `awskms://`, `azurekms://`, `hashivault://`) marked *(unreleased)* below are implemented on `main` and require the next `cosign` plugin release (`> v0.1.0`).

| Operation | Description |
| ----------- | ------------- |
| `sign` | Sign a pushed OCI artifact by digest (resolving tag references to their digest first without mutating the subject manifest) and attach the signature to the registry as an OCI 1.1 referrer or legacy tag |
| `sign-blob` *(unreleased)* | Sign a local file (`path`) or inline `content` and emit a detached base64 signature, optional certificate PEM, and optional `legacy` or `sigstore` bundle *(requires `> v0.1.0`)* |
| `verify-blob` *(unreleased)* | Verify a detached blob signature against a public key, certificate + pinned keyless identity/issuer, or bundle; returns an error on verification failure so workflow execution stops *(requires `> v0.1.0`)* |

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | Yes | Operation: `sign` (`v0.1.0+`), or `sign-blob` / `verify-blob` *(unreleased, requires `> v0.1.0`)* |
| `ref` | string | Conditional | Artifact reference to sign (`sign` operation; digest or tag reference) |
| `path` *(unreleased)* | string | Conditional | Local blob file path (`sign-blob` and `verify-blob`; mutually exclusive with `content`) |
| `content` *(unreleased)* | string | Conditional | Inline blob content (`sign-blob` and `verify-blob`; mutually exclusive with `path`) |
| `key` | string | No | Key reference for key-based signing (`sign`, or unreleased `sign-blob`/`verify-blob`): file path, `env://VAR`, `k8s://namespace/secret`, or KMS URI (`gcpkms://`, `awskms://`, `azurekms://`, `hashivault://`; *in-process KMS support is unreleased, requires `> v0.1.0`*). Omit for keyless signing |
| `keyless` | bool | No | Force keyless (OIDC) signing. Defaults to `true` when `key` is absent; cannot be combined with `key` |
| `oidc_handler` | string | No | Auth handler name to source an OIDC token from when no ambient OIDC provider (`SIGSTORE_ID_TOKEN`, GitHub Actions, SPIFFE) is available |
| `fulcio_url` | string | Conditional | Fulcio CA URL that issues ephemeral signing certificates (required for keyless signing, e.g. `https://fulcio.sigstore.dev`) |
| `rekor_url` | string | Conditional | Rekor transparency log endpoint (required when `tlog_upload` is enabled, including keyless signing unless `tlog_upload: false`; no default URL is hardcoded, e.g. `https://rekor.sigstore.dev`) |
| `tlog_upload` | bool | No | Upload signature entry to Rekor. Defaults to `true` for keyless, `true` for key-based when `rekor_url` is set, `false` otherwise |
| `referrers_mode` | string | No | Signature storage mode for `sign`: `oci-1-1` (default, OCI 1.1 referrer artifact) or `legacy` (`sha256-<digest>.sig` tag) |
| `annotations` | object or string | No | Signature payload annotations (`sign` operation; map or comma-separated `key=value` pairs) |
| `recursive` | bool | No | Sign child manifests of a multi-arch image index in addition to the index digest (`sign` operation) |
| `fulcio_insecure_skip_verify` | bool | No | Skip Fulcio client-side SCT verification for private Fulcio deployments |
| `retry` | bool, int, or object | No | Retry tuning for registry signature writes (`sign`): `true`, attempt count, or `{attempts, backoff, maxBackoff}` |
| `output_signature` *(unreleased)* | string | No | Output file path for the detached base64 signature (`sign-blob`) |
| `output_certificate` *(unreleased)* | string | No | Output file path for the Fulcio certificate PEM (`sign-blob`, keyless only) |
| `bundle` *(unreleased)* | string | No | Bundle file path written by `sign-blob` or read by `verify-blob` |
| `bundle_format` *(unreleased)* | string | No | Bundle format: `legacy` (default JSON) or `sigstore` (protobuf bundle; requires `trusted_root` on `verify-blob`) |
| `signature` *(unreleased)* | string | No | Inline base64 detached signature (`verify-blob`) |
| `signature_path` *(unreleased)* | string | No | Path to detached signature file (`verify-blob`) |
| `certificate` *(unreleased)* | string | No | PEM certificate file to verify a keyless signature against (`verify-blob`) |
| `certificate_identity` *(unreleased)* | string | Conditional | Expected SAN identity in the signing certificate (`verify-blob` keyless; or use `certificate_identity_regexp`) |
| `certificate_identity_regexp` *(unreleased)* | string | Conditional | Go regular expression matching the certificate identity (`verify-blob` keyless) |
| `certificate_oidc_issuer` *(unreleased)* | string | Conditional | Expected OIDC issuer in the signing certificate (`verify-blob` keyless; or use `certificate_oidc_issuer_regexp`) |
| `certificate_oidc_issuer_regexp` *(unreleased)* | string | Conditional | Go regular expression matching the OIDC issuer (`verify-blob` keyless) |
| `ca_roots` *(unreleased)* | string | No | PEM file of CA roots for private Fulcio verification (`verify-blob` legacy path) |
| `ca_intermediates` *(unreleased)* | string | No | PEM file of intermediate CA certificates (`verify-blob` legacy path) |
| `certificate_chain` *(unreleased)* | string | No | PEM certificate chain file (`verify-blob` legacy path) |
| `trusted_root` *(unreleased)* | string | Conditional | Path to Sigstore `trusted_root.json` (required with `bundle_format: sigstore` on `verify-blob`) |
| `ignore_tlog` *(unreleased)* | bool | No | Skip Rekor transparency log verification (`verify-blob`, e.g. for key-based signatures created without `tlog_upload`) |

### Output

| Field | Type | Description |
| ------- | ------ | ------------- |
| `success` | bool | Whether the operation succeeded |
| `ref` | string | Signed artifact reference (`sign`) |
| `digest` | string | Signed subject manifest digest (`sign`) or blob digest (`sign-blob`, *unreleased*), formatted as `sha256:...` |
| `mediaType` | string | Subject manifest media type (`sign`) |
| `signature_digest` | string | Digest of the signature referrer manifest or signature tag image (`sign`) |
| `signed_digests` | array | All digests signed, including child manifests when `recursive: true` (`sign`) |
| `referrers_mode` | string | Effective referrers storage mode (`oci-1-1` or `legacy`) |
| `tlog_index` | int | Rekor transparency log entry index (when uploaded) |
| `tlog_url` | string | Rekor transparency log entry URL (when uploaded) |
| `certificate` | string | Ephemeral Fulcio signing certificate PEM (keyless signing) |
| `error` | string | Error message on failure |
| `verified` *(unreleased)* | bool | `true` when blob verification succeeded (`verify-blob`) |
| `bundle_verified` *(unreleased)* | bool | Whether bundle/Rekor verification was performed (`verify-blob`) |
| `path` *(unreleased)* | string | Signed blob file path (`sign-blob`) |
| `signature` *(unreleased)* | string | Detached base64 signature (`sign-blob`) |
| `signature_path` *(unreleased)* | string | File path written for `output_signature` (`sign-blob`) |
| `certificate_path` *(unreleased)* | string | File path written for `output_certificate` (`sign-blob`) |
| `bundle_path` *(unreleased)* | string | File path written for `bundle` (`sign-blob`) |
| `bundle_format` *(unreleased)* | string | Bundle format written (`legacy` or `sigstore`) |

### Examples

```yaml
# Sign a pushed OCI image using a key from an environment variable
workflow:
  actions:
    sign-image:
      provider: cosign
      inputs:
        operation: sign
        ref: ghcr.io/myorg/myapp:v1.0.0
        key: env://COSIGN_SIGNING_KEY
        annotations:
          org.opencontainers.image.source: https://github.com/myorg/myapp

# Keyless OCI signing in CI with Sigstore Fulcio + Rekor
workflow:
  actions:
    sign-keyless:
      provider: cosign
      inputs:
        operation: sign
        ref: ghcr.io/myorg/myapp@sha256:abc123...
        fulcio_url: https://fulcio.sigstore.dev
        rekor_url: https://rekor.sigstore.dev

# Unreleased (requires cosign plugin > v0.1.0): sign a release checksums file
# and verify the detached signature
workflow:
  actions:
    sign-checksums:
      provider: cosign
      inputs:
        operation: sign-blob
        path: ./dist/SHA256SUMS
        key: ./cosign.key
        output_signature: ./dist/SHA256SUMS.sig
    verify-checksums:
      dependsOn: [sign-checksums]
      provider: cosign
      inputs:
        operation: verify-blob
        path: ./dist/SHA256SUMS
        key: ./cosign.pub
        signature_path: ./dist/SHA256SUMS.sig
        ignore_tlog: true
```

---

## debug

Debugging provider for inspecting resolver data during workflow execution (`from`, `transform`, `validation`, `action`).

See [Built-In Provider Reference -- `debug`](builtin-providers-reference.md#debug) for full inputs, output schemas, and examples.

---

## directory

Directory operations: listing contents with filtering, creating, removing, and copying directories.

### Capabilities

`from`, `action`

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | Yes | Operation: `list`, `mkdir`, `rmdir`, `copy` |
| `path` | string | Yes | Target directory path (absolute or relative) |
| `recursive` | bool | No | Enable recursive directory traversal (default: `false`) |
| `maxDepth` | int | No | Maximum recursion depth, 1--50 (default: `10`) |
| `includeContent` | bool | No | Read and include file contents in output (default: `false`) |
| `maxFileSize` | int | No | Maximum file size in bytes for content reading (default: `1048576`) |
| `filterGlob` | string | No | Glob pattern to filter entries (e.g., `*.go`). Mutually exclusive with `filterRegex` |
| `filterRegex` | string | No | Regex to filter entry names. Mutually exclusive with `filterGlob` |
| `excludeHidden` | bool | No | Exclude hidden files/directories (names starting with `.`) |
| `checksum` | string | No | Compute checksum for files: `md5`, `sha256`, `sha512` (requires `includeContent`) |
| `createDirs` | bool | No | Create parent directories for `mkdir` (like `mkdir -p`) |
| `destination` | string | No | Destination path for `copy` operation |
| `force` | bool | No | Force removal of non-empty directories for `rmdir` |

### Output (list)

| Field | Type | Description |
| ------- | ------ | ------------- |
| `entries` | array | List of directory entries |
| `entries[].path` | string | Relative path from the listed directory |
| `entries[].absolutePath` | string | Absolute filesystem path |
| `entries[].name` | string | File or directory name |
| `entries[].extension` | string | File extension including dot (e.g., `.go`) |
| `entries[].size` | int | Size in bytes |
| `entries[].isDir` | bool | Whether entry is a directory |
| `entries[].type` | string | Entry type: `file` or `dir` |
| `entries[].mode` | string | File permission mode (e.g., `0644`) |
| `entries[].modTime` | string | Last modification time (RFC3339) |
| `entries[].mimeType` | string | MIME type based on extension |
| `entries[].content` | string | File content (when `includeContent` is true) |
| `entries[].contentEncoding` | string | `text` or `base64` |
| `entries[].checksum` | string | File checksum (when `checksum` is specified) |
| `entries[].checksumAlgorithm` | string | Algorithm used |
| `totalCount` | int | Total number of entries |
| `dirCount` | int | Number of directories |
| `fileCount` | int | Number of files |
| `totalSize` | int | Total size of all files in bytes |
| `basePath` | string | Absolute path of the listed directory |

### Output (mkdir, rmdir, copy)

| Field | Type | Description |
| ------- | ------ | ------------- |
| `success` | bool | Whether the operation succeeded |
| `operation` | string | Operation that was performed |
| `path` | string | Absolute path of the target directory |

### Examples

```yaml
# List directory contents
resolve:
  with:
    - provider: directory
      inputs:
        operation: list
        path: ./src

# Recursively find all Go files
resolve:
  with:
    - provider: directory
      inputs:
        operation: list
        path: ./pkg
        recursive: true
        filterGlob: "*.go"
        excludeHidden: true

# List with file contents and checksums
resolve:
  with:
    - provider: directory
      inputs:
        operation: list
        path: ./config
        recursive: true
        includeContent: true
        filterGlob: "*.yaml"
        checksum: sha256
        maxFileSize: 524288

# Create nested directory structure
provider: directory
inputs:
  operation: mkdir
  path: ./output/reports/2026
  createDirs: true

# Force-remove a directory
provider: directory
inputs:
  operation: rmdir
  path: ./tmp/build-output
  force: true

# Copy a directory tree
provider: directory
inputs:
  operation: copy
  path: ./config
  destination: ./config-backup
```

### Security

The directory provider enforces several security measures:

- **Recursion depth limit**: The `maxDepth` input is clamped to 1--50 (default: 10). This prevents unbounded filesystem traversal that could cause resource exhaustion.
- **Symlink skipping**: Symbolic links are silently skipped during listing to prevent symlink escape attacks where a symlink points outside the intended directory tree.
- **File size limit**: When `includeContent` is enabled, `maxFileSize` (default: 1 MB) caps the content read per file to prevent memory exhaustion from large files.

---

## env

Read environment variables.

### Capabilities

`from`

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | Yes | Operation: `get`, `list` |
| `name` | string | No | Variable name (required for `get`) |
| `default` | string | No | Default value if variable not set |
| `prefix` | string | No | Filter variables by prefix (for `list`) |

### Output

| Field | Type | Description |
| ------- | ------ | ------------- |
| `value` | string | Variable value (for `get`) |
| `variables` | map | Key-value pairs (for `list`) |
| `found` | bool | Whether the variable exists |

### Examples

```yaml
# Get environment variable with default
resolve:
  with:
    - provider: env
      inputs:
        operation: get
        name: DATABASE_URL
        default: "postgres://localhost/dev"

# List all vars with prefix
resolve:
  with:
    - provider: env
      inputs:
        operation: list
        prefix: "APP_"
```

### Security

The env provider enforces several security measures:

- **Mandatory prefix for list**: The `list` operation **requires** a non-empty `prefix` input. Listing all environment variables without a scope would expose process secrets such as tokens, API keys, and database credentials.
- **No credential-bearing variables in output**: By forcing a prefix scope, the provider prevents accidental enumeration of variables like `AWS_SECRET_ACCESS_KEY`, `DATABASE_URL`, or `GITHUB_TOKEN` that happen to exist in the process environment.

---

## exec

Execute shell commands using an embedded cross-platform POSIX shell interpreter. Commands work identically on Linux, macOS, and Windows without requiring external shell binaries. Supports pipes, redirections, variable expansion, command substitution, and common coreutils on all platforms. Optionally use external shells (bash, pwsh, cmd) for platform-specific features.

> [!IMPORTANT]
> **Fallback provider (disabled by default on the API server):** Always prefer deterministic built-in and official providers (`http`, `git`, `github`, `directory`, `file`, `env`, `metadata`, `parameter`, `cel`, `validation`, `oci`, `cosign`) and native workflow control flow (`when`, `forEach`, `dependsOn`) first. Reserve `exec` for external CLI toolchains that have no dedicated provider (`go`, `npm`, `golangci-lint`, `goreleaser`, `terraform`). `scafctl validate` emits `prefer-provider-over-exec` warnings when `exec` is used as a stand-in for first-party providers.

### Capabilities

`from`, `transform`, `action`

### Inputs

| Field | Type | Required | Default | Description |
| ------- | ------ | :--------: | :-------: | ------------- |
| `command` | string | Yes | -- | Command to execute. Supports POSIX shell syntax including pipes, redirections, variable expansion, and command substitution by default |
| `args` | array | No | -- | Additional arguments appended to the command. Arguments are automatically shell-quoted for safety |
| `stdin` | string | No | -- | Standard input to provide to the command |
| `workingDir` | string | No | -- | Working directory for command execution |
| `env` | object | No | -- | Environment variables to set (key-value pairs). Merged with the parent process environment. `NO_COLOR=1` and `TERM=dumb` are injected automatically to prevent child processes from emitting ANSI escape codes in captured output (override by setting them explicitly) |
| `timeout` | int | No | -- | Timeout in seconds (0 or omit for no timeout, max 3600) |
| `shell` | string | No | `auto` | Shell interpreter to use: `auto` (embedded POSIX shell -- works on all platforms), `sh` (alias for auto), `bash` (external bash), `pwsh` (external PowerShell Core), `cmd` (external cmd.exe -- Windows only) |
| `raw` | bool | No | `false` | Return trimmed `stdout` string instead of the full result map (`from`/`transform` capabilities only; `action` always returns the full map). `exitCode` and `stderr` are preserved in output metadata for `failOnError` diagnostics |
| `passthrough` | bool | No | `false` | Stream `stdout`/`stderr` directly to the user's terminal in real time (`stderr` is also captured internally for `failOnError` error messages) |
| `echo` | bool | No | `false` | Print the resolved command to `stderr` before executing (useful for debugging dynamic commands built with `expr:`) |
| `failOnError` | bool | No | `true` (`action`), `false` (`from`/`transform`) | Return an error to the engine when the command exits with a non-zero exit code. Set `failOnError: true` on non-final `exec` sources in `resolve.with` fallback chains (checked by the `exec-source-without-fail-on-error` lint rule) |

### Output

| Field | Type | Description |
| ------- | ------ | ------------- |
| `stdout` | string | Standard output |
| `stderr` | string | Standard error |
| `exitCode` | int | Exit code |
| `success` | bool | Whether command succeeded (exit code 0) -- action capability only |
| `command` | string | The full command that was executed |
| `shell` | string | The shell interpreter that was used |

### Shell Modes

| Value | Description | Platform |
| ------- | ------------- | ---------- |
| `auto` | Embedded POSIX shell (default). Pure Go -- no external shell binary required. Supports pipes, redirections, variable expansion, command substitution, and Go-native coreutils on Windows. | All |
| `sh` | Alias for `auto` | All |
| `bash` | External bash binary from `$PATH`. Use for bash-specific features (globstar, arrays, etc.) | Linux, macOS |
| `pwsh` | External PowerShell Core from `$PATH`. Use for PowerShell cmdlets and Windows administration | All (where pwsh is installed) |
| `cmd` | External cmd.exe. Use for Windows batch commands | Windows |

### Examples

```yaml
# Simple command -- pipes and shell features work by default
provider: exec
inputs:
  command: "echo 'Hello, World!'"

# Command with arguments (automatically shell-quoted)
provider: exec
inputs:
  command: "echo"
  args: ["Hello", "World"]

# Shell pipeline -- works on all platforms
provider: exec
inputs:
  command: "echo 'hello world' | tr a-z A-Z"

# With environment variables and working directory
provider: exec
inputs:
  command: "./deploy.sh"
  workingDir: "/opt/app"
  env:
    ENVIRONMENT: production
  timeout: 300

# PowerShell command
provider: exec
inputs:
  command: "Get-ChildItem | Select-Object Name"
  shell: pwsh

# External bash for bash-specific features
provider: exec
inputs:
  command: "shopt -s globstar; echo **/*.go"
  shell: bash
```

### Security

The exec provider enforces several security measures:

- **Lint rule for deterministic provider replacements**: The `prefer-provider-over-exec` lint rule warns when a literal `command` invokes a standalone shell stand-in (`curl`, `wget`, `git rev-parse`/`status`/`branch`/`tag`/`clone`, `gh`, `mkdir`, `rm`, `cosign sign`/`sign-blob`/`verify-blob`, `crane`, `skopeo`) or OS-detection branching (`uname`, `go env GOHOSTOS`/`GOHOSTARCH`) covered by a deterministic provider or `when` condition. Suppress intentional uses with `# scafctl-lint-ignore: prefer-provider-over-exec`.
- **Lint rule for command injection**: The `exec-command-injection` lint rule emits a warning when the `command` input uses a dynamic expression (`expr`) or template (`tmpl`). Shell metacharacters in resolved values can escape the intended command and execute arbitrary code.
- **Shell-quoted arguments**: The `args` input automatically shell-quotes each argument before appending it to the command. Always pass dynamic/user-controlled data via `args` instead of interpolating it into the `command` string.

```yaml
# BAD -- dynamic value in command string risks injection
provider: exec
inputs:
  command:
    expr: "'echo ' + _.userInput"

# GOOD -- static command, dynamic value via args (shell-quoted)
provider: exec
inputs:
  command: echo
  args:
    - expr: "_.userInput"
```

---

## file

Filesystem operations (`read`, `write`, `merge`, `exists`, `delete`, `write-tree`) supporting `from`, `transform`, and `action`.

See [Built-In Provider Reference -- `file`](builtin-providers-reference.md#file) for full input/output schemas and examples, and the [File Provider Tutorial](../guides/templates-and-files/file-provider-tutorial.md) for a hands-on walkthrough.

### Security

The file provider enforces several security measures:

- **Output directory containment**: Mutating operations (`write`, `merge`, `write-tree`, and `delete`) enforce `--output-dir` containment in action mode so relative and anchored paths cannot escape the target directory.
- **Atomic file updates on merge**: The `merge` operation rejects symbolic links, enforces size and YAML alias-expansion bounds, writes to a temporary file in the target file's parent directory, and atomically renames it into place, skipping disk writes altogether when merged bytes already match existing content.
- **Path traversal protection**: The `write-tree` operation validates that every output file resolves to a path **inside** the declared `basePath`. Entries containing `..` segments that escape the base directory are rejected with an error.
- **outputPath traversal protection**: When `outputPath` is specified, the final templated path is also validated to remain within `basePath`. This prevents a crafted Go template from writing files outside the intended output directory.

---

## git

Performs Git version control operations on local and remote repositories using the local `git` executable (`from`, `action`).

See [Built-In Provider Reference -- `git`](builtin-providers-reference.md#git) for the full input/output schema, CLI usage, and examples. Mutating operations (`clone`, `pull`, `add`, `commit`, `push`, `checkout`) require `workflow.actions`; read-only operations (`status`, `log`, `remote`, `diff`, `merge-check`, and read-only `branch`/`tag` queries) work in both resolvers and actions.

### Examples

```yaml
# Inspect remote metadata or branch state in a resolver
spec:
  resolvers:
    repoBranch:
      resolve:
        with:
          - provider: git
            inputs:
              operation: branch
              path: .

  # Mutating operations run in workflow.actions
  workflow:
    actions:
      cloneRepo:
        provider: git
        inputs:
          operation: clone
          repository: https://github.com/org/repo.git
          path: ./repo
          depth: 1

      commitChanges:
        dependsOn: [cloneRepo]
        provider: git
        inputs:
          operation: commit
          path: ./repo
          message:
            expr: "'Release ' + _.version"

      pushChanges:
        dependsOn: [commitChanges]
        provider: git
        inputs:
          operation: push
          path: ./repo
          remote: origin
          branch: main
```

### Security

The `git` provider enforces several security measures:

- **Credential isolation**: Authentication credentials are passed via a temporary `.netrc` file with `0600` permissions instead of being embedded in command-line arguments.
- **Netrc injection prevention**: Username and password inputs reject whitespace and control characters (`<= 0x20` or `0x7f`).
- **Automatic cleanup**: Temporary credential and sandbox home directories are automatically removed after the git operation completes.
- **API server sandboxing**: In `runmode.API`, local paths are confined inside the staged workspace, repository metadata symlinks/alternates/config keys are checked, host environment variables are sanitized unless allowlisted, and `GIT_TERMINAL_PROMPT=0` prevents interactive hangs.

---

## github

Interact with GitHub via GraphQL (reads, issues, PRs, review threads, signed commits, branches, tags, repos, branch protection) and REST (releases, CI check runs, workflow runs, labels, milestones, reactions, collaborators, webhooks, Actions workflows, variables, environments, repo settings, topics, custom properties, security settings). Uses the configured GitHub auth handler automatically. Commit operations use `createCommitOnBranch` for GPG-signed multi-file atomic commits. Includes a generic `api_call` operation for arbitrary GitHub REST endpoints.

> For arbitrary GitHub REST endpoints not covered by a named operation, use the built-in `api_call` operation instead of falling back to the `http` provider.

### Capabilities

`from`, `transform`, `action`

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | Yes | API operation (see operations table below) |
| `owner` | string | Conditional | Repository owner (user or organization). Required for all operations except `create_repo` (defaults to authenticated user). |
| `repo` | string | Yes | Repository name. Required for all operations. |
| `api_base` | string | No | GitHub API base URL (default: `https://api.github.com`). Set for GitHub Enterprise. |
| `path` | string | No | File path within the repository (for `get_file`) |
| `ref` | string | No | Git reference (branch, tag, or commit SHA). Defaults to repo's default branch |
| `number` | int | No | Issue or pull request number |
| `state` | string | No | Filter by state: `open`, `closed`, `all`, `merged` (default: `open`) |
| `per_page` | int | No | Results per page, 1--100 (default: 30) |
| `title` | string | No | Title for issue or pull request create/update |
| `body` | string | No | Body text for issue, pull request, release, or comment |
| `labels` | array | No | Labels to apply (names for issues) |
| `assignees` | array | No | Assignee login usernames |
| `head` | string | No | Head branch for creating a pull request |
| `base` | string | No | Base branch for creating a pull request |
| `draft` | bool | No | Create PR as draft |
| `merge_method` | string | No | Merge method: `MERGE`, `SQUASH`, `REBASE` (default: `MERGE`) |
| `branch` | string | No | Branch name for commit/branch/tag operations |
| `message` | string | No | Commit message headline |
| `expected_head_oid` | string | No | Expected HEAD OID (40-char SHA) for optimistic locking in `create_commit` |
| `additions` | array | No | Files to add/update: `[{path, content}]` |
| `deletions` | array | No | Files to delete: `[{path}]` |
| `oid` | string | No | Git object ID (SHA) for branch/tag creation |
| `tag` | string | No | Tag name for tag operations |
| `tag_name` | string | No | Tag name for release |
| `name` | string | No | Release name/title |
| `release_id` | int | No | Release ID for update/delete |
| `prerelease` | bool | No | Whether release is a prerelease |
| `target_commitish` | string | No | Branch/SHA target for release tag |
| `visibility` | string | No | Repository visibility for `create_repo`: `public` or `private` (default: `public`) |
| `auto_init` | bool | No | Initialize repo with a README (uses REST Contents API) |
| `ruleset_name` | string | No | Name for the repository ruleset |
| `target` | string | No | Ruleset target type: `branch` or `tag` (default: `branch`) |
| `enforcement` | string | No | Ruleset enforcement level: `active`, `disabled`, `evaluate` (default: `active`) |
| `include_refs` | array | No | Ref patterns to include (e.g. `refs/heads/main`, `refs/tags/v*`) |
| `exclude_refs` | array | No | Ref patterns to exclude |
| `required_status_checks_contexts` | array | No | Required status check context names |
| `required_approving_review_count` | int | No | Minimum approving reviews required (0--10) |
| `required_linear_history` | bool | No | Require linear commit history |
| `allow_force_pushes` | bool | No | Allow force pushes to matching refs |
| `allow_deletions` | bool | No | Allow deletion of matching refs |
| `requires_commit_signatures` | bool | No | Require signed commits |
| `commit_sha` | string | No | Commit SHA for `list_commit_pulls` (alias: `sha`) |
| `endpoint` | string | No | Relative API path for `api_call` (e.g. `/repos/{owner}/{repo}/labels`). Must start with `/` |
| `method` | string | No | HTTP method for `api_call`: `GET`, `POST`, `PUT`, `PATCH`, `DELETE` (default: `GET`) |
| `request_body` | object | No | Request body for `api_call` (used with POST/PUT/PATCH) |
| `query_params` | object | No | Query string parameters for `api_call` (e.g. `{per_page: 100}`) |
| `state_reason` | string | No | Reason for closing an issue: `completed`, `not_planned`, `reopened` |
| `thread_id` | string | No | Review thread node ID for `reply_to_review_thread` and `resolve_review_thread` |
| `run_id` | int | No | Workflow run ID for `get_workflow_run`, `cancel_workflow_run`, `rerun_workflow` |
| `commit_title` | string | No | Commit title for `merge_pull_request` |
| `commit_message` | string | No | Commit message body for `merge_pull_request` |
| `message_body` | string | No | Extended commit message body for `create_commit` |
| `description` | string | No | Description for repo, label, milestone, or environment |
| `label_name` | string | No | Label name for label CRUD operations |
| `new_label_name` | string | No | New label name when renaming (`update_label`) |
| `color` | string | No | Hex color code for labels, without `#` (e.g. `00ff00`) |
| `label_description` | string | No | Description for a label |
| `milestone_number` | int | No | Milestone number for update/delete operations |
| `due_on` | string | No | Due date for milestone (ISO 8601: `YYYY-MM-DDTHH:MM:SSZ`) |
| `reaction_content` | string | No | Reaction emoji: `+1`, `-1`, `laugh`, `confused`, `heart`, `hooray`, `rocket`, `eyes` |
| `reaction_subject` | string | No | Subject type for reaction: `issue`, `pull_request`, `issue_comment` (default: `issue`) |
| `reaction_id` | int | No | Reaction ID for `delete_reaction` |
| `comment_id` | int | No | Comment ID for reaction/comment operations |
| `username` | string | No | GitHub username for collaborator operations |
| `permission` | string | No | Permission level: `pull`, `triage`, `push`, `maintain`, `admin` |
| `webhook_url` | string | No | Payload URL for the webhook |
| `webhook_events` | array | No | Events that trigger the webhook (e.g. `["push", "pull_request"]`) |
| `webhook_content_type` | string | No | Content type for webhook payloads: `json` or `form` (default: `json`) |
| `webhook_secret` | string | No | Secret for webhook signature verification (sensitive) |
| `webhook_active` | bool | No | Whether the webhook is active |
| `hook_id` | int | No | Webhook ID for update/delete operations |
| `workflow_id` | string | No | Workflow file name or numeric ID (e.g. `ci.yml`) |
| `workflow_inputs` | object | No | Input parameters for `dispatch_workflow` |
| `workflow_status` | string | No | Filter workflow runs by status (e.g. `completed`, `in_progress`, `queued`) |
| `variable_name` | string | No | Repository variable name |
| `variable_value` | string | No | Repository variable value |
| `environment_name` | string | No | Deployment environment name |
| `wait_timer` | int | No | Wait timer in minutes before deployments proceed (0--43200) |
| `reviewers` | array | No | Required reviewers for environment (objects with `type` and `id`) |
| `homepage` | string | No | Repository homepage URL (`update_repo`) |
| `default_branch` | string | No | Default branch name (`update_repo`) |
| `has_issues` | bool | No | Enable issues feature (`update_repo`) |
| `has_projects` | bool | No | Enable projects feature (`update_repo`) |
| `has_wiki` | bool | No | Enable wiki feature (`update_repo`) |
| `allow_squash_merge` | bool | No | Allow squash merging (`update_repo`) |
| `allow_merge_commit` | bool | No | Allow merge commits (`update_repo`) |
| `allow_rebase_merge` | bool | No | Allow rebase merging (`update_repo`) |
| `delete_branch_on_merge` | bool | No | Auto-delete head branches after merge (`update_repo`) |
| `archived` | bool | No | Archive the repository (`update_repo`) |
| `topics` | array | No | Repository topics/tags for `replace_topics` |
| `organization` | string | No | Organization to fork into (`fork_repo`) |
| `default_branch_only` | bool | No | Fork only the default branch (`fork_repo`) |
| `new_repo_name` | string | No | Name for new repository (`create_from_template`) |
| `new_owner` | string | No | Owner for new repository (`create_from_template`) |
| `include_all_branches` | bool | No | Include all branches when creating from template |
| `properties` | object | No | Custom properties to set (key-value map for `set_custom_properties`) |

### Operations

**Read operations** (capabilities: `from`, `transform`):

| Operation | Description |
| ----------- | ------------- |
| `get_repo` | Get repository metadata |
| `get_file` | Get file content (returned as plain text, not base64) |
| `list_releases` | List releases |
| `get_latest_release` | Get the latest release |
| `list_pull_requests` | List pull requests (filterable by state) |
| `get_pull_request` | Get a single pull request |
| `list_issues` | List issues (filterable by state) |
| `get_issue` | Get a single issue |
| `list_issue_comments` | List comments on an issue |
| `list_branches` | List branches |
| `get_branch` | Get a single branch |
| `list_tags` | List tags |
| `get_head_oid` | Get HEAD commit SHA for a branch |
| `list_pr_comments` | List comments on a pull request |
| `list_review_threads` | List review threads on a pull request |
| `list_check_runs` | List check runs for a ref (REST) |
| `get_workflow_run` | Get a workflow run by ID (REST) |
| `list_workflow_runs` | List workflow runs (REST, filterable by status) |
| `list_commit_pulls` | List pull requests associated with a commit SHA (REST) |
| `list_labels` | List repository labels (REST) |
| `list_milestones` | List milestones (REST) |
| `list_reactions` | List reactions on an issue, PR, or comment (REST) |
| `list_collaborators` | List repository collaborators (REST) |
| `list_webhooks` | List repository webhooks (REST) |
| `list_repo_variables` | List repository variables (REST) |
| `list_environments` | List deployment environments (REST) |
| `list_topics` | List repository topics (REST) |
| `list_custom_properties` | List custom properties (REST) |
| `api_call` | Generic REST API call to any GitHub endpoint (see below) |

**Write operations** (capability: `action` -- returns `success` boolean):

| Operation | API | Description |
| ----------- | ----- | ------------- |
| `create_issue` | GraphQL | Create a new issue |
| `update_issue` | GraphQL | Update an existing issue |
| `create_issue_comment` | GraphQL | Add a comment to an issue |
| `create_pull_request` | GraphQL | Open a new pull request |
| `update_pull_request` | GraphQL | Update a pull request |
| `merge_pull_request` | GraphQL | Merge a pull request |
| `close_pull_request` | GraphQL | Close a pull request |
| `create_commit` | GraphQL | Create a GPG-signed commit (multi-file, atomic) |
| `create_branch` | GraphQL | Create a branch |
| `delete_branch` | GraphQL | Delete a branch |
| `create_tag` | GraphQL | Create a lightweight tag |
| `delete_tag` | GraphQL | Delete a tag |
| `create_release` | REST | Create a release |
| `update_release` | REST | Update a release |
| `delete_release` | REST | Delete a release |
| `create_repo` | GraphQL | Create a repository (REST fallback for EMU) |
| `create_ruleset` | REST | Create a repository ruleset (branch or tag protection) |
| `enable_vulnerability_alerts` | REST | Enable Dependabot vulnerability alerts |
| `enable_automated_security_fixes` | REST | Enable Dependabot automated security fixes |
| `update_repo` | REST | Update repository settings |
| `reply_to_review_thread` | GraphQL | Reply to a review thread |
| `resolve_review_thread` | GraphQL | Resolve a review thread |
| `create_label` | REST | Create a repository label |
| `update_label` | REST | Update a label (name, color, description) |
| `delete_label` | REST | Delete a label |
| `add_labels_to_issue` | REST | Add labels to an issue |
| `remove_label_from_issue` | REST | Remove a label from an issue |
| `create_milestone` | REST | Create a milestone |
| `update_milestone` | REST | Update a milestone |
| `delete_milestone` | REST | Delete a milestone |
| `add_reaction` | REST | Add a reaction to an issue, PR, or comment |
| `delete_reaction` | REST | Remove a reaction |
| `add_collaborator` | REST | Add a repository collaborator |
| `remove_collaborator` | REST | Remove a repository collaborator |
| `create_webhook` | REST | Create a repository webhook |
| `update_webhook` | REST | Update a webhook |
| `delete_webhook` | REST | Delete a webhook |
| `dispatch_workflow` | REST | Trigger a workflow dispatch event |
| `cancel_workflow_run` | REST | Cancel a workflow run |
| `rerun_workflow` | REST | Re-run a workflow |
| `create_or_update_variable` | REST | Create or update a repository variable |
| `delete_variable` | REST | Delete a repository variable |
| `create_or_update_environment` | REST | Create or update a deployment environment |
| `delete_environment` | REST | Delete a deployment environment |
| `replace_topics` | REST | Replace all repository topics |
| `fork_repo` | REST | Fork a repository |
| `create_from_template` | REST | Create a repository from a template |
| `set_custom_properties` | REST | Set custom properties on a repository |

#### `api_call` operation

A generic escape hatch for any GitHub REST API endpoint not covered by a named operation.
Keeps auth handling, GHE hostname resolution, and API versioning consistent without
needing the `http` provider.

- `endpoint` is required and must be a relative path starting with `/`
- Path traversal (`..`) and query strings (`?`) in `endpoint` are rejected -- use `query_params` instead
- For `GET` requests, the output uses `readOutput` (same shape as other read operations)
- For mutating methods (`POST`/`PUT`/`PATCH`/`DELETE`), the output uses `actionOutput`
- `api_call` is intentionally excluded from the write-operation guard -- the user controls the HTTP method, so it cannot be classified at the provider level

### Output

**Read operations:**

| Field | Type | Description |
|-------|------|-------------|
| `result` | any | API response -- structure varies by operation |

**Write operations (action):**

| Field | Type | Description |
| ------- | ------ | ------------- |
| `success` | bool | Always `true` on success (failures return a Go error) |
| `operation` | string | The operation that was performed |
| `result` | any | API response data |

> Write operations return a Go error on failure, which stops dependent workflow actions and respects `continueOnError` handling.

> [!NOTE]
> The `create_commit` result includes `additions` and `deletions` as integer counts (e.g., `"additions": 3`), not nested objects.

### Examples

```yaml
# Get repository info
resolve:
  with:
    - provider: github
      inputs:
        operation: get_repo
        owner: octocat
        repo: hello-world

# Get file content from a specific branch (returns plain text)
transform:
  with:
    - provider: github
      inputs:
        operation: get_file
        owner: octocat
        repo: hello-world
        path: README.md
        ref: main

# Create a GPG-signed commit with multiple files
action:
  with:
    - provider: github
      inputs:
        operation: create_commit
        owner: my-org
        repo: my-repo
        branch: feature-branch
        message: "feat: add scaffolded files"
        expected_head_oid: abc123def456789012345678901234567890abcd
        additions:
          - path: src/main.go
            content: "package main\n\nfunc main() {}\n"
          - path: README.md
            content: "# My Project\n"

# Create an issue with labels
action:
  with:
    - provider: github
      inputs:
        operation: create_issue
        owner: my-org
        repo: my-repo
        title: "Bug: something is broken"
        body: "Steps to reproduce..."
        labels:
          - bug
          - priority/high

# Create a release (uses REST API)
action:
  with:
    - provider: github
      inputs:
        operation: create_release
        owner: my-org
        repo: my-repo
        tag_name: v1.0.0
        name: "Release 1.0.0"
        body: "First stable release"

# Create a repository with auto-init
action:
  with:
    - provider: github
      inputs:
        operation: create_repo
        owner: my-org
        repo: my-new-repo
        description: "A scaffolded project"
        visibility: private
        auto_init: true

# Create a branch protection ruleset
action:
  with:
    - provider: github
      inputs:
        operation: create_ruleset
        owner: my-org
        repo: my-repo
        ruleset_name: main branch protection
        target: branch
        enforcement: active
        include_refs:
          - refs/heads/main
        required_status_checks_contexts:
          - test
          - lint
        required_approving_review_count: 1
        required_linear_history: true
        requires_commit_signatures: true
        allow_force_pushes: false
        allow_deletions: false

# Enable Dependabot security features
action:
  with:
    - provider: github
      inputs:
        operation: enable_vulnerability_alerts
        owner: my-org
        repo: my-repo

# Update repository settings
action:
  with:
    - provider: github
      inputs:
        operation: update_repo
        owner: my-org
        repo: my-repo
        description: "Updated description"
        has_wiki: false
        delete_branch_on_merge: true

# Reply to a review thread
action:
  with:
    - provider: github
      inputs:
        operation: reply_to_review_thread
        owner: my-org
        repo: my-repo
        thread_id: "PRRT_abc123"
        body: "Fixed in the latest commit, thanks!"

# Create and manage labels
action:
  with:
    - provider: github
      inputs:
        operation: create_label
        owner: my-org
        repo: my-repo
        label_name: "priority/critical"
        color: "e11d48"
        label_description: "Critical priority issues"

# Add labels to an issue
action:
  with:
    - provider: github
      inputs:
        operation: add_labels_to_issue
        owner: my-org
        repo: my-repo
        number: 42
        labels:
          - bug
          - priority/critical

# Create a milestone
action:
  with:
    - provider: github
      inputs:
        operation: create_milestone
        owner: my-org
        repo: my-repo
        title: "v2.0.0"
        description: "Second major release"
        due_on: "2026-06-01T00:00:00Z"

# Add a reaction to an issue
action:
  with:
    - provider: github
      inputs:
        operation: add_reaction
        owner: my-org
        repo: my-repo
        number: 42
        reaction_content: "+1"

# Add a collaborator
action:
  with:
    - provider: github
      inputs:
        operation: add_collaborator
        owner: my-org
        repo: my-repo
        username: octocat
        permission: push

# Create a webhook
action:
  with:
    - provider: github
      inputs:
        operation: create_webhook
        owner: my-org
        repo: my-repo
        webhook_url: "https://example.com/webhook"
        webhook_events:
          - push
          - pull_request
        webhook_content_type: json

# Dispatch a workflow
action:
  with:
    - provider: github
      inputs:
        operation: dispatch_workflow
        owner: my-org
        repo: my-repo
        workflow_id: deploy.yml
        ref: main
        workflow_inputs:
          environment: production

# List workflow runs (read)
resolve:
  with:
    - provider: github
      inputs:
        operation: list_workflow_runs
        owner: my-org
        repo: my-repo
        workflow_id: ci.yml
        workflow_status: completed

# Create or update a repository variable
action:
  with:
    - provider: github
      inputs:
        operation: create_or_update_variable
        owner: my-org
        repo: my-repo
        variable_name: DEPLOY_ENV
        variable_value: production

# Create a deployment environment with reviewers
action:
  with:
    - provider: github
      inputs:
        operation: create_or_update_environment
        owner: my-org
        repo: my-repo
        environment_name: production
        wait_timer: 30
        reviewers:
          - type: User
            id: 12345

# Replace repository topics
action:
  with:
    - provider: github
      inputs:
        operation: replace_topics
        owner: my-org
        repo: my-repo
        topics:
          - go
          - cli
          - scaffolding

# Fork a repository
action:
  with:
    - provider: github
      inputs:
        operation: fork_repo
        owner: upstream-org
        repo: cool-project
        organization: my-org
        default_branch_only: true

# Create from template
action:
  with:
    - provider: github
      inputs:
        operation: create_from_template
        owner: template-org
        repo: go-template
        new_owner: my-org
        new_repo_name: my-new-service
        description: "Service from template"
        include_all_branches: false

# List check runs for a ref (read)
resolve:
  with:
    - provider: github
      inputs:
        operation: list_check_runs
        owner: my-org
        repo: my-repo
        ref: main

# List pull requests associated with a commit
resolve:
  with:
    - provider: github
      inputs:
        operation: list_commit_pulls
        owner: my-org
        repo: my-repo
        commit_sha: abc123def456

# Generic REST API call (read)
resolve:
  with:
    - provider: github
      inputs:
        operation: api_call
        endpoint: /repos/my-org/my-repo/labels
        query_params:
          per_page: 100

# Generic REST API call (write)
action:
  with:
    - provider: github
      inputs:
        operation: api_call
        endpoint: /repos/my-org/my-repo/labels
        method: POST
        request_body:
          name: bug
          color: d73a4a
          description: "Something isn't working"
```

> [!TIP]
> For a complete end-to-end example of repo creation with rulesets and security settings,
> see the [plugin-template solution](https://github.com/oakwood-commons/scafctl-solution-plugin-template).

---

## go-template

Transform data using Go `text/template` syntax (`transform`, `action`), supporting single-template rendering (`render`) and batch directory rendering (`render-tree`).

See [Built-In Provider Reference -- `go-template`](builtin-providers-reference.md#go-template) for full input/output schemas and [Go Template Functions Reference](go-template-reference.md) for all custom and Sprig v3 helpers.

### Advanced `render-tree` Patterns

#### Per-entry data (fan-out)

Each entry may carry an optional `data` map that is shallow-merged over the
shared top-level `data` for that entry only. On key conflicts, per-entry values
win over shared `data`, iteration variables, and resolver context. This enables
fan-out -- one template rendered once per item, each with its own variables and
output path -- in a single resolver, without a separate `forEach` render step
or a manual index-zip:

```yaml
resolve:
  with:
    - provider: go-template
      inputs:
        operation: render-tree
        data:
          platformAppName: my-app        # shared default (merge base)
        entries:
          expr: |
            _.environments.map(env, {
              "path":    "envs/" + env.name + "/backend.tf",
              "content": _.backendTemplate.entries[0].content,
              "data":    {"environment": env}   # per-entry, wins over shared
            })
```

Entries without a `data` field render against the shared `data` alone, so
existing `render-tree` usage is unaffected. A non-map `data` value fails with a
clear error naming the entry index and path.

#### Tree fan-out (forEach + pathTemplate)

Per-entry `data` fans out a hand-built entry list. To fan out a whole template
*tree* -- rendering every entry once per item in a collection, the way a
Terraform module is instantiated once per `for_each` value -- use `forEach`
together with `pathTemplate`. This keeps the template set defined once (e.g.
from a `directory` provider) and routes each item's copy to a distinct output
subtree:

```yaml
resolve:
  with:
    - provider: go-template
      inputs:
        operation: render-tree
        entries:
          expr: '_.templateFiles.entries'   # the shared template tree
        data:
          platformAppName: my-app           # shared across every copy
        forEach:
          item: env                         # alias for the current item
          in:
            rslvr: environments             # array resolved by the spec layer
        pathTemplate: >-
          envs/{{ .env.name }}/{{ if .__fileDir }}{{ .__fileDir }}/{{ end }}{{ .__fileStem }}
```

Given N template entries and M items, the result is a single flat array of
N x M rendered entries -- ready to hand straight to the `file` provider's
`write-tree`. For each copy:

- The current item is bound under the `forEach.item` alias (here `env`) and
  also under the reserved `__item`; the zero-based position is bound under
  `forEach.index` (if set) and `__index`.
- Template data precedence is: per-entry `data` > fan-out aliases
  (`item`/`index`, `__item`/`__index`) > shared `data` > resolver context.
- `pathTemplate` is rendered per copy with access to the item alias, `__index`,
  the shared `data`, and the reserved `__file*` path parts (`__fileDir`,
  `__fileStem`, `__fileName`, `__fileExtension`, `__filePath`) drawn from the
  entry's original `path`. `__fileStem` drops the extension (e.g. a trailing
  `.tpl`), and `__fileDir` preserves the source subdirectory.

`forEach.in` is resolved by the spec layer before the provider runs, so it may
be a resolver reference (`{rslvr: ...}`) or CEL (`{expr: ...}`) that yields an
array. A non-array value, a missing `in`, or a missing `pathTemplate` fails with
a clear error. Rendered output paths must be unique across the fan-out -- a
duplicate path is a hard error (it would otherwise silently collapse two copies
into one). An empty collection simply produces no entries.

#### Verbatim passthrough (raw)

To copy whole files through a `render-tree` pass unchanged -- for example a
fixture that is entirely Go-template-like syntax, or a GitHub Actions workflow
full of `${{ ... }}` -- mark them raw instead of parsing them. Two mechanisms,
which can be combined:

- **`rawGlobs`** (provider-level): a list of doublestar glob patterns matched
  against each entry's full relative `path`. This is the ergonomic choice for
  entries produced dynamically by the `directory` provider, since you cannot
  annotate those entries individually. Mirrors Cookiecutter's
  `_copy_without_render`.
- **`raw`** (per-entry bool): set on a hand-constructed entry (e.g. a CEL
  `map`). Takes precedence over `rawGlobs`: `raw: true` forces verbatim even
  without a glob match; `raw: false` forces rendering even when a glob matches.

A raw entry's `content` is copied byte-for-byte: no template parsing, no
delimiter handling, no `ignoredBlocks` processing, and any per-entry `data` is
ignored (a warning is emitted if `data` was supplied). Entries without string
`content` are still skipped with a warning, exactly as for rendered entries.

```yaml
resolve:
  with:
    - provider: go-template
      inputs:
        operation: render-tree
        rawGlobs:
          - "**/*.raw"           # nested; use *.raw for top-level only
        entries:
          expr: '_.templateFiles.entries'
        data:
          rslvr: vars
```

Glob semantics follow doublestar: `*.tf` matches only a top-level `main.tf`,
while `**/*.tf` also matches `modules/net/main.tf`. Unlike Cookiecutter, entry
`path` values are already-resolved strings, so there is no path templating to
preserve or skip.

The `missing-template-dependency` lint rule honors literal `rawGlobs`: resolver
references inside raw-matched files are not flagged, since those files are never
parsed. (Per-entry `raw` flags come from runtime entries and cannot be resolved
statically, so lint filtering is glob-only.)

### Ignored Blocks

Use `ignoredBlocks` to bypass template rendering for specific sections. This is useful when templates contain syntax that conflicts with Go template delimiters (e.g., Terraform `${}`, Helm `{{ }}`, GitHub Actions `${{ }}`).

#### Start/End Mode (Multi-line)

Define `start` and `end` markers. All content between matched markers (inclusive) is preserved:

```yaml
transform:
  with:
    - provider: go-template
      inputs:
        name: terraform-config
        template: |
          resource "aws_instance" "main" {
            ami           = "{{ .ami }}"
            instance_type = "{{ .instanceType }}"
            /*scafctl:ignore:start*/
            tags = {
              Name = "${var.name}"
            }
            /*scafctl:ignore:end*/
          }
        ignoredBlocks:
          - start: "/*scafctl:ignore:start*/"
            end: "/*scafctl:ignore:end*/"
```

#### Line Mode (Single-line)

Define a `line` marker. Every line containing that substring is preserved literally:

```yaml
transform:
  with:
    - provider: go-template
      inputs:
        name: workflow-config
        template: |
          name: Deploy {{ .appName }}
          steps:
            - run: echo ${{ secrets.TOKEN }}  # scafctl:ignore
            - run: echo "deployed"
        ignoredBlocks:
          - line: "# scafctl:ignore"
```

> [!NOTE]
> **Note:** `line` and `start`/`end` are mutually exclusive within a single entry, but different entries can use different modes.

The content between `start` and `end` markers (including the markers themselves) passes through unchanged. For `line` mode, the entire line containing the marker is preserved.

### Examples

```yaml
# Render a single template
transform:
  with:
    - provider: go-template
      inputs:
        name: config
        template: |
          server:
            host: {{ .host }}
            port: {{ .port }}
            env: {{ .environment }}

# Batch-render a directory of templates (render-tree)
resolve:
  with:
    - provider: go-template
      inputs:
        operation: render-tree
        entries:
          expr: '_.templateFiles.entries'
        data:
          rslvr: vars
```

---

## hcl

Process HCL (HashiCorp Configuration Language) content. Supports four operations: `parse` (default) extracts structured block information; `format` canonically formats; `validate` checks syntax; `generate` produces HCL from structured input. Accepts single files, multiple paths, or a directory of `.tf` files.

### Capabilities

`from`, `transform`

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | No | `parse` (default), `format`, `validate`, or `generate` |
| `content` | string | No | Raw HCL content to process |
| `path` | string | No | Path to a single HCL file |
| `paths` | array | No | Array of HCL file paths (merged for parse; per-file for format/validate) |
| `dir` | string | No | Directory path -- all `.tf`/`.tf.json` files are processed |
| `blocks` | object | No | Structured block data for `generate` (same schema as parse output) |
| `output_format` | string | No | Generation output format: `hcl` (default) or `json` (Terraform JSON syntax `.tf.json`) |

**Source selection:** For `parse`/`format`/`validate`, provide exactly one of `content`, `path`, `paths`, or `dir` (mutually exclusive). For `generate`, use `blocks` and optionally `output_format`.

### Output -- `parse` (default)

| Field | Type | Description |
| ------- | ------ | ------------- |
| `variables` | array | Variable blocks (name, type, default, description, sensitive, validation) |
| `resources` | array | Resource blocks (type, name, attributes, sub-blocks) |
| `data` | array | Data source blocks (type, name, attributes, sub-blocks) |
| `modules` | array | Module blocks (name, source, version, attributes) |
| `outputs` | array | Output blocks (name, value, description, sensitive) |
| `locals` | map | Local values merged across all `locals` blocks |
| `providers` | array | Provider configuration blocks (name, alias, attributes) |
| `terraform` | object | Terraform block (required_version, required_providers, backend, cloud) |
| `moved` | array | Moved blocks (from, to) |
| `import` | array | Import blocks (to, id, provider) |
| `check` | array | Check blocks (name, data, assertions) |

When multiple files are parsed (`paths` or `dir`), results are merged: arrays are concatenated, `locals` and `terraform` maps are merged (last-file-wins for conflicting keys).

### Output -- `format`

| Field | Type | Description |
|-------|------|-------------|
| `formatted` | string | The canonically formatted HCL content (single file) |
| `changed` | bool | `true` if the formatter modified the content |

Multi-file format returns `{ files: [{filename, formatted, changed}, ...], changed: bool }`.

### Output -- `validate`

| Field | Type | Description |
| ------- | ------ | ------------- |
| `valid` | bool | `true` if no syntax errors were found |
| `error_count` | int | Number of error-level diagnostics |
| `diagnostics` | array | Diagnostic entries with severity, summary, detail, range |

Multi-file validate returns `{ valid: bool, error_count: int, files: [{filename, valid, error_count, diagnostics}, ...] }`.

### Output -- `generate`

| Field | Type | Description |
|-------|------|-------------|
| `hcl` | string | Generated HCL text (native HCL syntax or Terraform JSON depending on `output_format`) |

**Metadata** includes `output_format` (`hcl` or `json`) indicating which format was produced.

### Examples

```yaml
# Parse inline HCL content (operation defaults to "parse")
resolve:
  with:
    - provider: hcl
      inputs:
        content: |
          variable "region" {
            type    = string
            default = "us-east-1"
          }

# Parse an HCL file
resolve:
  with:
    - provider: hcl
      inputs:
        path: ./main.tf

# Parse all .tf files in a directory (results merged)
resolve:
  with:
    - provider: hcl
      inputs:
        dir: ./terraform

# Parse multiple specific files
resolve:
  with:
    - provider: hcl
      inputs:
        paths:
          - ./main.tf
          - ./variables.tf
          - ./outputs.tf

# Transform: parse HCL from another resolver's output
transform:
  with:
    - provider: hcl
      inputs:
        content: "{{ .resolvers.tfFile.content }}"

# Format inline HCL content
resolve:
  with:
    - provider: hcl
      inputs:
        operation: format
        content: |
          variable "region" {
          type=string
          default="us-east-1"
          }

# Format all files in a directory
resolve:
  with:
    - provider: hcl
      inputs:
        operation: format
        dir: ./terraform

# Validate HCL syntax
resolve:
  with:
    - provider: hcl
      inputs:
        operation: validate
        path: ./main.tf

# Generate HCL from structured data
resolve:
  with:
    - provider: hcl
      inputs:
        operation: generate
        blocks:
          variables:
            - name: region
              type: string
              default: us-east-1
              description: "AWS region"

# Generate Terraform JSON (.tf.json) from structured data
resolve:
  with:
    - provider: hcl
      inputs:
        operation: generate
        output_format: json
        blocks:
          variables:
            - name: region
              type: string
              default: us-east-1
          resources:
            - type: aws_instance
              name: web
              attributes:
                ami: ami-12345
                instance_type: t3.micro
```

---

## http

HTTP client for API calls (`from`, `transform`, `action`) with built-in pagination, polling, and SSRF protection.

See [Built-In Provider Reference -- `http`](builtin-providers-reference.md#http) for the full input/output schema and CLI usage.

### Request body

`body` accepts either a string or a structured value:

- **String** -- sent verbatim. You control the exact bytes and the `Content-Type` header.
- **Object or array** -- serialized to compact JSON. When you do not set a `Content-Type` header, the provider defaults it to `application/json`. An explicit `Content-Type` (matched case-insensitively) is always preserved.

Passing a structured body lets you build the payload directly from resolver values with a CEL expression, avoiding a separate serializer resolver:

```yaml
# Object body built from a CEL expression -- serialized to JSON automatically
provider: http
inputs:
  url: https://api.example.com/graphql
  method: POST
  body:
    expr: '{"query": _.graphQuery, "variables": {"id": _.recordId}}'
```

### Pagination

The `pagination` input enables automatic multi-page fetching. Five strategies are supported to cover different API pagination patterns.

#### Pagination Fields

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `strategy` | string | Yes | One of: `offset`, `pageNumber`, `cursor`, `linkHeader`, `custom` |
| `maxPages` | int | Yes | Safety limit for max pages to fetch (default: 100, max: 10000) |
| `collectPath` | string | No | CEL expression to extract items from each response (e.g., `body.items`) |
| `stopWhen` | string | No | CEL expression; if true, stop paginating (e.g., `size(body.items) == 0`) |

**CEL variables available** in `collectPath`, `stopWhen`, and strategy-specific expressions:

| Variable | Type | Description |
| ---------- | ------ | ------------- |
| `statusCode` | int | HTTP response status code |
| `body` | any | Parsed JSON response body |
| `rawBody` | string | Raw response body string |
| `headers` | object | Response headers |
| `page` | int | Current page number (1-based) |

#### Strategy: `offset`

Increments an offset query parameter each page.

| Field | Type | Default | Description |
| ------- | ------ | --------- | ------------- |
| `limit` | int | *(required)* | Page size |
| `offsetParam` | string | `offset` | Query parameter name for offset |
| `limitParam` | string | `limit` | Query parameter name for limit |

#### Strategy: `pageNumber`

Increments a page number query parameter each page.

| Field | Type | Default | Description |
| ------- | ------ | --------- | ------------- |
| `pageSize` | int | *(required)* | Page size |
| `pageParam` | string | `page` | Query parameter name for page number |
| `pageSizeParam` | string | `pageSize` | Query parameter name for page size |
| `startPage` | int | `1` | Starting page number |

#### Strategy: `cursor`

Extracts a cursor token or next URL from the response to fetch subsequent pages.

| Field | Type | Description |
| ------- | ------ | ------------- |
| `nextTokenPath` | string | CEL expression to extract cursor from response (e.g., `body.nextCursor`) |
| `nextTokenParam` | string | Query parameter to set with the cursor value (required with `nextTokenPath` unless `bodyTemplate` is set) |
| `nextURLPath` | string | CEL expression to extract the full next page URL (e.g., `body['@odata.nextLink']`). Alternative to `nextTokenPath`. |

Use `nextTokenPath` + `nextTokenParam` for APIs that return a token. Use `nextURLPath` for APIs that return a full URL (e.g., Microsoft Graph `@odata.nextLink`).

#### Strategy: `linkHeader`

Follows `rel="next"` links in the `Link` response header (RFC 8288). Used by GitHub, GitLab, and other REST APIs. No additional configuration needed.

#### Strategy: `custom`

Full control using CEL expressions.

| Field | Type | Description |
|-------|------|-------------|
| `nextURL` | string | CEL expression returning the full next page URL (empty string = stop) |
| `nextParams` | string | CEL expression returning a map of query params for the next request (empty map = stop) |

#### Body-Based Pagination (bodyTemplate)

For APIs that paginate via the request body (GraphQL, Elasticsearch), use `bodyTemplate` to generate the POST body for each page instead of modifying URL query parameters.

| Field | Type | Description |
|-------|------|-------------|
| `bodyTemplate` | string | CEL expression evaluated per-page to produce the request body. Overrides the top-level `body` field. The expression may return a string (sent as-is) or a map/list (automatically JSON-marshaled). If the expression evaluates to `null`, an empty body is sent. |

**CEL variables available** in `bodyTemplate`:

| Variable | Type | Description |
| ---------- | ------ | ------------- |
| `__page` | int | Current page number (starts at `startPage`, default 1) |
| `__pageSize` | int | Page size from `pageSize` (pageNumber/cursor/linkHeader/custom) or `limit` (offset) |
| `__offset` | int | Current offset (increments by `__pageSize` each page) |
| `__cursor` | string | Last cursor value from `nextTokenPath` (cursor strategy) |

When `bodyTemplate` is set, the URL remains unchanged across all pages --- pagination state is carried entirely in the request body.

```yaml
# GraphQL pagination with bodyTemplate
provider: http
inputs:
  url: https://api.example.com/graphql
  method: POST
  headers:
    Content-Type: application/json
  pagination:
    strategy: cursor
    maxPages: 10
    pageSize: 50
    nextTokenPath: "body.data.pageInfo.endCursor"
    bodyTemplate: |
      __cursor == "" ?
        '{"query":"{ items(first: ' + string(__pageSize) + ') { nodes { id } pageInfo { endCursor hasNextPage } } }"}'
      :
        '{"query":"{ items(first: ' + string(__pageSize) + ', after: \"' + __cursor + '\") { nodes { id } pageInfo { endCursor hasNextPage } } }"}'
    collectPath: "body.data.items.nodes"
    stopWhen: "body.data.items.pageInfo.hasNextPage == false"

# Elasticsearch scroll with bodyTemplate
provider: http
inputs:
  url: https://es.example.com/my-index/_search
  method: POST
  headers:
    Content-Type: application/json
  pagination:
    strategy: offset
    maxPages: 20
    limit: 100
    bodyTemplate: |
      '{"from": ' + string(__offset) + ', "size": ' + string(__pageSize) + ', "query": {"match_all": {}}}'
    collectPath: "body.hits.hits"
    stopWhen: "size(body.hits.hits) == 0"
```

### Polling

The `poll` input enables re-executing the request until a response condition is met. This is different from `retry` (which handles transient failures) -- polling re-executes on successful responses until the content matches expectations.

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `until` | string | Yes | CEL expression evaluated against the response. Polling stops when this returns `true`. Available variables: `body` (parsed if JSON), `statusCode`, `headers` |
| `failWhen` | string | No | CEL expression that triggers immediate failure (e.g., terminal error states) |
| `interval` | string | No | Duration between polls (default: `5s`). Format: `1s`, `30s`, `2m` |
| `maxAttempts` | int | No | Maximum number of poll attempts (default: 60) |

```yaml
# Wait for deployment to complete
resolve:
  with:
    - provider: http
      inputs:
        url: https://api.example.com/deployments/123/status
        method: GET
        auth: entra
        autoParseJson: true
        poll:
          until: 'body.status == "succeeded"'
          failWhen: 'body.status == "failed"'
          interval: 10s
          maxAttempts: 30
```

### Output

| Field | Type | Description |
| ------- | ------ | ------------- |
| `statusCode` | int | HTTP status code (last page when paginating) |
| `body` | any | Response body as string, or parsed JSON object when `autoParseJson: true`. When paginating with `collectPath`, contains JSON array of all collected items |
| `headers` | object | Response headers (last page when paginating) |
| `success` | bool | Whether request succeeded (action only) |
| `pages` | int | Number of pages fetched (only when paginating) |
| `totalItems` | int | Total items collected across all pages (only when paginating) |

#### Non-JSON and Empty Response Bodies

`body` is only parsed into a structured value when `autoParseJson` is enabled
**and** the response `Content-Type` is JSON **and** the body is non-empty.
Otherwise `body` is the **raw response string**, and an empty response yields an
empty string (`""`).

Some endpoints return a bare scalar as `text/plain` rather than JSON --- for
example, a Microsoft Graph `$count` endpoint returns a number like `42`, and may
return an empty body when there is nothing to count. Coercing such a `body`
directly to a number fails on the empty string, so guard it in CEL and supply a
default before converting:

```yaml
resolvers:
  user_count_raw:
    resolve:
      with:
        - provider: http
          inputs:
            url: https://graph.microsoft.com/v1.0/users/$count
            headers:
              ConsistencyLevel: eventual

  user_count:
    type: int
    dependsOn: [user_count_raw]
    resolve:
      with:
        - provider: cel
          inputs:
            # Treat an empty/whitespace body as 0, then convert to int.
            expression: int(_.user_count_raw.body.trim() == "" ? "0" : _.user_count_raw.body.trim())
```

This keeps the generic `http` provider free of endpoint-specific behavior while
making the numeric coercion explicit and safe at the solution level.

### Examples

```yaml
# GET request
resolve:
  with:
    - provider: http
      inputs:
        url: https://api.example.com/config
        headers:
          Accept: application/json

# POST with body
provider: http
inputs:
  url: https://api.example.com/deploy
  method: POST
  headers:
    Content-Type: application/json
  body:
    expr: 'toJson({"image": _.image, "env": _.environment})'
  timeout: 60

# With retry
provider: http
inputs:
  url: https://api.example.com/status
  retry:
    maxAttempts: 3
    backoff: exponential
    initialDelay: 1s

# Authenticated GitHub API request
resolve:
  with:
    - provider: http
      inputs:
        url: https://api.github.com/user/repos
        headers:
          Accept: application/json
        auth: github
        scope: repo

# Cursor pagination (token-based)
provider: http
inputs:
  url: https://api.example.com/items
  pagination:
    strategy: cursor
    maxPages: 10
    nextTokenPath: "body.nextCursor"
    nextTokenParam: "cursor"
    collectPath: "body.items"
    stopWhen: "body.nextCursor == null"

# Cursor pagination (OData / Microsoft Graph nextLink)
provider: http
inputs:
  url: https://graph.microsoft.com/v1.0/users?$top=100
  authProvider: entra
  scope: "https://graph.microsoft.com/.default"
  pagination:
    strategy: cursor
    maxPages: 50
    nextURLPath: "body['@odata.nextLink']"
    collectPath: "body.value"

# Link header pagination (GitHub-style)
provider: http
inputs:
  url: https://api.github.com/users/octocat/repos?per_page=30
  headers:
    Accept: application/vnd.github+json
  pagination:
    strategy: linkHeader
    maxPages: 5
    collectPath: "body"

# Offset pagination
provider: http
inputs:
  url: https://api.example.com/records
  pagination:
    strategy: offset
    maxPages: 20
    limit: 50
    collectPath: "body.records"
    stopWhen: "size(body.records) < 50"

# Page number pagination
provider: http
inputs:
  url: https://api.example.com/products
  pagination:
    strategy: pageNumber
    maxPages: 10
    pageSize: 25
    pageParam: "page"
    pageSizeParam: "per_page"
    collectPath: "body.products"
    stopWhen: "size(body.products) == 0"

# Custom pagination with CEL expressions
provider: http
inputs:
  url: https://api.example.com/search?q=test
  pagination:
    strategy: custom
    maxPages: 10
    nextURL: "has(body.links) && has(body.links.next) ? body.links.next : ''"
    collectPath: "body.results"
    stopWhen: "!has(body.links) || !has(body.links.next)"
```

### Security

The HTTP provider enforces several security measures:

- **SSRF protection**: Requests to private, loopback, and link-local addresses are blocked by default. The check runs at dial time against the resolved IP, so a hostname that resolves into private space is blocked too. To reach an on-premises endpoint, name its range in `httpClient.allowedPrivateCIDRs` (`httpClient.allowPrivateIPs: true` unblocks every private range at once and is the blunter option). Cloud metadata addresses such as `169.254.169.254` can never be exempted via direct policy settings. For ambient proxies (`HTTP_PROXY`/`HTTPS_PROXY`), unset `httpClient.trustedProxy` and `httpClient.trustProxyResolution` default to `true` in CLI mode (including local stdio MCP) so corporate/proxy-only workstations work out of the box, and default to `false` (fail closed) in API server (`serve`), remote HTTP/SSE MCP, and library modes. Explicit `true` or `false` values always override the mode default. When proxy routing is active, the metadata and private-IP guarantees for proxied requests depend on the proxy enforcing its own egress policy.
- **Response body size limit**: Each response is limited to `httpClient.maxResponseBodySize` (default: 100 MB). This prevents denial-of-service via unbounded responses from malicious or misconfigured servers. Applies to both direct requests and each page in paginated requests.
- **Redirect validation**: Every redirect hop is checked at dial time, so a redirect from a public URL into private space is refused. Redirects that leave the original origin (changing scheme, hostname, or port, such as subdomain hops or `https`-to-`http` downgrades) automatically strip any `Authorization` header. A maximum of 10 redirects is enforced.
- **Pagination origin validation**: Pagination next URLs must stay on the same origin (scheme, hostname, and port) as the original request and must not contain embedded userinfo, preventing open-redirect and credential-leakage attacks.
- **Token security**: Authentication tokens are injected via the `Authorization` header and are never logged. For handlers advertising `token_hostname`, the target origin (or explicit `hostname` input) is forwarded on both initial acquisition and transparent 401 refresh. Per-execution 401 refresh callbacks travel on the request context rather than on the pooled HTTP client, so credentials and request contexts never bleed across concurrent or subsequent calls.
- **Connection pooling isolation**: Underlying HTTP clients are pooled per `(app HTTP config, timeout, retry)` key, keeping keep-alive connections isolated across distinct `httpClient` SSRF and proxy policies and releasing idle sockets when the provider is closed on server shutdown.

```yaml
# Override the default response body size limit (e.g. for large API responses)
# In config.yaml:
httpClient:
  maxResponseBodySize: 209715200  # 200 MB
```

---

## identity

Get authentication identity information without exposing tokens. Supports
reading stored session metadata or minting a fresh scoped access token to
inspect its claims on demand.

### Capabilities

`from`

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | Yes | Operation: `status`, `claims`, `groups`, `list` |
| `handler` | string | No | Auth handler name (e.g., `entra`, `github`) |
| `scope` | string | No | OAuth scope for on-demand token minting. When set, `claims` and `status` mint a fresh access token for the scope and return its details instead of stored session metadata. Not supported for `groups` or `list`. |

### Operations

| Operation | Description |
| ----------- | ------------- |
| `status` | Returns authentication status, expiry, and identity type from stored session metadata (or scoped token when `scope` is set) |
| `claims` | Returns identity claims (name, email, tenant, etc.) from stored session metadata (or scoped token JWT when `scope` is set) |
| `groups` | Returns Entra group memberships for the authenticated user |
| `list` | Lists all registered auth handler names |

### Output

| Field | Type | Description |
| ------- | ------ | ------------- |
| `operation` | string | The operation that was executed |
| `handler` | string | The auth handler that was used |
| `authenticated` | bool | Whether authenticated |
| `identityType` | string | Identity type: `user` or `service-principal` |
| `claims` | object | Token claims (email, name, subject, tenantId, etc.) |
| `tenantId` | string | Tenant ID (for Entra) |
| `expiresAt` | string | Token expiration in RFC3339 format |
| `expiresIn` | string | Human-readable duration until expiry |
| `groups` | array | Group display names (for `groups` operation) |
| `handlers` | array | Available handler names (for `list` operation) |
| `scopedToken` | bool | `true` when the response was derived from a scoped access token |
| `tokenScope` | string | The OAuth scope the token was minted for (when `scope` input was set) |
| `tokenType` | string | Token type, typically `Bearer` (when `scope` input was set) |
| `flow` | string | Auth flow that produced the token (when `scope` input was set) |
| `sessionId` | string | Stable session identifier (when `scope` input was set) |

> [!WARNING]
> **Opaque tokens:** When `scope` is provided and the access token is not a
> decodable JWT (e.g., encrypted Microsoft Graph tokens), claims will be `null`
> and a warning is added to the output. Token metadata (expiry, type) is still
> returned where available.

### Examples

```yaml
# Check if authenticated (Entra)
resolve:
  with:
    - provider: identity
      inputs:
        operation: status
        handler: entra

# Check if authenticated (GitHub)
resolve:
  with:
    - provider: identity
      inputs:
        operation: status
        handler: github

# Get claims from stored session metadata
resolve:
  with:
    - provider: identity
      inputs:
        operation: claims
        handler: entra

# Get GitHub claims (login, name, email)
resolve:
  with:
    - provider: identity
      inputs:
        operation: claims
        handler: github

# Mint a scoped token and inspect its claims
resolve:
  with:
    - provider: identity
      inputs:
        operation: claims
        scope: api://my-app/.default

# Check scoped token status (expiry, flow, tokenType)
resolve:
  with:
    - provider: identity
      inputs:
        operation: status
        scope: https://management.azure.com/.default
        handler: entra

# List all registered auth handlers
resolve:
  with:
    - provider: identity
      inputs:
        operation: list

# Get Entra group memberships
resolve:
  with:
    - provider: identity
      inputs:
        operation: groups
        handler: entra
```

---

## kubeconfig

Kubeconfig and cluster operations: write or remove an exec-credential entry
for a cluster (so `kubectl`/`helm` shell out to `scafctl` for auth), probe
cluster reachability, detect the cluster's auth type, or check current-user
identity (`whoami`).

> [!NOTE]
> **Not a general-purpose solution provider.** Unlike the other official
> providers on this page, `kubeconfig` cannot be referenced from a solution's
> `resolve.with` (requires `from`) or `workflow.actions` (requires `action`) --
> it declares a dedicated `kubeconfig` capability instead, and is only
> dispatched by the host-side `pkg/kubeconfig.Manager`. In practice you use it
> via:
>
> - **`scafctl kube login` / `logout` / `list` / `status`** -- the day-to-day
>   CLI commands that drive this provider internally to write/remove/inspect
>   kubeconfig entries. See the CLI help (`scafctl kube --help`) for the
>   supported auth flows.
> - **`scafctl run provider kubeconfig ...`** -- for direct testing/debugging
>   of a single operation outside a `kube login` flow (shown below).

### Capabilities

`kubeconfig` (dedicated capability; not `from`, `transform`, `validation`, or
`action`)

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | Yes | Operation: `kubeconfig_write`, `kubeconfig_remove`, `current_server`, `detect_auth_type`, `reachable`, `whoami` |
| `kubeconfig_path` | string | No | Path to kubeconfig (empty resolves `KUBECONFIG` or `~/.kube/config`) |
| `cluster_name` | string | No | Kubeconfig cluster name |
| `context_name` | string | No | Kubeconfig context name |
| `namespace` | string | No | Default namespace set on the written context (`kubeconfig_write` only); empty omits the namespace so the context has no default |
| `user_name` | string | No | Kubeconfig user name |
| `server` | string | No | Cluster API server URL |
| `ca_data` | string | No | PEM-encoded cluster CA bundle; preferred over `insecure_skip_tls` |
| `insecure_skip_tls` | bool | No | Skip TLS verification (development only) |
| `exec_command` | string | No | Exec-credential command baked into the user entry |
| `exec_args` | array | No | Exec-credential command arguments |
| `interactive_mode` | string | No | Exec plugin interactive mode: `Never`, `IfAvailable`, `Always` |
| `provide_cluster_info` | bool | No | Pass cluster details to the exec plugin via `KUBERNETES_EXEC_INFO` |
| `install_hint` | string | No | Message kubectl shows when the exec command is missing from `PATH` |
| `set_current_context` | bool | No | Set the written context as `current-context` |
| `token` | string | No | Bearer token (`whoami` only; never cached) |
| `audience` | string | No | Token audience (accepted for contract parity; not used by this provider) |

### Operations

| Operation | Description |
| ----------- | ------------- |
| `kubeconfig_write` | Writes (or updates) a cluster/context/user entry in the kubeconfig, wiring the user entry to an `exec`-based credential plugin |
| `kubeconfig_remove` | Removes a cluster/context/user entry from the kubeconfig |
| `current_server` | Returns the API server URL for the current (or a named) context |
| `detect_auth_type` | Probes the cluster and reports its authentication type (e.g., OIDC issuer/endpoint if configured) |
| `reachable` | Checks whether the cluster's API server is reachable |
| `whoami` | Returns the identity (username, UID, groups) the current credentials resolve to |

### Output

| Field | Type | Description |
| ------- | ------ | ------------- |
| `success` | bool | Whether the operation succeeded |
| `kubeconfig_path` | string | Path to the kubeconfig that was read or written |
| `context_name` | string | The context name involved in the operation |
| `server` | string | Cluster API server URL |
| `reachable` | bool | Whether the cluster was reachable (`reachable` operation) |
| `removed` | bool | Whether an entry was removed (`kubeconfig_remove` operation) |
| `auth_type` | string | Detected auth type (`detect_auth_type` operation) |
| `oidc_issuer` | string | OIDC issuer URL, if detected |
| `oauth_endpoint` | string | OAuth endpoint, if detected |
| `username` | string | Resolved username (`whoami` operation) |
| `uid` | string | Resolved user UID (`whoami` operation) |
| `groups` | array | Resolved group memberships (`whoami` operation) |
| `status` | int | HTTP-style status code, where applicable |
| `error` | string | Error detail, if the operation failed |

### Examples

These call the provider directly via `run provider` (its `kubeconfig`
capability), which is how you'd test or debug a single operation. Day-to-day
kubeconfig setup goes through `scafctl kube login` / `logout`, which drive
these same operations internally.

```bash
# Write a kubeconfig entry that shells out to `scafctl` for credentials
scafctl run provider kubeconfig \
  operation=kubeconfig_write \
  cluster_name=my-cluster \
  context_name=my-cluster-ctx \
  user_name=my-cluster-user \
  namespace=my-team \
  server=https://my-cluster.example.com:6443 \
  exec_command=scafctl \
  set_current_context=true

# Check whether the cluster is reachable before running kubectl
scafctl run provider kubeconfig operation=reachable context_name=my-cluster-ctx

# Detect the cluster's auth type
scafctl run provider kubeconfig operation=detect_auth_type server=https://my-cluster.example.com:6443

# Remove a previously written kubeconfig entry
scafctl run provider kubeconfig \
  operation=kubeconfig_remove \
  cluster_name=my-cluster \
  context_name=my-cluster-ctx \
  user_name=my-cluster-user
```

---

## metadata

Returns runtime metadata about the scafctl process and the currently-executing solution, including platform information. Requires no inputs -- all data is gathered from the execution context and process environment. Useful for conditional logic, auditing, cross-platform solutions, and passing runtime info to templates and downstream resolvers.

### Capabilities

`from`

### Inputs

None. The metadata provider accepts no inputs.

### Output

| Field | Type | Description |
| ------- | ------ | ------------- |
| `version` | object | Build version information |
| `version.buildVersion` | string | Semantic version of the scafctl build |
| `version.commit` | string | Git commit hash of the build |
| `version.buildTime` | string | Timestamp of the build |
| `args` | string[] | Command-line arguments passed to scafctl |
| `cwd` | string | Current working directory |
| `entrypoint` | string | How scafctl was invoked: `"cli"`, `"api"`, `"mcp"`, or `"unknown"`. Long-lived hosts declare their own entrypoint to the plugin pool: the CLI's `mcp serve` and the `pkg/mcp` server report `"mcp"`, the API server reports `"api"`. An embedder that wraps `pkg/mcp` gets `"mcp"` automatically (override via `mcp.WithEntrypoint`); `"unknown"` only appears when a custom pool-mode host neglects to declare one. |
| `command` | string | The command path (e.g. `scafctl/run/solution`) |
| `solution` | object | Metadata about the currently-running solution |
| `solution.name` | string | Solution name |
| `solution.version` | string | Solution version |
| `solution.displayName` | string | Solution display name |
| `solution.description` | string | Solution description |
| `solution.category` | string | Solution category |
| `solution.tags` | string[] | Solution tags |
| `solution.source` | string | Solution provenance: the local file path when run from a file, otherwise the author-declared `metadata.source` (e.g. a catalog or repository reference). Empty when neither is available. |
| `os` | string | Operating system (`runtime.GOOS`): `darwin`, `linux`, `windows`, etc. |
| `arch` | string | CPU architecture (`runtime.GOARCH`): `amd64`, `arm64`, etc. |
| `shell` | string | Detected shell name (e.g. `bash`, `zsh`, `fish`, `pwsh`, `powershell`, `cmd.exe`). On Unix, reads `$SHELL`. On Windows, detects PowerShell via `PSModulePath` and parent process inspection, then falls back to Git Bash (`$SHELL`) and finally `%ComSpec%`. Empty if not detected. |

### Examples

**Resolve runtime metadata:**

```yaml
resolvers:
  runtime-meta:
    resolve:
      with:
        - provider: metadata
```

**Use metadata in a downstream resolver via CEL:**

```yaml
resolvers:
  runtime-meta:
    resolve:
      with:
        - provider: metadata
  greeting:
    dependsOn: [runtime-meta]
    resolve:
      with:
        - provider: cel
          inputs:
            expression: >-
              "Running " + _.runtime_meta.solution.name +
              " v" + _.runtime_meta.solution.version +
              " via " + _.runtime_meta.entrypoint
```

---

## message

Outputs styled terminal messages (text mode) or renders structured data via `kvx` (data mode) for `action` steps.

See [Built-In Provider Reference -- `message`](builtin-providers-reference.md#message) for full input/output schemas and the [Message Provider Tutorial](../guides/templates-and-files/message-provider-tutorial.md) for styled output examples.

---

## oci

Perform daemonless OCI container image and artifact operations -- inspect digests, manifests, configs, tags, and catalogs, or copy, build, mutate, push, and sign-ready publish OCI 1.1 artifacts -- without requiring Docker, Podman, or external `crane`/`oras` binaries.

### Capabilities

`from`, `action`

### Operations

**Read operations** (capabilities: `from`, `action`):

| Operation | Description |
| ----------- | ------------- |
| `digest` | Resolve the digest, size, and media type of a remote image |
| `manifest` | Fetch the raw manifest JSON for a remote image |
| `config` | Fetch the OCI image configuration JSON (entrypoint, cmd, env, labels) |
| `ls` | List tags in a remote repository |
| `catalog` | List repositories in a registry |
| `validate` | Validate remote image or index integrity (manifest, config, and layer digests) |
| `blob` | Inspect or download an individual blob (layer) by digest |

**Write operations** (capability: `action`):

| Operation | Description |
| ----------- | ------------- |
| `pull` | Pull a remote image to a local Docker-style tarball |
| `push` | Push a local tarball to a remote registry |
| `push-artifact` | Assemble and push an arbitrary OCI 1.1 artifact (`artifactType`, optional config blob, raw-file layers) |
| `copy` | Copy an image or multi-arch index between registries (blobs before manifest, optional `skipIfExists` and referrer mirroring) |
| `append` | Append file, directory, or tarball layers onto a base image (or `scratch`) |
| `mutate` | Modify image config, annotations, or layers and push to a registry or write to a local tarball |
| `tag` | Add a new tag to an existing remote image without re-pushing blobs |
| `index` | Create a multi-arch OCI image index from per-platform manifests |
| `export` | Export the flattened image filesystem to a local tarball |
| `flatten` | Squash all image layers into a single layer |
| `rebase` | Swap base layers of an image onto a new base image |
| `delete` | Delete an image reference from a registry |

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | Yes | Operation to execute (see tables above) |
| `ref` | string | Conditional | Image or artifact reference (e.g. `ghcr.io/myorg/myapp:v1`, or `scratch` for `append`/`mutate`) |
| `src` | string | Conditional | Source image reference (`copy` operation) |
| `dst` | string | Conditional | Destination image reference (`copy`, `append`, `mutate`, `flatten`, `rebase`; required when `ref` is `scratch`) |
| `repository` | string | Conditional | Repository path (`ls` operation, e.g. `ghcr.io/myorg/myapp`) |
| `registry` | string | Conditional | Registry hostname (`catalog` operation, e.g. `ghcr.io`) |
| `path` | string | Conditional | Local file path for `pull`, `push`, `export`, or optional `blob` download |
| `platform` | string | No | Target `os/arch[/variant]` for multi-arch images (`all` copies the full index in `copy`) |
| `skipIfExists` | bool | No | Skip `copy` when the destination already holds the matching digest (`force: false` is an alias) |
| `force` | bool | No | Set to `false` as an alias for `skipIfExists: true` in `copy` |
| `preserveReferrers` | bool | No | Mirror attached OCI referrers (signatures, attestations, SBOMs) during `copy` (default: `true`) |
| `retry` | bool, int, or object | No | Retry transient registry errors (`408`/`429`/`5xx`) on `pull`, `push`, `push-artifact`, and `copy` |
| `layers` | array | Conditional | File, directory, or tarball paths to append as layers (`append` and `mutate`) |
| `layer_root` | string | No | Container path prefix for raw files/directories in `layers` (e.g. `/usr/local/bin`) |
| `layer_mode` | string or int | No | Octal Unix file mode for regular files in appended layers (e.g. `"0755"`, useful when building on Windows) |
| `artifact_type` | string | Conditional | Top-level OCI 1.1 `artifactType` (`push-artifact` operation) |
| `artifact_layers` | array | Conditional | Array of `{path, media_type, annotations?}` raw-file blobs for `push-artifact` (`>= 1` required) |
| `config_media_type` | string | Conditional | Config descriptor media type for `push-artifact` (required when `config_path` or `config_inline` is set; defaults to `application/vnd.oci.empty.v1+json`) |
| `config_path` | string | No | Path to config blob file for `push-artifact` (mutually exclusive with `config_inline`) |
| `config_inline` | string | No | Inline config blob content for `push-artifact` (mutually exclusive with `config_path`) |
| `manifests` | array | Conditional | Array of `{ref, platform?}` per-platform images for `index` |
| `config` | object | No | Nested image config mutations (`env`, `labels`, `entrypoint`, `cmd`, `user`, `workdir`) for `mutate` |
| `entrypoint` | string or array | No | Container entrypoint override (`mutate`) |
| `cmd` | string or array | No | Container command override (`mutate`) |
| `user` | string | No | Container user override (`mutate`) |
| `workdir` | string | No | Container working directory override (`mutate`) |
| `env` | string, array, or object | No | Environment variables for `mutate` (`KEY=VALUE` list, map, or comma-separated string) |
| `labels` | object or string | No | Image config labels (`mutate`) |
| `annotations` | object or string | No | OCI manifest annotations (`mutate` and `push-artifact`) |
| `exposed_ports` | array | No | Exposed ports for `mutate` (e.g. `["8080/tcp"]`) |
| `set_platform` | string | No | Target `os/arch[/variant]` written to image config (`mutate`) |
| `output` | string | No | Write result of `append` or `mutate` to a local tarball instead of pushing |
| `tag` | string | Conditional | New tag name to apply (`tag` operation) |
| `old_base` | string | Conditional | Original base image reference (`rebase` operation) |
| `new_base` | string | Conditional | Replacement base image reference (`rebase` operation) |
| `digest` | string | Conditional | Blob digest (`sha256:...`) to read (`blob` operation) |

### Output

| Field | Type | Description |
| ------- | ------ | ------------- |
| `success` | bool | Whether the operation succeeded |
| `skipped` | bool | Whether `copy` was skipped because the destination digest already matched |
| `ref` | string | Resolved or destination image reference |
| `src` | string | Source image reference (`copy`) |
| `dst` | string | Destination image reference (`copy`) |
| `digest` | string | Manifest or blob digest (`sha256:...`) |
| `size` | int | Image, artifact, or blob size in bytes |
| `mediaType` | string | OCI manifest or blob media type |
| `artifactType` | string | Top-level OCI 1.1 `artifactType` (`push-artifact`) |
| `layerDigests` | array | Digests of pushed raw-file layers in manifest order (`push-artifact`) |
| `manifest` | string | Raw manifest JSON (`manifest`) |
| `config` | string | Raw image config JSON (`config`) |
| `repository` | string | Repository path (`ls`) |
| `tags` | array | Repository tag names (`ls`) |
| `registry` | string | Registry hostname (`catalog`) |
| `repositories` | array | Registry repository names (`catalog`) |
| `path` | string | Local tarball output path (`pull`, `export`, local `append`/`mutate`) |
| `tag` | string | Applied tag reference (`tag`) |
| `layerCount` | int | Number of image layers (`validate`) |
| `referrersCopied` | int | Number of attached referrer manifests mirrored (`copy`) |
| `error` | string | Validation failure message when `success` is `false` (`validate`) |

### Examples

```yaml
# Resolve an image digest in a resolver (from capability)
resolvers:
  base_image:
    resolve:
      with:
        - provider: oci
          inputs:
            operation: digest
            ref: cgr.dev/chainguard/static:latest

# Build and push a container image from a compiled binary without Docker
workflow:
  actions:
    publish-image:
      provider: oci
      inputs:
        operation: mutate
        ref: cgr.dev/chainguard/static:latest
        layers:
          - ./dist/myapp
        layer_root: /usr/local/bin
        layer_mode: "0755"
        entrypoint: ["/usr/local/bin/myapp"]
        dst: ghcr.io/myorg/myapp:v1.0.0

# Mirror an image across registries idempotently, preserving signatures
workflow:
  actions:
    mirror-release:
      provider: oci
      inputs:
        operation: copy
        src: ghcr.io/myorg/myapp:v1.0.0
        dst: registry.example.com/myorg/myapp:v1.0.0
        skipIfExists: true
        preserveReferrers: true

# Push a custom OCI 1.1 artifact with raw-file layers
workflow:
  actions:
    push-bundle:
      provider: oci
      inputs:
        operation: push-artifact
        ref: ghcr.io/myorg/policies:v1.0.0
        artifact_type: application/vnd.example.policy.v1
        artifact_layers:
          - path: ./policy.yaml
            media_type: application/vnd.example.policy.layer.v1+yaml
```

---

## parameter

Access CLI parameters passed via `-r` flags or positional `key=value` arguments (`from`).

See [Built-In Provider Reference -- `parameter`](builtin-providers-reference.md#parameter) for full schema inputs.

### Read modes

- **Single key** (`key`): returns the parameter value directly, or `default`/an
  error when absent. `_.environment` is the scalar value.
- **Aliases** (`keys`, no `as`): resolves one logical value from the first
  provided alias (first-match-wins), falling back to `default`.
- **Explicit set** (`keys` + `as: map`): returns a map of the requested
  parameter names to their values. Requested keys not supplied via CLI are
  **omitted** from the map (not defaulted), so `has(_.myBag.keyB)` and
  `_.myBag.?keyB.orValue(d)` remain faithful. Each value uses `auto` inference.
- **All supplied** (`all: true`): returns a map of every CLI-supplied
  parameter to its `auto`-inferred value.

In map mode the resolver value is the bare map. The set of present keys (and, in
`keys` mode, the requested-but-absent keys) is reported in provider metadata,
visible via `scafctl run provider parameter ...` but not in the resolver value.

#### `type` values

| Value | Behavior |
| ------- | ---------- |
| `auto` | Default. For CLI values, infers booleans, numbers, JSON, and `file://` sources, falling back to the literal string. `http://`/`https://` values are **not** fetched (they stay literal strings -- use `fetch`), and comma-separated values are **not** split into a list (opt in with `csv`). An authored `default` keeps its YAML type under `auto` (a quoted `"false"` stays a string, a bare `false` stays a bool) and is never inferred; use an explicit `type` to coerce a default. When the enclosing resolver declares a scalar output type (`string`/`int`/`float`/`bool`), that declared type is authoritative -- the CLI value is coerced directly to it instead of being inferred and re-coerced (so `-r version=2.0` on a `type: string` resolver stays `"2.0"`). |
| `string` | Coerces the value to a string, stripping surrounding quotes. Use to keep a numeric-looking value (leading zeros, or a value used with CEL `matches()`) as a string. A resolver that already declares `type: string` gets this automatically under `auto`. |
| `raw` | Returns the value untouched -- no coercion or quote-stripping. A numeric YAML default stays numeric; a CLI string stays verbatim. The escape hatch to disable inference. |
| `int` | Forces integer parsing. Whole-number float syntax (e.g. `2.0`) is accepted; a fractional (e.g. `2.5`) or non-numeric value is an error. |
| `float` | Forces floating-point parsing. A non-numeric value is an error. |
| `bool` | Forces boolean parsing, accepting only `true`/`false` (case-insensitive). Any other value is an error. |
| `json` | Parses a string value as JSON. Invalid JSON is an error; non-string values pass through unchanged. |
| `csv` | Splits a comma-separated string into a list of trimmed strings. Non-string values pass through unchanged. |
| `fetch` | Performs an SSRF-guarded HTTP GET on an `http://`/`https://` value and returns the response body. A non-URL value is an error. For anything beyond a plain GET (auth, headers, methods, retries), use the `http` provider. |

### Output

In single-key/alias mode the output is the parameter value (typed per the
parsing rules), or the default when absent. In map mode (`keys` + `as: map`, or
`all: true`) the output is a map of present parameter names to their
auto-inferred values, with absent keys omitted.

### Examples

```yaml
# Get parameter with fallback
resolve:
  with:
    - provider: parameter
      inputs:
        key: environment
    - provider: static
      inputs:
        value: "dev"  # Default if not provided
```

```yaml
# Accept the same parameter under any of several flag names (aliases).
# Whichever of -r environment / -r e / -r env was provided wins.
resolve:
  with:
    - provider: parameter
      inputs:
        keys: [environment, e, env]
        default: dev
```

```yaml
# Read a set of distinct parameters at once into a map (opt in with as: map).
# Absent keys are omitted, so has(_.featureBag.keyB) stays faithful.
resolve:
  with:
    - provider: parameter
      inputs:
        keys: [keyA, keyB, keyC]
        as: map
```

```yaml
# Read every supplied CLI parameter into a single map.
resolve:
  with:
    - provider: parameter
      inputs:
        all: true
```

```yaml
# Coerce values with the "type" input. "auto" (default) infers bools,
# numbers, JSON, and file:// sources; http(s):// URLs stay literal strings
# (use "fetch" to GET them); other types force one coercion.
resolve:
  with:
    # Keep a numeric-looking ID as a string (leading zeros survive).
    - provider: parameter
      inputs:
        key: billingId
        type: string
        default: "00042"
    # Force integer parsing (a non-integer value is an error).
    - provider: parameter
      inputs:
        key: port
        type: int
        default: 8080
    # Opt in to list splitting: "a,b,c" -> [a, b, c].
    - provider: parameter
      inputs:
        key: regions
        type: csv
        default: us-east-1
    # Return the value exactly as received (no coercion, no quote-stripping).
    - provider: parameter
      inputs:
        key: token
        type: raw
```

Usage:

```shell
scafctl run solution -f sol.yaml -r environment=production
```

---

## secret

Retrieve encrypted secrets from the scafctl secrets store.

### Capabilities

`from`

### Inputs

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `operation` | string | Yes | Operation: `get` or `list` |
| `name` | string | No | Secret name (for `get`) |
| `pattern` | string | No | Regex pattern to match names |
| `required` | bool | No | Error if not found |
| `default` | string | No | Value when not found |

### Examples

```yaml
# Get secret
resolve:
  with:
    - provider: secret
      inputs:
        operation: get
        name: api-key
        required: true

# Get with default
resolve:
  with:
    - provider: secret
      inputs:
        operation: get
        name: optional-key
        default: "fallback-value"
```

Manage secrets via CLI:

```shell
scafctl secrets set api-key "my-secret-value"
scafctl secrets list
```

---

## sleep

Pause execution for a specified duration.

### Capabilities

`from`, `transform`, `validation`, `action`

### Inputs

| Field | Type | Required | Description |
|-------|------|:--------:|-------------|
| `duration` | string | Yes | Duration (Go format: `1s`, `500ms`, `2m`) |

### Examples

```yaml
# Wait between API calls
provider: sleep
inputs:
  duration: "2s"
```

---

## solution

Execute a child sub-solution and return its results as a structured envelope (`from`, `action`).

See [Built-In Provider Reference -- `solution`](builtin-providers-reference.md#solution) for full input/output schemas and examples.

---

## state

Read a resolver value that was persisted on a previous run (`from`).

See [Built-In Provider Reference -- `state`](builtin-providers-reference.md#state) for full input/output schemas and the [State Tutorial](../guides/state-and-snapshots/state-tutorial.md) for persistence lifecycle examples.

---

## static

Return a constant value (`from`, `transform`, `action`).

See [Built-In Provider Reference -- `static`](builtin-providers-reference.md#static) for input/output schemas and examples.

---

## validation

Validate data using regex patterns and CEL expressions (`transform`, `validation`).

See [Built-In Provider Reference -- `validation`](builtin-providers-reference.md#validation) for full input/output schemas and examples.

## forEach with Providers

The `forEach` clause iterates over an array, executing a provider once per element and collecting results into an output array.

### Supported Phases

| Phase | Supported | `forEach.in` | Notes |
| ------- | :---------: | :------------: | ------- |
| `transform.with` | Yes | Optional (defaults to `__self`) | Most common -- transform an existing value |
| `resolve.with` | Yes | **Required** | No `__self` in resolve phase |
| `validate.with` | No | -- | Not supported |

### forEach Clause Fields

| Field | Type | Required | Description |
| ------- | ------ | :--------: | ------------- |
| `item` | string | No | Variable name alias for current array element. `__item` is always available. |
| `index` | string | No | Variable name alias for current 0-based index. `__index` is always available. |
| `in` | ValueRef | Resolve: Yes, Transform: No | Array to iterate over. Defaults to `__self` (transform only). |
| `concurrency` | int | No | Maximum parallel iterations. `0` (default) means unlimited. |
| `keepSkipped` | bool | No | Retain `nil` entries for items skipped by `when` condition (default: `false`). |
| `onError` | string | No | Deprecated error handling (`fail` or `continue`; actions only, resolvers ignore this). Prefer `continueOnError`. |

### How It Works

1. The `in` source (or `__self` for transform) is evaluated to get an input array.
2. The provider executes once per element, with `__item`/`__index` (and any custom aliases) injected into the expression context.
3. Results are collected into an output array preserving order.
4. If a `when` condition is present, items where `when` is `false` are removed from the output (unless `keepSkipped: true`).

### Examples

```yaml
# Resolve: fan-out HTTP requests directly (no static placeholder needed)
resolve:
  with:
    - provider: http
      forEach:
        in:
          rslvr: moduleList
        item: mod
        concurrency: 10
      inputs:
        url:
          expr: '"https://registry.example.com/v1/modules/" + mod.name + "/versions"'
        method: GET
        autoParseJson: true

# Transform: double each number in an array
transform:
  with:
    - provider: cel
      forEach:
        item: num
        index: i
      inputs:
        expression: "num * 2"

# Transform: filter and keep only active users
transform:
  with:
    - provider: cel
      forEach:
        item: user
      when:
        expr: "user.active == true"
      inputs:
        expression: "user"

# Preserve index alignment with keepSkipped
transform:
  with:
    - provider: cel
      forEach:
        item: x
        keepSkipped: true
      when:
        expr: "x > 5"
      inputs:
        expression: "x"
```

> [!NOTE]
> On resolve steps, `forEach.in` is **required** because there is no `__self` in the resolve phase. On transform steps, `forEach.in` defaults to `__self` (the current value being transformed).

For a full walkthrough with runnable examples, see the [Resolver Tutorial -- Pipelines and `forEach`](../getting-started/resolver-tutorial.md#pipelines-and-foreach).

---

## Next Steps

- [Built-In Provider & Official Catalog Reference](builtin-providers-reference.md) -- Auto-generated built-in schemas and official plugin manifests
- [Provider Development](../guides/extending/provider-development.md) -- Build custom providers (builtin and plugin)
- [Auth Handler Development](../guides/extending/auth-handler-development.md) -- Build custom auth handlers (builtin and plugin)
- [Extension Concepts](../concepts/extension-concepts.md) -- Provider vs Auth Handler vs Plugin terminology
- [Resolver Tutorial](../getting-started/resolver-tutorial.md) -- Using providers within resolvers
- [Getting Started](../getting-started/getting-started.md) -- Run your first solution
