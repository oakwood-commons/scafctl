---
title: "Plugin Concurrency"
weight: 11
---

# Plugin concurrency model

How plugins are invoked when a resolver DAG runs, who shares what, and what
the host guarantees about sockets, listener files, and races. This document
is the reference for the concurrency behavior pinned by
`pkg/plugin/concurrency_test.go` and the
`tests/integration/solutions/plugins/concurrent-execution` functional suite.

## DAG parallelism

`pkg/resolver/executor.go` builds dependency-ordered phases and runs every
resolver of a phase concurrently (one goroutine per resolver, a `WaitGroup` to
join them). Phases run sequentially; `resolver.maxConcurrency` (config only,
no flag; `0` = unlimited) optionally bounds a phase with a semaphore. A wide
phase of N resolvers that all use the same provider therefore issues up to N
concurrent calls into ONE shared plugin client -- and a phase with several
different providers issues concurrent calls into several plugin clients at
once.

The end-to-end behavior is covered by the functional solution under
`tests/integration/solutions/plugins/concurrent-execution`: eight parallel
resolvers sharing the `env` plugin plus parallel resolvers on `exec` and
`sleep`, each case asserting every resolver's own value (cross-talk between
concurrent calls would fail the assertions).

## How clients are shared

- One plugin client is shared by all concurrent resolvers: the provider
  registry hands out the same `*ProviderWrapper` -> `*Client` for a provider,
  whether the resolver phase has one caller or a hundred.
- `ConfigureProvider` runs once per wrapper (`ProviderWrapper.mu` +
  `configured`).
- The `Client`'s descriptor cache is a benign duplicate-RPC cache
  (check-then-act; descriptors are immutable, so a duplicate write stores an
  identical value).
- Pool mode (serve/MCP/API): `EnsureAndAcquire` takes a per-entry refcount
  (`Acquire`/`Release`) that prevents idle eviction while callers work; the
  refcount does NOT serialize calls, so all callers can be in flight at once.
- Per-client serialization happens ONLY at the redaction tracker slot
  (`brokerTrackerSlot`, `pkg/plugin/grpc_host.go`), described below.

## Startup deduplication

Neither pool spawns a process per caller:

- `Pool.ensureOne` inserts an `entryStarting` placeholder under the pool lock;
  concurrent `Ensure` callers for the same plugin all wait on that entry's
  `ready` channel and observe the single spawned process. The same shape
  guards `VersionPool.ensureOneByVersion`; constraint and `latest` routes go
  through `fetchResolveCommit`, which re-checks under the lock so a redundant
  fetch is released instead of double-spawning. Fetches are singleflight.
- Pinned tests: `TestConcurrent_StartupEnsureRace` (48 goroutines ensure a
  not-yet-started plugin; exactly one process starts, every goroutine
  observes it ready).

## Register/Configure ordering (pools)

Both pools Configure a provider BEFORE registering it in the provider
registry, on every spawn path: the version pool's `registerProviders`, and the
classic pool's fetcher-backed `spawn` and its cache-only `spawnCacheEntry`
(used by `EnsureProvider` when the pool has no fetcher). So:

- a resolver that looks the provider up concurrently can never Execute
  against an unconfigured plugin (no zero host-service-ID callback dial), and
- a Configure failure can never leave a live registration behind that the
  pool's `unregisterProviders` cannot retract (the registry holds no client
  whose process the pool later kills).

A configure failure skips the provider and logs `plugin provider skipped: it
failed to configure` at `V(0)`, the `info` log level (the default `--log-level
none` shows nothing). The line comes from the spawn path, so it appears once per
skipped provider per plugin spawn, never per call. Measured on the built binary
under `mcp serve` with a plugin that serves two providers and whose
`ConfigureProvider` always fails: ten calls (five sequential, five concurrent)
produced one spawn and two lines, and sixteen calls across two plugin versions
produced two spawns and four lines. The one-shot CLI never reaches it: it does
not use the pools (see the registration helpers below). The remaining providers
of the plugin are unaffected. The classic pool used to register a provider
whose Configure failed anyway (and its cache-only path discarded the error), and
now skips it like the version pool does. A plugin whose providers ALL fail to
configure stays loaded and ready with nothing registered, so a resolver that
names one of its providers is told the provider is not found; deciding whether
such an entry should be marked dead belongs to failure handling, not to
registration order.

The one-shot registration helpers (`RegisterFetchedPlugins` and
`RegisterFetchedVersionedPlugins`, used by the CLI's per-run registry, `serve`'s
startup pre-load, and child-solution runs) still register first and configure
second, and only log a configure failure (at `V(1)`, and only when a base
provider config is supplied). The ordering change is scoped to the long-lived
pools, whose registry concurrent resolvers read while a spawn is in flight;
these helpers register into a registry built for one operation and were left as
they are.

The ordering is pinned by `TestPool_Spawn_RegistersOnlyAfterConfigure` and
`TestPool_EnsureProvider_CacheOnlyRegistersOnlyAfterConfigure` (the registry is
inspected while Configure is blocked),
`TestPool_Spawn_ConfigureFailureLeavesNoRegistration` and
`TestPool_EnsureProvider_CacheOnlyConfigureFailureLeavesNoRegistration`,
`TestPool_Spawn_NameTakenAfterConfigureIsSkipped` (the pool neither claims nor
retracts a name another plugin owns), and the `register error` /
`configure error` subtests of `TestVersionPool_startAndRegister`.

## brokerTrackerSlot semantics (per-client serialization)

`Client.acquireTracker` (used by ExecuteProvider/ExecuteProviderStream/
DescribeWhatIf) takes a turn on the client's `brokerTrackerSlot` so incoming
HostService callbacks are attributed to the active execution's redaction
tracker:

- Concurrent calls proceed TOGETHER only when the active tracker root, the
  placeholder flag, the auth profile, and the lineage all match the active
  slot state.
- Otherwise the later caller BLOCKS until the active count drains (or its
  context ends) -- incompatible calls serialize.
- A context with NO tracker gets a FRESH tracker per call
  (`Client.acquireTracker` creates one), and two fresh trackers never share a
  root, so such callers fully serialize. Redaction isolation is correct under
  this design; it is also a throughput ceiling and a head-of-line blocker
  when many callers run without a shared root.

These semantics are deliberately unchanged by the concurrency work; they are
pinned by `TestConcurrent_TrackerSlotSameRootOverlaps`,
`TestConcurrent_TrackerSlotIncompatibleSerializes`, and
`TestConcurrent_TrackerSlotContextCancelReleasesWaiters`.

## Socket naming

- The PLUGIN's own gRPC socket: go-plugin names it with
  `os.CreateTemp(dir, "plugin")` (random, `O_EXCL`), so two plugins can never
  collide. The host gives each plugin a host-owned `plugin-dir*` directory
  (`newSocketDir`) and deletes it in `Kill`, so a killed or crashed plugin
  leaves no socket file behind.
- The HOST's callback listener (HostService over the go-plugin broker):
  created by `GRPCBroker.Accept` via the same `os.CreateTemp` mechanism,
  historically served by a fire-and-forget `broker.AcceptAndServe` goroutine.
  See the next section for why that leaked.

## The host callback listener (and why the host owns it)

Every plugin client whose host wires `WithHostDeps` serves a HostService
callback server so the plugin can dial back for auth tokens and secrets. The
listener is a unix socket created by go-plugin's `GRPCBroker.Accept`.

go-plugin's own `AcceptAndServe` helper, which this package used to run on a
fire-and-forget goroutine, leaves nobody owning that listener. `Accept` creates
the socket and then sends its address to the plugin over the broker stream. If
the broker has already been closed -- which `Client.Kill` does -- that send
fails with `broker closed`, and `Accept` returns the error WITHOUT closing the
listener it just created. Nothing but closing a listener removes its socket
file, so the file stays in the temp directory. A short invocation whose plugin
never calls back can reach `Kill` before the goroutine has run `Accept`.

This reproduces deterministically against go-plugin v1.8.0: a healthy `Accept`
followed by closing its listener leaves nothing, while an `Accept` made after
the broker was closed returns a nil listener and leaves a `plugin<digits>`
socket file behind.

Measured on the revision this work is based on, with each binary run
alternately under its own short private `TMPDIR`: `run resolver` invocations
that use the `env` plugin left a `plugin<digits>` socket file behind in 7 of 60,
10 of 100, and 36 of 100 invocations across three samples (the rate varies from
run to run), and three functional-suite runs at concurrency 8 left 16 in
total. With the fix, every sample -- 260 `run resolver` invocations and the
three suite runs -- left none. The attribution of the leftovers seen in real
runs to this path rests on the reproduction above and on the files
disappearing once the window is removed; the base binary was not instrumented
to catch the failing `Accept` in the act.

The host now OWNS that listener instead (pkg/plugin/grpc_host_listener.go):

1. `GRPCPlugin.GRPCClient` / `AuthHandlerGRPCPlugin.GRPCClient` call
   `broker.Accept(id)` SYNCHRONOUSLY, keep the returned listener, and serve a
   `grpc.Server` on it in a tracked goroutine.
2. `Client.Kill` / `AuthHandlerClient.Kill` stop that server (graceful, with
   a bounded fallback), close the listener -- which removes its socket file
   and unblocks any pending accept -- and wait (bounded) for the serve
   goroutine to finish.
3. `HostDeps == nil` means no callback server at all (nothing to create or
   stop), and an `Accept` failure at startup fails the plugin start cleanly
   with no listener created on the host's side.

Notes on the owned server: it carries no TLS credentials, matching the broker,
because no client in this package enables AutoMTLS or a TLS config (a client
that did would need the same credentials passed to this server). Only `Kill`
stops it -- as with the goroutine it replaces, it is not tied to the plugin
process's exit -- so a client whose plugin died must still be killed. A client
whose dispensed plugin fails the interface check is killed and then has its
callback server stopped, the same order as `Kill`. go-plugin itself can still
leave a socket file behind inside a failed `Accept`, before the host ever sees
a listener; that is upstream and outside the host's reach.

Stopping the server has two waits, each bounded by the server's
`shutdownTimeout` (`hostServiceShutdownTimeout`, 5 seconds, unless a test
shortens it): the graceful drain of in-flight callbacks, after which the server
is forced down, and the serve goroutine's return after the listener closes,
after which the goroutine is left to exit with the process. Neither can hang
`Kill`. Each stop logs one `V(1)` line, `HostService callback server stopped`,
with the service ID.

Pinned by three groups of tests:

- In process, with no fixture binary. The
  `TestGRPCClient_KillRightAfterStartLeavesNoCallbackSocket` test (provider and
  auth handler clients, repeated) starts a client and stops it at once -- the
  race itself -- and requires an empty temp directory afterwards; it fails on
  the previous fire-and-forget design, which left the callback socket behind.
  `TestGRPCClient_CallbackListenerExistsFromStartAndIsRemovedOnStop` and
  `TestGRPCClient_NoHostDepsCreatesNoCallbackListener` pin the synchronous
  accept, the removal on stop, idempotence, and the no-host-deps case.
  `TestBuildPluginClient_WrongTypeStopsTheCallbackServer` pins the
  failed-interface-check path.
- The shutdown bounds, driving the server directly with a shortened
  `shutdownTimeout` (`TestHostCallbackServer_*`): a callback that never
  finishes is cancelled by the forced stop and the socket file is still removed
  (`StopForcesShutdownWhenACallbackNeverFinishes`); a callback that finishes
  during the drain completes untouched (`StopLetsAnInFlightCallbackFinish`); a
  serve goroutine that never returns is abandoned after its bound
  (`StopGivesUpOnAServeGoroutineThatNeverReturns`); and the stop is logged once
  at debug verbosity (`StopLogsOnceAtDebugVerbosity`).
- A real fixture process: `TestConcurrent_KillLeavesNoSocketFiles` (repeated
  rounds, the callback listener included, concurrent `Kill` calls),
  `TestConcurrent_HostCallbackServerStopsAfterDial`, and
  `TestConcurrent_ManyPluginsKilledTogether` pin that everything a real plugin
  leaves is gone after `Kill`.

## Per-client isolation

Each plugin client gets its own prompt broker and callback-lineage tracker when
it is built (`clientOptions.isolatePromptBroker`), so two auth handler clients
that share host dependencies cannot answer each other's prompts.

## Testing notes

- A plugin process snapshots its environment when it starts. Tests that need
  several fixture plugins with different control files create each sandbox and
  start its plugin before creating the next sandbox (see
  `TestConcurrent_WrapperManyCallersDifferentPlugins`). Sandboxes are always
  created under the process's original temp directory, so they never nest.
- A test process run under `scafctl run action` -- as the repository's own
  test recipes are -- inherits `PLUGIN_UNIX_SOCKET_DIR` from the exec plugin it
  runs under. The host treats an inherited value as an operator's choice and
  makes no socket directory of its own, so `plugintestutil.NewSandbox` clears
  the variable for the sandboxes it makes.

## Race safety and CI

The concurrency suite (and every unit package) runs under
`go test -race -shuffle=on` in CI: `.github/workflows/test.yml` job
`test-race` runs `./dist/scafctl run action test-race`, whose recipe
(`actions.yaml`) is
`CGO_ENABLED=1 GOWORK=off go test -count=1 -race -shuffle=on` over every
unit package except `/tests/`. The new concurrency tests live in
`pkg/plugin`, which that job covers; no CI changes were needed.

## Known concurrency ceilings (embedder notes)

- `Executor.dedupMemo` is reassigned at the start of every `Execute` call, so
  one `Executor` shared by concurrent `Execute` calls would race on the memo,
  and a run could see another run's de-duplicated results. The engine builds
  one Executor per run; an embedder must not share one across concurrent runs.
- `DescriptorCache` writes its cache file with a single `os.WriteFile`, so a
  writer killed mid-write, or two host processes writing the same entry at
  once, can leave a truncated file. A reader that cannot decode it treats it
  as a cache miss and fetches the descriptor again, so the worst case is a
  redundant RPC.
- `brokerTrackerSlot`'s fresh-tracker-per-call effect (above) serializes
  callers that arrive without a shared tracker root; hosts that want maximum
  plugin call concurrency should propagate one run-scoped tracker through
  the context of every resolver execution.
