---
title: "API Plugin Lifecycle"
weight: 30
---

# API Plugin Lifecycle

How the scafctl REST API server manages provider plugin processes.

---

## Problem

The CLI spawns plugin processes per-invocation and kills them when the command
exits. This model does not work for a long-running API server because:

- Spawning a gRPC process per HTTP request is expensive (~5-50ms fork+exec,
  plus Go runtime bootstrap at ~10-20MB per process).
- Under load, per-request spawning leads to PID exhaustion, file descriptor
  limits, and memory pressure.
- If cleanup fails (crash, timeout), zombie processes accumulate.

---

## Solution: Plugin Pool

The API server uses a **plugin pool** (`pkg/plugin.Pool`) that manages shared,
long-lived plugin processes with lazy initialization and idle eviction.

### Lifecycle Overview

~~~text
Server Start
  |-- Pre-load official providers (directory, env, git, ...; exec denied by default)
  |-- Adopt pre-loaded clients into the VersionPool as pinned entries
  '-- Start idle eviction goroutine

Request (POST /solutions/run, /render, /dryrun)
  |-- Load solution from URL
  |-- pool.Ensure(ctx, sol.Bundle.Plugins)
  |     |-- Plugin already in pool and healthy? --> no-op (hot path, ~100ns)
  |     |-- Plugin not in pool? --> fetch binary --> spawn --> register
  |     '-- Plugin dead? --> evict, re-spawn on next Ensure
  |-- Execute solution using shared provider registry
  '-- Return response (plugin stays alive for subsequent requests)

Idle (no requests for idle timeout)
  '-- Eviction goroutine: kill idle plugins, unregister from registry

Server Shutdown
  '-- pool.Shutdown() --> kill all managed plugin processes
~~~

---

## Two Categories of Plugins

### Official Providers (Eager & Pinned)

The official providers extracted from the monorepo (directory, env, git,
github, hcl, identity, metadata, secret, sleep; `exec` is denied by default in
API server mode unless explicitly opted in) are pre-loaded at server startup.
Their gRPC processes start immediately, are registered via `Adopt` as **pinned**
entries so the 5-minute idle eviction sweep never evicts them, and live for the
server's lifetime until `Shutdown()` terminates all child processes cleanly.

This ensures zero cold-start latency across idle periods and fail-fast behavior
-- if a provider binary is missing or broken, the server logs a warning at
startup.

Preloaded providers start with a sanitized environment and **no grants**: no
auth handler, no user secret, and only the environment variables the operator
lists under `plugins.env.allow`. A pinned process is shared by every request,
so it is reused only by requests whose declaration grants the plugin nothing. A
request whose `bundle.plugins` entry grants one of them something replaces it
while it is idle (the replacement is no longer pinned) when the server's plugin
policy lets the replacement start, and is refused with `ErrPluginGrantsConflict`
(HTTP 409) while it is in use. When the policy does not (external plugins
disabled, the plugin not on the allowlist), the request is refused with the
policy error (HTTP 403) and the preloaded process keeps serving every other
request. See
[Plugin Isolation and Credential Scoping](plugin-isolation.md#pooled-plugin-processes).

### External Plugins (Lazy)

External plugins declared in a solution's `bundle.plugins` section are loaded
on-demand when a request references them. The pool:

1. Checks if the plugin is already running and healthy.
2. If not, fetches the binary from the catalog, spawns the process with the
   declaration's grants (`env`, `authHandlers`, `secrets`; default deny when it
   lists none), registers its providers into the shared registry.
3. Keeps the process alive for subsequent requests that grant the plugin exactly
   the same things; a request with different grants replaces an idle process or
   is refused while it is in use.
4. Evicts after the idle timeout if no requests use it.

---

## Pool Configuration

The pool accepts three options, which can be tuned via server options:

| Option | Default | Description |
|--------|---------|-------------|
| `idleTimeout` | 5 minutes | Kill plugins unused for this duration. 0 disables eviction. |
| `maxPlugins` | 50 | Maximum concurrent external plugin processes. 0 is unlimited. |
| `healthCheckInterval` | 30 seconds | Background health check frequency. 0 checks only on use. |

---

## Concurrency Model

- The pool uses a `sync.Mutex` for the entry map and per-entry mutexes for
  state transitions.
- gRPC is multiplexed -- a single plugin process handles concurrent requests
  from multiple goroutines without spawning additional processes.
- If two requests call `pool.Ensure()` for the same new plugin simultaneously,
  only one spawn occurs. The second waiter blocks on a `ready` channel until
  the first completes.
- Entries with `refCount > 0` (acquired by in-flight requests) are never
  evicted.

---

## Health and Recovery

- **Ping**: `pool.Ping(ctx, name)` issues a lightweight `GetProviders` RPC to
  verify the plugin process is alive.
- **Dead detection**: If a gRPC call fails, the pool marks the entry as dead,
  unregisters its providers, and kills the process.
- **Recovery**: The next `pool.Ensure()` call for a dead plugin evicts the old
  entry and spawns a fresh process.

---

## Shutdown

`pool.Shutdown()` is called from `Server.Shutdown()`, and `Server.Start()` releases
the pool and any preloaded clients on every exit path, once in-flight requests
have drained (a signal, a cancelled server context, a failure to listen, invalid
TLS configuration):

1. Stops the eviction goroutine.
2. Marks the pool as closed (rejects new `Ensure` calls with `ErrPoolClosed`).
3. Kills all managed plugin processes.

A client handed to a pool that is already closed (`Adopt`) is killed rather than
dropped, because nothing else holds a reference that could stop it.

---

## Error Handling

| Scenario | Behavior | HTTP Status |
|----------|----------|-------------|
| Plugin binary not in catalog | `Ensure()` returns error | 502 Bad Gateway |
| Plugin not allowed, denied by policy, external plugins disabled, or a local build (`ErrPluginNotAllowed`, `ErrPluginDenied`, `ErrExternalDisabled`, `ErrLocalBuildNotAllowed`) | Rejected before fetch | 403 Forbidden |
| Dependency names a registry the server has no catalog for (`prepare.ErrUnconfiguredCatalog`, `ErrUnconfiguredRegistry`) | Rejected before fetch | 403 Forbidden |
| Dependency's source is malformed or contradicts its catalog (`solution.ErrInvalidPluginSource`, `ErrCatalogConflict`) | Rejected before fetch | 400 Bad Request |
| Plugin process crashes on spawn | Entry marked dead, error returned | 502 Bad Gateway |
| Plugin crashes mid-request | gRPC error propagates; pool marks dead | 502 Bad Gateway |
| Pool at max capacity | `ErrPoolFull` returned | 503 Service Unavailable |
| Context cancelled during fetch | Respects `ctx.Done()`, cleans up | 504 Gateway Timeout |
| Plugin already registered (builtin) | `Ensure()` is a no-op | -- |

---

## Comparison With CLI

| Aspect | CLI | API Server |
|--------|-----|------------|
| Plugin scope | Per-invocation | Shared across requests |
| Official providers | Fetched per `scafctl run` | Pre-loaded at startup, adopted into pool |
| External plugins | Fetched + killed per run | Lazy-loaded, pooled, idle-evicted |
| Cleanup | `defer` chain in `prepare.SolutionFromLoader()` | `pool.Shutdown()` on server stop |
| Concurrency | Single-threaded | gRPC multiplexing, mutex-protected |

---

## Key Files

| File | Purpose |
|------|---------|
| `pkg/plugin/pool.go` | Pool implementation |
| `pkg/plugin/pool_test.go` | Pool unit tests and benchmarks |
| `pkg/api/server.go` | `WithServerPluginPool` option, pool shutdown |
| `pkg/api/context.go` | `PluginPool` field on `HandlerContext` |
| `pkg/api/endpoints/solutions.go` | `pool.Ensure()` calls in run/render/dryrun |
| `pkg/cmd/scafctl/serve/serve.go` | Pool creation, official provider adoption |

---

## Design Decisions

**Why not per-request spawn (Terraform model)?**
Terraform is a CLI tool -- each `terraform apply` is a short-lived process.
Spawning per HTTP request recreates the CGI anti-pattern: expensive, not
scalable, and prone to resource exhaustion.

**Why not pure long-lived without eviction (Grafana model)?**
For official providers this is fine (they are always needed). But external
plugins may be used by a single solution -- keeping them alive indefinitely
wastes resources. Idle eviction balances availability with resource efficiency.

**Why a single shared registry instead of per-request clones?**
Providers are stateless -- the same gRPC process safely handles concurrent
calls. Cloning the registry per request would add overhead without benefit.
The first-loaded-wins behavior for version conflicts matches CLI semantics.

---

## Security

Running external executables and host-facing providers from HTTP requests
introduces significant risk. The API server applies layered mitigations
configured under `apiServer.plugins` and `apiServer.sandbox` in `config.yaml`:

~~~yaml
apiServer:
  plugins:
    allowExternal: false                   # default -- only pre-loaded official providers
    deniedPlugins: [exec]                  # default when omitted; set [] to clear
    allowedPlugins: [internal/my-plugin]   # explicit catalog/plugin allowlist
    allowedCatalogs: [internal]            # restrict fetch sources
  sandbox:
    allowedEnvPrefixes: [APP_PUBLIC_]      # empty (default) denies all host env reads
    allowedUpstreamHosts:                  # optional outbound HTTP host allowlist
      - https://api.example.com
      - "*.internal.example.com"
~~~

### 1. External Plugins Disabled by Default

`allowExternal: false` (the default) causes the pool to reject any plugin not
pre-loaded (adopted) at startup. Pre-loaded official providers that pass the
`deniedPlugins` check are adopted as pinned entries and remain usable while
external plugin loading is disabled.

### 2. Default Plugin Denylist (`deniedPlugins`)

When `deniedPlugins` is omitted (`nil`), the API server defaults to
`["exec"]`, preventing `exec` from being pre-loaded at startup or loaded on
demand (`403 Forbidden` via `ErrPluginDenied`). Entries support both
unqualified names (`"exec"`, blocking across all catalogs) and
catalog-qualified patterns (`"official/exec"`, `"official/*"`).

Precedence rules:
- Setting `deniedPlugins: []` clears the implicit default denylist.
- Listing an explicit non-wildcard entry (`"exec"` or `"official/exec"`) in
  `allowedPlugins` overrides the **implicit** default deny without clearing
  other protections.
- An **explicit** `deniedPlugins` entry always wins over `allowedPlugins`.

### 3. Plugin Name Allowlist (`allowedPlugins`)

When `allowedPlugins` is non-empty, only listed `catalog/plugin` (or
`catalog/*`) entries may be loaded. Requests referencing unlisted plugins
receive a `403 Forbidden` response.

### 4. Catalog Allowlist (`allowedCatalogs`)

`allowedCatalogs` restricts which configured catalogs the fetcher may pull
binaries from. If a solution references a plugin in an unlisted catalog, the
fetch is rejected before any download occurs.

### 5. Locally Built Plugins Rejected

The server's fetcher is built with `DisallowLocalBuilds`, so it only runs
plugins published to a registry, never ones built on the server host (for
example with `build plugin`). Local builds are excluded from plugin
resolution, so a short name always resolves against remote catalogs and a
stray local build cannot shadow a published plugin. A solution that pins a
`source.built` plugin, a lock entry locked from a local build, or a dependency
bound to the reserved `local` catalog is rejected with `ErrLocalBuildNotAllowed`
(`403 Forbidden`), whether or not a local catalog is configured; publish the
plugin to a registry and reference it from there. Cached binaries are served
only when attributable to a configured remote catalog -- a cache entry with no
recorded origin, or a lock entry whose origin is empty or not a configured
remote, is fetched fresh and re-checked instead. This is not configurable.

### 6. Environment Variable Sanitization & API Runtime Sandboxing

Plugin processes spawned by the pool inherit only a fixed allowlist of
environment variables: PATH, HOME, TMPDIR, USER, LANG, LC_ALL, TZ, the Windows
counterparts, and the go-plugin protocol variables (ports, magic cookie), plus
the variables the operator lists under `plugins.env.allow` and the plugin's own
`bundle.plugins[].env` grants. All other variables (including credentials,
tokens, proxy and CA bundle settings, and application-prefixed vars) are stripped
via `WithSanitizedEnv()`; the pool shares none of them on its own, so the operator
lists what the plugins need under `plugins.env.allow`.
Auth handler and user secret access is default deny and granted per plugin in
`bundle.plugins` (`authHandlers`, `secrets`).

In addition, every HTTP request handled by `api.Server` executes under
`runmode.API` with built-in sandboxing:
- **Go templates (`pkg/gotmpl`)**: `env` and `expandenv` functions are
  hard-disabled regardless of global `goTemplate.allowEnvFunctions`.
- **`env` provider (`apiServer.sandbox.allowedEnvPrefixes`)**: host environment
  variable reads and prefix listings are denied by default when
  `allowedEnvPrefixes` is empty, and restricted strictly to matching variable
  name prefixes when configured (also exposed programmatically via
  `api.IsEnvVarAllowed`).
- **`parameter` provider**: `file://` parameter values are rejected in API mode.
- **`file` and `directory` providers**: `read`, `exists`, `write`, `merge`,
  `delete`, `write-tree`, `state_*`, `list`, `mkdir`, `rmdir`, and `copy` paths
  are confined strictly within the request's staged workspace/bundle directory
  (and configured `action.outputDir`), rejecting host absolute paths, `..`
  traversal, and symlink escapes.
- **`http` provider and `parameter` `type: fetch`**: when
  `apiServer.sandbox.allowedUpstreamHosts` is configured, initial requests,
  redirects (checked prior to dialing each hop), pagination, and HTTP state
  operations are restricted to matching hosts or `scheme://host` origins.

### Key Files

| File | Security Role |
|------|---------------|
| `pkg/plugin/allowlist.go` | `AllowedPlugin`, `DeniedPlugin`, `DenyPolicy` precedence |
| `pkg/plugin/versionpool.go` | `VersionPool`, `WithVersionPoolDeniedPlugins`, pinned `Adopt` entries |
| `pkg/plugin/pool.go` | `Pool`, `WithDisableExternal`, `WithAllowedPlugins`, `WithDeniedPlugins` |
| `pkg/plugin/client.go` | `WithSanitizedEnv`, `safePluginEnv`, `pluginCmdSanitized` |
| `pkg/plugin/fetcher.go` | `AllowedCatalogs`, `checkCatalogAllowed`, `DisallowLocalBuilds` |
| `pkg/config/types.go` | `APIPluginConfig` and `APISandboxConfig` structs |
| `pkg/cmd/scafctl/serve/serve.go` | Wires config values into pool, preload, and fetcher |
