---
title: "Plugins"
weight: 9
aliases:
  - "/docs/design/plugins/"
---

# Plugins

## Purpose

Plugins are the extension mechanism for scafctl. They allow external binaries to contribute functionality to the system in a controlled, versioned, and discoverable way.

The primary purpose of plugins is to supply providers and auth handlers. "Plugin" is an internal implementation term - users interact with "providers" and "auth handlers" as catalog artifact kinds.

---

## Terminology

- **Plugin**: Internal term for a go-plugin binary. Not exposed to users.
- **Provider Artifact**: A plugin binary distributed via the catalog that exposes one or more providers. Users push/pull "providers" not "plugins".
- **Auth Handler Artifact**: A plugin binary distributed via the catalog that exposes one or more auth handlers.

---

## What a Plugin Is

A plugin is an external process that implements one or more scafctl extension interfaces and communicates with scafctl over RPC.

Plugins are:

- Discovered and loaded at runtime
- Versioned independently from scafctl
- Isolated from the core process
- Capable of exposing multiple providers or auth handlers

scafctl uses [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin) to manage plugin lifecycle, transport, and isolation.

---

## What a Plugin Is Not

A plugin is not:

- A provider itself
- A resolver
- An action
- A workflow engine
- A scripting environment

Plugins do not participate directly in execution graphs. They only expose capabilities that scafctl invokes.

---

## Primary Use: Provider and Auth Handler Distribution

Plugins exist primarily to distribute providers and auth handlers.

Under this model:

- Providers define behavior (data fetching, transformations, actions)
- Auth handlers define authentication flows (Entra, GitHub, custom identity providers)
- Plugin binaries package these capabilities
- scafctl orchestrates execution

A plugin may expose one or more providers OR one or more auth handlers (not both).

---

## Catalog Artifact Kinds

When distributed via the catalog, plugins are categorized by their purpose:

| Artifact Kind | Description | Repository Path |
| -------------- | ------------- | ----------------- |
| `provider` | go-plugin binary exposing providers | `/providers/` |
| `auth-handler` | go-plugin binary exposing auth handlers | `/auth-handlers/` |

Users interact with these as distinct artifact kinds:

```bash
# Push a provider artifact
scafctl catalog push provider aws-provider@1.0.0 --catalog ghcr.io/myorg

# Pull a provider artifact  
scafctl catalog pull ghcr.io/myorg/providers/aws-provider@1.0.0

# Push an auth handler artifact
scafctl catalog push auth-handler okta-handler@1.0.0 --catalog ghcr.io/myorg

# Pull an auth handler artifact
scafctl catalog pull ghcr.io/myorg/auth-handlers/okta-handler@1.0.0
```

---

## Why Plugins Exist (Instead of Built-ins Only)

Plugins exist to:

- Avoid baking all providers into scafctl
- Enable third-party and internal extensions
- Allow providers and auth handlers to evolve independently
- Isolate failures and crashes
- Support multiple languages via gRPC boundaries
- Keep the core binary small and stable

This mirrors patterns used by Terraform, Vault, Nomad, and Packer.

---

## Built-in Boundary Rule

A provider stays built-in when **any** of the following apply:

1. **Core engine dependency** -- The provider imports `pkg/celexp` or
   `pkg/gotmpl`. These packages are tightly coupled to the host's expression
   and template engines; serializing their state across a gRPC boundary is
   impractical.
2. **Serialization-dominated cost** -- The provider's execution is
   sub-microsecond with zero I/O and no external dependencies. The ~2-6ms
   gRPC round-trip overhead would represent a 10,000x+ penalty, making the
   plugin boundary pure waste.
3. **Orchestration coupling** -- The provider requires direct access to
   internal host state (e.g., the solution graph, resolver context mutations)
   that cannot be exposed through `HostService` callbacks.

All other providers default to plugin distribution. This keeps the core binary
small while ensuring providers that are inherently host-coupled or
performance-critical remain in-process.

### Current Built-in Providers

| Provider | Reason |
| ---------- | -------- |
| `cel` | Imports `pkg/celexp` (rule 1) |
| `go-template` | Imports `pkg/gotmpl` (rule 1) |
| `validation` | Imports `pkg/celexp` for CEL-based validation rules (rule 1) |
| `static` | Sub-microsecond, zero I/O data passthrough (rule 2) |
| `parameter` | Sub-microsecond, zero I/O context lookup (rule 2) |
| `http` | General-purpose; kept built-in for bootstrap (no plugin infra needed to fetch plugins) |
| `file` | General-purpose; kept built-in for bootstrap |
| `debug` | Development utility, zero external deps |
| `message` | Terminal output only, coupled to host writer |
| `solution` | Orchestration coupling -- invokes nested solution runs (rule 3) |

### Built-in Providers in bundle.plugins

Declaring a built-in provider in `bundle.plugins` is unnecessary and
triggers the `builtin-in-bundle-plugins` lint warning. At runtime the
plugin fetcher silently skips built-in entries before catalog resolution
(they are already pre-registered), so the solution still works -- but the
declaration is misleading and adds unnecessary noise.

Only declare **external** (catalog-distributed) providers in
`bundle.plugins`. Built-in providers are always available without an
explicit plugin declaration.

---

## Plugin Architecture

### Dependencies

- **External**: hashicorp/go-plugin (gRPC-based plugin system)
- **External**: google.golang.org/grpc (gRPC for plugin communication)
- **External**: google.golang.org/protobuf (Protocol buffers)

scafctl uses go-plugin with gRPC-based handshake.

Protocol buffer definition for plugin communication (abridged). The full definition is `plugin/proto/plugin.proto` in the `github.com/oakwood-commons/scafctl-plugin-sdk` module, not in this repository; `pkg/plugin/testdata/proto-schema.golden` records its schema. See [Plugin Protocol Contract](plugin-protocol-contract.md).

```protobuf
syntax = "proto3";
package plugin;
option go_package = "github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto";

// PluginService is the provider plugin service.
service PluginService {
  rpc GetProviders(GetProvidersRequest) returns (GetProvidersResponse);
  rpc GetProviderDescriptor(GetProviderDescriptorRequest) returns (GetProviderDescriptorResponse);
  rpc ConfigureProvider(ConfigureProviderRequest) returns (ConfigureProviderResponse);
  rpc ExecuteProvider(ExecuteProviderRequest) returns (ExecuteProviderResponse);
  rpc ExecuteProviderStream(ExecuteProviderRequest) returns (stream ExecuteProviderStreamChunk);
  rpc DescribeWhatIf(DescribeWhatIfRequest) returns (DescribeWhatIfResponse);
  rpc ExtractDependencies(ExtractDependenciesRequest) returns (ExtractDependenciesResponse);
  rpc StopProvider(StopProviderRequest) returns (StopProviderResponse);
}

// AuthHandlerService is the auth handler plugin service.
service AuthHandlerService {
  rpc GetAuthHandlers(GetAuthHandlersRequest) returns (GetAuthHandlersResponse);
  rpc ConfigureAuthHandler(ConfigureAuthHandlerRequest) returns (ConfigureAuthHandlerResponse);
  rpc Login(LoginRequest) returns (stream LoginStreamMessage);
  rpc Logout(LogoutRequest) returns (LogoutResponse);
  rpc GetStatus(GetStatusRequest) returns (GetStatusResponse);
  rpc GetToken(GetTokenRequest) returns (GetTokenResponse);
  rpc ListCachedTokens(ListCachedTokensRequest) returns (ListCachedTokensResponse);
  rpc PurgeExpiredTokens(PurgeExpiredTokensRequest) returns (PurgeExpiredTokensResponse);
  rpc StopAuthHandler(StopAuthHandlerRequest) returns (StopAuthHandlerResponse);
  rpc DetectAvailableFlows(DetectAvailableFlowsRequest) returns (DetectAvailableFlowsResponse);
  rpc ActivateServerMode(ActivateServerModeRequest) returns (ActivateServerModeResponse);
  rpc GetGroups(GetGroupsRequest) returns (GetGroupsResponse);
}

// HostService is a callback service that plugins can invoke on the host.
// Registered via the go-plugin GRPCBroker so plugins can access host-side
// resources (secrets, auth) that cannot be serialized.
service HostService {
  rpc GetSecret(GetSecretRequest) returns (GetSecretResponse);
  rpc SetSecret(SetSecretRequest) returns (SetSecretResponse);
  rpc DeleteSecret(DeleteSecretRequest) returns (DeleteSecretResponse);
  rpc ListSecrets(ListSecretsRequest) returns (ListSecretsResponse);
  rpc GetAuthIdentity(GetAuthIdentityRequest) returns (GetAuthIdentityResponse);
  rpc ListAuthHandlers(ListAuthHandlersRequest) returns (ListAuthHandlersResponse);
  rpc GetAuthToken(GetAuthTokenRequest) returns (GetAuthTokenResponse);
  rpc GetAuthGroups(GetAuthGroupsRequest) returns (GetAuthGroupsResponse);
  rpc PromptAuthResponse(PromptAuthResponseRequest) returns (PromptAuthResponseResponse);
}
```

### RPC Lifecycle

| Phase | RPC | Direction | When |
| ------- | ----- | ----------- | ------ |
| Discovery | `GetProviders` | host -> plugin | On plugin load |
| Schema | `GetProviderDescriptor` | host -> plugin | After discovery |
| Configuration | `ConfigureProvider` | host -> plugin | Once after load, before any execution |
| Execution | `ExecuteProvider` | host -> plugin | On provider invocation |
| Streaming | `ExecuteProviderStream` | host -> plugin | When IOStreams are available |
| Dry-run | `DescribeWhatIf` | host -> plugin | During `run solution --dry-run` |
| Dependencies | `ExtractDependencies` | host -> plugin | During DAG construction |
| Shutdown | `StopProvider` | host -> plugin | Reserved for aborting in-flight work; the host does not call it. A plugin is ended by killing its client (see Process Cleanup) |
| Callbacks | `HostService.*` | plugin -> host | Anytime during execution |

### Auth Handler RPC Lifecycle

| Phase | RPC | Direction | When |
| ------- | ----- | ----------- | ------ |
| Discovery | `GetAuthHandlers` | host -> plugin | On plugin load |
| Configuration | `ConfigureAuthHandler` | host -> plugin | Once after load, before any auth calls |
| Authentication | `Login` | host -> plugin | On `auth login` |
| Authentication | `Logout` | host -> plugin | On `auth logout` |
| Authentication | `GetStatus` | host -> plugin | On `auth status` |
| Token | `GetToken` | host -> plugin | On token request |
| Token | `ListCachedTokens` | host -> plugin | On cache listing |
| Token | `PurgeExpiredTokens` | host -> plugin | On cache cleanup |
| Groups | `GetGroups` | host -> plugin | On group membership lookup (`auth token --decode`, `HostService.GetAuthGroups`) |
| Shutdown | `StopAuthHandler` | host -> plugin | Reserved for releasing handler resources; the host does not call it. A plugin is ended by killing its client (see Process Cleanup) |
| Callbacks | `HostService.*` | plugin -> host | Anytime during handler operations |

### ConfigureProvider

Called once after plugin load with host-side configuration:

- `quiet` / `no_color` -- terminal output preferences
- `binary_name` -- the CLI binary name (e.g. "scafctl" or an embedder name)
- `settings` -- extensible key-value JSON settings
- `host_service_id` -- GRPCBroker service ID for HostService callbacks
- `protocol_version` -- the host's provider plugin protocol version (`PluginProtocolVersion`, currently 3), for feature detection by the plugin

The response's `protocol_version` is the version the plugin reports, which the host checks against the versions it supports. See [Protocol Version Check](#protocol-version-check).

### ConfigureAuthHandler

Called after auth handler plugin load (and re-sent when the effective auth profile or runtime overrides change), using the same configuration model as `ConfigureProvider`:

- `handler_name` -- which auth handler to configure (multi-handler plugins)
- `quiet` / `no_color` -- terminal output preferences
- `binary_name` -- the CLI binary name (e.g. "scafctl" or an embedder name)
- `settings` -- extensible key-value JSON settings
- `host_service_id` -- GRPCBroker service ID for HostService callbacks
- `protocol_version` -- the host's auth handler plugin protocol version (`AuthHandlerPluginProtocolVersion`, currently 2), for feature detection by the plugin
- `host_capabilities` -- optional host features advertised at configure time
  (see below)
- `auth_callback_pages` -- optional pre-rendered browser OAuth callback HTML
  documents (`success_html` and `failure_html`, each capped at 256 KiB) for
  deferred-completion interactive logins (see
  [Custom Browser Authentication Pages](auth-callback-pages.md))

The response includes a `protocol_version` field, which the host checks like the provider one (see [Protocol Version Check](#protocol-version-check)), and optional `diagnostics` (repeated `Diagnostic` messages) for structured warning/error reporting.

#### Host Capabilities

The `host_capabilities` field of `ConfigureAuthHandlerRequest` advertises
optional host features so handlers can rank login flows before the first
`Login` call. The current capability:

- `prompt_auth_response` -- the host implements `HostService.PromptAuthResponse`
  and can collect a pasted OAuth redirect URL from the user during a login.
  In remote sessions (DevSpaces, Codespaces) the browser redirect cannot reach
  the machine running the plugin, so the user pastes the URL they landed on;
  handlers may use this to rank interactive flows (authorization code + PKCE)
  ahead of device code. Plugins consult it via
  `ProviderConfig.SupportsPromptAuthResponse()`.

### StopAuthHandler

Lets an auth handler plugin release resources for a named handler. The RPC carries only the `handler_name`. The host does not currently call it: shutting a plugin down is `Kill()` on its client (see Process Cleanup). If the plugin does not implement `StopAuthHandler` (older plugins), a caller that does invoke it should treat the `Unimplemented` gRPC status as success.

### Process Cleanup

A plugin is a separate process that ignores SIGINT, so nothing but the host will ever stop it. The host's guarantees:

- **Graceful first.** `Client.Kill()` (and `AuthHandlerClient.Kill()`) asks the plugin's go-plugin server to shut down and allows two seconds for it to exit and close its own socket; only a plugin that does not exit in time is force-killed. This holds while a call is still blocked in the plugin.
- **The host owns the socket directory.** On Unix the host creates a private `plugin-dir*` directory under the temp directory per plugin, passes it as `PLUGIN_UNIX_SOCKET_DIR`, and deletes it in `Kill()`. A plugin that crashes, is killed, or fails its handshake cannot delete its own socket; the host-owned directory is what keeps that from leaving a file behind. Where the path would be too long for a socket, on Windows (TCP), and when `PLUGIN_UNIX_SOCKET_DIR` is already set in the host's environment (an operator's choice, which is honored and whose directory is never deleted), the plugin creates its socket itself.
- **Failure leaves nothing.** A failed start kills the plugin and removes the directory before the error is returned.
- **Owners release what they hold.** `Pool` and `VersionPool` kill managed plugins on `Shutdown`; a client handed to an already-closed pool via `Adopt` is killed rather than dropped; `api.Server.Start` releases its pool and preloaded clients on every exit path, after in-flight requests drain.

Plugins not built on the SDK should create their socket inside `PLUGIN_UNIX_SOCKET_DIR` when it is set.

### GetGroups

Called when the host resolves group memberships for an authenticated user (for example, `scafctl auth token <handler> --decode` when a JWT carries a `_claim_names.groups` overage, or `HostService.GetAuthGroups` callbacks from provider plugins). `GetGroupsRequest` carries `handler_name`, the resolved `profile`, and per-request JSON `settings` bytes for that profile so long-lived plugin processes stay profile-isolated without re-running `ConfigureAuthHandler`. Plugins that do not implement `plugin.AuthGroupsProvider` (including pre-v0.19.0 plugin binaries) return gRPC `Unimplemented`, which the host maps to `auth.ErrGroupsNotSupported`.

### HostService Callbacks

Plugins that need host-side resources (secrets, auth tokens) use the `HostService` callback service. The host registers this service via the go-plugin GRPCBroker during plugin startup.

| Callback | Purpose |
| ---------- | --------- |
| `GetSecret` / `SetSecret` / `DeleteSecret` / `ListSecrets` | Access the host's secret store |
| `GetAuthIdentity` | Retrieve identity claims from the host's auth registry |
| `ListAuthHandlers` | List available auth handlers (filtered by AllowedAuthHandlers) |
| `GetAuthToken` | Retrieve a valid access token from the host's auth registry |
| `GetAuthGroups` | Retrieve the authenticated user's group memberships |
| `PromptAuthResponse` | Collect a pasted OAuth redirect URL from the user during an interactive login |

Plugins access HostService via a client injected during `ConfigureProvider`.

`GetAuthGroups` returns the authenticated user's group memberships (as
ObjectIDs) for the named handler, resolving an empty name to the default
handler and forwarding `profile` (or resolving the host's active profile via
`ProfileResolverFunc`). Group membership is served by a separate paginated callback rather
than being folded into `GetAuthIdentity`'s `Claims`: Microsoft Entra emits a
`_claim_names.groups` overage (instead of a `groups` claim) once a user belongs
to more than 200 groups, so the full list must be fetched out of band. The
callback requires the resolved handler to implement the `auth.GroupsProvider`
interface; handlers that do not implement it return an actionable error rather
than an empty list. As with the other auth callbacks, the request is gated by
`AllowedAuthHandlers`.

`PromptAuthResponse` asks the host to prompt the user for the redirect URL of
an authorization code + PKCE login and returns the validated redirect URL
(normalizing scheme-less loopback pastes when `redirect_uri` uses `http://`). It
is valid only during an active `Login` for the calling handler; outside a
login or in a non-interactive session (no terminal, piped stdin, MCP/CI) the
host returns `Unavailable`, and hosts that predate the RPC return
`Unimplemented` (plugins detect it with `IsUnimplemented` and fall back to
another flow). The host writes the prompt text itself -- it displays the
plugin-supplied `authorization_url` (shape-checked: https with a host, or
http on loopback; held to the handler's `trustedVerificationDomains` like
device-code URLs), asks the user to paste the address they landed on, and
validates the paste against the expected `redirect_uri` prefix (required: a
missing or non-absolute `redirect_uri` is rejected with `InvalidArgument`).
Each auth plugin client gets its own broker, so one plugin cannot answer
another handler's prompt window; `--quiet` or any non-terminal
stdin/stdout/stderr disables the prompt. The pasted value (which
carries an authorization code) is never echoed or logged at any verbosity, and a
canceled RPC (the plugin's own localhost callback arrived first) stops the
prompt without leaving a reader on the terminal. In scafctl the gate is the
`AuthPromptBroker` window opened by the auth handler login wrapper; embedders
wire it via `HostServiceDeps.PromptBroker` and the interactive prompt itself
via `auth.WithPasteBack`.

### Diagnostics and Exit Codes

The `ExecuteProviderResponse` carries structured `Diagnostic` messages alongside the output. Each diagnostic includes a severity level, a summary, an optional detail string, and an optional attribute path. This allows plugins to report multiple warnings or errors in a single response.

An `exit_code` field on the response enables plugins to propagate typed exit codes back to the host. The host maps these to scafctl's `exitcode.ExitError` type so that callers can distinguish between different failure modes.

### Streaming Fallback

When IOStreams are available in the execution context, scafctl attempts `ExecuteProviderStream` first. If the plugin returns `ErrStreamingNotSupported`, the host transparently falls back to unary `ExecuteProvider`. This allows plugins to opt into streaming incrementally without breaking non-streaming hosts.

### Protocol Version Check

Two version numbers apply, and they are different things:

- The **handshake version** of hashicorp/go-plugin (provider 1, auth handler 2) is announced by the plugin on stdout before any RPC. go-plugin refuses a mismatch, and the host reports it as a handshake-stage failure that names the plugin and both versions. These numbers are frozen: changing one breaks every existing plugin, so protocol evolution never uses them.
- The **application protocol version** travels in the `protocol_version` field of `ConfigureProvider` and `ConfigureAuthHandler`. The host sends its own (provider 3, auth handler 2) so a plugin can enable or disable features, and reads the one the plugin reports. This is a check, not a negotiation: nothing is agreed between the two sides. A plugin reporting 2 or more is accepted (newer versions than the host knows included, noted at debug level), a plugin reporting 0 or not implementing Configure is accepted with a one-time warning, and a plugin reporting 1 or a negative value is refused.

A refused plugin is stopped, anything it registered is taken back, and the failure is reported as a handshake-stage error with an actionable message; the process exit code for a plugin that cannot be used is the same as for one that fails to start (8). Unknown protobuf fields are tolerated silently in both directions. The full contract, including the compatibility table, the messages, and the rules for changing the protocol, is in [Plugin Protocol Contract](plugin-protocol-contract.md).

### Descriptor Caching

The plugin client caches provider descriptors after the first `GetProviderDescriptor` call to avoid repeated gRPC round-trips. The cache is protected by a `sync.RWMutex` for safe concurrent access. Descriptors are immutable once loaded.

### gRPC Message Size

scafctl configures both `MaxCallRecvMsgSize` and `MaxCallSendMsgSize` on the gRPC dial options. The default is **64 MB** (`67108864` bytes). This replaces the gRPC library default of 4 MB and accommodates legitimately large provider inputs (e.g., a large HCL file) or large outputs.

Adjust via config when needed:

```yaml
plugins:
  grpcMaxMessageSize: 134217728  # 128 MB
```

Or with the CLI:

```bash
scafctl config set plugins.grpcMaxMessageSize 134217728
```

> **Note**: This limit applies only to the host side (the client's dial options). The plugin server side has a separate default from the gRPC library. For very large messages, both the host config and the plugin SDK's server options must be tuned. See [Plugin Protocol Efficiency](plugin-protocol-efficiency.md) for background.

### Resolver Context and the gRPC Boundary

scafctl resolves all `expr:`, `rslvr:`, and `tmpl:` ValueRefs in the solution **before** making any gRPC call. Plugins receive fully resolved, concrete input values. The resolver context (`_` map) is **not** sent to plugins.

This is intentional and correct:

- **Providers declare an input schema via `Descriptor()`.** That schema is the API contract. Inputs validated against the schema are the only data providers should need.
- **The engine does the resolution work.** By the time a plugin is called, all dependencies are resolved. Passing `_` would be redundant data that bypasses the schema.
- **Keeping `_` off the wire eliminates a class of gRPC `ResourceExhausted` errors** for solutions with large accumulated resolver data (see [issue #451](https://github.com/oakwood-commons/scafctl/issues/451)).

Built-in providers (CEL, go-template, validation, static, parameter) run in-process and can access the resolver context directly via `ResolverContextFromContext(ctx)`. Plugin providers must declare all their dependencies as explicit inputs.

### Schema Round-Trip

Provider descriptors carry both structured `Schema`/`OutputSchemas` fields and raw JSON bytes (`raw_schema`, `raw_output_schemas`). The raw bytes are preferred for lossless round-tripping of `jsonschema.Schema`; the structured fields serve as a backward-compatible fallback for older plugins.

### Official Catalog

scafctl appends an official OCI catalog (`ghcr.io/oakwood-commons`) to the catalog chain by default. This provides access to officially maintained provider and auth handler plugins.

To disable:

```yaml
settings:
  disableOfficialCatalog: true
```

### Official Provider Short Names

Provider short names expand to the official catalog, similar to how Terraform
expands a bare provider name to its default registry. scafctl keeps a
hardcoded registry of official providers distributed as external plugins.

**Official providers**: `directory`, `env`, `exec`, `git`, `github`, `hcl`,
`identity`, `kubeconfig`, `metadata`, `secret`, `sleep`

**Classification** (the same at run, package, and lint time):

| Reference | `bundle.plugins` entry | Resolves from |
| --- | --- | --- |
| Built-in provider | Not needed (a declaration is ignored and warned about) | The binary |
| Official provider | Optional; declare it to set a version constraint or defaults | The `official` catalog |
| Any other provider | Required; `source` is optional | `source.registry`, `source.built: true`, or -- with no `source` -- the catalog chain (first match) |

An official short name (no `source`) is only ever looked up in the `official`
catalog. It never walks the catalog chain, so a locally built or corporate
plugin cannot shadow an official provider. To use one of those, declare it
with `source.built: true` or `source.registry`.

A non-official short name is resolved through the catalog chain: the local
catalog first (including locally built plugins), then the configured catalogs
in order. The first catalog with a version matching the constraint wins, and
`scafctl package solution` records the resolved catalog, version, and digest
in `solution.lock`. When the same name may exist in more than one catalog,
pin it with `source.registry` or commit the lock file.

**Resolution flow** for `provider: hcl` with no `bundle.plugins` entry:

1. scafctl classifies `hcl` as an official provider
2. An implicit dependency is added at the registry's default version, bound to
   the `official` catalog
3. The plugin is fetched from `ghcr.io/oakwood-commons/providers/hcl` (or the
   cache), registered, and execution continues
4. `scafctl package solution` records the implicit dependency in
   `solution.lock` and vendors it like any declared plugin

**Errors**:

- A reference that is not built in, not official, and not declared fails
  preparation before any fetch. Lint reports it as `missing-provider`, with a
  paste-ready `bundle.plugins` entry as the suggestion.
- A declared non-official short name that no catalog in the chain provides
  fails at fetch time with the catalogs that were searched.

**Key properties**:

- Zero configuration for official providers
- The `--strict` flag on `run solution` / `run resolver` disables implicit
  resolution: every official provider must be declared in `bundle.plugins`
  (a declared short name still resolves from the `official` catalog)
- Embedders can override or extend the official list via
  `RootOptions.OfficialProviders`
- `settings.disableOfficialProviders: true` empties the official list, so every
  external provider must be declared (a declaration without a `source`
  resolves through the catalog chain)
- `settings.disableOfficialCatalog: true` removes the `official` catalog;
  official providers must then be declared, and a declared official short name
  resolves through the catalog chain (for example from an internal mirror)

**Strict mode** (`--strict`):

Use in CI/CD to enforce explicit plugin declarations:

~~~bash
scafctl run solution -f solution.yaml --strict
~~~

This fails if any official provider is referenced without a `bundle.plugins`
declaration, ensuring all dependencies are declared for reproducibility.

Conceptually:

- scafctl discovers a plugin binary
- scafctl starts it and completes the handshake
- scafctl configures it and checks the protocol version it reports
- Plugin advertises capabilities
- scafctl registers providers exposed by the plugin
- Providers are invoked through gRPC

The plugin process lifecycle is managed entirely by scafctl.

---

## Plugin Capabilities

Plugins expose providers or auth handlers that support full lifecycles:

**Provider plugins** support:

- **Discovery**: Advertise provider names and descriptors
- **Configuration**: Receive host-side settings (quiet, color, binary name)
- **Execution**: Synchronous and streaming execution modes
- **Dry-run**: Describe what would happen without executing (WhatIf)
- **Dependency extraction**: Custom dependency graph participation
- **Host callbacks**: Access secrets and auth tokens from the host

**Auth handler plugins** support:

- **Discovery**: Advertise handler names, flows, and capabilities
- **Configuration**: Receive host-side settings and HostService access
- **Authentication**: Login, logout, and status checking
- **Token management**: Token retrieval, cache listing, and expiry purging
- **Host callbacks**: Access secrets and auth identity from the host

Future capability types may include:

- Provider sets
- Schemas
- Validation helpers

However, plugins should not become a generic execution environment. Any new capability must align with scafctl core concepts.

---

## Provider Exposure Model

A plugin declares the providers it implements.

Conceptual example:

~~~text
plugin: scafctl-provider-api
provides:
  - provider: api
  - provider: http
~~~

Each provider exposed by a plugin:

- Has a stable name and version
- Declares capabilities (from, transform, validation, authentication, action)
- Declares an input schema (with typed parameters)
- Declares output schemas per capability for the `Data` property within `ProviderOutput`
- Provides catalog metadata (description, category, tags, examples, maintainers)
- Is invoked deterministically

scafctl treats built-in providers and plugin-provided providers identically. All providers expose a `ProviderDescriptor` that includes identity, versioning, schemas, capabilities, and catalog information.

---

## Invocation Flow

When a provider is used:

1. scafctl resolves all inputs
2. scafctl validates inputs against the provider schema
3. scafctl invokes the provider via gRPC (streaming when IOStreams are available, otherwise unary)
4. The plugin executes provider logic (optionally calling HostService for secrets/auth)
5. Provider returns `ProviderOutput` containing data, warnings, and metadata
6. scafctl validates output against the provider's output schema for the current capability
7. scafctl continues orchestration

Providers never see unresolved CEL, templates, or resolver references. All provider responses use the standardized `ProviderOutput` structure.

---

## Plugin Discovery

Plugins are discovered via multiple mechanisms:

- The local catalog (built or pulled plugins)
- Configured plugin directories on disk
- Explicit configuration
- Environment-based paths
- Solution dependencies (automatically fetched from remote catalogs)

When a solution declares plugin dependencies (under `bundle.plugins`):

```yaml
bundle:
  plugins:
    - name: aws-provider
      kind: provider
      version: "^1.5.0"
      defaults:
        region: us-east-1
```

scafctl will:

1. Resolve the plugin from its bound catalog: the declared `source`
   (`source.registry`, or the local catalog for `source.built: true`), the
   official catalog for an official short name, or the catalog chain (local
   first, then configured catalogs; first match) for any other short name
2. Pull missing plugins and cache them
3. Validate version constraints are met
4. Load the plugin binary
5. Apply plugin defaults (shallow-merged beneath inline inputs)

See [catalog-build-bundling.md](catalog-build-bundling.md) for the full design of `bundle.plugins`, including the `kind` field, ValueRef-aware defaults, and lock file integration.

Discovery does not execute plugins. Execution occurs only when a provider is invoked.

---

## Versioning and Compatibility

Plugins declare:

- Their provider versions (`Descriptor.Version`)
- The application protocol version they speak, in the response to `ConfigureProvider` or `ConfigureAuthHandler`

The handshake version is checked whenever a plugin process starts. The protocol
version a plugin reports is checked when scafctl configures the plugin, which
happens when it loads the plugin to use it: a plugin that is only probed, to list
its providers or auth handlers, is not configured and not checked.

- A plugin that reports a protocol version below the minimum (2), or whose
  handshake version differs, is refused: it is stopped, nothing it registered is
  kept, and the failure names the plugin, the versions on both sides, and how to
  fix it.
- A plugin that reports no version is accepted with a one-time warning; a future
  major release will refuse it.
- A plugin that reports a newer version than scafctl knows is accepted.
- Protobuf fields scafctl does not know are ignored; fields a plugin does not
  know are ignored by the plugin.

The schema evolves by adding fields and RPCs only. See
[Plugin Protocol Contract](plugin-protocol-contract.md) for the compatibility
table, the exact behavior for older and newer plugins, and the rules for
changing the protocol.

---

## Security Model

Plugins are isolated processes.

Security properties:

- No direct memory access to scafctl
- Explicit gRPC boundaries
- No implicit filesystem or network access beyond what the plugin implements
- Providers are the only exposed surface
- All inputs validated before sending to plugin
- Schema validation at scafctl boundary
- Type checking for all parameters

Plugin execution is explicit and auditable.

---

## Why Plugins Are Not a Separate Concept from Providers

Conceptually:

- Providers define behavior
- Plugins deliver providers

Introducing plugins as a separate user-facing concept would add unnecessary indirection.

Users reason about:

- Providers
- Actions
- Resolvers

Plugins are an implementation detail that enables extensibility.

---

## Design Constraints

- Plugins must not orchestrate execution
- Plugins must not resolve data
- Plugins must not mutate scafctl state
- Plugins may only expose declared capabilities
- Providers remain the sole execution primitive

## Notes

- Plugins use hashicorp/go-plugin (same as Terraform, Vault, Packer)
- gRPC communication provides language flexibility (Go, Python, Rust, etc.)
- Plugin providers and built-in providers are indistinguishable to users
- Plugins are the primary extensibility mechanism
- Plugin crashes are handled gracefully: the host surfaces an error, and the process and its socket are cleaned up (see Process Cleanup)
- Plugin directory is configurable
- Plugins may expose multiple providers
- Provider names must be unique across built-ins and plugins

---

## Auto-Fetch & Runtime Loading

When a solution declares plugin dependencies under `bundle.plugins`, scafctl automatically fetches missing binaries from configured catalogs at runtime.

### Architecture

| Component | Package | Responsibility |
| ----------- | --------- | ---------------- |
| **Fetcher** | `pkg/plugin/fetcher.go` | Orchestrates fetch + cache + registration |
| **Cache** | `pkg/plugin/cache.go` | Content-addressed binary cache under `$XDG_CACHE_HOME/scafctl/plugins/` |
| **ChainCatalog** | `pkg/catalog/chain.go` | Tries catalogs in order (local → remote OCI) |
| **PluginFetcher** | `pkg/catalog/plugin_fetcher.go` | Platform-aware binary extraction from catalog artifacts |
| **Platform** | `pkg/plugin/platform.go` | Detects OS/arch, generates cache keys |

### Flow

1. Solution is loaded with `bundle.plugins` entries
2. `Fetcher.FetchPlugins()` iterates declared plugins
3. For each plugin, the cache is checked first (by name + version + platform digest)
4. On cache miss, the plugin is fetched from its bound catalog: the declared
   `source`, the `official` catalog for an official short name, or -- for any
   other short name -- `ChainCatalog`, which queries configured catalogs in
   order and uses the first match
5. `PluginFetcher` extracts the platform-specific binary from the OCI artifact
6. Binary is stored in the content-addressed cache (atomic write, `0o755`)
7. `RegisterFetchedPlugins()` adds cached paths to the plugin registry

### CLI Commands

- **`scafctl plugins install`** — Pre-fetch plugin binaries from catalogs before a build or run
- **`scafctl plugins list`** — List cached plugin binaries with digest, size, and platform info.
  By default shows only the latest cached version per name+platform (matching
  `catalog list`'s dedupe behavior); pass `--all-versions` (or `--all`) to show
  every cached version.

Both commands live in `pkg/cmd/scafctl/plugins/`.

### Cache Layout

```
$XDG_CACHE_HOME/scafctl/plugins/
└── <sha256-digest>/           # Content-addressed binary
```

See the [Plugin Auto-Fetching Tutorial](../../guides/packaging/plugin-auto-fetch-tutorial.md) for a complete walkthrough.

---

## Multi-Platform Support via OCI Image Index

Plugin binaries are platform-specific — a Linux x86-64 binary cannot run on
macOS ARM64. To distribute a single plugin that works across OS/architecture
combinations, scafctl supports **OCI image indexes** (fat manifests).

### Architecture

| Component | Package | Responsibility |
| ----------- | --------- | ---------------- |
| **MultiPlatform helpers** | `pkg/catalog/multiplatform.go` | Platform↔OCI conversion, index matching |
| **StoreMultiPlatform** | `pkg/catalog/local_multiplatform.go` | Store multi-platform artifact as image index |
| **FetchByPlatform** | `pkg/catalog/local_multiplatform.go` | Fetch correct platform binary from image index |
| **PlatformAwareCatalog** | `pkg/catalog/plugin_fetcher.go` | Interface for catalogs with image index support |
| **package plugin** | `pkg/cmd/scafctl/packagecmd/plugin.go` | CLI for packaging multi-platform artifacts |

### OCI Image Index Structure

A multi-platform plugin is stored as an OCI image index referencing
per-platform image manifests:

```
image index (application/vnd.oci.image.index.v1+json)
├── platform: linux/amd64
│   └── manifest → config + binary layer
├── platform: darwin/arm64
│   └── manifest → config + binary layer
└── platform: windows/amd64
    └── manifest → config + binary layer
```

### Platform Resolution Strategy

When `PluginFetcher.FetchPlugin()` is called:

1. **OCI image index** — If the catalog implements `PlatformAwareCatalog`,
   try `FetchByPlatform()` which resolves the platform from the image index.
   If the artifact IS an image index but the platform is missing, return
   `PlatformNotFoundError` (no fallback — the artifact is explicitly
   multi-platform).

2. **Annotation matching** (legacy) — Fall back to listing artifacts and
   matching the `dev.scafctl.plugin.platform` annotation on individual
   manifests.

3. **Direct fetch** — Fall back to fetching the artifact directly
   (single-platform artifacts without platform metadata).

### Supported Platforms

- `linux/amd64`
- `linux/arm64`
- `darwin/amd64`
- `darwin/arm64`
- `windows/amd64`
- `windows/arm64`

### Building Multi-Platform Artifacts

```bash
scafctl package plugin \
  --name my-provider \
  --kind provider \
  --version 1.0.0 \
  --platform linux/amd64=./dist/linux-amd64/my-provider \
  --platform darwin/arm64=./dist/darwin-arm64/my-provider
```

See the [Multi-Platform Plugin Build Tutorial](../../guides/extending/multi-platform-plugin-build.md) for a complete walkthrough.

---

## Signature Verification

Plugin binaries fetched from catalogs can be verified using
[Sigstore/cosign](https://docs.sigstore.dev/) keyless signatures. This protects
against supply chain attacks by ensuring that only binaries signed by trusted
identities are loaded.

### Verification Modes

| Mode | Behavior |
| ------ | ---------- |
| `off` (default) | Digest-only verification; no signature check |
| `warn` | Verify signature; log a warning on failure but continue |
| `enforce` | Verify signature; fail on missing or invalid signature |

### Configuration

Set the verification policy in `~/.config/scafctl/config.yaml`:

```yaml
plugins:
  signatures:
    mode: "warn"
    trustedIssuers:
      - "https://token.actions.githubusercontent.com"
    trustedIdentities:
      - "https://github.com/oakwood-commons/*"
```

| Field | Description |
| ------- | ------------- |
| `mode` | `off`, `warn`, or `enforce` |
| `trustedIssuers` | OIDC token issuers whose signing certificates are trusted |
| `trustedIdentities` | Glob patterns matching the certificate subject/identity |

Both `trustedIssuers` and `trustedIdentities` must have at least one entry when
mode is `warn` or `enforce`.

### How It Works

1. A plugin binary is fetched from a catalog as an OCI artifact
2. If signature verification is enabled, the verifier queries the Sigstore
   transparency log (Rekor) for a cosign signature on the artifact
3. The signing certificate is validated against Fulcio root certificates
4. The certificate's OIDC issuer and subject identity are matched against the
   policy's `trustedIssuers` and `trustedIdentities`
5. On success, the `SignatureResult` records the issuer, identity, and timestamp
6. On failure, the policy mode determines whether execution is blocked (`enforce`)
   or continues with a warning (`warn`)

### Keyless Signing (Sigstore)

scafctl uses Sigstore's keyless signing model:

- No private keys to manage or rotate
- Signing certificates are issued by Fulcio using short-lived OIDC tokens
- Signatures are recorded in the Rekor transparency log
- Verification checks certificate validity, OIDC issuer, and subject identity

This is the same model used by projects like Kubernetes and npm for supply chain
security.

### Build Tag Gating

The cosign verification library is behind a Go build tag (`cosign`) to avoid
pulling heavy dependencies into the default binary:

- **With cosign**: `go build -tags cosign` -- full Sigstore verification
- **Without cosign** (default): a stub verifier returns `ErrCosignNotAvailable`

When the stub is active and mode is `warn`, a warning is logged. When mode is
`enforce`, execution fails with a clear error indicating the binary needs to be
rebuilt with the `cosign` tag.

### Embedder Override

Embedders can enforce a signature policy programmatically via `RootOptions`:

```go
opts := &scafctl.RootOptions{
    PluginSignaturePolicy: &plugin.SignaturePolicy{
        Mode:              plugin.SignatureModeEnforce,
        TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
        TrustedIdentities: []string{"https://github.com/my-org/*"},
    },
}
```

This takes precedence over user configuration, allowing embedders to enforce
stricter policies without relying on user-managed config files.

### Context Propagation

The signature policy flows through the context:

1. `RootOptions.PluginSignaturePolicy` (embedder override, highest priority)
2. `plugin.SignaturePolicyFromContext(ctx)` (set via `WithSignaturePolicy`)
3. `config.Plugins.Signatures` (user configuration, lowest priority)

The `prepare.BuildPluginFetcherWithConfig` function resolves the policy using
this priority chain.

---

## Version Pinning

When multiple versions of a plugin provider are cached locally, users can pin
execution to a specific version. This is essential during plugin development
and testing workflows where different versions must be compared.

### Pinning Mechanisms

| Mechanism | Scope | Example |
| ----------- | ------- | --------- |
| `name@version` positional syntax | Single `run provider` invocation | `scafctl run provider hcl@0.5.0 content='variable "x" {}'` |
| `--plugin-version` flag | Single `run provider` invocation | `scafctl run provider hcl --plugin-version 0.5.0 content='variable "x" {}'` |
| `bundle.plugins[].version` | Solution-level constraint | `version: "0.5.0"` or `version: "^1.0.0"` |
| MCP `plugin_version` parameter | Single `run_provider` tool call | `"plugin_version": "0.5.0"` |

### Resolution Strategy

1. Parse `name@version` from the positional argument (splits on last `@`)
2. If `--plugin-version` flag is also set, the flag takes precedence
3. Look up the exact version in the local plugin cache (`pkg/plugin/cache.go`)
4. If the version is not cached, return an error -- no fallback to latest

The `@` syntax is parsed by `parseProviderNameVersion()` in the CLI layer.
A bare `@` at position 0 (e.g., `@latest`) is treated as a name with no version.

### Implementation

| Component | Package | Role |
| ----------- | --------- | ------ |
| `parseProviderNameVersion` | `pkg/cmd/scafctl/run/provider.go` | Splits `name@version` |
| `RegisterCachedPluginVersion` | `pkg/plugin/fetcher.go` | Loads exact version from cache |
| `PluginVersion` field on `ProviderOptions` | `pkg/cmd/scafctl/run/provider.go` | Carries version through CLI |
| `ensureProvider(ctx, name, version...)` | `pkg/mcp/tools_provider.go` | MCP version-aware resolution |

### Visibility

Plugin versions are visible through:

- `scafctl plugins list` -- shows version column for cached plugins (latest per
  name+platform by default; `--all-versions`/`--all` shows every cached version)
- `scafctl get provider -o json` -- includes version for all providers
- `scafctl catalog list --kind provider --all-versions` -- shows all available versions
- MCP `list_providers` tool -- returns version field per provider

Pre-release versions are hidden by default in `catalog list`. A warning indicates
how many were filtered and suggests `--pre-release` to reveal them.

### Behavior Without Pinning

When no version is specified, the latest cached version is used. The resolution
order is:

1. Exact version match (when pinned)
2. Latest cached version matching platform (default)
3. Auto-fetch from the plugin's source if not cached (`source.registry`,
   the local build for `source.built`, the official catalog for an official
   short name, or the catalog chain for any other short name)

---

## Summary

Plugins are the extensibility layer of scafctl. They exist to supply providers in an isolated, versioned, and scalable way using go-plugin. Plugins are not a new execution model or abstraction. They are the mechanism by which providers are distributed and invoked, keeping the core system small, stable, and extensible.

Plugins are distributed through the catalog system as OCI artifacts, enabling:

- Versioned plugin releases with semantic versioning
- Multi-platform support (linux/amd64, darwin/arm64, etc.)
- Offline distribution via `scafctl save/load`
- Automatic dependency resolution when solutions declare required plugins
