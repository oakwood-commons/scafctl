---
title: "Plugin Protocol Contract"
weight: 41
aliases:
  - "/docs/design/plugin-protocol-contract/"
---

# Plugin Protocol Contract

This document defines the contract between the scafctl host and its plugin
processes: what each side may rely on, what the host does when a plugin is older
or newer than it, and what plugin authors must do when they change the protocol.
It covers provider plugins (`PluginService`) and auth handler plugins
(`AuthHandlerService`), plus the callbacks plugins make to the host
(`HostService`). For the architecture around it, see [Plugins](plugins.md).

The contract is enforced by tests (see [How the contract is tested](#how-the-contract-is-tested)),
not only described here: a change that breaks it fails the build.

## Where the wire schema lives

The protobuf schema is not in this repository. It is `plugin/proto/plugin.proto`
in the `github.com/oakwood-commons/scafctl-plugin-sdk` module, which the host and
every SDK-built plugin both compile against. Which SDK release scafctl builds
against is the version in `go.mod`.

Because the schema arrives as a dependency, a schema change reaches scafctl as a
dependency bump. To make such a change a conscious decision, the schema is
checked in as a golden file, `pkg/plugin/testdata/proto-schema.golden`: every
service and RPC, every message with each field's number, name, type, repeated,
map and oneof, reserved numbers, and every enum. `TestProtoSchema_MatchesGolden`
renders the same description from the protobuf descriptors the SDK registers and
fails, with a line diff, when the two differ. After reviewing the change against
this document (is it additive?), regenerate the file:

~~~bash
go test ./pkg/plugin -run TestProtoSchema_MatchesGolden -update
~~~

The host builds every message from the SDK's generated types, so what it sends
conforms to the schema by construction. `TestWireConformance_*` checks it on the
wire anyway: it captures the bytes of every message the host sends and receives,
for every RPC of all three services, and decodes each one against the published
descriptors, failing on any field the schema does not define.

## Two version layers

Two numbers decide whether a host and a plugin can work together. They are
checked at different times and fail in different ways.

| | Handshake version | Application protocol version |
| --- | --- | --- |
| Defined by | go-plugin `HandshakeConfig.ProtocolVersion`, in the SDK, re-exported as `plugin.HandshakeConfig` and `plugin.AuthHandlerHandshakeConfig` | `PluginProtocolVersion` and `AuthHandlerPluginProtocolVersion` in the SDK, re-exported by `pkg/plugin` |
| Current values | provider 1, auth handler 2 | provider 3, auth handler 2 |
| Carried by | the plugin's first line of stdout, before any RPC | the `protocol_version` field of the `Configure` RPC, in both directions |
| Checked | when the process starts, by go-plugin | when the host configures the plugin, by the host |
| Fails as | `*plugin.HandshakeVersionError` | `*plugin.ProtocolVersionError` |
| Meaning | which generation of the plugin interface the binary speaks | a floor below which the host no longer supports a plugin, and a hint to either side about the other's capabilities |

### The handshake numbers are frozen

The handshake versions (provider 1, auth handler 2) never change to signal
protocol evolution. A new value would make go-plugin refuse every plugin built
before the change, at the cookie layer, before any message is exchanged, with no
chance to degrade gracefully. All evolution therefore happens in the application
protocol, which tolerates it. The only reason to change a handshake version is a
deliberate, announced break of every existing plugin, and that is a major
release.

go-plugin reports a mismatch only as text:
`incompatible API version with plugin. Plugin version: N, Client versions: [M]`.
The host recognizes it and reports it as a `HandshakeVersionError` that names the
plugin and both versions and says how to fix it. A go-plugin upgrade that rewords
the message is caught by the tests that start a real plugin with a mismatched
handshake.

### The application protocol version

The host sends its version in `ConfigureProviderRequest.protocol_version` (the
provider constant, currently 3) and in `ConfigureAuthHandlerRequest.protocol_version`
(the auth handler constant, currently 2). The plugin reports its own in
`protocol_version` of the response. Both directions are plain information: a
plugin may read the host's version to switch features on or off, and the host
reads the plugin's version to decide whether it will use the plugin at all.

One quirk shapes the rules below. Every published SDK server answers Configure
with `PluginProtocolVersion` (the provider constant), including the auth handler
server. So an auth handler plugin built with a current SDK reports 3 even though
the auth handler constant is 2. The host's notion of "the newest version it
knows" is therefore the larger of the two constants (3), for both kinds of
plugin, so that no current auth handler plugin looks newer than the host.

### History

Checked against the published SDK sources:

| SDK releases | Provider handshake | Provider protocol | Auth handshake | Auth protocol constant |
| --- | --- | --- | --- | --- |
| v0.1.1 to v0.4.0 | 1 | 2 | 1 | none |
| v0.5.0 to v0.16.0 | 1 | 2 | 2 | 2 |
| v0.17.0 onward | 1 | 3 | 2 | 2 |

The provider protocol version was never 1. Version 3 added two fields, both
additive (`ExecuteProviderRequest.settings` and `SolutionMeta.source`). Since
then further fields and RPCs (`PromptAuthResponse`, `GetGroups`, per-call
settings, host capabilities) were added to the auth handler and host services
without changing any version number. This is the intended shape of evolution: add
fields and RPCs, and let protobuf and `Unimplemented` carry the compatibility.

Auth handler plugins built with an SDK older than v0.5.0 announce handshake
version 1, and a host that requires 2 refuses them; rebuild them with v0.5.0 or
later.

## Compatibility table

What the host does with a plugin, for each version the plugin reports. "Refused"
means the plugin is stopped, nothing it registered is kept, and the failure is a
handshake-stage error. "Warned" means the plugin loads and one warning is shown.

| Case | Provider plugin | Auth handler plugin |
| --- | --- | --- |
| Announces a different handshake version | Refused: `HandshakeVersionError` | Refused: `HandshakeVersionError` |
| Reports a negative version | Refused | Refused |
| Reports 1 | Refused: `ProtocolVersionError` | Refused: `ProtocolVersionError` |
| Reports 0, or answers `Unimplemented` to Configure | Warned, then used | Warned, then used |
| Reports 2 | Accepted | Accepted |
| Reports 3 (the current provider version, and what every SDK auth server reports) | Accepted | Accepted |
| Reports more than 3 | Accepted, noted at debug level | Accepted, noted at debug level |
| Configure fails and reports no version | Plugin reported its own failure; version not judged | Same |
| Configure fails and reports 1 | Refused | Refused |

The bounds are `plugin.MinProviderProtocolVersion` (2),
`plugin.MinAuthHandlerProtocolVersion` (the auth handler constant, 2), and the
newest version the host knows (3).

### Messages

A refused protocol version:

~~~text
protocol version 1 reported by plugin "echo" (/path/to/echo) is not supported: provider plugins must report version 2 or later (this application implements version 3); upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk
~~~

A refused handshake:

~~~text
handshake version 99 announced by plugin "echo" (/path/to/echo) does not match the version 1 this application requires of provider plugins; the plugin and this application are from incompatible plugin generations, so rebuild the plugin with a scafctl-plugin-sdk release that matches this application, or use the release of this application that the plugin was built for
~~~

A plugin that predates versioning (a warning on stderr, shown once):

~~~text
plugin "echo" (/path/to/echo) predates plugin protocol versioning (it did not report a protocol version); it still loads, but a future major release will reject it: rebuild it with a newer scafctl-plugin-sdk
~~~

A plugin found by scanning a directory that cannot be loaded:

~~~text
plugin skipped: protocol version 1 reported by plugin "echo" (/path/to/echo) is not supported: ...
skipping plugin /path/to/other: failed to connect to plugin: ...
~~~

### Exit codes and stages

A refused plugin is reported as a handshake-stage failure (`plugin.StageHandshake`),
not as a failure to spawn it: the process started and was then refused. Both
stages map to the same exit code, so the code scripts see for a plugin that
cannot be used is the same either way: 8 (`CatalogError`, "catalog or plugin
acquisition failure"). A plugin loaded from `--plugin-dir` is skipped with a warning instead
(see [Discovery](#discovery)), and the command then fails as it does for any
provider it cannot find.

The error explainer (`pkg/errexplain`, behind the MCP `explain_error` tool)
recognizes both messages, as the categories `plugin_protocol` and
`plugin_handshake`, and answers with the plugin, the versions on both sides, and
how to fix it. Its patterns match the text of the errors above, and a test in
`pkg/plugin` checks that the two stay in step.

## Plugins that report no version

A plugin that reports 0, or that does not implement Configure at all, is older
than protocol versioning. Today it is accepted, with one warning per plugin per
process (not one per provider, and not one per configure call, however often a
pool starts it again). The warning goes to stderr through the command's writer,
so it never reaches structured stdout and `--quiet` silences it; a caller with no
writer, such as an API server, gets it in the log at the default level.

This follows the repository's deprecation rule: warn now, error in the next major
release. A future major release will refuse these plugins like any other plugin
below the minimum. No published SDK release is affected: they all report a
version. The plugins that are affected are ones not built with the SDK.

## Older plugin, newer core

A plugin built against an older SDK keeps working with a newer scafctl, as long
as it reports a version at or above the minimum, because everything a newer host
adds is additive:

- Fields the host adds to its requests are unknown fields to the plugin, which
  ignores them. The tests derive the schema of protocol version 2 from the
  published one (without `ExecuteProviderRequest.settings` and
  `SolutionMeta.source`), decode a real request from the host with it, and check
  that every field the older plugin knows arrives intact and that exactly the two
  added fields are set aside.
- RPCs the host adds are answered `Unimplemented` by the older plugin, and the
  host falls back:

| RPC | When the plugin answers `Unimplemented` |
| --- | --- |
| `ConfigureProvider`, `ConfigureAuthHandler` | The plugin is treated as reporting no version: a warning, then used |
| `ExecuteProviderStream` | The host uses the unary `ExecuteProvider` |
| `DescribeWhatIf` | An empty description; the host shows a generic message |
| `ExtractDependencies` | The host extracts dependencies generically |
| `StopProvider`, `StopAuthHandler` | Treated as success |
| `DetectAvailableFlows` | An empty list; the host selects a flow by default |
| `ActivateServerMode` | Success when no settings were sent; an error when settings were sent, so server mode is never assumed |
| `GetGroups` | `auth.ErrGroupsNotSupported` |

The other RPCs (`GetProviders`, `GetProviderDescriptor`, `ExecuteProvider`,
`GetAuthHandlers`, `Login`, `Logout`, `GetStatus`, `GetToken`,
`ListCachedTokens`, `PurgeExpiredTokens`) are required: a plugin that does not
implement them fails the call that needs them.

- A plugin below the minimum, or whose handshake differs, is refused cleanly:
  stopped, nothing left registered, no process, socket or directory left behind,
  and a message that says what to do.

## Newer plugin, older core

A plugin built against a newer SDK works with an older scafctl, because the host
never refuses a plugin for being newer:

- A plugin that reports a version above the newest the host knows is accepted and
  noted at debug level (`--log-level debug`).
- Fields the plugin adds to its responses, nested ones included, are unknown
  fields to the host, which ignores them (see below).
- The host's version arrives in `ConfigureProviderRequest.protocol_version`. A
  newer plugin that needs a capability the host may lack should read it and
  degrade rather than fail. For callbacks, a host that predates a `HostService`
  RPC answers `Unimplemented`, and the plugin must handle that.
- A plugin whose handshake version is newer than the host's is refused: that is
  a different plugin generation, and the message says to upgrade the application
  or use the release of it that the plugin was built for.

## Unknown protobuf fields

Unknown fields are tolerated silently. This is the default behavior of protobuf,
and it is the contract:

- A message that carries fields its receiver does not define decodes without
  error; the known fields are intact; the unknown ones are kept, not parsed, and
  not reported. The host emits no warning and no log line about them.
- It holds in both directions: in requests the host receives (the `HostService`
  calls plugins make) and the requests plugins receive, and in responses.
- It holds for provider, auth handler and host callback messages, for unary
  messages and for every message of a stream (`ExecuteProviderStream`, `Login`),
  and for messages nested at any depth.
- A message that is passed on keeps its unknown fields.

Two cautions for authors:

- Protobuf keeps an unknown enum number instead of rejecting it. The host reads
  a `Diagnostic` of a severity it does not know as neither an error nor a
  warning, and ignores it; a failure must be reported in the response's `error`
  field, never only in a new severity.
- Unknown fields are never a way to carry data an older peer must act on. They
  are for data it can safely lose.

## Where the check runs

The version is reported in the response to Configure, so the check runs when the
host configures a plugin, in `GRPCClient.ConfigureProvider` and
`AuthHandlerGRPCClient.ConfigureAuthHandler`, which share one function. The
commands, the API server and the MCP server all configure the plugins they load.
A caller of the registration functions that passes no `ProviderConfig` (nil)
asks the host not to configure the plugins, and so not to check the version they
report; the handshake check, which go-plugin makes when the process starts, still
applies. Every way of loading a plugin that does configure it handles a refusal:

| Way of loading a plugin | What happens to a refused plugin |
| --- | --- |
| `RegisterFetchedPlugins`, `RegisterFetchedVersionedPlugins` (every `run` command that fetches a plugin) | The whole call fails with the `ProtocolVersionError`; every plugin it started is stopped and every provider any of them registered is taken back |
| `RegisterFetchedAuthHandlerPlugins` and the lazy auth handler wrapper | The call (or the first use of the handler) fails with the error; every plugin the call started is stopped and every handler any of them registered is taken back |
| `Pool` and `VersionPool` (the API and MCP servers) | The entry fails and is not kept; the plugin is stopped; its providers are taken back |
| `RegisterPluginProviders` (`--plugin-dir`) | The plugin is skipped with a warning that names it and says why, and is not among the clients returned; the other plugins load as before |
| `RegisterScopedAuthHandlerPlugins` (the auth plugin directories) | The other plugins load as before; the error that comes back joins one error per plugin that was refused, which the command line shows as a warning |

The registration functions are all or nothing: a plugin that cannot be started,
or whose providers cannot be listed, fails the call in the same way, with the
same clean-up. So a failed call never leaves a provider registered that is backed
by a stopped plugin.

The client that detects a refusal also stops the plugin itself: `Client.Kill`
asks the plugin to shut down, force-kills it after a short grace period, and
removes the directory that held its socket. So a caller that ignores the error
cannot leave a process or a file behind. The tests assert exactly that, against
real plugin processes, for the client by itself and for every way of loading
provider and auth handler plugins.

Probes that only read static metadata, such as describing a plugin or reading an
auth handler's info, never configure the plugin and do not apply the check.

### Discovery

Scanning a directory for plugins (`--plugin-dir`, and the auth plugin directories
an embedder configures) skips any executable that cannot be loaded as a plugin of
the kind being scanned. It never fails the scan and never changes which other
plugins load, and it says what it skipped and why, naming the executable.
Embedders reach this through `plugin.DiscoverContext` and
`plugin.DiscoverAuthHandlersContext`, which warn through the writer or logger in
the context they are given. `Discover` and `DiscoverAuthHandlers` call them with a
background context, which has no writer, so their warnings reach only the
process-wide logger.

## Upgrade guidance

| You see | It means | Do this |
| --- | --- | --- |
| `protocol version 1 reported by plugin ...` | The plugin reports a version below the minimum | Rebuild it with a newer scafctl-plugin-sdk, or install a newer release of the plugin |
| `handshake version N announced by plugin ...` | The plugin was built for a different plugin generation | Rebuild it with an SDK that matches this application, or use the release of it that the plugin was built for. An auth handler built with an SDK older than v0.5.0 announces 1 |
| `... predates plugin protocol versioning ...` | The plugin reports no version | It works today; rebuild it with a newer SDK before the next major release |
| `plugin skipped: ...` or `skipping plugin ...` | A directory scan found an executable it could not load | The text says why; remove it from the directory if it is not a plugin |
| exit code 8 from `run` | A plugin could not be acquired or used | Read the message above it |

## For plugin authors and SDK maintainers

- Add fields; never change one. Use a new number, never reuse or renumber one,
  and keep the type. Mark a number you stop using `reserved`. The golden file test
  fails on any other change so that it is reviewed.
- Add RPCs freely, and handle `Unimplemented` from the other side. A host must
  treat `Unimplemented` from a plugin as the table above says, and a plugin must
  handle it from `HostService`.
- Do not bump `PluginProtocolVersion` for an additive change. Bump it when one
  side needs to detect the other's capability, and read the peer's
  `protocol_version` to do so. A new value above 3 needs no change in scafctl:
  hosts accept newer plugins.
- Raising the minimum a host accepts, or changing a handshake version, is a break
  of every older plugin. It happens only in a major release, announced with a
  warning release first, as happened for plugins that report no version.
- The auth handler server in the SDK reports the provider constant. Hosts accept
  that; do not rely on it.
- A plugin built without the SDK must report `protocol_version` in its Configure
  responses, and implement Configure, or it falls into the warned category above.

## How the contract is tested

| Criterion | Tests |
| --- | --- |
| Messages conform to the published schema | `TestProtoSchema_MatchesGolden` (the golden file), `TestWireConformance_ProviderMessages`, `TestWireConformance_AuthHandlerMessages`, `TestWireConformance_HostServiceMessages` (every message on the wire decodes against the published descriptors, with the version and settings fields checked by number) |
| An older plugin works, or is cleanly refused | `TestProtocolContract_VersionMatrix` (reports 0, 1, 2, 3, 4, 99; Configure ok, unimplemented, failing, against the real fixture binary), `TestProtocolContract_AuthHandlerVersionMatrix` (the same for an auth handler plugin), `TestWireCompat_APluginBuiltFromAnOlderSchemaIgnoresWhatThisHostAdded`, `TestProtocolContract_ClientStopsARefusedPluginByItself`, `TestProtocolContract_RefusedPluginIsStoppedByEveryWayOfLoadingIt`, `TestProtocolContract_AFailedFetchStopsEveryPluginItStarted`, and for auth handlers `TestProtocolContract_AuthHandlerClientStopsARefusedPluginByItself`, `TestProtocolContract_AuthHandlerFailedFetchStopsEveryPluginItStarted`, `TestProtocolContract_LazyAuthHandlerIsRefusedOnFirstUse`, `TestProtocolContract_ScopedAuthHandlerRegistrationSkipsARefusedPlugin`; `TestProtocolContract_HandshakeMismatch` |
| A newer plugin is handled per the contract | `TestProtocolContract_VersionMatrix` (4 and 99), `TestProtocolContract_OlderAndNewerPluginsServeTheSameResults`, `TestWireCompat_ANewerPluginSchemaIsReadByThisHost`, `TestProtocolContract_VersionPoolLoadsOlderAndNewerPlugins` |
| Unknown fields are tolerated | `TestUnknownFields_ProviderRequestsAndResponses`, `TestUnknownFields_AuthHandlerRequestsAndResponses`, `TestUnknownFields_HostServiceRequestsAndResponses` (unary and stream, requests and responses, nested), `TestProtocolContract_UnknownFieldsInRequests`, `TestProtocolContract_UnknownFieldsInResponses` (real plugin process) |
| The host checks the version a plugin reports | `TestCheckProtocolVersion`, `TestGRPCClient_ConfigureProvider_ProtocolContract`, `TestAuthHandlerGRPCClient_ConfigureAuthHandler_ProtocolContract`, and the per-path tests in `protocol_paths_test.go` |
| Handshake failures read clearly | `TestConnectError`, `TestProtocolErrors_AreExplainedByTheErrorExplainer`, `TestExplain_PluginProtocolVersion`, `TestExplain_PluginHandshakeVersion`, `TestErrorExitCode_HandshakeFailureKeepsTheSpawnFailureExitCode`, the `TestIntegration_PluginProtocolContract_*` tests that run the built binary |

The fixture plugin (`pkg/plugin/plugintestutil`) is a provider. It selects the
behavior a test needs through its control file: `ProtocolVersion` sets the
version it reports, `OmitProtocolVersion` makes it report none, `Configure` makes
Configure succeed, be unimplemented, or fail, `HandshakeVersion` changes the
handshake it announces, and `UnknownFields` adds fields outside the schema to
every response. The auth handler tests use `pkg/plugin/testdata/authrefuse`, a
small auth handler plugin that reports the version named by the environment
variable `SCAFCTL_TEST_AUTHREFUSE_VERSION` (1 when unset) and records its process
id in the file named by `SCAFCTL_TEST_AUTHREFUSE_PIDFILE`, so a test can check
that the process is gone.
