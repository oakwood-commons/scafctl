---
title: "Bundle Plugins & Built-in Providers"
weight: 136
---

# Bundle Plugins & Built-in Providers

This tutorial explains the `bundle.plugins` section, how it interacts with
built-in providers, and how to avoid the common mistake of declaring a
built-in provider as a plugin dependency.

## Overview

scafctl ships with a set of **built-in providers** compiled into the binary.
These are always available without any plugin declaration:

| Built-in Provider |
|-------------------|
| `cel` |
| `debug` |
| `file` |
| `go-template` |
| `http` |
| `message` |
| `parameter` |
| `solution` |
| `state` |
| `static` |
| `validation` |

**External providers** are distributed as catalog plugins. How they are
declared depends on whether they are **official** (e.g., `directory`, `env`,
`exec`, `git`, `github`, `hcl`, `identity`, `kubeconfig`, `metadata`, `secret`,
`sleep`):

| Provider | `bundle.plugins` entry | Resolves from |
| --- | --- | --- |
| Built-in | Not needed (a declaration is ignored and warned about) | The scafctl binary |
| Official | Optional; declare it to set a version constraint or defaults, or to [grant it environment variables, auth handlers, or secrets](#granting-a-plugin-access-to-your-environment-and-credentials) | The `official` catalog |
| Any other provider | Required; `source` is optional | `source.registry`, `source.built: true`, or -- with no `source` -- the catalog chain (first match) |

Run `scafctl get providers -w '_.source == "official"'` to list the official
providers. See the [Plugin Auto-Fetching](../plugin-auto-fetch-tutorial/)
tutorial for details on how plugin resolution works.

## The Problem: Built-in Provider in bundle.plugins

A common mistake is declaring a built-in provider in `bundle.plugins`:

~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-solution
  version: 1.0.0

# BAD: cel is a built-in provider -- do not declare it here.
bundle:
  plugins:
    - name: cel
      kind: provider
      version: "1.0.0"

spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'hello world'"
~~~

This is **unnecessary and misleading**. The `cel` provider is already compiled
into the binary and does not need to be fetched. Declaring it:

1. Is silently skipped by the plugin fetcher at runtime (builtins are
   filtered out before catalog resolution).
2. Suggests the solution depends on an external plugin when it does not.

At runtime, scafctl silently skips built-in entries in `bundle.plugins`, so
the solution still works -- but the declaration is noise.

## Detection: The `builtin-in-bundle-plugins` Lint Rule

scafctl's linter catches this mistake automatically:

~~~shell
scafctl validate -f ./solution.yaml
~~~

Output:

~~~
WARNING  bundle  builtin-in-bundle-plugins
  bundle.plugins entry "cel" is a builtin provider and will be ignored at runtime
  Fix: Remove this entry; builtin providers are always available without an explicit plugin declaration
~~~

The rule fires for every `bundle.plugins` entry whose `name` matches a
built-in provider and whose `kind` is `provider`.

### Getting Help on the Rule

To see a detailed explanation with examples:

~~~shell
scafctl validate rules builtin-in-bundle-plugins
~~~

Or via the MCP server:

~~~
explain_lint_rule(ruleName: "builtin-in-bundle-plugins")
~~~

## The Fix

Remove built-in provider entries from `bundle.plugins`. Only declare
**external** (catalog-distributed) providers -- and official ones only when you
want to constrain the version or set defaults:

~~~yaml
# CORRECT: only declare external plugins
bundle:
  plugins:
    - name: aws-provider
      kind: provider
      version: "^1.5.0"
~~~

An official provider declared by its short `name` (no `source`) always resolves
from the `official` catalog; it never walks the chain below, so a local build
or a corporate plugin with the same name cannot shadow it.

Any other external plugin without a `source` is resolved by its short `name`
through the configured plugin catalog chain (first match wins):

1. Locally built plugins in the `local` catalog (`scafctl package plugin`)
2. Configured user or organization OCI catalogs (in configuration order)
3. The `official` catalog (`oci://ghcr.io/oakwood-commons`), unless disabled

Both runtime execution (`scafctl run solution`) and solution packaging
(`scafctl package solution`) walk this same chain automatically -- you do **not**
need to run `scafctl catalog pull` beforehand to vendor short-name plugins into
`solution.lock`. At package time, `scafctl package solution` resolves the
matching version and multi-platform content digests directly from the winning
catalog's OCI manifests (without downloading plugin binaries) and records
`resolvedFrom` and `resolvedCanonical` in `solution.lock`.

To pin a plugin to an explicit OCI registry instead, add a `source` block
(`source.registry` / `source.artifact`):

~~~yaml
bundle:
  plugins:
    - name: exec                        # solution-local alias used as the provider handle
      kind: provider
      version: "^1.5.0"                  # semver constraint or "latest"
      source:
        registry: ghcr.io/oakwood-commons   # OCI registry + namespace
        artifact: scafctl-exec-provider     # artifact leaf name within the registry
~~~

Here `name` is only the solution-local handle you reference from a resolver or
action (`provider: exec`); the real OCI coordinates are `source.registry` +
`source.artifact`. When `artifact` differs from `name` the dependency is
"aliased". `source.registry` must map to a **configured catalog**. See
[Pinning a plugin to a specific registry](../plugin-auto-fetch-tutorial/#pinning-a-plugin-to-a-specific-registry)
in the Plugin Auto-Fetching tutorial for the full field reference and how the
origin is recorded in the lock file.

To require a locally built copy from the `local` catalog (`source.built`), set
`built: true` instead of `registry`:

~~~yaml
bundle:
  plugins:
    - name: my-local-provider
      kind: provider
      version: "^0.1.0"
      source:
        built: true
~~~

If your solution only uses built-in and official providers, `bundle.plugins`
is optional -- omit it entirely unless you want to pin versions:

~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-solution
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
~~~

## Updating Locked Plugins

Once `scafctl package solution` writes `solution.lock`, subsequent builds replay
pinned plugin versions that still satisfy the constraints in `bundle.plugins` so
packaging stays reproducible. When a newer compatible plugin release is
published to a configured catalog, use `scafctl lock update` to check for and
apply upgrades without manually editing or deleting `solution.lock`:

~~~shell
# Preview available plugin and sub-solution upgrades without modifying files
scafctl lock update --dry-run

# Emit a structured JSON update report on stdout (progress goes to stderr)
scafctl lock update --dry-run -o json

# Upgrade all locked plugins and vendored sub-solutions within their constraints
scafctl lock update

# Upgrade a single plugin while keeping all other lock entries pinned as-is
scafctl lock update --dependency exec

# Disambiguate when a provider and auth-handler share the same short name
scafctl lock update --dependency auth-handler/github

# Include pre-release versions when resolving 'latest' (or use a -0 range such as ^0.1.0-0)
scafctl lock update --pre-release
~~~

`scafctl lock update` queries live remote catalogs directly (bypassing local
pull-through cache fallbacks for remote plugins and sub-solutions while still
honoring locally built artifacts), respects `source.registry`, `source.built`,
short-name catalog chain priority, and active plugin signature policies, writes
updated sub-solution files and prunes superseded vendor files (with `--lock-only`
pins materialized automatically on the next `scafctl package solution` build),
and leaves `solution.lock` untouched when every dependency is already up to date.

## Granting a Plugin Access to Your Environment and Credentials

A provider plugin is separate, third-party code. It starts with a minimal
environment (`PATH`, `HOME`, `TMPDIR`, `USER`, `LANG`, `LC_ALL`, `TZ`, and the
Windows equivalents, plus your proxy and CA bundle variables when you run an
interactive CLI command) and **no** access to your auth handlers or user secrets.
Give each plugin exactly what it needs on its own `bundle.plugins` entry:

| Field | Grants | Syntax |
| --- | --- | --- |
| `env` | Environment variables the plugin process can see | Exact names, or a prefix ending in one `*` (`MYAPP_*`); at most 64 |
| `authHandlers` | Auth handlers the plugin can ask the host for tokens, identity, and groups | Lowercase handler names (`github`, `entra`); at most 32 |
| `secrets` | User secrets the plugin can read (read-only) | Exact names, or a prefix ending in one `*` (`mydb-*`); at most 64 |

~~~yaml
bundle:
  plugins:
    - name: env
      kind: provider
      version: latest
      env: [DEPLOY_ENV, "MYAPP_*"]   # the env provider can read only these
    - name: secret
      kind: provider
      version: latest
      secrets: [api-token, "db-*"]   # the secret provider can read and list only these
    - name: identity
      kind: provider
      version: latest
      authHandlers: [entra]          # the identity provider can use only entra
~~~

Grants are only valid on `kind: provider` entries, and a plugin that is not
declared has none. Official providers still resolve without a declaration;
declare one when it needs a grant.

What happens without a grant:

- **Environment**: a variable that is not granted reads as unset. The official
  `env` provider returns its `default` (or reports the variable as missing), with
  no error.
- **Auth handlers and secrets**: the request fails with a message that names the
  plugin, the resource, and the YAML to add, for example
  `plugin "identity" is not granted auth handler "entra": add it to bundle.plugins[name=identity].authHandlers`.
  A provider that asks for the host's default handler without naming one is
  denied too; set the handler in the provider's inputs (for example
  `handler: entra`) and grant it.

Internal secrets (`scafctl.*` and your CLI's own prefix) can never be granted.
`scafctl lint` reports malformed grants, forbidden secret prefixes, and grants on
a non-provider entry with the `invalid-plugin-grant` rule, for example:

~~~shell
scafctl lint -f ./solution.yaml
# error  bundle.plugins[0].secrets[1]  invalid plugin grant: "scafctl.auth.*" is in the reserved internal namespace "scafctl."
~~~

Variables that every plugin on your machine needs, such as proxy settings and
certificate bundles, are an operator decision rather than a solution decision.
Put them in your config:

~~~yaml
# config.yaml
plugins:
  env:
    allow: [HTTPS_PROXY, NO_PROXY, SSL_CERT_FILE]
~~~

A complete example is at
[examples/plugins/plugin-grants.yaml](https://github.com/oakwood-commons/scafctl/blob/main/examples/plugins/plugin-grants.yaml).
See [Plugin Isolation and Credential Scoping](../design/plugin-isolation.md) for
the full model, and the [Security Hardening Guide](security-hardening.md) for
operational advice.

## Mixing Built-in and External Providers

When a solution uses both built-in and external providers, only declare the
external ones. Official providers can be declared to pin a version; any other
external provider must be declared:

~~~yaml
bundle:
  plugins:
    # Official: optional, declared here to constrain the version
    - name: exec
      kind: provider
      version: "^1.0.0"
    # Non-official: required; no source, so it resolves through the catalog chain
    - name: team-provider
      kind: provider
      version: "^2.0.0"
    # Do NOT add: cel, static, file, http, etc.

spec:
  resolvers:
    timestamp:
      resolve:
        with:
          # Built-in -- no plugin declaration needed
          - provider: cel
            inputs:
              expression: "now()"
    script-output:
      resolve:
        with:
          # Official -- declared above only to pin the version
          - provider: exec
            inputs:
              command: echo
              args: ["hello"]
    team-output:
      resolve:
        with:
          # Non-official -- must be declared in bundle.plugins
          - provider: team-provider
~~~

## Example Solution

A complete example demonstrating the lint warning is available at
[examples/plugins/builtin-in-bundle-plugins.yaml](https://github.com/oakwood-commons/scafctl/blob/main/examples/plugins/builtin-in-bundle-plugins.yaml).

~~~shell
# See the lint warning
scafctl validate -f ./examples/plugins/builtin-in-bundle-plugins.yaml

# Run resolvers (succeeds -- builtin entries are silently skipped)
scafctl run resolver -f ./examples/plugins/builtin-in-bundle-plugins.yaml -o json
~~~

## Summary

- **Built-in providers** are always available -- never declare them in `bundle.plugins`.
- **Official providers** resolve from the `official` catalog without a
  declaration; declare one to constrain its version, set defaults, or grant it
  environment variables, auth handlers, or secrets (`--strict` on `run`, `lint`,
  `validate solution`, and `package solution` requires the declaration).
- **Provider plugins start with no access to your environment, auth handlers, or
  secrets.** Grant each one what it needs with `env`, `authHandlers`, and
  `secrets` on its entry.
- **Other external providers** must be declared in `bundle.plugins`. `source`
  is optional: without it the plugin resolves through the catalog chain (first
  match), recorded in `solution.lock` at package time.
- `missing-provider` flags an undeclared non-official provider and suggests the
  `bundle.plugins` entry to add.
- The `builtin-in-bundle-plugins` lint rule catches built-in declarations automatically.
- At runtime, the plugin fetcher silently skips built-in entries, so existing
  solutions are not broken -- but the unnecessary declaration should be removed.
