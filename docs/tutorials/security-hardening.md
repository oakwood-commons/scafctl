---
title: Security Hardening
weight: 68
---

# Security Hardening Guide

This guide covers scafctl's built-in security protections and how to configure them for production environments.

## HTTP Provider Security

### Response Body Size Limits

The HTTP provider limits the amount of data it will read from any single response to prevent denial-of-service via unbounded responses. The default limit is **100 MB**.

```yaml
# config.yaml — adjust the limit
httpClient:
  maxResponseBodySize: 104857600  # 100 MB (default)
```

The limit applies to both direct requests **and** each page in paginated requests. If a response exceeds the limit, the provider returns an error rather than consuming unbounded memory.

### SSRF Protection

Requests to private, loopback, link-local, and CGNAT IP addresses are **blocked by default**. This prevents Server-Side Request Forgery (SSRF) attacks where a malicious solution file could probe internal network endpoints or cloud metadata services (e.g., `169.254.169.254`).

Blocked ranges:

- `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` (RFC 1918)
- `127.0.0.0/8` (loopback), `::1/128` (IPv6 loopback)
- `169.254.0.0/16` (link-local / cloud metadata)
- `100.64.0.0/10` (CGNAT)
- `fc00::/7`, `fe80::/10` (IPv6 private/link-local)

#### Enforcement happens when the connection is made

The check runs at **dial time**, against the IP address the connection is
actually opened to -- not against the text of the URL beforehand. This matters
because a URL-only check can be defeated by a hostname:
`https://internal.example.com/` is not an IP literal, so it passes a string
inspection, and only then does the HTTP client resolve it to `10.0.0.5` and
connect. Checking the resolved address closes that gap, and closes DNS
rebinding with it -- there is no window between the check and the connection
for an answer to change.

One consequence worth knowing: the same check applies on every redirect hop
and to every policy-protected request scafctl makes -- solution fetches, the
`http` provider, and parameter fetches -- because it lives in the dialer
rather than in any one call site. It does not govern every outbound request
scafctl makes: a few internal subsystems, such as catalog enumeration and the
OAuth handlers, use their own plain clients and are not fetching
caller-supplied URLs, so this policy does not apply to them.

#### Permitting specific destinations

Use `allowedPrivateCIDRs` to name the ranges an on-premises deployment actually
needs. This is the preferred control: it grants exactly the destinations you
list and nothing else.

```yaml
# config.yaml -- reach an internal artifact host, and nothing else private
httpClient:
  allowedPrivateCIDRs:
    - 10.42.0.0/16      # a CIDR block
    - 192.168.1.50      # a bare address means just that host
```

`allowPrivateIPs: true` remains available and unblocks **every** private range
at once. Prefer a narrow `allowedPrivateCIDRs` list: `allowPrivateIPs` is a
blunt instrument, and in a deployment that fetches caller-supplied URLs it
hands your entire internal network to whoever supplies them.

```yaml
# config.yaml -- broad access, for local development only
httpClient:
  allowPrivateIPs: true
```

#### Relaxing the policy for local development only

Every setting above is also readable from the environment, so a developer can
reach a service on `localhost` without hand-editing a configuration file:

```bash
# reach anything private, for one command
SCAFCTL_HTTPCLIENT_ALLOWPRIVATEIPS=true scafctl lint http://127.0.0.1:8080/solution.yaml

# or stay narrow, even locally -- separate multiple ranges with commas
SCAFCTL_HTTPCLIENT_ALLOWEDPRIVATECIDRS=127.0.0.0/8,10.42.0.0/16 scafctl run
```

Substitute your binary's own prefix for `SCAFCTL_` when embedding.

Note that an environment variable relaxes the policy for that process, but it is
not automatically temporary: `scafctl config set` rewrites the whole
configuration from the values currently loaded, so running it while the variable
is set bakes the relaxation into `config.yaml`, where it outlives the variable.
Check the file afterwards if you have both in play.

This is a **local-development** convenience. A deployed server should carry its
policy in configuration, where it is reviewable, rather than in the environment
of whoever happened to start the process. `scafctl serve` prints a warning to
stderr at startup when `allowPrivateIPs` is enabled, however it was set, so a
permissive setting inherited from a local config or a stray environment variable
cannot widen a deployment silently. The warning goes to stderr rather than
through the logger deliberately: the default logging level discards informational
messages, and an exposure warning must not be silenced by a setting that exists
to quiet operational noise. A narrow `allowedPrivateCIDRs` list is deliberate
by construction and does not warn. Note also that neither mechanism can reach
cloud metadata -- that remains blocked regardless.

**When both are set, `allowedPrivateCIDRs` wins** and the client reaches only
the ranges you listed. This is deliberate: adding an allowlist to an existing
`allowPrivateIPs: true` configuration should *tighten* it, not be silently
ignored. A present but empty list (`allowedPrivateCIDRs: []`) means "no
exceptions" and also overrides `allowPrivateIPs`; omit the field entirely to
leave `allowPrivateIPs` in force. That distinction survives `scafctl config
set` and any other rewrite of the file -- an empty list is written back as
`allowedPrivateCIDRs: []`, not dropped, so a configuration that reads as
restrictive cannot quietly reload as permissive.

#### Behind an HTTP proxy

Proxy behavior depends on how scafctl is running when `httpClient.trustedProxy`
and `httpClient.trustProxyResolution` are unset:

- **CLI mode** (including local `mcp serve --transport stdio`): both default to
  `true` so corporate and proxy-only workstations with `HTTP_PROXY`/`HTTPS_PROXY`
  work out of the box. Set either key to `false` to opt out in CLI mode.
- **Server and library modes** (`serve`, `mcp serve --transport sse|http`, and
  direct Go library usage): both default to `false` (**fail closed**). A proxied
  request is dialed to the proxy, not the target, so the dial-time check above
  never runs for that hop -- the target is instead checked once against a local
  DNS answer before the request is handed to the proxy, and a proxy whose own
  resolution differs (split-horizon DNS, a rebind between check and hand-off)
  could reach somewhere that local check never saw. Rather than accept that gap
  silently on a network server, no proxy is used until you say the configured
  proxy can be trusted:

```yaml
httpClient:
  trustedProxy: true
```

On a server with `trustedProxy: true` and `trustProxyResolution` left unset,
scafctl still resolves the target hostname locally first and refuses one that
resolves into blocked space. That **fails closed**: in a proxy-only environment
with no direct resolver, requests fail local DNS. If the proxy itself enforces
egress policy and target names may not resolve locally at all, additionally
relax just that case:

```yaml
httpClient:
  trustedProxy: true          # required on servers: enables proxy routing
  trustProxyResolution: true  # optional on servers: also allow a target that fails to resolve locally
```

`trustProxyResolution` has no effect unless proxy routing is active (`trustedProxy`
is effective `true`).

#### Cloud metadata is never reachable

**Cloud metadata addresses can never be permitted.** `169.254.169.254`,
`169.254.170.23` (EKS Pod Identity), and `100.100.100.200` (Alibaba) stay
blocked under every configuration, including `allowPrivateIPs: true` and an
`allowedPrivateCIDRs` entry that covers them. Reaching them yields instance
credentials, so there is no configuration in which allowing them is correct.

The exception is the trusted-proxy path. `trustedProxy: true` is what
re-enables proxy routing at all, and doing so hands the actual connection
decision to the proxy -- even when local DNS resolves a target outside
blocked space, the proxy dials it, and the guarantee above becomes the
proxy's to keep, not this client's. `trustProxyResolution: true` widens that
further, letting a target that fails to resolve locally through as well. A
proxy that will resolve a hostname to a metadata or private address defeats
the guarantee either way. Enable either setting only when the proxy itself
blocks those destinations.

A denied request names the setting that would permit it, so an operator hitting
a legitimate internal endpoint is not left guessing:

```
blocked by SSRF policy: ... (to permit this destination, add its address range
to httpClient.allowedPrivateCIDRs; cloud metadata addresses can never be
permitted)
```

A malformed entry in `allowedPrivateCIDRs` is rejected at startup rather than
skipped, so a typo cannot silently narrow the allowlist you thought you had.

#### Upgrading: what changed and what may break

Enforcement moved from a check on the URL *text*, performed before the request,
to a check on the address actually connected to. Four behaviors change:

1. **A hostname that resolves into private space is now blocked.** Previously
   only IP literals were caught, so `https://internal.example.com/` pointing at
   `10.0.0.5` was allowed through. This is the hole the change closes, and it is
   the most likely source of a newly-failing solution.
2. **Every redirect hop is checked.** A public URL that redirects into private
   space is now refused at the redirect.
3. **Server and library requests through a proxy fail closed by default** until
   `httpClient.trustedProxy` (and, when local DNS cannot resolve proxied hosts,
   `httpClient.trustProxyResolution`) are explicitly enabled -- CLI invocations
   (including local stdio MCP) honor ambient proxy settings by default.
4. **Cloud metadata is unreachable even with `allowPrivateIPs: true`.**
   Previously that setting skipped the address check entirely, which left
   `169.254.169.254` (and the other metadata addresses) reachable. They are now
   refused under every configuration, including `0.0.0.0/0`. A solution that
   deliberately read instance metadata over HTTP will stop working and cannot be
   re-enabled by configuration.

If a solution that worked before now fails with `blocked by SSRF policy`, the
destination was reaching private address space. Decide whether that was
intended; if it was, name the specific range:

```yaml
httpClient:
  allowedPrivateCIDRs:
    - 10.42.0.0/16   # not allowPrivateIPs: true
```

Reach for `allowPrivateIPs: true` only for local development. If you already had
it set, consider replacing it with the narrower list -- and note that adding the
list now takes precedence over it.

### Redirect and Pagination Safety

- Every redirect hop is checked at dial time, so a redirect into private space is refused even when the original URL was public
- Redirects that change scheme, hostname, or port (including subdomain redirects and `https`-to-`http` downgrades) automatically strip the `Authorization` header so credentials never leak to another origin
- Maximum 10 redirects are permitted before the request fails
- Pagination next URLs must stay on the same origin (scheme, hostname, and port) as the original request and must not contain URL userinfo

### TLS Verification

All HTTP connections verify TLS certificates by default. The `--insecure` flag on catalog commands disables TLS verification for local development only and should never be used in production.

## Secret Store Security

### OS Keyring

scafctl encrypts all cached secrets (auth tokens, master keys) using AES-256-GCM. The master encryption key is stored in your operating system's keyring:

| Platform | Keyring |
| ---------- | --------- |
| macOS | Keychain |
| Linux | Secret Service (GNOME Keyring / KWallet) |
| Windows | Credential Manager |

### Requiring the Secure Keyring

When the OS keyring is unavailable (e.g., headless CI, containers), scafctl falls back to a file-based or environment-variable-based master key with a logged warning. To **prevent this insecure fallback**, enable `requireSecureKeyring`:

```yaml
# config.yaml
settings:
  requireSecureKeyring: true
```

Or via environment variable:

```bash
export SCAFCTL_REQUIRE_SECURE_KEYRING=true
```

When enabled, scafctl will fail with a clear error instead of falling back to insecure storage:

```
OS keyring is unavailable and settings.requireSecureKeyring is enabled;
insecure keyring backend "file" would be used — refusing to proceed.
```

### Secret Export Encryption

Exported secrets (`scafctl secrets export --encrypt`) use:

- **PBKDF2-HMAC-SHA256** with 600,000 iterations for key derivation
- **AES-256-GCM** for authenticated encryption
- A unique random salt and nonce per export

The minimum accepted iteration count for decryption is 600,000 to prevent KDF downgrade attacks from tampered export files.

### Plaintext Secret Metadata (`--description` and `--tag`)

Optional secret metadata (`scafctl secrets set <name> --description "..." --tag key=value`) and `createdAt`/`updatedAt` timestamps are stored in a `0600`-permission **plaintext** sidecar file (`metadata.json` inside the secrets directory) so `scafctl secrets list` and MCP `secrets_list` can list and filter secrets without decrypting values or prompting the OS keychain. Never put secret values, credentials, or tokens in `--description` or `--tag`.

### Avoiding Orphaned Secrets

If the OS keychain is cleared or reset (e.g., OS reinstall), existing encrypted secrets become orphaned and are automatically deleted on next startup. To prevent data loss:

```shell
# Before clearing the keychain, export your secrets
scafctl secrets export --encrypt --output-file secrets-backup.enc
```

### Credential Injection and Output Redaction (`scrt:` and `tkn:`)

Prefer `scrt:` and `tkn:` `ValueRef` inputs over passing secrets through plain environment variables or non-sensitive resolvers:

- `scafctl render solution` and `--dry-run` substitute symbolic placeholders (`<redacted:scrt:<name>>`, `<redacted:tkn:<handler>>`, `scrt:<name>`, `tkn:<handler>`) without contacting the secret store or minting tokens.
- Resolved credential values (`>= 4` bytes, including trimmed values and individual lines `>= 4` bytes of multi-line credentials) are scrubbed to `[REDACTED]` across streaming `IOStreams`, non-sensitive provider outputs, `ActionResult.Inputs`, warnings, metadata, and errors, and emit `::add-mask::` workflow commands when `GITHUB_ACTIONS=true`.
- Provider plugins receive read-only access only to the user secrets their `bundle.plugins` entry grants (see [Environment and Credential Scoping](#environment-and-credential-scoping)); `<binary>.*` internal auth secrets can never be granted, and write/delete RPCs remain blocked.

See the [Credential Injection & Redaction Tutorial](credentials-tutorial.md) for syntax examples and lint rules.

## Plugin Security

### Mandatory Digest Verification

All plugin binaries are verified against a SHA-256 digest before execution. This is **mandatory** — if no digest is available (from the lock file or catalog), the fetch fails:

```
plugin my-plugin@1.0.0: no digest available for verification;
run 'scafctl package solution' to generate a lock file with pinned digests
```

Always use lock files in production:

```shell
# Generate a lock file with pinned versions and digests
scafctl package solution -f solution.yaml

# The lock file pins exact versions and digests
cat .scafctl.lock.yaml
```

### Environment and Credential Scoping

A provider plugin is third-party code, so it starts with nothing from your host
beyond what the solution and you grant. Three things are scoped, all default
deny:

| Resource | A provider plugin gets | Granted by |
| --- | --- | --- |
| Environment variables | A minimal set (`PATH`, `HOME`, `TMPDIR`, `USER`, `LANG`, `LC_ALL`, `TZ`, and the Windows equivalents); an interactive CLI also passes the proxy and CA variables (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `ALL_PROXY`, their lower-case spellings, `SSL_CERT_FILE`, `SSL_CERT_DIR`) | `bundle.plugins[].env` (per plugin) and `plugins.env.allow` (config) |
| Auth handlers (`GetAuthToken`, `GetAuthIdentity`, `GetAuthGroups`, `ListAuthHandlers`) | None | `bundle.plugins[].authHandlers` |
| User secrets (`GetSecret`, `ListSecrets`; read-only) | None | `bundle.plugins[].secrets` |

Grant exactly what each plugin needs, on its own entry:

```yaml
bundle:
  plugins:
    - name: github
      kind: provider
      version: latest
      authHandlers: [github]          # may use the github handler's token, no other
      secrets: [npm-token, "mydb-*"]  # exact names, or a prefix ending in one *
      env: [GH_HOST]                  # exact names, or a prefix ending in one *
```

Credentials such as `GITHUB_TOKEN` or `AWS_SECRET_ACCESS_KEY` in your shell are
**not** visible to a plugin unless named. A variable that is not granted reads as
unset (the official `env` provider returns its `default`), and a denied
credential request fails with a message that names the plugin, the resource, and
the YAML to add:

```
plugin "github" is not granted auth handler "github": add it to bundle.plugins[name=github].authHandlers
```

Operator-level needs that apply to every plugin, such as a corporate proxy or
certificate bundle, belong in your config, not in each solution:

```yaml
# config.yaml
plugins:
  env:
    allow: [HTTPS_PROXY, NO_PROXY, SSL_CERT_FILE]
```

Things to know:

- A plugin you grant a secret to can keep it in memory for as long as its
  process lives; pooled plugins (the API server) live across requests. Grant
  secrets only to plugins you trust with them.
- The API server and MCP server share one plugin process among requests, so a
  process is reused only by requests that grant the plugin exactly what it was
  started with. A request with different grants replaces an idle process and is
  refused (`plugin ... is serving other requests with different ... grants`) while
  the process is busy; it never runs on another solution's grants. The providers
  the server preloads at startup carry no grants, and the server replaces one only
  when its plugin policy would let it start that plugin: with external plugins
  disabled (the default) a solution that declares grants for a preloaded provider
  is refused (HTTP 403) rather than run without them.
- A variable granted to the `exec` plugin is visible to every command it runs.
  Prefer reading a value with the `env` provider and passing it to one action's
  `env` input.
- Internal secrets (`scafctl.*` and your CLI's own prefix) can never be granted.
  `scafctl lint` reports malformed or forbidden grants (`invalid-plugin-grant`).
- `scafctl mcp serve` gives plugins the full host environment, because an
  interactive MCP session runs as you; credential grants still apply there.
- Auth-handler plugin processes still inherit the host environment; their
  secret access is limited to their own namespace.

See [Plugin Isolation and Credential Scoping](../design/plugin-isolation.md) for
the full model and the migration guide.

### Supply Chain Best Practices

1. **Always build lock files** before deploying solutions
2. **Commit lock files** to version control
3. **Review digest changes** in lock file diffs during code review
4. **Use trusted catalogs** -- verify catalog registry URLs in config
5. **Pin non-official plugins** -- every non-official plugin must be declared in `bundle.plugins`; without a `source` it resolves through the catalog chain (first match), so set `source.registry` (or `source.built: true`) or commit a lock file when a name could exist in more than one catalog. Official short names never walk the chain, so they cannot be shadowed
6. **Use `--strict` in CI** -- require official providers and auth handlers to be declared explicitly

### Strict Mode for CI/CD

During solution execution (`run solution`, `run resolver`, `render`), an
official provider referenced without a `bundle.plugins` entry resolves
implicitly from the `official` catalog, and official **auth handlers** (fetched
via the `identity` provider) are auto-resolved. The `--strict` flag turns both
off, so every official provider and auth handler must be declared:

```shell
# CI pipeline: require every official dependency to be declared
scafctl run solution -f ./solution.yaml --strict
```

Without `--strict`, undeclared official dependencies are fetched at runtime.
While convenient for development, this introduces network dependencies and
potential non-determinism in CI. Combine `--strict` with a lock file and
[strict lock mode](lock-modes-tutorial.md) for fully reproducible runs.

### Provider Allowlist and Denylist Policy (CLI and MCP)

While `apiServer.plugins` governs REST API server requests (`scafctl serve`), top-level `providers` restricts which built-in and plugin providers may execute across CLI commands (`run solution`, `run action`, `run resolver`, `run provider`), nested `provider: solution` calls, and `scafctl mcp serve` (`run_solution`, `preview_resolvers`, `preview_action`, `dry_run_solution`, `render_solution`, `run_provider`, `list_providers`):

~~~yaml
# ~/.config/scafctl/config.yaml
providers:
  allowed: []           # Empty = allow all (unless denied); supports bare names and catalog/name or catalog/* patterns
  denied:               # Explicit denylist; always takes precedence over allowed
    - exec
  allowedCatalogs: []   # Optional catalog allowlist for provider plugin auto-fetch
  allowExternal: true   # Default true on CLI/MCP; set false to block non-official bundle provider plugins
~~~

The same policy can be supplied per-environment or per-invocation (precedence: CLI flags > environment variables > `config.yaml` > `config.d` > `RootOptions.ConfigDefaults` > defaults):

~~~shell
# Block exec via environment variable in a CI pipeline or MCP harness
SCAFCTL_PROVIDERS_DENIED=exec scafctl run solution -f ./solution.yaml

# Restrict a pipeline step to a narrow allowlist via CLI flags
scafctl --allow-providers http,file,cel,parameter,validation --deny-providers exec run action build

# Block non-official external bundle provider plugins and restrict catalog auto-fetch
SCAFCTL_PROVIDERS_ALLOW_EXTERNAL=false SCAFCTL_PROVIDERS_ALLOWED_CATALOGS=official scafctl run solution -f ./solution.yaml

# Inspect active provider policy and diagnostics
scafctl config get providers
scafctl doctor --offline --category config
~~~

Embedders building a custom CLI with `scafctl.Root(&scafctl.RootOptions{...})` can ship baseline provider restrictions via `ConfigDefaults`, and environment overrides automatically follow `BinaryName` (`<BINARY_PREFIX>_PROVIDERS_ALLOWED`, `<BINARY_PREFIX>_PROVIDERS_DENIED`, `<BINARY_PREFIX>_PROVIDERS_ALLOW_EXTERNAL`, `<BINARY_PREFIX>_PROVIDERS_ALLOWED_CATALOGS`).

## Authentication Security

### GitHub App Private Key Storage

The private key can be provided from three sources (checked in priority order):

| Source | Security Level | Recommendation |
| -------- | :---: | --- |
| `privateKeySecretName` | ✅ Best | Key encrypted by OS keychain. Use in production. |
| `privateKeyPath` | ✅ Good | Key in a file. Use `chmod 600` to restrict permissions. |
| `privateKey` (inline) | ⚠️ Low | Key visible in config or env var. Use only in ephemeral CI. |

When the inline method is used, scafctl logs a security warning. Prefer `privateKeySecretName` or `privateKeyPath`:

```yaml
# Recommended: use the encrypted secret store
auth:
  github:
    appId: "12345"
    installationId: "67890"
    privateKeySecretName: "github-app-private-key"
```

```shell
# Store the key in the secret store first
scafctl secrets set github-app-private-key < private-key.pem
```

## Template and Expression Security

### Go Template Safety

- The `env` and `expandenv` Sprig functions are **disabled by default** to prevent templates from reading process environment variables
- Enable with `goTemplate.allowEnvFunctions: true` in config only if needed for CLI runs; in API server mode (`scafctl serve`), `env` and `expandenv` are **always hard-disabled** regardless of `goTemplate.allowEnvFunctions`
- Templates use `text/template` (not `html/template`) -- do not use for generating HTML

### CEL Expression Limits

CEL expressions are evaluated in a **sandboxed environment** with:

- **Cost limit**: 1,000,000 operations (configurable via `cel.costLimit`)
- **No file I/O**: No filesystem read/write functions
- **No network**: No HTTP or socket functions
- **No code execution**: No `exec`, `shell`, or reflection
- **Context-aware cancellation**: Inline CEL in templates respects parent timeouts

```yaml
# config.yaml — adjust CEL limits
cel:
  costLimit: 1000000  # default
```

## Production Hardening Checklist

```yaml
# config.yaml — recommended production settings
settings:
  requireSecureKeyring: true

httpClient:
  maxResponseBodySize: 104857600  # 100 MB
  # Private/loopback/link-local destinations are blocked by default.
  # Name only the ranges you actually need; prefer this over
  # allowPrivateIPs: true, which unblocks every private range at once.
  # allowedPrivateCIDRs:
  #   - 10.42.0.0/16
  enableCache: true
  retryMax: 3

cel:
  costLimit: 1000000

apiServer:
  # Bind loopback unless the server is deliberately exposed. Binding a
  # non-loopback address with auth disabled logs a startup warning.
  host: "127.0.0.1"
  port: 8080

  # Authentication is OFF by default. The API executes caller-submitted
  # solutions by design, so enable auth before exposing the server.
  auth:
    azureOIDC:
      enabled: true
      tenantId: "<tenant-id>"
      clientId: "<client-id>"

  # DNS-rebinding protection. An empty list accepts ANY Host header.
  allowedHosts:
    - "api.example.com"

  tls:
    enabled: true
    cert: "/etc/scafctl/tls/server.crt"
    key: "/etc/scafctl/tls/server.key"

  # Resource limits.
  requestTimeout: "60s"
  idleTimeout: "60s"
  maxHeaderBytes: 1048576   # 1 MB
  maxRequestSize: 10485760  # 10 MB
  maxConcurrent: 1000

  rateLimit:
    global:
      maxRequests: 100
      window: "1m"

  audit:
    enabled: true

  plugins:
    allowExternal: false
    # ["exec"] is denied by default when omitted; set [] only if command execution is explicitly required.
    deniedPlugins:
      - "exec"

  sandbox:
    # Deny all host env reads by default; list only safe public prefixes if needed.
    allowedEnvPrefixes: []
    # Optional allowlist restricting outbound provider HTTP requests and redirects.
    allowedUpstreamHosts:
      - "https://api.example.com"

  requestContext:
    # Empty by default; credential-bearing headers (Authorization, Cookie, X-Authorization-*) are always blocked.
    allowedHeaders: []
    includePII: false
    trustProxy: false
```

- [ ] Use lock files for all solutions (`scafctl package solution`)
- [ ] Grant each provider plugin only the environment variables, auth handlers, and secrets it needs (`bundle.plugins[].env`, `authHandlers`, `secrets`); keep `plugins.env.allow` to operator-level variables, such as the proxy settings a server's plugins need (an interactive CLI passes its own proxy and CA variables to plugins automatically)
- [ ] Store GitHub App private keys in the secret store
- [ ] Enable `requireSecureKeyring` in production
- [ ] Leave private-address access at its default (blocked); if an internal endpoint is genuinely needed, name it in `allowedPrivateCIDRs` rather than setting `allowPrivateIPs: true`
- [ ] Export secrets backup before OS keychain changes
- [ ] Review lock file digest changes during code review

### API server (`scafctl serve`)

`scafctl serve` executes caller-submitted solutions by design. Treat it like a
build runner, not a read-only API: anyone who can reach the port and pass
authentication can make the server run a solution.

Built-in API server sandboxing enforces the following automatically on every request:
- `exec` is blocked by default via `apiServer.plugins.deniedPlugins` (unless explicitly opted in via `deniedPlugins: []` or `allowedPlugins: ["official/exec"]`).
- Go template `env` and `expandenv` functions are hard-disabled even if `goTemplate.allowEnvFunctions: true` is set globally.
- `parameter` provider `file://` values are rejected.
- `file` provider operations are confined strictly within the request's staged bundle/workspace directory (and configured action output directory), blocking host absolute paths, `..` traversal, and symlink escapes.
- `apiServer.sandbox.allowedUpstreamHosts` optionally restricts outbound `http` provider and `parameter` `type: fetch` requests (including redirects) to listed hosts or `scheme://host` origins.
- `apiServer.requestContext` exposes sanitized caller metadata (`__request`) with an empty header allowlist by default, hard-blocking `Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, `X-Authorization`, and `X-Authorization-*`, and excluding PII claims (`email`, `name`) unless `includePII: true` is configured.

- [ ] Enable `apiServer.auth.azureOIDC` before binding a non-loopback address
- [ ] Keep `apiServer.host` at `127.0.0.1` unless the server is deliberately exposed
- [ ] Set `apiServer.allowedHosts` -- empty accepts any `Host` (no DNS-rebinding protection)
- [ ] Configure `apiServer.sandbox.allowedUpstreamHosts` when outbound HTTP calls should reach only known services
- [ ] Keep `apiServer.plugins.deniedPlugins` blocking `exec` unless arbitrary command execution is deliberately intended
- [ ] Enable `apiServer.tls`, or terminate TLS at an authenticating proxy
- [ ] Tune `apiServer.rateLimit.global` -- a 100-request/minute per-IP limit applies by default
- [ ] Block the admin routes at the proxy when fronting the server with one -- the
      prefix follows `apiServer.apiVersion` (`/v1/admin/` by default). The startup
      warning prints the resolved path, but only when the server binds a
      non-loopback address with authentication disabled
- [ ] Enable `apiServer.audit` to retain a record of executed solutions
- [ ] Do not expose `/metrics` publicly -- it bypasses API middleware by design
