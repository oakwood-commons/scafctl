---
title: "Plugin Isolation and Credential Scoping"
weight: 15
---

# Plugin Isolation and Credential Scoping

## Purpose

This document defines the isolation boundary between the host and provider
plugin processes: which environment variables a plugin process inherits, which
credentials it may request from the host, how one plugin's grants differ from
another's, and which values are masked before they reach snapshots, state
files, or command output.

The model is **default deny**: a provider plugin receives nothing from the host
environment or credential stores unless the solution (or the operator) says it
should. Gratitude is spelled in `bundle.plugins`.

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
- **State files and snapshots** are written to disk and often committed or
  exported. A credential that reaches one of them in plaintext has left the
  trust boundary.

Not in scope: a plugin attacking the host process over the gRPC channel (the
callback surfaces are parameter-validated), and one plugin impersonating another
to the registry (names are host-controlled).

## The matrix

Rows are host entry points; columns are the resources a plugin may touch.
"Provider plugins" and "auth-handler plugins" are the two plugin kinds.

| Entry point \ Resource | Provider plugin: process environment | Provider plugin: auth handlers | Provider plugin: user secrets | Auth-handler plugin: environment | Auth-handler plugin: secrets |
| --- | --- | --- | --- | --- | --- |
| `run` / `render` / `run resolver` / `run action` (one-shot CLI) | sanitized: base allowlist + `plugins.env.allow` + `bundle.plugins[].env` | only `bundle.plugins[].authHandlers` | only `bundle.plugins[].secrets` (read-only) | inherits host env (unchanged) | own `scafctl.auth.<name>.` namespace (unchanged) |
| `run provider` / `run solution` (provider plugin autoload, `ResolveProviderPlugin`) | same as run | default deny (no declaration carries grants) | default deny | n/a | n/a |
| `scafctl serve` (API server, pools) | sanitized (pool default) | grants from the solution being served | grants from the solution being served | inherits host env | own namespace |
| `scafctl mcp serve` (MCP pool) | **full host environment, by design** (interactive) | only granted handlers | only granted secrets | full host environment | own namespace |
| Probes and discovery (`describe`, auth-handler probing, provider discovery) | always sanitized; no HostService wiring | none (no HostService) | none (no HostService) | always sanitized | none |
| Embedder code calling `plugin.NewClient` directly | sanitized unless the embedder passes `WithHostDeps`-style open deps and no grants | nil allowlist = unrestricted (embedder's choice; see D3) | unrestricted only if the embedder leaves `AllowedSecretPatterns` unset and provides a store | unchanged | unchanged |

Two consequences of the matrix are deliberate:

- **MCP keeps the full host environment** (decision D2). An interactive MCP
  session is the operator's own machine and the operator asked for the plugins
  to see their credentials (SSH agent sockets, tokens). MCP pools *do* enforce
  per-plugin credential grants: env breadth is a convenience, credential RPCs
  are authority.
- **Auth-handler plugin processes keep inheriting the host environment**
  across all entry points (decision D1). They are scoped for secrets by
  `WithSecretScope` and are registered outside solution `bundle.plugins`
  discovery; env-scoping them is a separate follow-up (tracked as a local issue
  draft).

## Environment: default-deny allowlists

### Base allowlist

The base allowlist is the set of environment variables every sanitized plugin
process receives. It must stay free of anything that commonly carries
credentials:

~~~text
PATH, HOME, TMPDIR, LANG, TZ, USER, LOGNAME,
PLUGIN_MIN_PORT, PLUGIN_MAX_PORT
~~~

The existing regression test (`TestSafeEnvKeys_NoSensitiveDefaults`) asserts
`AWS_*`, `KUBECONFIG`, `SSH_AUTH_SOCK`, `GITHUB_TOKEN`, `NPM_TOKEN`, and
`DATABASE_URL` are not in it. Proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`,
`NO_PROXY`, `ALL_PROXY`) and certificate variables (`SSL_CERT_FILE`,
`SSL_CERT_DIR`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`) are **not** added to
the base list: proxy URLs can embed credentials
(`http://user:pass@proxy:8080`) and CA bundle paths vary by provisioning, so
both belong to explicit grants. `LC_ALL` joins the base list -- it is locale
formatting only, cannot carry credentials, and multi-byte-aware plugins that
shipped assuming it now fail loudly without it.

### Grant syntax

Both global and per-plugin env lists accept entries matching

~~~text
^[A-Za-z_][A-Za-z0-9_]*\*?$
~~~

that is, an exact variable name, or a name prefix followed by exactly one
trailing `*` (`MYAPP_*` grants `MYAPP_TOKEN` and friends). At most 64 entries
per list. Entries are matched case-sensitively against the host environment;
a granted-but-unset variable contributes nothing.

### Composition

A provider plugin process's environment is

~~~text
base allowlist + config plugins.env.allow + the plugin's own bundle.plugins[].env list
~~~

evaluated in that order; the host environment is filtered through the union of
the three lists, so values are the operator's, not synthesized. Composition
applies only where the environment is sanitized; an unsanitized session (MCP)
passes the host environment through untouched (D2).

Keep the base allowlist free of anything that commonly carries credentials
(the existing test must still hold). Proxy, certificate and locale helpers
(`SSL_CERT_FILE`-style) stay *out* of the base list and are opt-in through
`plugins.env.allow` or per-plugin `env`: proxy URLs can embed credentials, and
authorities differ across environments.

### Entry points flip

- The one-shot CLI paths (`run`, `render`, and `resolver`/`action` execution)
  previously passed the **full host environment** to provider plugins
  (`pluginCmd` left `cmd.Env` nil, go-plugin appended `os.Environ()`). They are
  now sanitized by default under the composed allowlist.
- The pools already sanitized by default (`sanitizeEnv: true`); they now
  additionally honor the per-plugin grants of whatever solution caused the
  spawn.
- MCP keeps its explicit `WithSanitizeEnv(false)`.

### Auth-handler plugin processes

Auth-handler plugin clients keep their current environment behavior:
unsanitized host inheritance by default, exactly as today. Their authority is
already constrained to their own secret namespace by `WithSecretScope`, and
their names are host-validated before registration. This asymmetry is
documented and deliberate (D1); env-scoping auth-handler plugin processes is a
tracked follow-up.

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
      authHandlers: [github]     # GetAuthToken/GetAuthIdentity/GetAuthGroups/ListAuthHandlers
      secrets: [npm-token, mydb-*]  # GetSecret/ListSecrets (read-only)
      env: [GH_*]                # process environment, sanitized sessions only
~~~

- `authHandlers`: handler names, exact match, lowercased on comparison.
- `secrets`: exact names or trailing-`*` prefixes.
- `env`: see the environment section above.

Official providers resolved by short name without a declaration have nowhere
to carry grants, so they get **none** -- default deny. A solution that wants an
official provider to call back for tokens declares it in `bundle.plugins` with
its grants (declaring an official provider is a no-op for resolution, and
`builtin-in-bundle-plugins` does not fire for official names).

Internal secret prefixes (`scafctl.` and `<binaryName>.`) can never be
granted: validation rejects them at load/lint time and the host denies them at
runtime even if a grant slipped through.

### Auth handlers (D3)

A provider plugin may use `GetAuthToken`, `GetAuthIdentity`, `GetAuthGroups`,
and `ListAuthHandlers` only for handlers listed in its
`bundle.plugins[].authHandlers`. `ListAuthHandlers` returns only the granted
names (and omits the default handler when it is not granted).

Enforcement is per client, not per shared registry: provider plugin clients get
a **non-nil** allowlist (empty = deny all), while auth-handler plugin clients
and embedders that never set one keep today's unrestricted behavior. The
field's semantics change from "nil or empty = allow all" to:

> `AllowedAuthHandlers`: nil = unrestricted; non-nil = exactly this set
> (empty non-nil = deny all).

Within a single solution run, a shared `HostServiceDeps` is derived per client,
so plugin A's grants never widen plugin B's view.

### User secrets (D4)

A provider plugin may read only secrets matching its
`bundle.plugins[].secrets` list (exact names or trailing-`*` prefixes),
read-only as today. `ListSecrets` reports only granted names. There is no way
to grant the internal prefixes. One plugin reading a secret granted only to
another plugin is denied, with the same message shape.

### Global operator config

~~~yaml
plugins:
  env:
    allow: [MYPLUGIN_*, SSL_CERT_FILE]
~~~

`plugins.env.allow` applies to every provider plugin in every sanitized
execution on the machine (it widens the base allowlist; it cannot grant
credentials, only environment variables). There is intentionally **no** global
auth-handler or secret grant: credentials are per-solution decisions, and a
machine-wide grant would be indistinguishable from the old open behavior.

### Denials are self-explaining (D5)

Every denial is a gRPC `PermissionDenied` whose message names the plugin, the
denied resource, and the exact YAML to add:

~~~text
plugin "github" is not granted auth handler "github": add it to bundle.plugins[name=github].authHandlers

plugin "github" is not granted secret "npm-token": add it to bundle.plugins[name=github].secrets
~~~

The plugin sees this through its HostService client; the operator sees it in
the failing provider's error output.

### Lint rules

New lint rules validate grant syntax at load/lint time:

- `invalid-plugin-grant` (error): a malformed entry in `env`, `authHandlers`,
  or `secrets` (bad pattern), a secret grant naming an internal prefix, or a
  grant on a non-provider-kind plugin declaration.
- `undeclared-auth-handler-grant`-style cross-checks stay out of scope: lint
  cannot know which provider executes which credential reference
  (dependencies flow through `tkn:`/`scrt:` inputs, not plugin names), so
  run-time denials remain the source of truth for missing grants.

### Embedder contract

The behavior is reachable from `RootOptions`/domain APIs:

- `solution.PluginDependency` fields (YAML surface) drive per-plugin grants.
- `plugin.WithAllowedAuthHandlers(...)` (a new `ClientOption`) and the
  existing `WithSecretScope`/`AllowedSecretPrefix` machinery carry grants to
  provider clients; embedders that compose clients manually keep full
  control.
- Config `plugins.env.allow` widens the sanitize composition for any embedder
  using the standard wiring helpers.

## Masking: snapshots, state, and output

What is masked today stays masked (snapshots unconditionally mask
`CredentialBacked` resolver values; `--redact` additionally masks
`sensitive: true` ones; state persists `[REDACTED]` for sensitive or
credential-backed resolver values).

New in this change (decision D7):

- **State parameters**: parameter values that ARE credential-backed references
  (`scrt:`/`tkn:` resolved through the credential resolver) or whose solution
  parameter default is a credential reference are persisted to state as
  `[REDACTED]` instead of the resolved value. Other parameters are persisted as
  before -- state replay needs them.

Deliberately not changed (documented, decision D8):

- json/yaml structured output reveals `sensitive: true` resolver values by
  design (machine consumption; the human-rendered table redacts them).

## Trust-model notes (D6, D8)

- **Pooled plugins remember what they are granted.** A provider plugin the pool
  keeps alive across requests can cache any secret it was granted in its own
  memory, and nothing the host does at teardown recalls it. Granting a secret
  to a plugin is granting it for the process lifetime, not the request
  lifetime. This is accepted and documented; it is inherent to long-lived
  plugin processes.
- **Credential-backed values in structured output are visible on purpose**
  (D8). Operators who pipe json output to other tools receive real secret
  bytes there; that is what `sensitive` protects against in table output, not
  in structured output.

## Migration guide

This change is **breaking** for three classes of solution:

1. **Solutions whose provider plugins read the host environment** (via the
   official `env` or `exec` providers, or a custom plugin's own
   `os.Environ`): those reads now see only the composed allowlist. Fix by
   declaring what the plugin needs:

   ~~~yaml
   bundle:
     plugins:
       - name: env
         kind: provider
         version: latest
         env: [MY_TOOL_TOKEN]
   ~~~

   or by granting it machine-wide in config (`plugins.env.allow`).

2. **Solutions whose provider plugins call back for auth tokens or read user
   secrets**: those RPCs are now denied unless the plugin's
   `bundle.plugins[]` entry grants them. The denial message names the exact
   YAML to add.

3. **Embedders** calling `plugin.NewClient` on a host registry with no
   allowlist now get deny-all for provider plugins (previously allow-all for
   auth handlers and secrets). Pass `plugin.WithAllowedAuthHandlers` /
   compose `HostServiceDeps.AllowedSecretPatterns` to open exactly the
   surface the embedder intends.

In-repo solutions, examples, tests, and tutorials were updated in the same
change; run `scafctl lint` after upgrading to surface the new grant rules.

## What is deliberately not covered

- Masking `sensitive: true` values in structured (json/yaml) output (D8).
- Env-scoping **auth-handler plugin** processes (they keep host env; tracked
  as a follow-up issue draft).
- Per-solution credential grants outside `bundle.plugins[]` (e.g. granting an
  undeclared official provider tokens by name-only reference).
- constraining a plugin's network egress or filesystem access beyond the
  existing SSRF dialer policy.
- No global opt-out switch restores the old open behavior; the escape hatches
  are the explicit allow lists.
