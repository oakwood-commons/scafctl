---
title: "Plugin Isolation and Credential Scoping"
weight: 15
---

# Plugin Isolation and Credential Scoping

## Purpose

This document defines the isolation boundary between the host and provider
plugin processes: which environment variables a plugin process inherits, which
credentials it may request from the host, how one plugin's grants differ from
another's, and which values are masked before they reach state files.

The model is **default deny**: a provider plugin receives nothing from the host
environment or credential stores unless the solution (or the operator) says it
should. Grants are spelled in `bundle.plugins`.

## Threat model

- A **provider plugin binary** is third-party code fetched from a catalog. It is
  hostile until proven otherwise: it may read whatever it can reach, exfiltrate
  it over its own network connections, and cache values in its own memory
  across runs when pooled.
- A **solution file** is configuration, but it selects plugin binaries and
  wires their inputs. A malicious solution is out of scope for this model (it
  can already ask the `exec` provider to run commands); the model constrains
  *plugins*, not solution logic.
- The **host environment** often carries operator credentials
  (`GITHUB_TOKEN`, `AWS_*`, `SSH_AUTH_SOCK`, `DATABASE_URL`). Any child process
  that inherits the full environment can read them in a single syscall.
- The **host secret store** holds user secrets and internal token caches. A
  plugin that can mint a token for *any* registered auth handler, or read
  *every* user secret, has all of the operator's authority, not just the slice
  the solution intended.
- **State files** are written to disk and often committed or exported. A
  credential that reaches one in plaintext has left the trust boundary.

Not in scope: a plugin attacking the host process over the gRPC channel (the
callback surfaces are parameter-validated), one plugin impersonating another
to the registry (names are host-controlled), and a plugin reading what any
process of the same user can read (files, the network). Isolation covers what
the host hands to a plugin, not what the operating system lets a process reach.

## The matrix

Rows are host entry points; columns are the resources a plugin may touch.
"Provider plugins" and "auth-handler plugins" are the two plugin kinds.

| Entry point \ Resource | Provider plugin: process environment | Provider plugin: auth handlers | Provider plugin: user secrets | Auth-handler plugin: environment | Auth-handler plugin: secrets |
| --- | --- | --- | --- | --- | --- |
| `run solution` / `run resolver` / `run action` / `render` (one-shot CLI) | sanitized: base allowlist + the CLI proxy and trust-root variables (see [below](#proxy-and-certificate-variables-in-cli-mode)) + `plugins.env.allow` + `bundle.plugins[].env` | only `bundle.plugins[].authHandlers` | only `bundle.plugins[].secrets` (read-only) | inherits host env (unchanged) | own `scafctl.auth.<name>.` namespace (unchanged) |
| `run provider` (one provider, no solution) | sanitized: base allowlist + the CLI proxy and trust-root variables + `plugins.env.allow` (no declaration to carry more) | default deny (no declaration) | default deny (no declaration) | n/a | n/a |
| `scafctl serve` (API server, pools) | sanitized (pool default) + `plugins.env.allow`; no proxy or certificate variable unless listed there | grants of the declaration that started the process; a process is reused only by requests with identical grants (see [Pooled plugin processes](#pooled-plugin-processes)) | same | inherits host env | own namespace |
| `scafctl mcp serve` (MCP pool) | **full host environment, by design** (interactive) | only granted handlers (same pooling rule) | only granted secrets (same pooling rule) | full host environment | own namespace |
| Probes and discovery (`describe`, auth-handler probing, provider discovery) | always sanitized; no HostService wiring | none (no HostService) | none (no HostService) | always sanitized | none |
| Embedder code calling `plugin.NewClient` directly | the embedder's choice (`WithSanitizedEnv`, `WithEnvGrants`) | nil allowlist = unrestricted (the embedder's choice) | nil patterns = unrestricted (the embedder's choice) | unchanged | unchanged |

Three consequences of the matrix are deliberate:

- **MCP keeps the full host environment.** An interactive MCP session is the
  operator's own machine and the operator asked for the plugins to see their
  credentials (SSH agent sockets, tokens). MCP pools *do* enforce per-plugin
  credential grants: env breadth is a convenience, credential RPCs are
  authority. The per-plugin and operator-wide `env` grants have no effect in an
  MCP session, because nothing is withheld.
- **Auth-handler plugin processes keep inheriting the host environment**
  across all entry points. They are scoped for secrets by `WithSecretScope`
  and are registered outside solution `bundle.plugins` discovery; env-scoping
  them is a separate follow-up.
- **`run provider` cannot carry per-plugin grants.** It runs one provider
  without a solution, so only the operator-wide `plugins.env.allow` widens its
  environment and its credential RPCs are denied.

## Environment: default-deny allowlists

### Base allowlist

The base allowlist is the set of environment variables every sanitized plugin
process receives. It must stay free of anything that commonly carries
credentials:

~~~text
PATH, HOME, TMPDIR, LANG, LC_ALL, TZ, USER, LOGNAME,
PLUGIN_MIN_PORT, PLUGIN_MAX_PORT
~~~

plus the Windows counterparts a process needs to locate its own directories and
run commands:

~~~text
USERPROFILE, USERNAME, HOMEDRIVE, HOMEPATH, TEMP, TMP, APPDATA, LOCALAPPDATA,
PROGRAMDATA, SYSTEMROOT, SYSTEMDRIVE, WINDIR, COMSPEC, PATHEXT
~~~

The regression tests assert `AWS_*`, `KUBECONFIG`, `SSH_AUTH_SOCK`,
`GITHUB_TOKEN`, `NPM_TOKEN`, and `DATABASE_URL` are not in it. Proxy variables
(`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `ALL_PROXY`) and certificate variables
(`SSL_CERT_FILE`, `SSL_CERT_DIR`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`) are
**not** in the base list: proxy URLs can embed credentials
(`http://user:pass@proxy:8080`) and CA bundle paths vary by provisioning. An
interactive CLI shares the proxy variables, `SSL_CERT_FILE` and `SSL_CERT_DIR` on
top of the base list (see
[Proxy and certificate variables in CLI mode](#proxy-and-certificate-variables-in-cli-mode));
every other mode, and the other certificate variables, need an explicit grant.
`LC_ALL` is in the base list: it is locale formatting only and cannot carry
credentials.

Environment variable names compare **case-sensitively** everywhere except
Windows, where they compare without regard to case (`Path` and `PATH` are one
variable there).

### Proxy and certificate variables in CLI mode

The host's own HTTP clients honor the ambient proxy in interactive CLI mode and
tell their plugins so: `httpClient.trustedProxy` and
`httpClient.trustProxyResolution` default to true for a command that carries the
CLI proxy defaults. A plugin reads the proxy from its own process environment,
so withholding the variables would leave a plugin behind a corporate proxy
unable to reach the network. A command that carries the CLI proxy defaults
(every command except the network servers) therefore adds these variables to a
provider plugin's environment, on top of the base allowlist:

- the TLS trust-root variables `SSL_CERT_FILE` and `SSL_CERT_DIR`;
- the proxy variables `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` and `ALL_PROXY`,
  and their lower-case spellings `http_proxy`, `https_proxy`, `no_proxy` and
  `all_proxy` (Unix environment names are case-sensitive, and tools read both
  spellings). They follow the effective `httpClient.trustedProxy`: an explicit
  `false` withholds them, which also keeps proxy URLs, which can embed
  credentials, out of the plugin.

The API server (`serve`) and the remote MCP transports
(`mcp serve --transport sse|http`) never carry the CLI proxy defaults, so they
share none of these variables and stay fail-closed. A server whose plugins need
a proxy or a custom CA bundle lists the variables under `plugins.env.allow`;
`httpClient.trustedProxy: true` alone does not forward them. Interactive stdio
MCP carries the defaults but keeps the full host environment regardless.

Only the named variables are shared. CLI mode grants the CA variables Go's TLS
stack honors (`SSL_CERT_FILE`, `SSL_CERT_DIR`) automatically, but a non-Go plugin
behind a TLS-intercepting proxy that reads another variable (for example
`REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, or `NODE_EXTRA_CA_CERTS`) needs an
explicit `plugins.env.allow` entry for it, as does every other
credential-bearing variable.

### Grant syntax

Both global and per-plugin env lists accept entries matching

~~~text
^[A-Za-z_][A-Za-z0-9_]*\*?$
~~~

that is, an exact variable name, or a name prefix followed by exactly one
trailing `*` (`MYAPP_*` grants `MYAPP_TOKEN` and friends). At most 64 entries
per list. A granted-but-unset variable contributes nothing.

### Composition

A provider plugin process's environment is

~~~text
base allowlist
  + proxy and trust-root variables (a command with the CLI proxy defaults only)
  + config plugins.env.allow
  + embedder grants (RootOptions.PluginEnvAllow)
  + the plugin's own bundle.plugins[].env list
~~~

The host environment is filtered through the union of the lists, so values are
the operator's, not synthesized. Composition applies only where the environment
is sanitized; an unsanitized session (MCP) passes the host environment through
untouched.

A withheld variable is indistinguishable from an unset one to the plugin: the
official `env` provider returns "not set" (or its `default`) for a variable that
was not granted, with no error. When a solution reads a variable and gets
nothing, check that the plugin's entry lists it.

Commands that a plugin starts (the `exec` provider) inherit the plugin
process's environment, so they see the same composed set. A variable that an
exec action needs must be granted to the `exec` plugin, or passed explicitly
through the action's `env` input from a value read by another provider.

### Entry points flip

- The one-shot CLI paths (`run`, `render`, and `resolver`/`action` execution)
  previously passed the **full host environment** to provider plugins
  (`pluginCmd` left `cmd.Env` nil, go-plugin appended `os.Environ()`). They are
  now sanitized by default under the composed allowlist.
- The pools already sanitized by default (`sanitizeEnv: true`); they now
  additionally honor the per-plugin grants of whatever declaration caused the
  spawn, and the operator-wide grants.
- MCP keeps its explicit `WithVersionPoolSanitizeEnv(false)`. When `sanitizeEnv`
  is disabled, the pool's grants comparison also ignores `env` (every spawned
  plugin inherits the full host environment regardless of a declaration's env
  list, so that list has no effect on reuse or conflict detection); auth
  handler and secret grants still apply.
- Helper providers the host starts for itself (the kubeconfig manager, nested
  solution execution) are sanitized the same way. The kubeconfig manager also
  grants its plugin `KUBECONFIG`, the variable that names the file it edits.

### Auth-handler plugin processes

Auth-handler plugin clients keep their current environment behavior:
unsanitized host inheritance by default. Their authority is already constrained
to their own secret namespace by `WithSecretScope`, and their names are
host-validated before registration. This asymmetry is documented and
deliberate; env-scoping auth-handler plugin processes is a tracked follow-up.

## Credentials: default-deny grants

### Declaration surface: `bundle.plugins[]`

Provider plugins carry their grants where they are declared, on
`solution.PluginDependency` (all `omitempty`):

~~~yaml
bundle:
  plugins:
    - name: github
      kind: provider
      version: latest
      authHandlers: [github]        # GetAuthToken/GetAuthIdentity/GetAuthGroups/ListAuthHandlers
      secrets: [npm-token, mydb-*]  # GetSecret/ListSecrets (read-only)
      env: [GH_*]                   # process environment, sanitized sessions only
~~~

- `authHandlers`: handler names (lowercase alphanumerics and hyphens, at most
  32), matched exactly.
- `secrets`: exact user secret names or a prefix with one trailing `*` (at most
  64).
- `env`: see the environment section above.

Official providers resolved by short name without a declaration have nowhere
to carry grants, so they get **none** -- default deny. A solution that wants an
official provider to call back for tokens or secrets declares it in
`bundle.plugins` with its grants (declaring an official provider does not
change how it resolves, and `builtin-in-bundle-plugins` does not fire for
official names). Grants are valid only on `kind: provider` entries.

Internal secret prefixes (`scafctl.` and `<binaryName>.`) can never be
granted: validation rejects them at load, lint, and build time, and the host
denies them at run time even if a grant slipped through (the reserved-namespace
check runs before the grant check, so an internal name is never reported as
merely "not granted").

### Auth handlers

A provider plugin may use `GetAuthToken`, `GetAuthIdentity`, `GetAuthGroups`,
and `ListAuthHandlers` only for handlers listed in its
`bundle.plugins[].authHandlers`. `ListAuthHandlers` returns only the granted
names, and reports the default handler only when it is granted.

A request that names no handler asks for the host's default handler. A grant set
never covers the default implicitly, so the request is denied and the hint tells
the author to name a handler in the provider's inputs (for example
`handler: entra` on the `identity` provider) and to grant it.

Enforcement is per client, not per shared registry: the provider plugin clients
the host starts get a **non-nil** allowlist (empty = deny all), while
auth-handler plugin clients and embedders that never set one keep today's
unrestricted behavior. The semantics of `HostServiceDeps.AllowedAuthHandlers`
are:

> nil = unrestricted; non-nil = exactly this set (empty non-nil = deny all).

Within a single run, each plugin client derives its own `HostServiceDeps`, so
plugin A's grants never widen plugin B's view.

### User secrets

A provider plugin may read only secrets matching its
`bundle.plugins[].secrets` list (exact names or trailing-`*` prefixes),
read-only. `ListSecrets` reports only granted names, and
`HostServiceDeps.AllowedSecretPatterns` follows the same nil / non-nil
semantics as the handler list. There is no way to grant the internal prefixes.
One plugin reading a secret granted only to another plugin is denied, with the
same message shape.

### Pooled plugin processes

The API server (`scafctl serve`) and MCP server (`scafctl mcp serve`) keep plugin
processes alive and share one process among every request that uses the plugin.
Environment, auth handler and secret grants are properties of the process, so
they are fixed when it is started, and the pools only ever hand a process to a
request whose declaration grants **exactly** what the process was started with
(order and repetition do not matter):

- A request whose grants differ from those of an **idle** process replaces it:
  the process is stopped and a new one is started with the request's grants. This
  includes a provider the server preloaded at startup (which starts with no
  grants and is otherwise pinned): the first request that grants it something
  replaces it, and a later request that grants nothing replaces it again. A
  replacement is a normal pooled process, so it is subject to the same spawn
  policy as any other (below).
- A preloaded provider is exempt from the server's spawn policy (external
  plugins disabled, the allowlist, the deny list), so it is replaced **only when
  that policy would let the replacement start**. Otherwise the request is refused
  with the policy error (`external plugins disabled`, `plugin not in allowlist`,
  `plugin is denied by policy`; HTTP 403) and the preloaded process is left
  running for every request whose grants it matches. By default the API server has
  external plugins disabled, so a solution that declares `env`, `authHandlers` or
  `secrets` for an official provider is refused there; the operator opts in with
  `apiServer.plugins.allowExternal: true` (and the allowlist, if any, must list
  the plugin).
- A request whose grants differ from those of a process that is **in use** is
  refused with `plugin.ErrPluginGrantsConflict` ("plugin ... is serving other
  requests with different env, authHandlers or secrets grants"; HTTP 409 over the
  API); it is never run on another solution's grants. This is the same rule a busy
  process applies to a conflicting version.
- A process started with no declaration (a preloaded official provider, a plugin
  adopted without grants) is default deny.
- A `latest` or range constraint resolves to one loaded version when the request
  acquires its process, and the request runs on exactly that version: the
  execution registry is handed the pinned version, never the constraint. The
  grants rule therefore applies to the one process the request acquired. Another
  loaded version of the plugin that was started with other grants is neither
  replaced for the request nor a reason to refuse it.
- The pool loads the process before it looks at its grants, so a request the
  server's policy rejects never disturbs a process the pool already holds. A
  request that was waiting on a process that another request replaced, or that
  the idle sweep removed, in the meantime loads again instead of failing or being
  handed a process that is already stopped. A removed process's providers leave
  the shared registry before any replacement can be inserted, so a replacement
  always registers its own.

Two solutions that grant the same plugin different things therefore cannot use it
at the same moment on one server; the second is refused and retries. Operators who
need heterogeneous grants on a busy server should run separate servers. `Ensure`
(no reference held) loads a plugin but gives no guarantee after it returns; the
pools' `EnsureAndAcquire` is the call that holds the plugin for a request.

### Global operator config

~~~yaml
plugins:
  env:
    allow: [HTTPS_PROXY, NO_PROXY, SSL_CERT_FILE, MYCORP_*]
~~~

`plugins.env.allow` applies to every provider plugin in every sanitized
execution on the machine (it widens the base allowlist; it cannot grant
credentials, only environment variables). An interactive CLI needs no entry for
the proxy and trust-root variables; list them for the API server and the remote
MCP transports. There is intentionally **no** global
auth-handler or secret grant: credentials are per-solution decisions, and a
machine-wide grant would be indistinguishable from the old open behavior. There
is also no switch that restores the old open behavior; the escape hatch is the
explicit lists.

### Denials are self-explaining

Every credential denial names the plugin, the denied resource, and the exact
YAML to add:

~~~text
plugin "github" is not granted auth handler "github": add it to bundle.plugins[name=github].authHandlers

plugin "github" is not granted secret "npm-token": add it to bundle.plugins[name=github].secrets

plugin "identity" is not granted the default auth handler: name a handler in the provider inputs and add it to bundle.plugins[name=identity].authHandlers
~~~

The HostService responses for these RPCs carry an in-band `error` string (the
protocol has no status code for them), so the plugin sees the text through its
HostService client and wraps it into the failing provider's error; the operator
sees it in the resolver or action failure output.

### Lint and validation

Grant syntax is validated wherever a solution is loaded:

- `Solution.Validate` (every `run`, `render`, `lint`, and `build`) rejects a
  malformed `env`, `authHandlers`, or `secrets` entry, a list over its limit, a
  secret grant naming an internal prefix, and grants on a non-provider entry,
  listing every problem at once.
- The build step applies the same checks to the bundle's plugin list.
- The `invalid-plugin-grant` lint rule (error) reports each bad entry at its own
  location, for example `bundle.plugins[0].secrets[1]`, and honors the
  embedder's binary name for the reserved prefix.

Lint does not try to infer missing grants: which provider executes which
credential call depends on provider internals, so run-time denials remain the
source of truth for a grant that is missing.

### Embedder contract

The behavior is reachable from `RootOptions` and domain APIs:

- `RootOptions.PluginEnvAllow` ships operator-wide environment grants without
  user config; it is merged with `plugins.env.allow` and validated at startup
  (an invalid entry fails the command). `plugin.WithEnvAllow(ctx, ...)` is the
  context API behind it.
- `plugin.ProviderClientOptions(ctx)` returns the client options for a provider
  plugin the host starts on its own behalf: the sanitized environment plus the
  operator-wide grants (`plugin.SanitizedEnvOptions(ctx)`; `plugin.EnvGrantOptions(ctx, cfg)`
  returns just the grants) and default-deny credentials
  (`plugin.DenyCredentialOptions()`, an empty auth handler set and an empty
  secret set). Every host spawn site that has no declaration composes its
  options with it.
- `solution.PluginDependency` (`env`, `authHandlers`, `secrets`) drives
  per-plugin grants; `plugin.GrantClientOptions(dep, name)` derives the client
  options (`WithEnvGrants`, `WithAuthHandlerGrants`, `WithSecretGrants`) and
  always produces a non-nil credential grant set for a provider declaration.
  Appended after `ProviderClientOptions`, it replaces the empty sets with the
  plugin's own grants.
- `plugin.ErrPluginGrantsConflict` is what the pools return for a request whose
  grants conflict with a busy process (see
  [Pooled plugin processes](#pooled-plugin-processes)).
- Embedders that compose clients themselves with `plugin.NewClient` and
  `WithHostDeps` keep full control: with no grant option, a client keeps the
  lists in its `HostServiceDeps`, where nil is unrestricted. They opt in to
  scoping with the same options, or by setting `AllowedAuthHandlers` and
  `AllowedSecretPatterns` themselves. `plugin.EffectiveProviderHostDeps(deps, opts...)`
  reports the deps a client built with the given options would hand its plugin,
  without starting a process.

## Masking: state parameters

What is masked today stays masked: snapshots mask `CredentialBacked` resolver
values; state persists `[REDACTED]` for the resolver values of sensitive or
credential-backed resolvers.

New in this change:

- **State parameters.** A parameter value passed with `-r` that is read, through
  the `parameter` provider, by a resolver marked `sensitive: true` or by a
  resolver whose result is credential-backed (it resolved or derived from a
  `scrt:` or `tkn:` value) is persisted as `[REDACTED]`, in the saved parameter
  set and in the record of the invocation (`command.parameters`) that the full
  format stores. It applies to the checkpoint write and the final save alike.
  A dynamic parameter name, `all: true`, or a `call:` whose body is not visible
  masks every parameter, so an indirect read can never leak. Parameters read by
  ordinary resolvers are saved as before: replay needs them.
- **Masked entries are not replayed.** A later run treats a parameter whose saved
  value is the placeholder as not supplied: it falls back to its default, or
  must be passed again. The placeholder is never handed to a resolver as the
  parameter's value.

Deliberately not changed:

- json/yaml structured output reveals `sensitive: true` resolver values by
  design (machine consumption; the human-rendered table redacts them).

## Trust-model notes

- **Pooled plugins remember what they are granted.** A provider plugin the pool
  keeps alive across requests can cache any secret it was granted in its own
  memory, and nothing the host does at teardown recalls it. Granting a secret
  to a plugin is granting it for the process lifetime, not the request
  lifetime. This is accepted and documented; it is inherent to long-lived
  plugin processes.
- **Credential-backed values in structured output are visible on purpose.**
  Operators who pipe json output to other tools receive real secret bytes
  there; that is what `sensitive` protects against in table output, not in
  structured output.
- **A pooled process serves one set of grants at a time.** See
  [Pooled plugin processes](#pooled-plugin-processes): a busy process refuses a
  request that grants the plugin something different.
- **A granted variable is the plugin's.** An environment variable granted to the
  `exec` plugin is visible to every command that plugin runs, in every action of
  the solution. Grant the narrowest names that work.

## Migration guide

This change is **breaking** for five classes of solution:

1. **Solutions whose provider plugins read the host environment** (via the
   official `env` or `exec` providers, or a custom plugin's own
   `os.Environ`): those reads now see only the composed allowlist, and a
   variable that is not granted reads as unset. Fix by declaring what the
   plugin needs:

   ~~~yaml
   bundle:
     plugins:
       - name: env
         kind: provider
         version: latest
         env: [MY_TOOL_TOKEN]
   ~~~

   or by granting it machine-wide in config (`plugins.env.allow`), which is the
   place for operator-level needs. An interactive CLI already shares the proxy
   and trust-root variables with its plugins; a server lists them here.

2. **Solutions whose provider plugins call back for auth tokens or read user
   secrets** (the official `github`, `identity`, and `secret` providers): those
   RPCs are now denied unless the plugin's `bundle.plugins[]` entry grants them,
   and a provider that relied on the default auth handler must name one. The
   denial message names the exact YAML to add.

   ~~~yaml
   bundle:
     plugins:
       - name: identity
         kind: provider
         version: latest
         authHandlers: [entra]
       - name: secret
         kind: provider
         version: latest
         secrets: [api-token, "db-*"]
   ~~~

3. **Embedders** that build `scafctl.Root` get the new defaults, and can ship
   operator-wide environment grants with `RootOptions.PluginEnvAllow`. Embedders
   that call `plugin.NewClient` with their own `HostServiceDeps` see no change:
   a client with no grant option keeps the lists in its deps, and nil is
   unrestricted. They adopt the model with `plugin.ProviderClientOptions` and
   `plugin.GrantClientOptions`, or the individual `WithEnvGrants`,
   `WithAuthHandlerGrants`, and `WithSecretGrants` options.

4. **Solutions that use state with sensitive parameters**: a parameter read by a
   sensitive or credential-backed resolver is no longer saved to state in
   plaintext, so it is not replayed on a later run and must be passed with `-r`
   again.

5. **Solutions that declare grants for an official provider on the API
   server**: the server preloads the official providers without grants, and
   starts one with a solution's grants only when its plugin policy allows it. With
   `apiServer.plugins.allowExternal` false, the default, such a request is refused
   (HTTP 403) and the preloaded provider keeps serving the others. Set
   `allowExternal: true` (and list the plugin in the allowlist, if one is set) to
   let the request restart the provider with its grants.

In-repo solutions, examples, tests, and tutorials were updated in the same
change; run `scafctl lint` after upgrading to surface invalid grant syntax.

## What is deliberately not covered

- Masking `sensitive: true` values in structured (json/yaml) output.
- Env-scoping **auth-handler plugin** processes (they keep host env; tracked as
  a follow-up).
- Operator-level credential grants for the providers the API server preloads: on
  a server with external plugins disabled they run without any (tracked as a
  follow-up).
- Per-solution credential grants outside `bundle.plugins[]` (for example
  granting an undeclared official provider tokens by name-only reference).
- A plugin's own filesystem and network reach, which the operating system, not
  the host, decides.
- A diagnostic for an environment variable that a solution reads but never
  grants (it reads as unset); tracked as a follow-up.
