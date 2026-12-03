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
registry, so:

- a resolver that looks the provider up concurrently can never Execute
  against an unconfigured plugin (no zero host-service-ID callback dial), and
- a Configure failure can never leave a live registration behind that the
  pool's `unregisterProviders` cannot retract (the registry holds no client
  whose process the pool later kills).

A configure failure skips the provider (logged); the remaining providers of
the plugin are unaffected. This ordering is pinned by the
`register error`/`configure error` subtests of `TestVersionPool_startAndRegister`
and by `TestConcurrent_PoolManyCallers*`.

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

The broker is shut down by `Client.Kill()`, but that shutdown races the
pending `AcceptAndServe`: when the broker's stream `Send` fails (with
"broker closed") AFTER `Accept` created the listener but BEFORE anything
serves it, go-plugin never closes the listener, and nothing but closing a
listener removes its socket file. Measured on the base revision, roughly one
in six short invocations that use an external provider plugin left a
`$TMPDIR/plugin<digits>` unix socket file behind, held by the host process
(40-run alternating comparison: base 7 leaks vs fixed 0 over 60 runs; see
`TestConcurrent_KillLeavesNoSocketFiles` for the per-round pin).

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

go-plugin itself can still leak a socket file it created internally before a
failed `Accept` send; that is outside the host's reach upstream.

## Track-while-run effects on concurrency

- `streamForwarder` serializes stream sends, so concurrent streaming calls on
  one client interleave chunk-by-chunk but never tear a gRPC message.
- `authCallbackLineage` and the prompt broker are per-client isolated at
  construction, so two auth handler clients cannot answer each other's
  prompts.

## Race safety and CI

The concurrency suite (and every unit package) runs under
`go test -race -shuffle=on` in CI: `.github/workflows/test.yml` job
`test-race` runs `./dist/scafctl run action test-race` on every PR, whose
recipe (`actions.yaml`) is
`CGO_ENABLED=1 GOWORK=off go test -count=1 -race -shuffle=on` over every
unit package except `/tests/`. The new concurrency tests live in
`pkg/plugin`, which that job covers; no CI changes were needed.

## Known concurrency ceilings (embedder notes)

- `Executor.dedupMemo` is reassigned at the start of every `Execute` call,
  so one `Executor` instance shared across concurrent `Execute` calls would
  race on the memo. The engine constructs one Executor per run; embedders
  reusing an Executor across concurrent runs must not share the instance (or
  must use the opt-in dedup per run).
- `DescriptorCache` writes its cache file with a single `os.WriteFile`, so
  two host processes writing the same cache entry concurrently can tear the
  file. The cache read path tolerates a torn file (deletes it), so the worst
  case is a redundant re-fetch, not corruption of a running host.
- `brokerTrackerSlot`'s fresh-tracker-per-call effect (above) serializes
  callers that arrive without a shared tracker root; hosts that want maximum
  plugin call concurrency should propagate one run-scoped tracker through
  the context of every resolver execution.
