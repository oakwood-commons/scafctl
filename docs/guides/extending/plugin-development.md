---
title: "Plugin Development Guide"
weight: 10
aliases:
  - "/docs/tutorials/plugin-development/"
---

# Plugin Development Guide

> [!NOTE]
> **This page is an overview.** Detailed plugin development instructions are now part of each extension type's development guide.

## What is a Plugin?

A plugin is a standalone executable that extends scafctl by communicating over gRPC using [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin). Plugins run in separate processes, providing crash isolation and independent distribution.

scafctl supports two types of plugins:

| Plugin Type | Artifact Kind | Interface | Guide |
|-------------|---------------|-----------|-------|
| **Provider Plugin** | `provider` | `plugin.ProviderPlugin` (8 methods) | [Provider Development Guide -- Delivering as a Plugin](provider-development.md#delivering-as-a-plugin) |
| **Auth Handler Plugin** | `auth-handler` | `plugin.AuthHandlerPlugin` (10 methods) | [Auth Handler Development Guide -- Delivering as a Plugin](auth-handler-development.md#delivering-as-a-plugin) |

## Architecture

```mermaid
flowchart LR
  A["<b>scafctl (Host)</b><br/>Discovers &amp; configures plugins<br/>Calls extensions &amp; manages lifecycle"] <-->|"gRPC"| B["<b>Your Plugin</b><br/>Exposes providers &amp; handlers<br/>Executes &amp; calls HostService"]

  classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
  classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
  class A primary
  class B accent
```

Each plugin binary exposes **one** extension type (provider OR auth handler). The handshake cookie determines which type the host expects.

### Plugin Lifecycle

1. **Discovery** -- scafctl finds the plugin binary (via catalog auto-fetch or directory scanning)
2. **Load** -- scafctl starts the plugin process and completes the go-plugin handshake (a handshake version that does not match is refused)
3. **Configure** -- scafctl calls `ConfigureProvider` once per provider with host settings (quiet, color, binary name, HostService broker ID) and its protocol version, and checks the protocol version your plugin reports in the response (see [Protocol versions](#protocol-versions))
4. **Execute** -- scafctl invokes providers as needed (unary or streaming)
5. **Callbacks** -- plugins can call back to the host for secrets and auth tokens via the `HostService` gRPC service
6. **Shutdown** -- scafctl asks the plugin to shut down, force-kills it if it does not exit promptly, and removes the directory that held its socket

On Unix the host passes the plugin a private directory in the `PLUGIN_UNIX_SOCKET_DIR` environment variable (unless you have already set that variable for scafctl, in which case your value is used). Plugins built with the SDK use it automatically. If you implement the go-plugin protocol without the SDK, create your socket inside that directory when the variable is set, so the host can remove it even if your plugin crashes.

### Protocol versions

The plugin SDK reports the protocol version for you, so a plugin built with a
current `scafctl-plugin-sdk` needs to do nothing. The rules scafctl applies:

- A plugin that reports protocol version 2 or later is loaded. A version newer than
  the scafctl in use knows is accepted too, so a newer plugin works with an older
  scafctl.
- A plugin that reports no version, because it was not built with the SDK or does
  not implement `ConfigureProvider`, still loads, with one warning on stderr. A
  future major release will refuse it, so report `protocol_version` in your
  `ConfigureProvider` response (an SDK-built plugin already does).
- A plugin that reports version 1, or whose handshake version does not match the
  scafctl's, is refused with an error that names the plugin and the versions on
  both sides. Rebuild the plugin with a current `scafctl-plugin-sdk`.
- Fields your plugin does not know about, and fields scafctl does not know about,
  are ignored on both sides. Add fields rather than changing them.

See [Plugin Protocol Contract](../../contributing/design/plugin-protocol-contract.md) for the full
compatibility table and the rules for changing the protocol.

## Plugin Discovery

scafctl resolves plugins through two mechanisms:

1. **Catalog Auto-Fetch (Recommended)** — Declare plugins in `bundle.plugins` and scafctl fetches, caches, and loads them automatically:

   ```yaml
   spec:
     bundle:
       plugins:
         - name: my-plugin
           kind: provider          # or "auth-handler"
           version: ">=1.0.0"
   ```

2. **Directory Scanning** — For local development, place plugin binaries in the plugin cache:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
```bash
CACHE_DIR="$(scafctl config paths -q -w '_.name == "Cache"' -e '_[0].path')"
mkdir -p "$CACHE_DIR/plugins"
cp my-plugin "$CACHE_DIR/plugins/"
```
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
```powershell
$cacheDir = scafctl config paths -q -w '_.name == "Cache"' -e '_[0].path'
$pluginDir = Join-Path $cacheDir "plugins"
New-Item -ItemType Directory -Force -Path $pluginDir
Copy-Item my-plugin $pluginDir
```
{{< /shell-pane >}}
{{< /shell-toggle >}}

Directory scanning loads every executable it finds as a plugin of the kind
being scanned. An executable that cannot be loaded, because it does not start,
is not a plugin, or reports an unsupported protocol version, is skipped with a
warning that names it and says why, and the other plugins load as before.

## Plugin CLI Commands

```shell
# Search catalogs for installable provider and auth-handler plugins
scafctl plugins search
scafctl plugins search github --kind provider

# Pre-fetch plugins declared in a solution
scafctl plugins install -f my-solution.yaml

# List cached plugin binaries (remote download cache only)
scafctl plugins list

# Push to a remote registry
scafctl catalog push provider my-plugin@1.0.0 --catalog ghcr.io/myorg
```

> **Note:** `plugins list` shows only plugins fetched from the remote catalog
> cache. Local builds loaded via `--plugin-dir` are not listed. By default it
> shows only the latest cached version of each plugin; pass `--all-versions`
> (or `--all`) to see every cached version. To discover all available versions
> from catalogs (including pre-release), use:
> `scafctl plugins search --all --pre-release`

## Next Steps

- [Extension Concepts](../../concepts/extension-concepts.md) -- Provider vs Auth Handler vs Plugin terminology
- [Provider Development Guide](provider-development.md) -- Build providers (builtin + plugin)
- [Auth Handler Development Guide](auth-handler-development.md) -- Build auth handlers (builtin + plugin)
- [Plugin Auto-Fetching](../packaging/plugin-auto-fetch-tutorial.md) -- Catalog-based distribution and signature verification
