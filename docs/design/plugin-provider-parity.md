---
title: "Plugin Provider Parity"
weight: 41
---

# Plugin Provider Parity

## Purpose

A provider can run in two forms: compiled into scafctl (built in), or in a
separate process that scafctl talks to over gRPC (a plugin). The contract is
that a provider gives the same outputs and the same errors in either form, so
moving a provider between them, as `static` and `parameter` were moved back and
forth, changes nothing a solution can observe.

No provider ships in both forms, so nothing would catch a drift between them.
This suite manufactures the second form: it serves a built-in provider through
the real plugin machinery and runs the same inputs through both forms with the
same assertions.

Where the forms differ, the difference is not left to be discovered. Every known
one is listed below as fixed, by design, or filed, with the test that pins its
current behavior.

## What Is Compared

~~~text
built-in form:   test -> provider.Execute
plugin form:     test -> ProviderWrapper -> Client -> GRPCClient
                          -> gRPC -> SDK GRPCServer -> adapter -> provider.Execute
~~~

The seam is `provider.Provider.Execute`, plus the descriptor functions the host
reads off the same provider (`WhatIf`, `ExtractDependencies`). `ProviderWrapper`
is the object the provider registry holds for an external provider, so the plugin
form exercises exactly what a solution run does: conversion of the request, the
wire, the SDK's server, conversion of the response, and the wrapper's own error,
stream and redaction handling.

The plugin side uses the SDK's `GRPCServer`, the server every plugin binary built
with the SDK runs. scafctl's own `GRPCServer` in `pkg/plugin` is test-only and
behaves differently (it sends exit codes and diagnostics), so it is not used for
parity. `NewClientFromPlugin` is not used either: it skips serialization and would
let every comparison pass.

## How the Suite Works

All of it lives in `pkg/plugin`, in files named `parity_*_test.go`.

| Piece | Where | Role |
| ----- | ----- | ---- |
| Adapter | `pkg/plugin/internal/providerplugin` | Serves a built-in provider through the plugin interface. There is no SDK helper for this, so it is written here and kept internal. |
| In-memory wire | `parity_harness_test.go` | The SDK server behind a `bufconn` connection, reached by the host's real `GRPCClient`. |
| Tables | `parity_providers_test.go` | Inputs per reference provider. Each case runs through both forms in every host mode. |
| Pinned differences | `parity_gaps_test.go` | One subtest per known difference. |
| Fix tests | `parity_fixes_test.go` | The behavior changed by the fixes below. |
| Real process | `parity_binary_test.go`, `testdata/parityplugin` | The same assertions against a plugin built and run as a separate executable. Skipped under `-short`. |

The adapter is plain on purpose. It forwards to `Provider.Execute` with the
context the SDK server built from the request, so anything the wire does not
carry is absent for it exactly as for a real plugin. It refuses a provider whose
descriptor sets `Decode`, which cannot be carried, instead of silently changing
what that provider receives. A provider that writes to the `IOStreams` in its
context is served the way a plugin must serve it: the streaming call hands it
capturing streams and relays each write as a stdout or stderr chunk.

### Reference providers

Each exists to exercise one seam. Nothing is extracted; `static` and `parameter`
stay built in.

| Provider | Seam |
| -------- | ---- |
| `static` | Every value type a provider can return or be given: numbers, strings, nested maps, arrays, nil, empty collections. |
| `go-template` | Dependency extraction, integer counts and string-slice paths in outputs, the injected scan context. |
| `file` | Errors from the operating system, string-slice and integer outputs, dry-run, files left on disk. |
| `message` | Output written to the terminal while the call runs, and the `Streamed` flag. |
| `cel` | Dry-run, dependency extraction, and the resolver-context gap. |

### Host modes

The wrapper takes one of three paths, chosen by the context the host gives it.
Each table case runs in each mode that applies.

| Mode | Context | Wrapper path |
| ---- | ------- | ------------ |
| `unary` | no terminal, no execution mode | unary `ExecuteProvider` |
| `stream` | terminal streams | `ExecuteProviderStream`, chunks written to the terminal |
| `action` | action execution mode, no terminal | `ExecuteProviderStream`, chunks captured |

For every case the suite requires: the same canonical output, the same error
text and exit-code class, the same text written to the terminal, the same files
left on disk, and the same `WhatIf` text. Dependency extraction and descriptors
have their own tables.

### The one canonicalization step

Both outputs are marshaled to JSON and decoded back with numbers kept as their
literal text, by one helper (`parityCanonicalize`), and the results are compared. The
helper does not change the wire format.

It hides only differences JSON cannot express:

- the Go type of a number: `int`, `int64`, `uint64` and an integral `float64`
  that print the same are equal;
- the Go type of a collection: `[]string` and `[]any`, `map[string]string` and
  `map[string]any`;
- values that marshal to strings: `time.Time`, `[]byte`;
- a struct and the map it encodes to.

It keeps everything else: every key and element, `null` versus `[]` versus `{}`,
string content, `Warnings`, `Metadata`, `Streamed`, and the exact digits of every
number, so a value changed on the wire still shows. The type differences it hides
are real, and `D3` pins them exactly.

### Error comparison

Errors are compared by their text with one decoration removed, and by exit-code
class.

- The host prefixes a plugin error with `"<provider>: "` unless it already has
  that prefix. The helper (`parityErrorText`) strips that one prefix from both
  sides and compares the rest verbatim.
- The host can also reassemble a plugin's structured diagnostics into
  `summary: detail (attribute: X)`. The SDK server never sends diagnostics, so
  there is nothing to strip for a real plugin.
- The exit-code class is `exitcode.GetCode(err)`: the code of an `ExitError` in
  the chain, 130 for a cancellation, otherwise 1. The `run provider`, `run
  resolver` and `run action` commands wrap a provider error in their own coded
  error, so a provider's own code does not reach the process exit status on those
  paths; it matters to embedders and the API, which call the provider directly.

Failures of the transport itself (a crash, a timeout) are not provider errors and
are covered by the plugin lifecycle tests.

### Running it

~~~bash
go test -race -shuffle=on -count=1 -run 'TestParity' ./pkg/plugin/
~~~

Add `-short` to skip the real-process test, which runs `go build`.

### Adding a provider

Add its tables to `parity_providers_test.go` with the same runner. A case that
turns out to differ does not belong in a table: pin it in
`TestParity_PinnedDifferences` and add a row here. If the provider should also be
checked against a real process, serve it from `testdata/parityplugin`.

## Known Differences

**Fixed** means this change closed it. **By design** means it follows from the
wire being JSON or from a deliberate decision, and stays. **Filed** means it is a
gap in the SDK or the host that this change documents and pins but does not fix;
it is left for a follow-up.

A subtest that starts failing means a difference closed or a new one opened.
Update the row and the assertion together.

| ID | Difference | Class | Pinned by |
| -- | ---------- | ----- | --------- |
| F1 | The scan context that `go-template` reads to ignore `forEach` aliases and data keys arrived as a JSON object and was silently ignored, so a plugin reported dependencies the built-in did not. | Fixed | `TestParity_Dependencies/go-template`, `TestExtractDependencies_DepScanContextWireForm`, `TestDepScanContextFromValue` |
| F2 | `WhatIf` text for an input that is not a `map[string]any` dropped the input and described the provider generically. Such an input now reaches the plugin as the JSON object it encodes to, with every integer digit kept on the wire; the SDK's server then reads numbers as `float64` (`D1`, `D2`). | Fixed | `TestParityFix_WhatIfInputThatIsNotAMap`, `TestWhatIfInputs`, `TestParityFix_WhatIfInputKeepsIntegerDigitsOnTheWire` |
| F3 | Dependency extraction ran under a fresh background context, ignoring the context the wrapper was built with. It now runs under that context, with the 30 second limit as the upper bound, so cancelling it, or a deadline on it, ends a call, including one made after the cancellation. A call ended that way falls back as in `D12`. A wrapper a plugin pool registers outlives the context that bounds the plugin's spawn, which ends with the spawn, so the pool builds it with `WithSpawnContext`: building the wrapper is still bounded by that context, while its extraction calls keep the context's values and do not end with it. | Fixed | `TestParityFix_ExtractDependenciesHonorsTheWrapperContext`, `TestParityFix_ExtractDependenciesOutlivesTheSpawnContext`, `TestParityFix_SpawnContextBoundsBuildingTheWrapper`, `TestWrapperContextOptions`, `TestPool_ExtractionSurvivesTheEndOfTheSpawn` |
| D1 | Every number in an input arrives as `float64`. An integer given to CEL becomes a double and `x * 3` fails; a template comparing an integer fails; `WhatIf` prints `1e+06` for a million. | Filed (SDK) | `D1 input numbers arrive as float64`, `D1 integers given to CEL and templates behave as doubles` |
| D2 | Integers above 2^53 and `uint64` values change value, because `float64` cannot hold them. | Filed (SDK) | `D2 integers beyond float64 precision change value` |
| D3 | A value comes back as a JSON type: `int` as `int64`, an integral `float64` as `int64`, typed slices and maps as `[]any` and `map[string]any`, `time.Time` and `[]byte` as strings. | By design | `D3 output values come back as JSON types` |
| D4 | `NaN` and infinity cannot be sent or received. | By design | `D4 NaN and infinity cannot cross the wire` |
| D5 | A typed nil slice or map is JSON `null`, which a provider that tells `null` from an empty collection reads as absent (`go-template` `render-tree` fails on a nil `entries`). `WhatIf` text prints such values, and `[]byte` and `time.Time`, in their JSON form. | By design | `D5 a typed nil collection is null` |
| D6 | A nil output becomes an empty output. | By design | `D6 a nil output becomes an empty output` |
| D7 | The resolver context and every other context value the request does not carry is absent in the plugin. See the list below. | By design | `D7 context values the request does not carry` |
| D8 | Only the error text crosses the wire, not the error chain: `errors.As` and `errors.Is` on a plugin error find nothing. | By design | `D8 the error chain does not cross the wire` |
| D9 | The wrapper scrubs tracked secrets from a plugin's error text, warnings and metadata. A built-in's own output is scrubbed later, by the executor and the display layer. | By design | `D9 tracked secrets are scrubbed from plugin errors and warnings` |
| D10 | An exit code or diagnostics from a plugin built with the SDK are dropped: the SDK server sends only the error text, so the host always sees exit code 1. | Filed (SDK) | `D10 exit codes from an SDK-built plugin are dropped` |
| D11 | A plugin that finds no dependencies returns an empty list, which arrives as no list. The graph builder reads that as "extraction failed" and runs generic extraction, where a built-in's empty list means "handled, nothing found". | Filed | `D11 an empty dependency list arrives as no list` |
| D12 | A failed extraction call is logged and answered with no list, so the graph builder falls back to generic extraction. A call ended by a cancelled context is such a failure. | By design | `D12 a failed extraction call falls back to generic extraction` |
| D13 | With no terminal and no capture sink, a plugin's streamed output is folded into the output as `stdout` and `stderr`; a built-in `message` provider writes nothing without a terminal. With a sink the output stays clean and the sink holds the text. The action executor always attaches a sink, so actions are not affected. | Filed | `D13 streamed output is folded into action output` |
| D14 | The wrapper replaces the descriptor name with the registry key, replaces missing output schemas with a generic fallback per capability, and cannot carry `Decode`. | By design | `TestNewProviderWrapper_NormalizesDescriptorNameForRegistryLookup`, `TestNewProviderWrapper_AddsFallbackOutputSchemasForLegacyPlugins`, `TestParity_Descriptors` |

Everything not in the table is identical, by the tables above: outputs, error
text and exit-code class, terminal output (including the `Streamed` flag when a
terminal is present), files left on disk, `WhatIf` text (apart from how `D1` and
`D5` print numbers and non-JSON values), dependency lists, and descriptors,
including schemas, sensitive fields and write operations.

### D1 and D2: where the numbers change

The SDK's server decodes the request input without preserving integers, so a
number is a `float64` on the plugin side whatever the host sent. The output
direction is not affected: the host decodes a response with the integers kept, so
an integer a plugin returns comes back as `int64`. The host's own encoding of a
request does not lose digits either: a `WhatIf` input converted from a typed map
or a struct (`F2`) goes out with its integers intact, so the change happens in
the SDK's server. Nothing in scafctl can fix this from the host side without
changing the wire format, which this change does not do.

### D7: context values

The request carries these, and the provider reads the same values through the same
context accessors as a built-in: dry-run, execution mode, working directory,
output directory, conflict strategy, backup, parameters, iteration context and
solution metadata. The request also carries per-execution settings and the
authentication profile, which the SDK server hands to the plugin through the
SDK's own settings and profile accessors instead of the host's.

These are not carried, by design: the resolver context (`_`), the invoking
directory, the solution directory (it stands in for an absent working directory,
so relative paths resolve the same), the declared scalar type, the template
function binder, the pre-resolved-inputs flag, the secret-property set, and the
run settings (`quiet`, `no color`), which reach a plugin through
`ConfigureProvider` instead.

The engine resolves every value reference before the call, so a plugin needs only
the concrete inputs. Forwarding the resolver context would bloat requests and
give a plugin a way to read data its input schema never declared. Whether to
forward any of these is a protocol decision, not a fix.

### Why the message provider matches with a terminal

With terminal streams, a built-in `message` provider writes to them and sets
`Streamed`. The plugin form reaches the same result: the adapter relays what the
provider wrote as stream chunks, the wrapper writes them to the same streams, and
the final result carries `Streamed: true`. The two forms differ only when there is
no terminal (`D13`).

## Out of Scope

- Extracting a provider. `static` and `parameter` stay built in because
  serialization dominated their cost.
- Changing the wire format, forwarding more context, or changing SDK behavior.
- Plugin lifecycle: sockets, pools, eviction, protocol checks, crashes and
  timeouts. The only change to a pool is the option it passes when it builds a
  wrapper (`F3`).
- A public SDK helper that adapts a provider into a plugin. The adapter here is
  internal and for tests.
