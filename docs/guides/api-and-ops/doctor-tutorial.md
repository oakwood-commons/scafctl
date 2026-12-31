---
title: "Environment Diagnostics (doctor)"
weight: 60
aliases:
  - "/docs/tutorials/doctor-tutorial/"
---

# Environment Diagnostics (`scafctl doctor`)

`scafctl doctor` runs categorized, read-only health checks across your local `scafctl` installation and prints full untruncated details plus copy-pasteable remediation commands for any warnings or failures.

Instead of running multiple troubleshooting commands separately (`config validate`, `config paths`, `auth diagnose`, `plugins list`, `catalog remote list`), run one command to inspect the entire setup.

## Quick Start

~~~shell
# Run all environment and setup checks
scafctl doctor

# Show only warnings and failures (prints a concise pass summary when healthy)
scafctl doctor --problems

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
| `cli` | Binary version, resolved executable path, package-manager ownership, duplicate binaries on `PATH` (`PATH` shadowing), online release freshness (skipped under `--offline` or dev builds), and managed credential-helper shims (`~/.local/bin/{git,docker}-credential-scafctl`) | `scafctl update` or `scafctl git-credential install --shim --force` |
| `config` | `config.yaml` YAML syntax and schema validity, active `providers` allowlist/denylist restrictions (`info`), `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY` URL syntax and effective `httpClient.trustedProxy` / `httpClient.trustProxyResolution` state, `SSL_CERT_FILE`/`SSL_CERT_DIR`/`telemetry.caFile` PEM readability (only shown when configured), plus read/write permissions on XDG config, data, and cache directories | `scafctl config validate` or `scafctl config set httpClient.trustedProxy true; scafctl config set httpClient.trustProxyResolution true` |
| `secrets` | Master-key accessibility, OS keychain vs env/file fallback backend, and `0600` permissions on `master.key` when present | `chmod 0600 ~/.local/share/scafctl/master.key` |
| `auth` | Registered and cached auth handlers, token expiration, auth environment variables, and HTTPS clock skew (skipped under `--offline`) | `scafctl auth login github` |
| `catalog` | Configured catalog URLs/paths, plugin signature verification policy, effective OCI credential source (configured `authProvider` handler, environment variable, Docker/Podman config, native store, or anonymous -- also reported under `--offline`), and OCI `/v2/` registry reachability (skipped under `--offline`) | `scafctl catalog login registry.example.com` |
| `plugins` | Cached plugin OS/architecture header match (`ELF`, `Mach-O`, `PE`), offline cache hygiene (reclaimable older versions and legacy flat-layout entries reported as `info`), online outdated plugin checks (skipped under `--offline`), and `solution.lock` consistency when a local solution is auto-discovered | `scafctl plugins update <name> --kind <kind>`, `scafctl plugins prune`, or `scafctl lock update` |
| `mcp` | Project and user MCP harness configuration files (`vscode`, `claude`, `cursor`, `opencode`, `agy`) pointing at missing or outdated binary paths | `scafctl mcp init --target vscode --scope project` |

## Filtering and Output Formats

By default (non-interactive `auto` mode), `scafctl doctor` prints an unboxed, category-grouped checklist with full untruncated messages and inline `-> <command>` remediation directly beneath each warning or failure.

Explicit output modes (`-o table`, `-o list`, `-o tree`, `-o json`, `-o yaml`, `-e`, and interactive `-i`) render through `kvx`:

- `-o table` prints a bordered table grouped by category plus a `Remediation:` footer containing full untruncated messages and copy-pasteable `-> <command>` fixes for every `warn` or `fail` row.
- `-i` opens the interactive TUI with grouped check cards and a split detail view.

Use `--problems` to hide passing and informational rows while keeping the full check summary and exit code:

~~~shell
# Show only warnings and failures in the default unboxed checklist
scafctl doctor --problems

# Combine with --offline and JSON output (emits [] when healthy)
scafctl doctor --offline --problems -o json
~~~

## Structured Output and Interactive Exploration

`scafctl doctor` integrates with `kvx` (`-o`, `-i`, `-e`, `-w`), emitting a homogeneous array of check objects (`status` in `pass|info|warn|fail`, `category`, `check`, `message`, `remediation`):

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Emit a bordered kvx table with Remediation footer
scafctl doctor --offline -o table

# Emit machine-readable JSON or YAML
scafctl doctor --offline -o json
scafctl doctor --offline -o yaml

# Filter with CEL (combines with --problems)
scafctl doctor --offline -w '_.status in ["warn", "fail"]' -o table
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Emit a bordered kvx table with Remediation footer
scafctl doctor --offline -o table

# Emit machine-readable JSON or YAML
scafctl doctor --offline -o json
scafctl doctor --offline -o yaml

# Filter with CEL (combines with --problems)
scafctl doctor --offline -w '_.status in ["warn", "fail"]' -o table
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

> **PowerShell note:** Single-quoted inner double quotes target PowerShell 7.3+ (`Standard` mode); on PowerShell 5.1 or `Legacy` mode, escape inner quotes as `\"`.

Browse check cards and remediation steps in the interactive TUI:

~~~shell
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
