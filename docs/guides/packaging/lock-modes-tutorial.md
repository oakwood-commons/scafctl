---
title: "Plugin Lock Modes"
weight: 40
aliases:
  - "/docs/tutorials/lock-modes-tutorial/"
---

# Plugin Lock Modes

When a solution depends on **external plugin providers** (anything declared in
`bundle.plugins`), scafctl has to decide *which version* of each plugin to load
at run time. The **lock mode** controls that decision -- whether a lock file is
consulted, and whether the exact pinned version or the original constraint range
is used.

This tutorial covers the three lock modes, how the `--lock-mode` flag works, and
the source-based defaults that apply when you do not set one.

> **Note:** Lock modes only affect **external plugin providers** declared in
> `bundle.plugins`. Solutions that use only built-in providers (`cel`, `http`,
> `static`, ...) are unaffected -- there is nothing to pin.

## The Three Modes

| Mode | Requires a lock file? | Version used | Behavior |
| ------------- | :---: | ------------- | ---------- |
| `strict` | Yes | Exact pinned version from the lock | Fully deterministic. No network resolution -- the plugin is loaded at the version the lock recorded, and its digest is verified. |
| `constrained` | Yes | The lock entry's original constraint (range) | Keeps the locked catalog, but may fetch to resolve a newer version within the constraint. The digest is not verified. |
| `bestEffort` | No | The locked version when the lock has a usable entry, otherwise the `bundle.plugins` constraint | Pins to the lock when it can (and verifies the digest); an out-of-date entry is ignored with a warning instead of failing the run. |

### Which catalog a lock entry can bind

Every mode applies the same rule for the **catalog** a plugin is loaded from:

- A plugin the solution **binds** to a catalog keeps that catalog. That is an
  official provider (always the `official` catalog), a `source.registry` entry
  (the catalog configured for that registry), or a `source.built` entry (the
  `local` catalog). A lock entry that resolved it from a different catalog is
  out of sync with `bundle.plugins`.
- A **non-official short name** without a `source` block resolves through the
  catalog chain, so it adopts the catalog its lock entry was resolved from.

A lock entry from a catalog that is not configured on this machine is also out
of sync. `strict` and `constrained` fail on any out-of-sync entry;
`bestEffort` ignores it (see below).

### `strict`

Strict mode pins every external plugin to the exact version recorded in the lock
file and performs **no version resolution over the network**. This is the mode
you want for reproducible, auditable runs (CI/CD, releases).

Strict mode **requires a lock file**. If none is available, or if the lock is
out of sync with `bundle.plugins`, preparation fails:

~~~text
provider "exec": strict mode requires a lock file but none was provided
~~~

~~~text
provider "exec": no lock entry matches constraint "^1.0.0"; the solution lock is out of sync with bundle.plugins
~~~

~~~text
provider "exec": lock entry resolved from catalog "dev", but bundle.plugins binds it to catalog "official"; the solution lock is out of sync with bundle.plugins
~~~

Regenerate the lock with `scafctl package solution` to fix an out-of-sync lock.

### `constrained`

Constrained mode keeps the lock entry's original semver **constraint** (for
example `^1.5.0`) rather than the exact resolved version, then resolves a
concrete version satisfying that constraint at run time, within the catalog the
lock recorded. Use it when you want the lock to fix the *catalog* and *range*
but still allow newer patch/minor releases within the constraint. It requires a
lock file and fails on an out-of-sync entry just like `strict`. Because the
version may differ from the locked one, the locked digest is not verified.

### `bestEffort`

Best-effort mode does **not** require a lock file. When the lock has a usable
entry for a plugin, the plugin is pinned to the locked version (and the locked
digest is verified), and a non-official short name is loaded from the locked
catalog. When the lock is absent, or has no entry for the plugin, resolution
falls back to the `bundle.plugins` constraint.

An entry that is **out of date** is ignored with a warning, and the plugin
resolves as if the lock had no entry for it. An entry is out of date when:

- its constraint no longer matches the one in `bundle.plugins`,
- it was resolved from a catalog that is not configured,
- it was resolved from a catalog other than the one the solution binds the
  plugin to, or
- its locked version no longer satisfies the `bundle.plugins` constraint.

~~~text
ignoring out-of-date lock entry for provider "exec" (lock constraint "^1.0.0" does not match "^1.2.0" in bundle.plugins); resolving without it -- re-package the solution to refresh solution.lock
~~~

This is the developer-iteration mode: it never fails just because you have not
packaged a lock yet, or because you edited `bundle.plugins` since you did.

## The `--lock-mode` Flag

Both `scafctl run` and `scafctl render` accept `--lock-mode`:

```shell
# Pin exact versions from the lock (deterministic)
scafctl run solution -f ./solution.yaml --lock-mode strict

# Resolve within the locked constraint range
scafctl run resolver -f ./solution.yaml --lock-mode constrained

# Use the lock when present, fall back when absent
scafctl render solution -f ./solution.yaml --lock-mode bestEffort
```

When you omit `--lock-mode`, scafctl picks a **source-based default** (below).

## Source-Based Defaults

If you do not pass `--lock-mode`, the default depends on where the solution came
from:

| Solution source | Default mode | Why |
| ----------------- | ------------- | ----- |
| Local file or stdin (`-f ./solution.yaml`, `-f -`) | `bestEffort` | Developer iteration -- an adjacent `solution.lock` pins versions when it is up to date, and runs never fail for lack of a lock. |
| Catalog / remote artifact **with** an embedded lock layer | `strict` | The artifact carries pinned versions; fetch-by-digest makes the run reproducible. |
| Catalog / remote artifact **without** a lock layer | `bestEffort` (with a warning) | An older artifact predating the lock feature; plugins resolve unpinned. |

The warning emitted for a lock-less remote artifact looks like:

~~~text
solution has no embedded lock layer; external plugin versions are unpinned;
re-package to embed a lock if it uses external providers
~~~

> **API server:** the HTTP API defaults `lockMode` to `strict` when the request
> omits it (rather than using the source-based default). Pass an explicit
> `lockMode` of `strict`, `constrained`, or `bestEffort` in the request body to
> override.

## Producing a Lock File

Strict and constrained modes need a lock file. Generate one with:

```shell
# Resolve every bundle.plugins entry and write a lock file with pinned
# versions, digests, and source catalogs
scafctl package solution -f ./solution.yaml
```

For catalog/remote solutions, the lock is embedded as a dedicated layer in the
packaged artifact, so a consumer that pulls the artifact gets strict pinning
automatically.

## What a Lock Entry Records

Each `bundle.plugins` entry produces one plugin entry in the lock file. Every
entry -- whether the plugin was declared by short `name` or with an explicit
`source` block -- records the origin it was resolved from, which is how a later
run knows **where to fetch the plugin from**:

| Field | Recorded for | Meaning |
| ------- | -------------- | --------- |
| `name` | all | Resolved OCI artifact leaf (not the solution-local alias). |
| `version` | all | Exact resolved semver the constraint was pinned to. |
| `constraint` | all | Requested constraint as written (e.g. `^1.5.0`); refreshed each build. |
| `digest` / `digests` | all | SHA-256 content digest(s) verified on every fetch. |
| `resolvedCanonical` | remote plugins | Machine-independent canonical origin (e.g. `ghcr.io/org/plugins`), empty for locally built copies. Portable across machines and survives catalog **renames**. |
| `resolvedFrom` | all | The local catalog **alias** the origin mapped to on the machine that produced the lock. Human-facing; may differ per machine. |
| `source.registry` / `source.built` | sourced only | Present only when the `bundle.plugins` entry used a `source` block (`source.registry` or `source.built`); binds its lock identity to that source form. |

The key point for determinism: **`resolvedCanonical` is written for every
remote-origin plugin**, not just those declared with `source.registry`. It is the
stable, alias-proof record of where each remote plugin came from, so a teammate
who has the same registry configured under a *different* catalog alias still
resolves the identical artifact. Because the alias-facing `resolvedFrom` can vary
per machine while `resolvedCanonical` does not, **commit the lock file** and
review `resolvedCanonical`/`digest` changes in diffs.

## Choosing a Mode

- **CI/CD and releases** -- use `strict` (explicitly, or rely on the strict
  default for packaged catalog artifacts). Commit the lock file to version
  control and review digest changes in diffs.
- **Controlled upgrades** -- use `constrained` when you want to stay within a
  locked range but pick up new patch/minor releases.
- **Local development** -- the `bestEffort` default is usually what you want; no
  lock file is required to iterate, and a committed lock keeps teammates on the
  same plugin versions until someone changes `bundle.plugins`.

## Related

- [Plugin Auto-Fetching](plugin-auto-fetch-tutorial.md) -- how plugins are
  resolved, cached, and verified, and why external providers must be declared in
  `bundle.plugins`.
- [Security Hardening](../../concepts/security-hardening.md) -- supply-chain best practices,
  digest and signature verification.
