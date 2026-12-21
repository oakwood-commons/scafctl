---
title: "Embedding Guide: White-Label, Subcommand, Air-Gapped, and Telemetry Setup"
---

# Embedding Guide: White-Label, Subcommand, Air-Gapped, and Telemetry Setup

`scafctl` can be embedded as a Go library in two topologies:

1. **White-label root CLI (`acme ...`)** -- `scafctl.Root` owns the top-level command tree under your organization's binary name, branding, catalogs, auth handlers, and telemetry defaults.
2. **Subcommand-mounted CLI (`acme platform ...`)** -- `scafctl.Root` is mounted as a subcommand (`Use: "platform"`) inside an existing multi-domain CLI while keeping `BinaryName: "acme"` for XDG paths, environment variable prefixes (`ACME_*`), secret namespaces, and telemetry `service.name`.

For catalog merge rules and reserved catalog names (`local` and `official`), see [Embedder Guide: Catalog Default Configuration](embedder-catalog-defaults.md).

## RootOptions Reference for Enterprise & Air-Gapped Embedders

| Field | Default when unset | Purpose |
|---|---|---|
| `BinaryName` | `"scafctl"` | Scopes XDG config/data/cache directories, `<PREFIX>_*` env vars, secret keyring namespace, and default OTel `service.name` |
| `Use` | sanitized `BinaryName` | Overrides Cobra `Use` on the returned command (set `Use: "platform"` when mounting underneath a parent CLI) |
| `Short` / `Long` | built-in scafctl help | Customizes one-line and long Cobra command descriptions |
| `DisabledCommands` | `nil` (all enabled) | Removes top-level commands (e.g. `[]string{"serve", "lsp", "lock"}`) and omits any command groups left empty |
| `GroupCore` .. `GroupServer` | exported constants | Group IDs (`scafctl.GroupCore`, `GroupInspect`, `GroupArtifact`, `GroupConfig`, `GroupPlugin`, `GroupServer`) for attaching custom embedder subcommands |
| `VersionExtra` | `nil` | Stamps the embedder's version as primary `service.version`, MCP `version`, and REST/OpenAPI `version` while recording `scafctl.engine.version` (`engineVersion`) from Go module build info |
| `DisableOfficialCatalog` | `false` | Strips the built-in `official` (`oci://ghcr.io/oakwood-commons`) catalog at runtime and during `config reset` |
| `DisableEmbeddedAuthDefaults` | `false` | Omits built-in `auth.github` and `auth.entra` OAuth client IDs on config bootstrap/reset and login scope fallback |
| `DisableOfficialProviders` | `false` | Prevents automatic OCI resolution of first-party providers from `ghcr.io/oakwood-commons` |
| `DisableOfficialAuthHandlers` | `false` | Prevents automatic OCI resolution of first-party auth handler plugins from `ghcr.io/oakwood-commons` |
| `ErrorFormatter` | `errfmt.Format` | Customizes human-facing CLI error formatting and `Hint:` remediation lines on `stderr` (preserves raw `%w` chains under `--debug`) |
| `PluginEnvAllow` | `nil` (base allowlist only) | Environment variables every provider plugin process may see in addition to the minimal built-in set, merged with the user's `plugins.env.allow`. Exact names or a prefix with one trailing `*` (at most 64); an invalid entry fails the command at startup. Use it to ship defaults for a server, or variables of your own (interactive commands already share the standard proxy and CA bundle variables). It widens the environment only: auth handler and secret access are granted per plugin in `bundle.plugins`. Has no effect for `mcp serve`, which keeps the full host environment. See [Plugin Isolation and Credential Scoping](plugin-isolation.md) |

## Pattern 1: White-Label Enterprise CLI (`acme ...`)

~~~go
package main

import (
	_ "embed"
	"os"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/spf13/cobra"
)

//go:embed defaults.yaml
var acmeDefaults []byte

var (
	version   = "1.4.0"
	commit    = "unknown"
	buildTime = "unknown"
)

func main() {
	scafctl.RegisterDefaults()

	rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		BinaryName: "acme",
		Short:      "Acme internal developer platform CLI",
		VersionExtra: &settings.VersionInfo{
			BuildVersion: version,
			Commit:       commit,
			BuildTime:    buildTime,
		},
		ConfigDefaults:              acmeDefaults,
		DisabledCommands:            []string{"lsp", "lock"},
		DisableOfficialCatalog:      true,
		DisableEmbeddedAuthDefaults: true,
		DisableOfficialProviders:    true,
		DisableOfficialAuthHandlers: true,
		PluginSignaturePolicy: &plugin.SignaturePolicy{
			Mode:              "enforce",
			TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
			TrustedIdentities: []string{"https://github.com/example-org/*"},
		},
	})
	defer cleanup()

	// Add custom commands directly into standard help groups.
	rootCmd.AddCommand(&cobra.Command{
		Use:     "doctor",
		Short:   "Verify enterprise workstation prerequisites",
		GroupID: scafctl.GroupCore,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.Println("ok")
			return nil
		},
	})

	// For standard white-label CLIs without custom Cobra subcommands, call
	// os.Exit(scafctl.Execute(context.Background(), opts)) to get automatic
	// SIGINT/SIGTERM context cancellation (exit code 130), plugin/telemetry
	// cleanup, and RegisterDefaults() out of the box. When attaching custom
	// Cobra subcommands, use Root() directly:
	if err := rootCmd.Execute(); err != nil {
		os.Exit(exitcode.GetCode(err))
	}
}
~~~

Example `defaults.yaml` embedded via `ConfigDefaults`:

~~~yaml
auth:
  entra:
    clientId: "11111111-2222-3333-4444-555555555555"
    tenantId: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
    defaultFlow: interactive
    defaultScopes:
      - openid
      - profile
      - offline_access

catalogs:
  - name: enterprise
    type: oci
    url: oci://registry.example.com/platform-catalog
    authProvider: entra
    discoveryStrategy: auto

settings:
  defaultCatalog: enterprise

telemetry:
  endpoint: "https://otel-gateway.example.com"
  protocol: "http/protobuf"
  caFile: "/etc/ssl/certs/enterprise-root-ca.pem"
  authProvider: "entra"
  authScope: "api://otel-gateway/.default"
  shutdownTimeout: "1500ms"
  headers:
    X-Platform-Channel: "stable"
~~~

## Pattern 2: Subcommand-Mounted CLI (`acme platform ...`)

When mounting `scafctl.Root` inside a larger parent CLI, set `BinaryName: "acme"` and `Use: "platform"`:

~~~go
platformCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
	BinaryName:                  "acme",
	Use:                         "platform",
	Short:                       "Run declarative platform solutions and actions",
	VersionExtra:                &settings.VersionInfo{BuildVersion: version, Commit: commit, BuildTime: buildTime},
	ConfigDefaults:              acmeDefaults,
	DisabledCommands:            []string{"serve", "lsp"},
	DisableOfficialCatalog:      true,
	DisableEmbeddedAuthDefaults: true,
})
defer cleanup()

parentCmd := &cobra.Command{
	Use:   "acme",
	Short: "Acme developer CLI",
}
parentCmd.AddCommand(platformCmd)
~~~

Subcommand-aware behaviors work automatically without extra glue:

- `acme platform --help` and subcommand help print `Use "acme platform options"`.
- `acme platform mcp init` registers `args: ["platform", "mcp", "serve"]` (and `command: ["acme", "platform", "mcp", "serve"]` for OpenCode) and renders `acme platform ...` examples in `SKILL.md`.
- `acme platform git-credential install` writes `!"/path/to/acme" platform git-credential` into gitconfig and writes a forwarding script shim when `--shim` is requested.
- `acme platform credential-helper install` writes a forwarding script shim (`exec "/path/to/acme" platform credential-helper "$@"`) so Docker and Podman route through the `platform` subcommand.

> **Note on process-global default paths:** `scafctl.Root` updates `paths.SetAppName(binaryName)` as the process-wide default for single-binary CLI execution. Callers inspecting paths for multiple app names within one Go process should call the explicit `paths.*For(appName)` functions (`paths.ConfigFileFor`, `paths.DataDirFor`, `paths.AllPathsFor`, etc.).

## Authenticated OTLP/HTTP Telemetry & Privacy Opt-Outs

Enterprise networks frequently inspect TLS traffic via corporate HTTP proxies (`HTTPS_PROXY`) and block unauthenticated HTTP/2 gRPC streams at L7 ingress gateways. Setting `telemetry.protocol: http/protobuf` exports traces (`/v1/traces`), metrics (`/v1/metrics`), and logs (`/v1/logs`) over standard HTTPS using a dedicated transport cloned from `http.DefaultTransport`:

- **Corporate proxies & private PKI**: Honors `HTTPS_PROXY`, `HTTP_PROXY`, and `NO_PROXY`, and appends custom root certificates from `telemetry.caFile`, `telemetry.caCert` (inline PEM in `ConfigDefaults`), or `OTEL_EXPORTER_OTLP_CERTIFICATE` onto the system root pool.
- **Zero-secret authentication**: `telemetry.authProvider` (for example `"entra"` or `"entra@work"`) acquires a cached bearer token non-interactively within `1s` via `telemetry.authScope`. If the user has not logged in yet or no valid cached token is available (unless an explicit `Authorization` header is configured), exports are skipped locally without sending unauthenticated collector requests -- telemetry never triggers interactive login prompts or cold-start remote plugin downloads.
- **Silent, bounded CLI exit**: Unreachable collectors time out silently within `telemetry.shutdownTimeout` (default `1500ms`) with OTel SDK internal error logging suppressed unless `--debug` is set.
- **Standard user & CI opt-outs**: Any of the following disables remote export even when an embedder configures a default `telemetry.endpoint`:
  - `telemetry.enabled: false` in user `config.yaml` or `config.d`
  - `DO_NOT_TRACK=1` (any non-empty value other than `"0"` or `"false"`)
  - `OTEL_SDK_DISABLED=true`
  - `<PREFIX>_TELEMETRY_DISABLED=true` (for example `ACME_TELEMETRY_DISABLED=true`)

## Version Provenance (`service.version` + `scafctl.engine.version`)

When an embedder imports `scafctl` as a Go module without custom `-X` ldflags on `pkg/settings.VersionInformation` and passes `RootOptions.VersionExtra`:

- OTel resources set `service.version` to `VersionExtra.BuildVersion` and `scafctl.engine.version` to the `github.com/oakwood-commons/scafctl` module version read via `runtime/debug.ReadBuildInfo()`.
- `mcp serve --info` and the `get_version` MCP tool emit both `version` and `engineVersion`.
- `serve` (`/`, `/health`, `/v1/admin/info`, and OpenAPI `info.version`) and `get openapi` report `VersionExtra.BuildVersion` alongside `engineVersion`.

## Reference OpenTelemetry Collector Gateway Configuration

Deploy a central OpenTelemetry Collector gateway behind your ingress so embedded CLIs never hold vendor API keys (Grafana Cloud, Datadog, Azure Monitor, or Splunk):

~~~yaml
extensions:
  oidc:
    issuer_url: "https://login.microsoftonline.com/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee/v2.0"
    audience: "api://otel-gateway"

receivers:
  otlp:
    protocols:
      http:
        endpoint: "0.0.0.0:4318"
        auth:
          authenticator: oidc
      grpc:
        endpoint: "0.0.0.0:4317"
        auth:
          authenticator: oidc

processors:
  memory_limiter:
    check_interval: 1s
    limit_mib: 512
  attributes/redact:
    actions:
      - key: http.request.header.authorization
        action: delete
      - key: db.statement
        action: delete
  batch:
    send_batch_size: 1024
    timeout: 5s

exporters:
  # Vendor-neutral OTLP upstream (Grafana Tempo / Mimir / Loki, Honeycomb, etc.)
  otlphttp/grafana:
    endpoint: "https://otlp-gateway.grafana.example.com/otlp"
    headers:
      Authorization: "Basic ${env:GRAFANA_OTLP_BASIC_AUTH}"

  # Optional: Datadog exporter (otelcol-contrib)
  # datadog:
  #   api:
  #     key: "${env:DD_API_KEY}"
  #     site: "datadoghq.com"

  # Optional: Azure Monitor exporter (otelcol-contrib)
  # azuremonitor:
  #   connection_string: "${env:APPLICATIONINSIGHTS_CONNECTION_STRING}"

  # Optional: Splunk HEC / SignalFx exporter (otelcol-contrib)
  # splunk_hec:
  #   token: "${env:SPLUNK_HEC_TOKEN}"
  #   endpoint: "https://splunk-hec.example.com:8088/services/collector"

service:
  extensions: [oidc]
  pipelines:
    traces:
      receivers: [otlp]
      processors: [memory_limiter, attributes/redact, batch]
      exporters: [otlphttp/grafana]
    metrics:
      receivers: [otlp]
      processors: [memory_limiter, attributes/redact, batch]
      exporters: [otlphttp/grafana]
    logs:
      receivers: [otlp]
      processors: [memory_limiter, attributes/redact, batch]
      exporters: [otlphttp/grafana]
~~~
