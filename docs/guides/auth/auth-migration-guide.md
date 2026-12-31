---
title: "Auth Handler Migration Guide"
weight: 70
aliases:
  - "/docs/tutorials/auth-migration-guide/"
---

# Auth Handler Migration Guide

This guide covers the plugin-based auth handler architecture in `scafctl` and how to migrate legacy built-in auth handler configurations and tokens.

## Overview

`scafctl` runs all four official authentication handlers (`entra`, `github`, `gcp`, and `openshift`) as external gRPC plugin processes rather than compiled-in code. This architecture enables independent handler updates, third-party custom handlers, and catalog-based distribution.

## What Changed

### Auto-Resolution

Auth handlers are resolved automatically from the official auth handler registry. When you run `scafctl auth login github`, `scafctl`:

1. Checks the local auth registry and plugin cache for a handler named `github`.
2. Checks the official registry for a catalog reference when no cached binary is present.
3. Auto-fetches and installs the plugin from the catalog.
4. Registers it and proceeds with login.

### Handler Discovery

Use `scafctl get auth-handlers` to inspect all known handlers and their status:

~~~shell
scafctl get auth-handlers
~~~

Output columns:

| Column | Description |
| --- | --- |
| `name` | Handler identifier (`entra`, `github`, `gcp`, `openshift`) |
| `displayName` | Human-readable name |
| `status` | `installed`, `available`, or `not-found` |
| `source` | `plugin` or `catalog` |
| `flows` | Supported authentication flows |
| `loggedIn` | Whether currently authenticated |

### Disabling Auto-Resolution

Disable official auth handler auto-fetching in configuration (or via environment variable) to require all handlers to be pre-installed:

~~~yaml
# ~/.config/scafctl/config.yaml
settings:
  disableOfficialAuthHandlers: true
~~~

Or for a single command:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
SCAFCTL_SETTINGS_DISABLEOFFICIALAUTHHANDLERS=true scafctl auth login github
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
$env:SCAFCTL_SETTINGS_DISABLEOFFICIALAUTHHANDLERS = "true"
try { scafctl auth login github } finally { Remove-Item Env:SCAFCTL_SETTINGS_DISABLEOFFICIALAUTHHANDLERS -ErrorAction SilentlyContinue }
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

For solutions that reference auth handlers, pass `--strict` to `scafctl validate` or `scafctl run solution` so official plugins must be declared in `bundle.plugins`. This fails fast in CI environments when a required handler is not pinned.

## Configuration Changes

### Entra Settings

Entra handler configuration lives under `auth.handlers.entra` (or legacy `auth.entra`):

~~~yaml
auth:
  entra:
    clientId: "your-client-id"
    tenantId: "your-tenant-id"
    defaultScopes:
      - "https://graph.microsoft.com/.default"
~~~

These settings are forwarded to the plugin via the `ConfigureAuthHandler` RPC.

### GitHub Enterprise Server (GHES) Hostname

~~~yaml
auth:
  github:
    hostname: "github.example.com"
    clientId: "your-ghes-client-id"
~~~

### GCP Service Account Impersonation

~~~yaml
auth:
  gcp:
    clientId: "your-client-id"
    impersonateServiceAccount: "sa@project.iam.gserviceaccount.com"
~~~

### Trusted Verification Domains

Third-party (non-official) or custom handlers do **not** inherit the default official trust domains, so declare their device-code verification domains explicitly under the per-handler namespace:

~~~yaml
auth:
  handlers:
    custom-sso:
      trustedVerificationDomains:
        - "sso.example.com"
~~~

## Telemetry

The plugin auth system includes OpenTelemetry instrumentation:

- `auth.plugin.login` -- span for each login operation
- `auth.plugin.status` -- span for each status query
- `auth.plugin.get_token` -- span for each token retrieval
- `auth_plugin_startup_duration_seconds` -- histogram for plugin process startup latency

Use `scafctl auth diagnose` to see startup latency per handler.

## Offline Behavior

When offline, plugin-based handlers behave as follows:

- **Cached tokens**: Token retrieval works normally from the local cache.
- **Login**: Requires network for OAuth flows; PAT and workload/service-principal flows work against their configured endpoints.
- **Auto-fetch**: Downloading a missing plugin requires network; pre-install offline environments with `scafctl plugins install <name> --kind auth-handler` or set `settings.disableOfficialAuthHandlers: true`.

## Token Migration

If upgrading from older token cache layouts, run `scafctl auth migrate` to migrate stored credentials:

~~~shell
scafctl auth migrate
~~~

## Diagnostics

Run `scafctl auth diagnose` for a full health check including:

- Registered handler status and source (`plugin` vs `catalog`)
- Plugin startup latency
- Configuration validation
- Secrets store health (master-key acquisition -- auth token caching depends on it)
- Token cache health and network connectivity
