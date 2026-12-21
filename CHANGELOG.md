# Changelog

All notable changes to this project will be documented in this file.

## [unreleased]

### 🚀 Features

- *(state)* [**breaking**] Split the solution `state` block into `state.load` (read only, before resolvers run) and `state.save` (a list of targets, the only write mechanism, after a successful run). `state.backend`, `state.emit`, and `saveOverrides` are removed and rejected when a solution is decoded, with a migration hint: rename `backend` to `load` and add `save: [{extends: load}]` to keep writing to the same place. An `extends: load` target inherits the load block's provider and inputs with its own inputs merged on top, replacing `saveOverrides` (e.g. load from `main`, save to a feature branch). Each save target has its own `format` (`full`, or the lean, timestamp-free `intent` projection with an opaque `attestation` carried verbatim), `parameters` include/exclude narrowing, `enabled` condition, and opt-in `checkpoint: true`, which also writes a full-format target before workflow actions so immutable locks survive an action failure (previously locks were always committed before actions). Relative state paths now resolve against the invoking working directory, not the solution directory -- including for bundled catalog solutions. `state.enabled` and `state.load.inputs` are optional in the schema (#835)
- *(cli)* [**breaking**] `--state-file` on `run solution`, `run resolver`, and `run action` now only replaces the load block: the file must exist (exit 3 otherwise), the solution's save targets still run, and the file itself is never overwritten. Add `--state-output` (write the full document to one file instead of the save targets), `--no-state-output` (skip every save target), and `--allow-missing-locks`: replaying a document that has parameters but no immutable locks (such as an intent document) through a solution with immutable resolvers now fails unless it is given. State loads and saves print one-line stderr indicators (`state: reusing ...`, `state: saved <location> (<format>)`), and every flag that replaces declared configuration says so (#835)
- *(lint)* [**breaking**] State lint rules follow the load/save split (80 rules): rename `missing-/invalid-state-backend` to `missing-/invalid-state-load-provider`, `missing-/invalid-state-emit-backend` to `missing-/invalid-state-save-provider`, and `state-save-override-state-ref` to `state-save-state-ref`; remove `state-format-lossy-with-immutable`; add `invalid-state-save-extends`, `invalid-state-save-checkpoint`, `state-requires-load`, `state-requires-full-save`, `immutable-without-checkpoint`, and `empty-state-config`. `immutable-requires-state` also fires for a state block that neither loads nor saves (#835)
- *(mcp)* [**breaking**] Rename the `list_context_variables` phase `state-backend` to `state`, and document `__params` as available to Go templates as well as CEL (#835)
- *(lsp)* Add `scafctl lsp` language server (stdio) with live lint diagnostics, hover, completion, go-to-definition/references, and document symbols for solution YAML files (#753)
- *(lsp)* Add quick-fix code actions for lint diagnostics surfaced by the language server (#792)
- *(refactor)* Add `scafctl refactor rename resolver` (and rename for actions, calls, and author functions) -- source-preserving, comment/formatting-safe renames across a solution file, backed by a positioned reference index (#752)
- *(solution)* Add solution-author-defined Go template functions (`spec.functions`) so authors can define and invoke their own reusable template helpers (#732)
- *(editors)* Add a VS Code extension for scafctl solution files: syntax highlighting, snippets, and language-server integration (#756)
- *(cli)* `plugins list` now dedupes to the latest cached version per plugin (name+platform) by default, matching `catalog list`'s existing behavior; pass `--all-versions` (or its alias `--all`) to show every cached version (#532)
- *(provider)* [**breaking**] Give the `parameter` provider an explicit `type` enum (`auto`, `string`, `raw`, `int`, `float`, `bool`, `json`, `csv`) for per-type coercion, replacing the previous all-or-nothing `type: string` escape hatch. Automatic inference (`auto`, the default) no longer splits comma-separated values into lists -- set `type: csv` to opt in. Numeric-looking values continue to infer to numbers under `auto`; use `type: string` to keep them strings (e.g. for CEL `matches()`) or `type: raw` to disable inference entirely. Typed values that fail to parse now error clearly instead of silently returning the wrong type (#624)
- *(lint)* Add `parameter-numeric-matches` rule (warning) to flag resolvers that read a numeric `parameter` default without an explicit `type` yet call `matches()` on the value, where automatic inference would coerce the value to an integer and fail at runtime
- *(lint)* Add `unknown-resolver-reference` rule (error) to catch an unambiguous reference -- hard CEL access (`_.name`, `_["name"]`), an explicit `rslvr:` reference, or an explicit template accessor (`{{ ._.name }}` / `{{ ._name }}`) -- that names a resolver which is not defined. Previously such a typo only surfaced indirectly as an `unused-resolver` warning on the correctly-spelled resolver, or at run time when the dependency graph failed to build. Bare Go-template accessors remain the domain of `template-unknown-accessor` (which understands `data`-key and `forEach`-alias scope) and optional access (`_.?name`) of `undefined-optional-reference`. Engine-injected context keys are exempt: the whole `__` namespace (`__actions`, `__item`, `__index`, `__error`, `__plan`, ...) is reserved for the engine and never reported (#696)
- *(lint)* [**breaking**] Make `unused-resolver` severity context-dependent: it stays a warning when the solution has a `spec.workflow` (a workflow could have consumed the resolver, so an unreferenced one is a genuine orphan), and is reported at info when the solution has no workflow (every graph-terminal resolver IS the intended output, run directly via `run resolver <name>`). An explicit but empty `workflow: {}` counts as having a workflow and stays at warning. This clears ~294 benign warnings across the bundled examples while keeping the 33 genuine orphans visible. Solutions gated with `validate solution --strict` that relied on these warnings failing will now pass; the typo class those warnings incidentally caught is now covered directly by the new `unknown-resolver-reference` error (#696)

- *(resolver)* [**breaking**] Decouple validation from the resolution dependency graph via two-phase execution. Validation rules that reference other resolvers (including message-only references) are now *deferred* and run after all resolvers resolve, so cross-resolver validation no longer forms false ordering cycles. Rules referencing only `__self` run *inline* and fail fast. Immutable-lock state now commits after deferred validation passes and before actions run (previously after actions). The old "sink resolver" workaround for cross-resolver validation is retired (#552)
- *(lint)* Add `deferred-validation-not-fail-fast` rule (info) advising when a resolver has a cross-resolver validation rule that runs in the deferred phase
- *(provider)* Add optional per-entry `data` map to the go-template `render-tree` operation, shallow-merged over the shared `data` (per-entry values win), enabling single-resolver fan-out where one template renders once per item with its own variables and output path
- *(provider)* Add verbatim (raw) passthrough to the go-template `render-tree` operation: a provider-level `rawGlobs` list of doublestar patterns matched against each entry's full relative path, plus a per-entry `raw` boolean that overrides the globs (`true` forces verbatim, `false` forces rendering). Raw entries are copied byte-for-byte with no parsing, delimiters, `ignoredBlocks`, or per-entry `data`. The `missing-template-dependency` lint rule skips `rawGlobs`-matched files. Mirrors Cookiecutter's `_copy_without_render`.
- *(provider)* Add tree fan-out to the go-template `render-tree` operation via `forEach` (`{item?, index?, in}`) plus a required `pathTemplate`. The whole entry set renders once per item in the collection into a single flat array (N entries x M items), routing each item's copy to a distinct output path computed from the item alias, `__index`, shared `data`, and the reserved `__file*` path parts. `forEach.in` is resolved by the spec layer (resolver/CEL references yielding an array); duplicate rendered paths are a hard error. Mirrors Terraform module `for_each`.

- *(auth)* [**breaking**] Drop the legacy OAuth token-metadata compatibility shim when bumping scafctl-plugin-sdk to v0.11.0. Credentials persisted by earlier versions (which carried fields such as `refreshTokenExpiresAt` / `loginFlow`) no longer deserialize, so a one-time re-login is required after upgrading.
- *(state)* Add `saveOverrides` field to state backend for save-time-only input resolution, enabling patterns like loading from `main` and saving to a resolver-derived feature branch
- *(cli)* Add `--no-state` flag to `run solution`, `run resolver`, `run action`, and `render solution` to skip the entire state lifecycle (load, immutable verification, and save) for CI/offline runs. A one-line stderr notice is emitted when a state-enabled solution is run with the flag; resolvers that read the `state` provider fall back to their defaults (#622)
- *(lint)* Add `resolver-cycle` rule (error) to detect circular dependencies in the resolver dependency graph
- *(lint)* Add `missing-template-dependency` rule (warning) to detect render-tree resolvers missing template file dependencies
- *(lint)* Change `hyphenated-name` severity from info to warning and recommend camelCase instead of underscores
- *(lint)* Add template-file scanning to prevent false-positive `unused-resolver` warnings for resolvers only referenced in `.tpl` files
- *(lint)* Add `state-save-override-state-ref` rule (error) to catch circular state provider references in saveOverrides
- *(lint)* Add `state-github-no-save-branch` rule (info) to suggest save-specific branch configuration for GitHub state backends
- *(cli)* [**breaking**] Unified solution auto-discovery and resolution chain across all commands (#260)
  - Add `taskfile.yaml` and `taskfile.yml` to default discovery search order (after solution/binary files, before actions)
  - All commands now use the same resolution chain: `-f` flag → positional catalog ref → auto-discovery
  - Multi-match ambiguity handling: low-risk commands (run, lint, test) warn and use first match; high-risk commands (build) error and require `-f`
  - Auto-discovery now prints "Using {path}" when a solution is found
  - Fix lint auto-discovery bug where discovered path was not passed to the linter
  - Fix test functional error message to include searched paths
  - `taskfile.yaml` is NOT searched in action discovery mode
- *(dryrun)* [**breaking**] Replace static `MockBehavior` string with dynamic `WhatIf` function on provider `Descriptor` for context-aware dry-run messages
- *(dryrun)* [**breaking**] Remove resolver-level dry-run (`run resolver --dry-run` removed); use `run solution --dry-run` or `run resolver --graph` instead
- *(dryrun)* [**breaking**] Resolvers now execute normally during dry-run (side-effect-free) instead of being mocked, providing real data for WhatIf messages
- *(dryrun)* Add `--verbose` flag to `run solution --dry-run` to include materialized inputs in report
- *(plugin)* Add `DescribeWhatIf` gRPC RPC so plugin providers generate WhatIf messages identical to builtin providers
- *(mcp)* [**breaking**] Rename `mock_data` parameter to `resolver_overrides` in `dry_run_solution` MCP tool
- *(file)* [**breaking**] Add conflict resolution strategies to file provider (`onConflict` input with five strategies: `error`, `overwrite`, `skip`, `skip-unchanged`, `append`)
- *(file)* [**breaking**] Change file provider default write behavior from silent-overwrite to `skip-unchanged` (SHA256 content comparison)
- *(file)* [**breaking**] Change `filesWritten` semantics in `write-tree` output from `len(entries)` to `created + overwritten + appended` (files actually written to disk)
- *(file)* Add `backup` input for `.bak` file creation before mutating existing files (overwrite, skip-unchanged when content differs, append)
- *(file)* Add `append` strategy with `dedupe` option for line-level deduplication (e.g., `.gitignore` management)
- *(file)* Add `failFast` input for `error` strategy in `write-tree` (default: collect all conflicts, then fail)
- *(file)* Add per-file status reporting (`created`, `overwritten`, `skipped`, `unchanged`, `appended`) in `write` and `write-tree` outputs
- *(file)* Add per-entry `onConflict`, `backup`, `dedupe` overrides in `write-tree` entries
- *(cli)* Add `--on-conflict` flag to `run solution` and `run provider` commands
- *(cli)* Add `--backup` flag to `run solution` and `run provider` commands
- *(file)* Add conflict-aware dry-run with `_plannedStatus` and `_strategy` reporting
- *(auth)* [**breaking**] Add builtin GitHub authentication handler (#78)
- *(auth)* Add GCP authentication handler (#80)
- Prepare codebase for MCP server integration (#81)
- *(mcp)* Add MCP server implementation with tools for solutions, providers, CEL, auth, catalog, schema, and examples (#82)
- [**breaking**] Consolidate test schema under \spec.testing\ and add mock HTTP… (#84)
- *(auth/gcp)* [**breaking**] Native browser OAuth for GCP login, add gcloud-adc flow (#85)
- Add schema validation to lint, Entra group membership, and AADS… (#86)
- Add auto and list output formats to kvx (#87)
- *(mcp)* Add solution developer experience tools (Phase 5) (#88)
- *(kvx,provider)* Replace bespoke TUI with schema-driven kvx card-l… (#95)
- *(auth)* Add diagnose command, enhance list/status/token/login com… (#96)

### 🛡️ Security

- *(plugin)* [**breaking**] Provider plugins start with a sanitized environment on every CLI path. `run`, `render`, `run provider`, nested solution execution, the API server's pools, and the kubeconfig helper previously handed a provider plugin the full host environment (`GITHUB_TOKEN`, `AWS_*`, `SSH_AUTH_SOCK`, ...); they now pass only a base allowlist (`PATH`, `HOME`, `TMPDIR`, `USER`, `LOGNAME`, `LANG`, `LC_ALL`, `TZ`, the go-plugin port variables, and the Windows counterparts) plus the variables named in the new config key `plugins.env.allow`, the embedder grants in `RootOptions.PluginEnvAllow`, and the plugin's own `bundle.plugins[].env`. Entries are exact names or a prefix with one trailing `*` (at most 64); names match case-sensitively except on Windows. A variable that is not granted reads as unset, with no error. MCP sessions keep the full host environment, and auth-handler plugin processes keep inheriting it. Migration: declare what a plugin reads on its entry -- for example `bundle.plugins: [{name: env, kind: provider, version: latest, env: [DEPLOY_ENV]}]` for the `env` provider, or `env: [SSH_AUTH_SOCK]` for `git` over SSH -- and list operator-level variables under `plugins.env.allow`. Interactive CLI commands need no entry for a proxy or a custom CA bundle: they pass `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `ALL_PROXY` (and the lower-case spellings), `SSL_CERT_FILE`, and `SSL_CERT_DIR` to their plugins on their own, except that an explicit `httpClient.trustedProxy: false` withholds the proxy variables. The API server and the remote MCP transports share none of them, so a server whose plugins need a proxy lists them under `plugins.env.allow`. A variable granted to `exec` is visible to every command that entry runs. `run provider` has no declaration to carry grants, so only `plugins.env.allow` widens its environment. The API and MCP servers share one plugin process among requests and reuse it only for a request that grants the plugin exactly what it was started with: a request with different grants replaces an idle process (including a preloaded official provider, when the server's plugin policy lets the replacement start) and is refused with `plugin.ErrPluginGrantsConflict` (HTTP 409 over the API) while the process is busy. With external plugins disabled, the API server's default, a solution that declares grants for a preloaded official provider is refused with HTTP 403 instead and the preloaded provider keeps serving other requests; set `apiServer.plugins.allowExternal: true` to let such a request restart the provider with its grants. `scafctl kube login` and its siblings still honor `KUBECONFIG`.
- *(plugin)* [**breaking**] Provider plugins are denied auth handlers and user secrets unless their `bundle.plugins` entry grants them. A provider plugin could previously ask the host for a token from any registered auth handler and read any user secret outside the reserved internal namespaces; it now reaches only the handlers listed in `authHandlers` (`GetAuthToken`, `GetAuthIdentity`, `GetAuthGroups`, `ListAuthHandlers`, which lists only the granted ones) and the secrets listed in `secrets` (`GetSecret`, `ListSecrets`; exact names or a prefix with one trailing `*`, read-only). A request that names no handler is denied. The internal prefixes (`scafctl.` and the embedder's own) can never be granted. `run provider` has no declaration to carry grants, so a plugin run that way is denied every auth handler and secret. `HostServiceDeps.AllowedAuthHandlers` and `AllowedSecretPatterns` now mean "nil is unrestricted, non-nil is exactly this set, an empty set denies all", and the CLI gives every provider plugin a non-nil set; auth-handler plugin clients and embedders that never set one keep today's behavior. A denial names the plugin, the resource, and the YAML to add (`plugin "github" is not granted auth handler "github": add it to bundle.plugins[name=github].authHandlers`). Migration: declare the official `github` (`authHandlers: [github]`), `identity` (`authHandlers: [entra]` and an explicit `handler:` input), and `secret` (`secrets: [api-token]`) providers with the grants they use. Embedders compose `plugin.GrantClientOptions`, `WithAuthHandlerGrants`, `WithSecretGrants`, and `WithEnvGrants`.
- *(solution)* [**breaking**] Add `env`, `authHandlers`, and `secrets` to `bundle.plugins[]` (valid on `kind: provider` entries only) and validate them wherever a solution loads: a malformed entry, a list over its limit (64 env, 32 handlers, 64 secrets), a secret grant under an internal namespace, or a grant on a non-provider entry now fails `run`, `render`, `lint`, and `build` with every problem listed. Add the `invalid-plugin-grant` lint rule (error, 93 rules), reported at the offending entry such as `bundle.plugins[0].secrets[1]`. The repository's own `actions.yaml`, examples, and integration solutions declare the grants they rely on.
- *(state)* [**breaking**] Mask sensitive parameters before they are written to state. A `-r` value read through the `parameter` provider by a resolver marked `sensitive: true`, or whose result is credential-backed (it resolved or derived from a `scrt:` or `tkn:` value), is persisted as `[REDACTED]` in the saved `parameters` and in the invocation record `command.parameters`, on the final save and on a `checkpoint: true` write. A dynamic key, `all: true`, or a `call:` source masks every parameter. A masked entry is not replayed: the parameter falls back to its default or must be passed with `-r` again (a saved value that is exactly `[REDACTED]` is treated as masked). Parameters read only by ordinary resolvers are saved and replayed as before.

- *(plugin)* Auth-handler plugin clients registered by the CLI now receive the host secret store scoped to their own namespace (`scafctl.auth.<handler>.`) through a new `plugin.WithSecretScope` client option, applied at both registration sites (lazy fallback resolver and cached-official wrapper loop). They previously got the store with an empty `AllowedSecretPrefix` -- the gate's allow-all state -- so any fetched or cached auth-handler plugin could read, overwrite, or delete every secret in the store, including other handlers' refresh tokens. The scope is order-independent and fails closed on an empty or non-segment (e.g. dotted) handler name -- a dotted name would otherwise nest one handler's namespace inside another's under plain prefix matching; embedders composing `WithHostDeps` themselves keep the existing semantics (#873)

- *(solution)* Apply the private-IP SSRF guard when fetching a solution from a URL. `Getter.FromURL` -- the single choke point for `Get`, `GetWithBundle`, and `GetWithLayers` -- previously fetched any caller-supplied URL without the check the `http` provider already applied, so loopback, private, link-local, and cloud-metadata addresses (e.g. `169.254.169.254`) were reachable. The guard denies by default and yields only to an explicit `httpClient.allowPrivateIPs: true`. Note the shared validator inspects IP literals and a small known-hostname set; a DNS name resolving to a private address is still not blocked
- *(api)* Enforce the admin authorization policy the API surface documentation already described but never implemented. `/v1/admin/*` now requires an `admin` role claim when authentication is enabled, and a loopback peer address when it is disabled. Proxy headers (`X-Forwarded-For`, `Forwarded`, `X-Real-IP`) are never trusted to grant access, and a loopback request carrying one is denied -- otherwise a same-host reverse proxy, the deployment the server itself recommends, would expose admin endpoints to every caller. All denials return an identical 403 so the authentication mode cannot be probed
- *(api)* Add `apiServer.allowedHosts`, a `Host` header allowlist providing DNS-rebinding protection for `/v1/*` (supports `*.example.com` wildcards). An empty list -- the default -- accepts any `Host`, so enabling the check is opt-in and cannot break an existing deployment. `/health` and `/metrics` stay exempt so Kubernetes probes continue to work
- *(api)* Add `apiServer.idleTimeout` and `apiServer.maxHeaderBytes`. The idle default matches `requestTimeout`: Go falls back to `ReadTimeout` when `IdleTimeout` is unset, so a larger value would have *extended* the idle window rather than bounding it
- *(api)* Warn at startup when the server binds a non-loopback address with authentication disabled. The API executes caller-submitted solutions by design, so that combination exposes solution execution to anyone who can reach the port
- *(docs)* Document the API server in the production hardening checklist, which previously omitted it entirely, and correct the `requestTimeout` (30s -> 60s) and `maxConcurrent` (100 -> 1000) defaults in the API surface reference
- *(httpc)* [**breaking**] Disable HTTP/HTTPS proxy routing by default for every policy-protected client (`http` provider, parameter fetches, solution `fetch:`, `solution/get.Getter`). A proxied request is dialed to the proxy, not the target, so the dial-time destination-address check never runs for that hop -- only a one-time check against a LOCAL DNS answer does, before hand-off to the proxy. A proxy whose own resolution differs (split-horizon DNS, a rebind between check and hand-off) could previously reach a private or metadata address through that gap even with `httpClient.trustProxyResolution` left at its default `false`. No `HTTP_PROXY`/`HTTPS_PROXY` environment variable is honored unless the new `httpClient.trustedProxy: true` explicitly marks the configured proxy as trusted to enforce an equivalent egress policy itself (#846)
- *(httpc)* [**breaking**] `httpc.NewClient` now defaults an omitted `Transport` to the no-proxy transport, and both `ProxyAwareTransport` variants ship without a preinstalled dialer so the upstream library installs its enforcing one: a blocked destination is refused BEFORE the TCP connection is established, not connected and rejected afterwards. Previously the no-proxy transport inherited `http.DefaultTransport`'s `DialContext`, which selected upstream's connect-then-check path -- a probe could learn a port was open on a blocked address from the successful connection alone -- and a bare `NewClient(nil)` still honored ambient `HTTP_PROXY`/`HTTPS_PROXY` with no `trustedProxy` opt-in. Callers restoring proxy routing now pass `ProxyAwareTransport(true)` explicitly; nothing observable changes for permitted requests (the upstream enforcing dialer uses the same 30s dial/keep-alive defaults) (#846)
- *(config)* [**breaking**] Reject IPv4-mapped IPv6 CIDR notation (for example `::ffff:127.0.0.1/32`) in `httpClient.allowedPrivateCIDRs`. Go masks such an entry in its 16-byte form, so that example does not name one host -- it silently grants the network `::/32`, a vast range including `::1`. The rejection error names the equivalent IPv4 CIDR to write instead; a mapped literal without a prefix continues to narrow to the single IPv4 host it names (#846)
- *(docs)* `config init --full`'s embedded template now documents the destination-address policy section (`allowedPrivateCIDRs`, `allowPrivateIPs`, `trustedProxy`, `trustProxyResolution`) to match `examples/config/full-config.yaml`, so the security controls this release ships are no longer missing from the one file the generator writes (#846)

### 🐛 Bug Fixes

- *(httpc)* [**breaking**] `solution/get.Getter`'s destination-address (SSRF) policy is now fixed when the Getter is constructed (`NewGetter`/`NewGetterFromContext`), not re-derived per call from the `ctx` passed to `FromURL`/`Get`/`GetWithBundle`/`GetWithLayers`. An embedder that built a bare `NewGetter()` and relied on passing a differently-configured `ctx` on each call to vary the policy will now silently get the policy in effect at construction time. Pass `WithAppConfig(&cfg.HTTPClient, logger)` to `NewGetter` (or use `NewGetterFromContext`, which already applies it) instead (#846)
- *(config)* `config set` now persists the four destination-address policy keys (`httpClient.allowPrivateIPs`, `allowedPrivateCIDRs`, `trustProxyResolution`, `trustedProxy`). Set stored the value in the config layer but did not synchronize the loaded configuration, so Save overwrote the whole `httpClient` subtree from the stale in-memory copy: the command reported success and the value was gone on the next load. The allowlist's absent-versus-empty distinction survives the round trip, and a value Set cannot interpret fails closed to unset rather than guessing a security setting (#846)
- *(config)* `Manager.Save`/`Manager.SaveAs` now validate before writing, so a configuration the loader would reject can no longer be persisted: `config set httpClient.allowedPrivateCIDRs <invalid CIDR>` reports the offending key and value and exits with the file untouched, instead of reporting success and leaving a config every subsequent Load refuses. The `allowedPrivateCIDRs` 100-entry cap holds at the persistence boundary too, and no `Save`/`SaveAs` caller can regress an on-disk file that was valid (#846)
- *(auth)* A hostname-inventory fetch refused by the destination-address policy now names `httpClient.allowedPrivateCIDRs` in its error -- the key an operator can actually change -- instead of the upstream library's Go-field wording, matching every other policy-protected fetch path (#846)
- *(httpc)* Policy-denial errors no longer give contradictory advice for non-exemptible destinations. A cloud-metadata or IPv4-derived IPv6 denial now says no configuration setting can permit the destination, while an ordinary private-address denial still names `httpClient.allowedPrivateCIDRs` as the control that would allow it (#846)
- *(provider)* [**breaking**] The `parameter` provider no longer applies `auto` type inference to an authored `default`. A default keeps its YAML-authored type (a quoted `"false"` stays the string `"false"`, `"0123"` keeps its leading zeros, a bare `false`/`42` stays a bool/int), which stops surprising, lossy coercions of quoted string defaults. Inference and `file://`/stdin source resolution now apply only to CLI-supplied values (always untyped strings), matching how Terraform/Helm treat typed defaults vs. stringly-typed overrides. Set an explicit `type` (e.g. `type: int`) to coerce a default. The `parameter-numeric-matches` lint rule now fires only for a *bare* numeric default, and quoting the default is a valid fix.
- *(auth)* Preserve login-time client ID during token rotation (#79)
- *(plugin)* Plugin processes and their sockets no longer outlive an invocation that ends badly. On Unix the host now creates a private `plugin-dir*` directory for each plugin's socket, passes it to the plugin in `PLUGIN_UNIX_SOCKET_DIR`, and removes it when the client is killed, so a plugin that crashes, panics, is killed, or fails its handshake no longer leaves a socket file in the temp directory. The host makes no directory on Windows (go-plugin uses TCP), when the socket path would exceed the platform limit, or when `PLUGIN_UNIX_SOCKET_DIR` is already set in its environment, which it honors.
- *(plugin)* `Pool.Adopt` and `VersionPool.Adopt` now kill the client they are handed when the pool is already closed, instead of dropping it and leaving the plugin process running. `VersionPool.Adopt` also checks that the pool is open under the lock `Shutdown` takes, so an adopted client can no longer slip in after `Shutdown` has taken its snapshot.
- *(plugin)* `VersionPool` no longer drops a live plugin process from the pool when a request that was waiting on an evicted process cleans up after it. The cleanup removed the entry by key, so a request that had already replaced the evicted process (for example one that needed different grants) lost its replacement from the pool while requests still held it, and `Shutdown` never stopped the orphaned process. It now removes only the entry it waited on, and a request that finds the process it was about to use replaced loads again instead of failing with `plugin evicted while idle`. The idle-timeout sweep also marks an entry as evicted under the lock that found it idle: a request that had already looked the entry up could previously take a reference on a process the sweep was about to stop, or had just stopped, and now loads again. A removed entry's providers are also retracted from the shared registry before the pool lock is released, so a replacement that loads straight away can no longer find its provider identity still taken, skip registering, and then lose the departed entry's registration, which left a running process that nothing could reach.
- *(api)* `Server.Start` now releases the plugin pool and any clients passed to `WithServerPluginClients` when it fails to start (the server cannot listen, or its TLS configuration is invalid), as it already did when it was stopped by a signal or a cancelled context. Previously those start failures left the plugin processes running. An embedder that keeps using a client it passed to the server after `Start` returns will find it killed.
- *(docs)* The plugin documentation no longer says the host calls `StopProvider`/`StopAuthHandler` when shutting a plugin down: `Client.Kill()` asks the go-plugin server to shut down, waits briefly, then force-kills. A new "Process Cleanup" section documents the cleanup guarantees and the known limitation that a second interrupt, or SIGKILL, skips cleanup.

### 💼 Other

- *(deps)* Bump github.com/danielgtaylor/huma/v2 from 2.37.1 to 2.37.2 (#93)
- *(deps)* Bump github.com/oakwood-commons/kvx from 0.4.0 to 0.6.0 (#92)
- *(deps)* Bump goreleaser/goreleaser-action from 6 to 7 (#91)

### 🚜 Refactor

- *(mcp)* Reduce MCP server-instructions context footprint and Go-source duplication: dedupe repeated `cwd` parameter descriptions and the `onConflict`/provider-capability enum literals into shared constants in `pkg/mcp/descriptions.go` (a source-level maintainability cleanup -- each tool's JSON schema still serializes its own copy of the description text, so this does not by itself shrink the `ListTools` wire payload), trim the `preview_resolvers` tool description from tutorial prose to a factual summary, and cut `serverInstructionsTemplate` by ~71% (14.7KB -> ~4.3KB) by replacing inlined tutorials (CEL variables, function catalogs, CLI examples, tool latency guide) with pointers to the equivalent on-demand MCP tools (`list_context_variables`, `list_cel_functions`, `get_provider_schema`, `explain_concepts`, etc) -- the `preview_resolvers` and `serverInstructionsTemplate` trims are what actually shrink the wire payload. No tool behavior, schema values, or enum values changed (#729)
- [**breaking**] Remove all deprecated wrappers, aliases, and dead code (#117)
  - Delete `pkg/cmd/scafctl/resolver/` package; use `run resolver` instead
  - Delete forwarding wrappers in `pkg/cmd/scafctl/run/common.go`; callers use `pkg/solution/execute` directly
  - Delete `pkg/cmd/scafctl/secrets/validation.go`; callers use `pkg/secrets` and `pkg/secrets/crypto` directly
  - Delete type aliases from `cache/info.go`, `cache/clear.go`, `config/paths.go`, `get/resolver/refs.go`; callers use domain packages (`pkg/cache`, `pkg/paths`, `pkg/resolver/refs`)
  - Remove deprecated wrappers from `get/celfunction/celfunction.go`; callers use `pkg/provider/detail` directly
  - Delete dead `fallbackKeyring` struct from `pkg/secrets/keyring.go`
  - Rename `ProviderDescriptor.Deprecated` → `ProviderDescriptor.IsDeprecated` (JSON tag `deprecated` preserved for wire compatibility)

### 🧪 Testing

- Add solution integration tests for exclusive actions, forEach f… (#83)
- *(plugin)* Add the `plugintestutil` package: a configurable fixture plugin (start failures, hangs, crashes, panics, undecodable output, early stream end, protocol-version and unknown-field behavior, host callbacks) and a per-test sandbox that counts the processes, sockets and socket directories a test leaves behind, with lifecycle tests for the plugin client, pools, `api.Server` and the `scafctl` binary.

## [0.4.0] - 2026-02-17

### 🚀 Features

- [**breaking**] Add object type coercion, single final-value coercion, and action streaming output (#77)

## [0.3.0] - 2026-02-16

### 🚀 Features

- *(build)* Add incremental build caching and remote artifact auto-caching (#47)
- *(soltesting)* Implement functional testing framework (#49)
- *(testing)* Add subprocess executor and functional integration test suite (#63)
- *(test)* Add test init command and watch mode for functional testing (#64)

### 🚜 Refactor

- *(cmd)* [**breaking**] Eliminate Root() package-level state for parallel exection (#48)

### ⚙️ Miscellaneous Tasks

- Prepare repository for public release (#65)
- Block fork PR workflows and update Go dependencies (#76)

## [0.2.0] - 2026-02-12

### 🚀 Features

- *(secrets)* [**breaking**] Add file-based keyring fallback with user-facing warnings (#35)
- *(provider)* Add directory builtin provider with documentation (#36)
- *(examples)* Add k8s-clusters forEach template rendering example (#37)
- *(logging)* [**breaking**] Overhaul CLI logging with quiet-by-default and user-controlled output (#38)
- *(exec)* [**breaking**] Add cross-platform embedded POSIX shell interpreter (#39)
- *(run)* [**breaking**] Add 'run resolver' command for debugging and inspection  (#40)
- *(paths)* [**breaking**] Use CLI conventions for XDG paths on macOS (#41)
- *(run resolver)* [**breaking**] Add graph, snapshot, dry-run, and skip-transform modes (#42)
- *(cli)* Add 'scafctl run provider' command for direct provider execution (#43)

### 🐛 Bug Fixes

- *(release)* Migrate from deprecated brews to homebrew_casks (#33)

### 📚 Documentation

- [**breaking**] Comprehensive Hugo site improvements and release pipeline enhancements (#34)

## [0.1.0] - 2026-02-10

### 🚀 Features

- *(solution)* Add mycli get solution command (#1)
- *(cel)* Start cel implementation (#2)
- *(cel)* Implement custom CEL extension functions (#3)
- *(gotmpl)* Implement Go templating service with customizable options (#5)
- *(celexp)* [**breaking**] Add comprehensive testing, helpers, and validation features (#14)
- New design docs (#13)
- *(httpc)* [**breaking**] Add production-grade HTTP client enhancements (#16)
- *(design)* [**breaking**] Add provider capabilities and execution context support (#17)
- *(provider)* Add comprehensive provider system (#19)
- *(spec)* [**breaking**] Add shared spec package with ValueRef, type coercion, and snapshot support (#20)
- *(cmd)* [**breaking**] Integrate kvx library for interactive result viewing (#22)
- [**breaking**] Major release with catalog system, bundling, and public release prep (#24)

### 💼 Other

- *(deps)* Update kvx to latest version (#25)

### 📚 Documentation

- *(resolvers)* Clarify execution semantics and add implementation guidance (#18)
- *(internal)* [**breaking**] Consolidate internal docs into design/ (#32)

### ⚙️ Miscellaneous Tasks

- *(start)* Where it all starts
- *(actions)* Add github actions (#4)
- Update solution struct (#6)
- Update design docs (#7)
- Update docs (#8)
- *(docs)* Fix some issues copilot found (#10)
- Rename package for org rename (#11)
- Make copilot instructions less verbose (#12)
- *(docs)* Fix docs (#15)
- Update license (#21)

<!-- generated by git-cliff -->
