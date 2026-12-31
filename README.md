<div align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/oakwood-commons/scafctl/main/static/images/scafctl-logo-dark-card.svg">
    <source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/oakwood-commons/scafctl/main/static/images/scafctl-logo-light.svg">
    <img alt="scafctl" src="https://raw.githubusercontent.com/oakwood-commons/scafctl/main/static/images/scafctl-logo-light.svg" width="320">
  </picture>
</div>

<p align="center">
  <a href="https://scafctl.oakwood-commons.org/docs/concepts/stability/"><img src="https://img.shields.io/badge/Status-Beta-00b4d8" alt="Status: Beta"></a>
  <a href="https://goreportcard.com/report/github.com/oakwood-commons/scafctl"><img src="https://goreportcard.com/badge/github.com/oakwood-commons/scafctl" alt="Go Report Card"></a>
  <a href="https://github.com/oakwood-commons/scafctl/blob/main/LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-blue.svg" alt="License"></a>
  <a href="https://github.com/oakwood-commons/scafctl/releases"><img src="https://img.shields.io/github/v/release/oakwood-commons/scafctl" alt="Release"></a>
  <a href="https://github.com/oakwood-commons/scafctl/actions/workflows/test.yml"><img src="https://github.com/oakwood-commons/scafctl/actions/workflows/test.yml/badge.svg" alt="CI"></a>
  <a href="https://codecov.io/gh/oakwood-commons/scafctl"><img src="https://codecov.io/gh/oakwood-commons/scafctl/graph/badge.svg" alt="codecov"></a>
  <a href="https://scafctl.oakwood-commons.org/"><img src="https://img.shields.io/badge/docs-scafctl.oakwood--commons.org-blue" alt="Documentation"></a>
</p>

> **Beta** (`v0.x`): Core Solution YAML (`scafctl.io/v1`) and CLI workflows are
> settled with no sweeping rewrites planned. Patch releases (`0.x.PATCH`) ship
> backward-compatible bug and security fixes only, and any pre-1.0 rename or
> removal on Stable-track surfaces (such as Solution YAML fields or core CLI
> commands/flags) ships with a deprecation warning for at least one minor (`0.x`)
> release first. See
> [Stability & Versioning](https://scafctl.oakwood-commons.org/docs/concepts/stability/)
> for details, or start a
> [Discussion](https://github.com/oakwood-commons/scafctl/discussions) with
> questions.

**Declaratively discover data, shape configuration, and run portable workflows for humans and AI agents.**

`scafctl` is a cross-platform CLI and workflow engine that turns project setup, configuration, and automation into testable, reusable **Solutions**. Gather live data from APIs, files, Git, and environments, transform and merge configuration safely with [CEL](https://cel.dev/), execute parallel action graphs identically across Linux, macOS, Windows, and CI, distribute versioned bundles through OCI registries, and let AI coding assistants inspect schemas, lint, and preview changes deterministically via `scafctl mcp serve`.

### Core Concepts

- **Solution**: A YAML file that declares what data to gather and what work to do. Solutions are versionable, composable, and shareable via OCI registries.
- **Resolver**: A named unit that gathers or computes a value using one or more providers. Resolvers can depend on each other and execute in parallel when possible.
- **Action**: A side-effect operation (run a command, call an API, write a file) organized into a dependency graph with support for parallelism, retries, conditions, and `forEach` loops.
- **Provider**: A pluggable backend that does the actual work (for example `http`, `exec`, `file`, `cel`). `scafctl` ships with 20 built-in providers and 4 official plugin providers that auto-resolve from OCI catalogs.

## Installation

### Homebrew (macOS / Linux)

```bash
brew install oakwood-commons/tap/scafctl
```

### From Release Binaries

Signed archives (`x86_64` and `arm64`) are published on
[GitHub Releases](https://github.com/oakwood-commons/scafctl/releases/latest).

#### Linux (`x86_64`)

```bash
TAG=$(basename "$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/oakwood-commons/scafctl/releases/latest)")
curl -fsSL "https://github.com/oakwood-commons/scafctl/releases/download/${TAG}/scafctl_${TAG#v}_Linux_x86_64.tar.gz" \
  | sudo tar -xz -C /usr/local/bin scafctl
```

> **macOS binary note:** If you download a `Darwin` `.tar.gz` archive directly instead of using Homebrew, remove the quarantine attribute if prompted:
>
> ```bash
> xattr -dr 'com.apple.quarantine' /usr/local/bin/scafctl
> ```

#### Windows (PowerShell)

```powershell
$rel = Invoke-RestMethod "https://api.github.com/repos/oakwood-commons/scafctl/releases/latest"
$ver = $rel.tag_name.TrimStart('v')
Invoke-WebRequest -Uri "https://github.com/oakwood-commons/scafctl/releases/download/$($rel.tag_name)/scafctl_${ver}_Windows_x86_64.zip" -OutFile scafctl.zip
Expand-Archive -Force scafctl.zip -DestinationPath .
```

Extract `scafctl.exe` and add its directory to your `PATH` (`Windows_arm64.zip` is also available on [GitHub Releases](https://github.com/oakwood-commons/scafctl/releases/latest)).

#### From Source

```bash
go install github.com/oakwood-commons/scafctl/cmd/scafctl@latest
```

### Upgrading

Standalone binaries can check for new releases and upgrade in place with cryptographic checksum and Sigstore bundle verification:

```bash
scafctl update --check
scafctl update
```

Homebrew installations are detected automatically and directed to `brew upgrade oakwood-commons/tap/scafctl`. To restore the previous binary after an in-place upgrade, run `scafctl update --rollback`.

### Shell Completion

Generate completions for your shell and add them to your profile:

```bash
# Bash
scafctl completion bash > /usr/local/etc/bash_completion.d/scafctl

# Zsh
scafctl completion zsh > "${fpath[1]}/_scafctl"

# Fish
scafctl completion fish > ~/.config/fish/completions/scafctl.fish

# PowerShell
scafctl completion powershell | Out-String | Invoke-Expression
```

Restart your shell (or `source` the file) for completions to take effect.
Zsh users must have `compinit` loaded before the completion file is sourced.

## Features

- **Resolvers**: Gather and transform configuration data from multiple sources
- **Actions**: Execute side-effect operations as a declarative action graph
- **Cross-Platform Shell**: Run shell actions identically on Linux, macOS, and Windows using an embedded POSIX shell with zero WSL or Git Bash dependency
- **AI Agent Integration (`MCP`)**: Expose live schemas, CEL/template evaluation, linting, refactoring, and dry-run previews to AI coding tools via `scafctl mcp serve`
- **Functional Testing**: Verify resolvers, validation rules, and workflows deterministically with `scafctl test functional`
- **CEL Integration**: Use Common Expression Language for dynamic evaluation
- **Providers**: 20 built-in + 4 official plugin providers (HTTP, exec, file, directory, git, github, hcl, kubeconfig, oci, cosign, CEL, and more)
- **Catalog**: Publish, version, and share reusable solutions via OCI registries
- **Secrets**: Encrypted secrets management with OS keyring integration
- **Plugins**: Extend scafctl with custom providers via a plugin system
- **Snapshots**: Capture and diff resolver output over time
- **Linting**: Validate solution files for correctness before execution
- **Logging**: Quiet by default with user-controlled verbosity, format, and file output
- **Language Server**: `scafctl lsp` provides live lint diagnostics, hover, completion, go-to-definition, and document symbols for editors (VS Code extension included)
- **Refactoring**: `scafctl refactor rename` performs source-preserving renames of resolvers, actions, calls, and author functions across a solution file
- **Author Functions**: Define reusable Go template helpers in `spec.functions` for use across a solution

## Quick Start

### Resolvers: Compute Data

Resolvers gather and transform configuration data:

```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-config
  version: 1.0.0

spec:
  resolvers:
    environment:
      type: string
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: ENVIRONMENT
              default: development
              raw: true
```

Run: `scafctl run solution -f config.yaml`

### Actions: Execute Work

Actions perform side-effect operations based on resolver data:

```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: deploy-workflow
  version: 1.0.0

spec:
  resolvers:
    targets:
      type: array
      resolve:
        with:
          - provider: static
            inputs:
              value: ["server1", "server2"]

  workflow:
    actions:
      deploy:
        provider: exec
        forEach:
          in:
            expr: "_.targets"
        inputs:
          command:
            expr: "'deploy.sh ' + __item"
```

Run: `scafctl run solution -f deploy.yaml`

## Providers

scafctl ships with 24 providers: 20 compiled in (built-in) and 4 distributed as auto-fetched plugins (official). Use `scafctl get provider <name>` to see full schema and examples.

| Provider | Description |
| ---------- | ------------- |
| `cel` | Evaluate CEL expressions |
| `cosign` | Sign and verify OCI artifacts using Sigstore/Cosign |
| `debug` | Log debug information during execution |
| `directory` | List, create, remove, copy, and move directories |
| `env` | Read environment variables |
| `exec` | Execute shell commands |
| `file` | Read and write files |
| `git` | Perform Git version control operations on local and remote repositories |
| `github` | Interact with the GitHub API (repos, issues, PRs, releases, commits) |
| `go-template` | Render Go templates |
| `hcl` | Parse and evaluate HCL/Terraform configuration files |
| `http` | Make HTTP requests |
| `identity` | Retrieve authenticated identity claims and token metadata |
| `kubeconfig` | Write and manage kubeconfig exec-credential entries |
| `message` | Output styled terminal messages or structured data |
| `metadata` | Access runtime metadata such as OS, architecture, and build info |
| `oci` | Inspect, copy, and tag OCI images and artifacts without a container daemon |
| `parameter` | Access CLI-provided parameters |
| `secret` | Read encrypted secrets |
| `sleep` | Pause execution for a duration |
| `solution` | Compose sub-solutions recursively |
| `state` | Read a previously persisted resolver value |
| `static` | Return static values |
| `validation` | Validate values against rules |

See the [Provider Reference](docs/reference/provider-reference.md) and [Provider Development](docs/guides/extending/provider-development.md) guide.

## Documentation

### Tutorials & Guides

- [Getting Started](docs/getting-started/getting-started.md) -- First steps with scafctl
- [Resolvers](docs/getting-started/resolver-tutorial.md) -- Gathering and transforming data
- [Actions](docs/getting-started/actions-tutorial.md) -- Executing operations
- [Authentication](docs/guides/auth/auth-tutorial.md) -- Microsoft Entra ID, GitHub, Google Cloud, and OpenShift authentication
- [Catalog](docs/getting-started/catalog-tutorial.md) -- Publishing and sharing solutions
- [CEL Expressions](docs/guides/authoring/cel-tutorial.md) -- Dynamic evaluation with CEL
- [Go Templates](docs/guides/templates-and-files/go-templates-tutorial.md) -- Templating with Go templates
- [Configuration](docs/guides/api-and-ops/config-tutorial.md) -- Managing application settings
- [Logging](docs/guides/api-and-ops/logging-tutorial.md) -- Controlling log output, formats, and destinations
- [Caching](docs/guides/api-and-ops/cache-tutorial.md) -- Provider result caching
- [Directory Provider](docs/guides/templates-and-files/directory-provider-tutorial.md) -- Listing, scanning, and managing directories
- [Snapshots](docs/guides/state-and-snapshots/snapshots-tutorial.md) -- Capturing and diffing output
- [Provider Development](docs/guides/extending/provider-development.md) -- Building providers (builtin and plugin)
- [Auth Handler Development](docs/guides/extending/auth-handler-development.md) -- Building auth handlers (builtin and plugin)
- [Extension Concepts](docs/concepts/extension-concepts.md) -- Provider vs Auth Handler vs Plugin terminology
- [Plugin Development](docs/guides/extending/plugin-development.md) -- Plugin overview and discovery
- [Language Server (LSP)](docs/guides/authoring/lsp-tutorial.md) -- Editor integration: diagnostics, hover, completion, code actions
- [Refactoring](docs/guides/authoring/refactor-tutorial.md) -- Source-preserving renames of resolvers, actions, calls, and functions
- [MCP Server](docs/guides/api-and-ops/mcp-server-tutorial.md) -- Exposing scafctl to AI agents (Copilot, Claude, Cursor)
- [Template Directory Rendering](docs/guides/templates-and-files/template-directory-rendering.md) -- Rendering a directory tree of templates in one action

This is a curated set of the most-used guides and tutorials -- see [docs/_index.md](docs/_index.md) for the full documentation map (Getting Started, Concepts, Guides, Cookbooks, and Reference).

### Design Documents

Architecture and design decisions are documented in [docs/contributing/design/](docs/contributing/design/).

### Examples

- [Resolver examples](examples/resolvers/)
- [Action examples](examples/actions/)
- [Catalog examples](examples/catalog/)
- [Solution examples](examples/solutions/)

## Authentication

scafctl supports pluggable authentication handlers with encrypted token caching. Official handlers:

- **Microsoft Entra ID** (`entra`) -- Interactive browser (OAuth 2.0 + PKCE), Device Code, Service Principal, and Workload Identity
- **GitHub** (`github`) -- Device Code (default, with automatic browser open in interactive sessions), Interactive browser (OAuth 2.0 + PKCE when custom OAuth App `clientSecret` is configured), Personal Access Token (`pat`), and GitHub App (`github-app`)
- **Google Cloud Platform** (`gcp`) -- Interactive browser (OAuth 2.0 + PKCE), Device Code, Service Principal (service account key), Workload Identity, GCE Metadata Server (`metadata`), and `gcloud` Application Default Credentials (`gcloud-adc`)
- **OpenShift** (`openshift`) -- Per-cluster browser OAuth web login (`--hostname` / `kube login`) and cluster-scoped token routing

### Quick Auth Setup

```bash
# Interactive browser OAuth + PKCE (Entra ID and GCP)
scafctl auth login entra
scafctl auth login gcp

# GitHub default login (device code + automatic browser open)
scafctl auth login github

# GitHub browser redirect (OAuth 2.0 + PKCE; requires auth.github.clientSecret in config)
scafctl auth login github --client-id <your-oauth-app-client-id>

# OpenShift per-cluster browser web login
scafctl auth login openshift --hostname https://api.mycluster.example.com:6443

# Headless / SSH: Authenticate using device code (no browser launch)
scafctl auth login entra --flow device-code
scafctl auth login github --flow device-code
scafctl auth login gcp --flow device-code

# CI/CD: Authenticate Entra ID with a service principal
export AZURE_CLIENT_ID="..."
export AZURE_TENANT_ID="..."
export AZURE_CLIENT_SECRET="..."
scafctl auth login entra --flow service-principal

# List handlers and check authentication status
scafctl get auth-handler
scafctl auth status

# Use authenticated HTTP requests
scafctl run solution -f my-solution.yaml
```

### Authenticated HTTP Requests

Use the `authProvider` and `scope` properties in HTTP providers:

```yaml
spec:
  resolvers:
    me:
      type: object
      resolve:
        with:
          - provider: http
            inputs:
              url: "https://graph.microsoft.com/v1.0/me"
              method: GET
              authProvider: entra
              scope: "https://graph.microsoft.com/.default"
```

See the [Authentication Tutorial](docs/guides/auth/auth-tutorial.md) for more details.

## Catalog

The catalog system lets you publish, version, and share solutions using OCI-compatible registries:

```bash
# Package a solution into an OCI artifact
scafctl package solution -f solution.yaml

# Push to a registry
scafctl catalog push my-solution@1.0.0 --catalog ghcr.io/myorg

# Pull from a configured catalog
scafctl catalog pull my-solution@1.0.0 --catalog my-registry
scafctl catalog inspect my-solution@1.0.0

# List local catalog entries
scafctl catalog list
```

See the [Catalog Tutorial](docs/getting-started/catalog-tutorial.md) and [Catalog Design](docs/contributing/design/catalog.md).

## Configuration

scafctl stores its configuration in XDG-compliant paths. Use the `config` command to manage settings:

```bash
# Initialize default config
scafctl config init

# View current config
scafctl config view

# Show where each value comes from (file / env / default)
scafctl config view --show-origin

# Set / get / unset values
scafctl config set defaultOutput json
scafctl config get defaultOutput
scafctl config unset defaultOutput

# Manage catalog registries
scafctl catalog remote add my-registry --type oci --url oci://ghcr.io/myorg
scafctl catalog remote remove my-registry
```

See the [Configuration Tutorial](docs/guides/api-and-ops/config-tutorial.md).

## Logging

By default, scafctl produces **no structured log output** -- only styled user messages (errors, warnings, success). This keeps the CLI clean for human users and pipe-friendly for scripts.

### Quick Reference

```bash
# Default: no logs, just styled errors/warnings
scafctl run solution -f solution.yaml

# Enable debug logging (human-readable console format)
scafctl run solution -f solution.yaml --debug
scafctl run solution -f solution.yaml --log-level debug

# JSON structured logs (for log aggregation / piping)
scafctl run solution -f solution.yaml --log-level info --log-format json

# Write logs to a file instead of stderr
scafctl run solution -f solution.yaml --debug --log-file /tmp/scafctl.log

# Environment variables (useful for CI/CD)
export SCAFCTL_DEBUG=1             # Enable debug logging
export SCAFCTL_LOG_LEVEL=info      # Set specific level
export SCAFCTL_LOG_FORMAT=json     # Set format
export SCAFCTL_LOG_PATH=/tmp/scafctl.log  # Log to file
```

### Log Levels

| Level | Description |
| ------- | ------------- |
| `none` | No log output (default) |
| `error` | Errors only |
| `warn` | Warnings and errors |
| `info` | Informational messages |
| `debug` | Verbose debugging (V-level 1) |
| `trace` | Very verbose (V-level 2) |
| `1`-`3` | Numeric V-levels for fine-grained control |

### Precedence

Flag (`--log-level`) > `--debug` > environment variable > config file > default (`none`)

See the [Logging Tutorial](docs/guides/api-and-ops/logging-tutorial.md) for detailed examples.

## Secrets

scafctl provides encrypted secrets management backed by the OS keyring, the `SCAFCTL_SECRET_KEY` environment variable, or an automatic `master.key` file fallback (mode `0600`) so it also works on headless/WSL/CI Linux:

```bash
# Store a secret with optional plaintext description and tags (never put secrets in metadata)
scafctl secrets set my-api-key --value "s3cr3t" --description "Production API token" --tag env=prod

# Update only metadata on an existing secret without re-providing its value
scafctl secrets set my-api-key --description "Rotated production token" --tag rotated=true

# Retrieve or check a secret
scafctl secrets get my-api-key
scafctl secrets exists my-api-key

# List secrets and metadata without decrypting values or prompting the OS keychain
scafctl secrets list
scafctl secrets list -w 'has(_.tags) && _.tags["env"] == "prod"'

# Include internal secrets (e.g. auth tokens)
scafctl secrets list --all
scafctl secrets get scafctl.auth.entra.metadata --all

# Rotate encryption key
scafctl secrets rotate

# Import / export for migration
scafctl secrets export --output-file secrets.enc --encrypt
scafctl secrets import secrets.enc
```

Use the `secret` provider to access secrets in solutions:

```yaml
spec:
  resolvers:
    api_key:
      type: string
      resolve:
        with:
          - provider: secret
            inputs:
              name: my-api-key
```

## Plugins

scafctl supports external plugins that extend the provider and auth handler systems. Plugins are standalone executables that communicate via gRPC.

See the [Plugin Design](docs/contributing/design/plugins.md), [Provider Development Guide](docs/guides/extending/provider-development.md#delivering-as-a-plugin), and [Auth Handler Development Guide](docs/guides/extending/auth-handler-development.md#delivering-as-a-plugin).

## Actions Overview

The Actions system enables executing operations as a declarative dependency graph:

### Key Features

- **Dependencies**: Actions can depend on other actions
- **Parallel Execution**: Independent actions run in parallel
- **ForEach**: Iterate over arrays with concurrency control
- **Conditions**: Skip actions based on conditions
- **Error Handling**: Continue or fail on errors
- **Retry**: Automatic retry with backoff strategies
- **Timeouts**: Per-action timeout limits
- **Finally**: Cleanup actions that always run

### Example: CI/CD Pipeline

```yaml
workflow:
  actions:
    build:
      provider: exec
      inputs:
        command: "go build ./..."

    test:
      provider: exec
      dependsOn: [build]
      inputs:
        command: "go test ./..."

    deploy:
      provider: exec
      dependsOn: [test]
      forEach:
        in:
          expr: "_.servers"
        concurrency: 2
      inputs:
        command:
          expr: "'deploy.sh ' + __item"

  finally:
    notify:
      provider: http
      inputs:
        url: "https://slack.webhook/..."
```

## CLI Commands

scafctl is organized into command groups. Run `scafctl <command> --help` for details on any command.

```bash
# Run a solution (resolvers + actions)
scafctl run solution -f config.yaml
scafctl run solution -f config.yaml -o json      # JSON output
scafctl run solution -f config.yaml --dry-run     # Dry run
scafctl run solution -f config.yaml --progress    # Progress output

# Run resolvers only (debugging and inspection)
scafctl run resolver -f config.yaml
scafctl run resolver db config -f config.yaml     # Specific resolvers
scafctl run resolver --verbose -f config.yaml     # Verbose mode

# Render solution to structured output
scafctl render solution -f config.yaml -o json
scafctl render solution -f config.yaml -o yaml

# Build and bundle solutions
scafctl package solution -f solution.yaml

# Catalog operations
scafctl catalog list
scafctl catalog push my-solution@1.0.0
scafctl catalog pull my-solution@1.0.0
scafctl catalog inspect my-solution@1.0.0

# Bundle diffing and extraction
# (bundle completeness is verified automatically: package fails the build if
# incomplete, and catalog pull warns by default -- use --strict to fail)
scafctl diff bundle my-solution@1.0.0 my-solution@2.0.0
scafctl extract bundle my-solution@1.0.0

# Inspect schemas, providers, and solutions
scafctl explain solution
scafctl get provider
scafctl get provider http
scafctl get solution -f solution.yaml

# Validate solutions, resolvers, schemas, and rules
scafctl validate -f solution.yaml
scafctl validate rules

# Snapshots
scafctl render solution -f solution.yaml --snapshot --snapshot-file baseline.json
scafctl get snapshot baseline.json
scafctl diff snapshot baseline.json current.json

# Resolver dependency graph
scafctl run resolver -f solution.yaml --graph

# Configuration and secrets
scafctl config view
scafctl secrets list
scafctl secrets list --all  # include auth tokens

# Authentication
scafctl auth login entra
scafctl auth status

# Lockfile and dependency management
scafctl lock update -f solution.yaml

# Cache management
scafctl cache info
scafctl cache clear

# Environment diagnostics
scafctl doctor
scafctl doctor --offline

# Version
scafctl version
```

## Contributing

Contributions are welcome! Please see:

- [CONTRIBUTING.md](CONTRIBUTING.md) -- Development setup, coding standards, and contribution workflow
- [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) -- Community guidelines
- [SECURITY.md](.github/SECURITY.md) -- Reporting security vulnerabilities

Have a question? Start a [GitHub Discussion](https://github.com/oakwood-commons/scafctl/discussions).

## License

This project is licensed under the Apache License 2.0 -- see the [LICENSE](https://github.com/oakwood-commons/scafctl/blob/main/LICENSE) file for details.

The `scafctl` wordmark outlines in `static/images/` are derived from [Inter](https://github.com/rsms/inter) Bold 700 (Copyright (c) 2016 The Inter Project Authors), licensed under the [SIL Open Font License 1.1](https://github.com/oakwood-commons/scafctl/blob/main/static/images/INTER-OFL-LICENSE.txt).
