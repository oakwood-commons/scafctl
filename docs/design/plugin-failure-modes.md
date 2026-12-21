---
title: "Plugin Failure Modes"
weight: 31
---

# Plugin Failure Modes

A plugin is a separate process, so it can fail in ways a built-in provider
cannot. This document defines what scafctl does when a plugin:

1. **exits** in the middle of a call (crash, panic, kill),
2. **hangs**: stops answering and ignores cancellation,
3. returns **malformed output**, or
4. returns **partial output**: a stream that ends without a result.

For each, the contract is the same four things: a clear error that names the
plugin, a command that returns instead of hanging, no plugin process or socket
left behind, and a defined effect on a shared (pooled) plugin and on retries.

The behavior applies to provider plugins. Auth handler plugins have their own
client and are not covered here.

## Summary

| Failure | What the user sees | Exit code | Pooled host (API / MCP server) | Retry |
|---------|--------------------|-----------|--------------------------------|-------|
| Plugin exits mid-call | `plugin <name> exited unexpectedly while running <provider>: <gRPC error>` | `1` (resolver, `run provider`); `6` (action) | Entry retired: providers unregistered at once, process stopped when in-flight requests release it, next `Ensure` starts a fresh process | Host never retries. `action.retry` re-runs the same (dead) instance and fails fast again; a new request gets a fresh process |
| Plugin hangs | `plugin <name> did not respond within <limit> while running <provider>: <gRPC error>` at the caller's deadline | `9` | Entry retired, same as an exit; the wedged process is stopped when the last in-flight request releases it | A timeout ends the action: no further attempts. Resolvers do not retry |
| Output cannot be decoded | `<provider>: plugin <name> returned output that could not be decoded: <decode error>` | `1` (resolver, `run provider`); `6` (action) | None: the process is fine | Retried only by `action.retry`, as any action failure |
| Stream ends without a result | `<provider>: plugin <name> ended its output stream without a result` | `1` / `6` | None | As above |
| Stream carries an error result | `<provider>: <the plugin's error>` (an error result wins over a missing one) | the plugin's own code if it sent one, else `1` / `6` | None | As above |
| Empty or `null` output | Succeeds with an empty output | `0` | None | n/a |

The underlying error always stays in the error chain (`%w`), so `--debug` output
and callers that use `errors.Is` / `errors.As` still reach it.

## Where messages come from

Each failure is classified where the host talks to the plugin
(`pkg/plugin/grpc.go`, `pkg/plugin/failuremodes.go`). An exit or a timeout is
named the same way for every call that runs a provider: execute, stream,
what-if (`DescribeWhatIf`) and dependency extraction (`ExtractDependencies`).

| Cause | Detected as | Matches |
|-------|-------------|---------|
| Process exited | gRPC `Unavailable` (the connection dropped under the call) | `plugin.ErrPluginExited` |
| Did not answer in time | gRPC `DeadlineExceeded` (the caller's deadline passed) | `context.DeadlineExceeded` |
| Undecodable output | the response is not a JSON object | `plugin.ErrMalformedOutput` |
| No result | the stream hit EOF before a result chunk | `plugin.ErrStreamEndedWithoutResult` |

The plugin name is the plugin binary's file name; for a plugin fetched from a
catalog that is its artifact name. The limit in the timeout message is how long
the caller allowed the call when it began (`30s`, `1m0s`), not how long the call
ran. A call that never reached the plugin because it was queued behind another
call on the same plugin reports the same timeout message when its deadline
passes. So does a call whose deadline had already passed when its turn came.

The crash and timeout messages already name the provider, so the wrapper does not
add its usual `<provider>:` prefix in front of them. The other messages do not
name it and keep the prefix. The provider is named once either way.

A caller that cancels its own call (an interrupt) is not a plugin failure: the
error is not reported as an exit or a timeout, and the command exits `130`.

## Streaming and partial output

Resolvers and actions reach the plugin through the unary call or the streaming
call, depending on the context: the streaming call is used when the caller has
terminal streams or the provider runs as an action. Both are covered by the same
rules.

On the streaming call:

- A provider that succeeds **always ends the stream with a result chunk**. A
  provider with nothing to return sends an empty (or `null`) result and still
  succeeds.
- A stream that reaches EOF before any result chunk, and without an error result,
  **fails** with `ended its output stream without a result`. It is never a silent
  success.
- If the plugin sent an **error result**, that error is the failure; it takes
  precedence over a stream that also ended.
- Chunks already forwarded **stay forwarded**. What a plugin printed before it
  failed stays on the terminal; for an action run with structured output it is
  kept on the failed action's result. A failure never retracts output.

The plugin SDK does not itself guarantee the result chunk: a plugin author's
`ExecuteProviderStream` must send one (a non-nil `Result` through the callback)
before it returns. A streaming plugin that returned without one used to succeed
with an empty output; it now fails with the message above.

## Output decoding

The host decodes a plugin's output as a JSON object (`provider.Output`).

| Output | Result |
|--------|--------|
| A JSON object | decoded |
| Empty (no bytes) | success, empty output |
| The JSON literal `null` | success, empty output |
| Not JSON (`this is not json`) | `could not be decoded` |
| JSON of another shape (an array) | `could not be decoded` |
| Cut off part-way (`{"data":`) | `could not be decoded` |

The host does **not** validate the output against the provider's declared output
schema; a well-formed object of the wrong content is the provider's own
responsibility.

## Exit codes

A deadline that expires now exits with `9` (`exitcode.TimeoutError`) instead of
`1` or `6`. This is a **breaking change** for scripts that matched the old codes.

`exitcode.GetCode` decides:

- An error that carries its own code (`exitcode.ExitError`) keeps it, with one
  refinement: a general failure (`1`) or an action failure (`6`) whose cause is a
  deadline becomes `9`. Every other code (validation `2`, invalid input `3`,
  missing file `4`, config `7`, catalog `8`, ...) is kept even if a deadline was
  involved somewhere beneath it.
- A deadline is `context.DeadlineExceeded` or a gRPC `DeadlineExceeded` status.
  An error that also wraps `context.Canceled` is not a timeout.
- `context.Canceled` still maps to `130`, and a real action failure still maps
  to `6`.
- A run that collects several resolver failures is a timeout if any of them is:
  `AggregatedExecutionError` matches `context.DeadlineExceeded` when a failed
  resolver's error does, so one resolver that timed out makes the run exit `9`
  even when another failed for a different reason. Cancellation outranks the
  deadline: when a failed resolver's error matches `context.Canceled` the
  aggregate matches `context.Canceled` instead and not `context.DeadlineExceeded`,
  so the run is not a timeout, and an aggregate that carries no exit code of its
  own reports `130`. It matches no other sentinel.

The deadlines the contract covers: a resolver that outlives its timeout
(`--resolver-timeout`, default 30s, or the resolver's own `timeout`), an action
that outlives its timeout (`--action-timeout`, default 5m, or the action's own
`timeout`), and a plugin call that outlives the deadline it was given. The
mapping is not limited to those: any general or action failure whose cause is an
expired deadline exits `9`, including a network request a provider made that ran
out of time.

`run provider` has no per-call timeout flag: a hung plugin there blocks until
the command is interrupted (first interrupt: the command cancels, stops the
plugin, and exits `130`).

## Pooled hosts

The API and MCP servers keep plugins alive across requests, in a `Pool` or a
`VersionPool`. A shared process that has failed must not be handed to the next
request.

A client the pool owns carries a failure hook that the pool points at the entry
that owns the client. When a call to run a provider (execute, stream, what-if, or
dependency extraction) fails because the process **exited** (gRPC `Unavailable`)
or **did not answer in time** (`DeadlineExceeded`), the hook retires the entry.
Other calls (configuring a provider, reading descriptors) do not report; a
plugin that died between calls is retired by the next call that runs a provider.
Retiring an entry:

1. The entry is marked dead through the existing `markDead` / `teardownEntry`
   path. Its providers are **unregistered at once**, so no new lookup resolves to
   it.
2. The process is stopped when the last in-flight request **releases** it, or
   immediately if nothing holds it. A wedged process is therefore never killed
   under a request still using it, and never left running after the last request
   lets go.
3. When the last reference is released the entry is **dropped**, so the **next
   `Ensure` starts a fresh process**.

Properties:

- **Once per entry.** Several callers can observe one failure at once; the entry
  is retired once. The hook belongs to the entry that owned the client, not to a
  name, so a late failure from a client the pool has already replaced retires only
  that old entry and never the one that replaced it.
- **A failure while the plugin is still starting counts.** The hook is installed
  before the first provider is registered, so a call that fails once a provider
  can be looked up is not missed even if its spawn has not finished. The hook
  records the failure, and the spawn, once it has registered its providers,
  retires the entry instead of marking it ready: it stops the process and
  unregisters the providers it registered. Until then the entry stays in the pool,
  so a request for the plugin waits for the spawn and no second process is started
  alongside the failed one. The request that started the plugin gets
  `plugin "<name>" is dead: <cause>`, and the next `Ensure` starts a fresh process.
- **At most one process per plugin.** While the failed entry still has callers,
  `Ensure` does not start a second process next to it. A request that arrives in
  that window gets `plugin "<name>" is dead: <cause>` and can retry: it succeeds
  once the failed requests have finished. After a crash the window is the time the
  in-flight calls take to fail; after a hang it ends when the last in-flight call
  reaches its own deadline.
- **Adopted plugins are not restarted by the pool.** A plugin preloaded at startup
  (`Adopt`) has no recipe to start it again. When it fails its providers are
  unregistered and its process is stopped, the same as any entry, and the pool
  does not restart it by itself. A later `Ensure` of a dependency that names the
  plugin loads a fresh copy through the normal path if the pool has a fetcher.
- **Both pools behave the same.** `VersionPool` retires the failed version and
  leaves other versions of the plugin alone.
- **A slow plugin is replaced too.** The pool cannot tell a wedged plugin from one
  that is merely slow, so a `DeadlineExceeded` retires a healthy but slow plugin.
  That is the accepted cost of not serving the next caller from a plugin that has
  already missed a deadline. Size caller timeouts for the plugin's real latency.
- **Only these two failures retire an entry.** An application error the provider
  reports, undecodable output, a stream without a result, and a call the caller
  cancelled say nothing about the process and leave the entry alone. So does a
  call whose deadline had already passed when its turn on the plugin came: it is
  not sent, it reports the caller's timeout, and the plugin keeps serving.
- **No background health checker.** Health is learned from calls (and from `Ping`
  when a caller asks). `WithHealthCheckInterval` is accepted and has no effect.

## Retry

The host never retries a plugin call by itself.

- **`action.retry`** applies to plugin failures like any other action failure:
  `maxAttempts`, backoff and `retryIf` see the error, whose message names the
  failure. A call that exhausts the action's own timeout ends the action: a
  timeout is terminal and no further attempt is made. `action.retry` re-runs the
  call on the same provider instance, which the executor resolved once. After a
  crash that instance's process is gone, so an in-request retry fails fast with
  the same message; it does not get a fresh process.
- **A new request gets a fresh process** in a pooled host: the failed request
  retired the entry, so the retry's `Ensure` starts a new one (once the failed
  request has released it).
- **Resolvers do not retry.** A resolver that fails once fails; sources in a
  `resolve.with` list are fallbacks, not retries.
- In the **one-shot CLI** a plugin that died stays dead for the rest of the
  invocation: there is no pool to start another. The command reports the failure
  and exits.

## Not covered

- **A second interrupt, or SIGKILL, of the CLI.** The first SIGINT or SIGTERM
  cancels the command, which unwinds and stops its plugins. A second interrupt or
  SIGKILL ends the process without that cleanup, and the plugin outlives it. A
  fix would put the plugin in a process group or arrange for it to be signalled
  when its parent dies; on Linux the parent-death signal fires when the creating
  OS *thread* exits, so it needs `runtime.LockOSThread` discipline in whichever
  goroutine starts the process, and a process group on its own does not stop an
  orphan. This is deferred.
- **A plugin that never finishes starting** is bounded by `WithStartTimeout`
  (spawn timeout in a pool), not by the call deadlines above.
- **Auth handler plugins** use a separate client.

## Testing

The fixture plugin (`pkg/plugin/testdata/lifecycleplugin`, driven by
`plugintestutil`) misbehaves on request: `crash`, `panic`, `hang`, `malformed`
(`invalid`, `array`, `truncated`, `empty`, `null`), `partial-stream`
(`no-result`, `abort`, `crash`), `stream-error`, `stream-hang`, and the one-shot
`crash-once` and `hang-once` that misbehave only the first time anything in the
sandbox asks, which lets a test show a retry succeeding on a respawned plugin.
`crash`, `panic` and `hang` also take effect through the input of a what-if or a
dependency-extraction request. The `Sandbox` counts the processes, sockets and
socket directories a test leaves.

| Area | Where |
|------|-------|
| One-shot client, unary and streaming, every failure | `pkg/plugin/failuremodes_client_test.go` |
| Wrapper: message shape, partial output kept | `pkg/plugin/failuremodes_wrapper_test.go` |
| `Pool`: retire, respawn, concurrency, adopted, retry | `pkg/plugin/failuremodes_pool_test.go` |
| `VersionPool`: the same | `pkg/plugin/failuremodes_versionpool_test.go` |
| A failure while a pool is still registering a plugin's providers | `pkg/plugin/failuremodes_spawn_test.go` |
| Classification, messages, hook, drop-if-drained, calls that never start | `pkg/plugin/failuremodes_test.go` |
| Exit-code mapping | `pkg/exitcode/timeout_test.go` |
| Timeout versus cancellation in a run that collects resolver failures | `pkg/resolver/errors_timeout_test.go` |
| Built binary: messages, exit codes, no hang, no orphan | `tests/integration/plugin_failure_modes_test.go` |
| Solution-level resolver timeout (official plugin) | `tests/integration/solutions/edge-cases/timeout-enforcement` |
