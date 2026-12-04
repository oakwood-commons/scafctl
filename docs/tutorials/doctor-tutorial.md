---
title: "Environment Diagnostics (doctor)"
weight: 67
---

# Environment Diagnostics (`scafctl doctor`)

`scafctl doctor` (also available via the `scafctl diagnose` alias) runs categorized, read-only health checks across your local `scafctl` installation and prints copy-pasteable remediation commands for any warnings or failures.

Instead of running multiple troubleshooting commands separately (`config validate`, `config paths`, `auth diagnose`, `plugins list`, `catalog remote list`), run one command to inspect the entire setup.

## Quick Start

~~~shell
# Run all environment and setup checks (or 'scafctl diagnose')
scafctl doctor

# Run offline with zero outbound network requests (ideal for air-gapped hosts or fast preflight)
scafctl doctor --offline

# Scope checks to one or more subsystem categories (comma-separated or repeated)
scafctl doctor --category mcp
scafctl doctor --category cli,mcp

# Treat warnings as failures in CI pipelines
scafctl doctor --offline --strict
~~~

## Diagnostic Categories

| Category (`--category`) | What It Checks | Example Remediation |
| --- | --- | --- |
| `cli` | Binary version, resolved executable path, package-manager ownership, and managed credential-helper shims (`~/.local/bin/{git,docker}-credential-scafctl`) | `scafctl git-credential install --shim --force` |
| `config` | `config.yaml` YAML syntax and schema validity, active `providers` allowlist/denylist restrictions (`info`), plus read/write permissions on XDG config, data, and cache directories | `scafctl config validate` |
| `secrets` | Master-key accessibility, OS keychain vs env/file fallback backend, and `0600` permissions on `master.key` when present | `chmod 0600 ~/.local/share/scafctl/master.key` |
| `auth` | Registered and cached auth handlers, token expiration, auth environment variables, and HTTPS clock skew (skipped under `--offline`) | `scafctl auth login github` |
| `catalog` | Configured catalog URLs/paths, plugin signature verification policy, and OCI `/v2/` registry reachability (skipped under `--offline`) | `scafctl catalog login registry.example.com` |
| `plugins` | Cached plugin binary OS/architecture header match (`ELF`, `Mach-O`, `PE`) and `solution.lock` consistency when a local solution is auto-discovered | `scafctl lock update` |
| `mcp` | Project and user MCP harness configuration files (`vscode`, `claude`, `cursor`, `opencode`, `agy`) pointing at missing or outdated binary paths | `scafctl mcp init --target vscode --scope project` |

## Structured Output and Interactive Exploration

`scafctl doctor` integrates with `kvx` (`-o`, `-i`, `-e`, `-w`), emitting a homogeneous array of check objects (`status` in `pass|info|warn|fail`, `category`, `check`, `message`, `remediation`):

~~~shell
# Emit machine-readable JSON or YAML
scafctl doctor --offline -o json
scafctl doctor --offline -o yaml

# Filter to warnings and failures with CEL
scafctl doctor --offline -w '_.status in ["warn", "fail"]' -o table

# Browse check cards and remediation steps in the interactive TUI
scafctl doctor -i
~~~

## Exit Codes

| Exit Code | Meaning |
| --- | --- |
| `0` | All checks passed (or produced only `info`/`warn` results without `--strict`; `info` never fails `--strict`) |
| `2` | One or more checks reported `fail`, or `--strict` was set with one or more `warn` results |
| `3` | Unexpected positional arguments or unknown `--category` value |

## Embedder Customization (`RootOptions.DoctorChecks`)

CLIs embedding `scafctl` via `pkg/cmd/scafctl.Root` inherit `<binary> doctor` automatically (with all remediation commands using `RootOptions.BinaryName`) and can register custom environment checks via `RootOptions.DoctorChecks`:

~~~go
rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
    BinaryName: "mycli",
    DoctorChecks: []doctor.Check{
        {
            Name:       "internal-gateway",
            Category:   "network",
            OnlineOnly: true,
            Run: func(ctx context.Context, opts doctor.RunOptions) []doctor.CheckResult {
                return []doctor.CheckResult{{
                    Status:   doctor.StatusPass,
                    Message:  "gateway reachable",
                }}
            },
        },
    },
})
defer cleanup()
~~~
