---
title: "Cache"
weight: 70
aliases:
  - "/docs/tutorials/cache-tutorial/"
---

# Managing the Cache

This tutorial covers how to use scafctl's cache management commands to view and clear cached data.

## What is Cached?

scafctl caches data locally to speed up execution and reduce repeated downloads:

| Cache Type | Description | Use Case |
|------------|-------------|----------|
| **HTTP Cache** | Responses from HTTP provider requests | Avoid repeated network calls |
| **Build Cache** | Incremental build fingerprints | Skip unchanged solution rebuilds |
| **Plugin Cache** | Cached provider and auth-handler plugin binaries | Reuse verified plugin binaries without re-downloading |
| **Fingerprint Cache** | Action `sources` / `generates` up-to-date fingerprints | Skip unchanged local tasks without `.scafctl/` repo clutter |

Downloaded solution bundles from remote OCI catalogs are stored in the local catalog (`scafctl catalog list`, `scafctl catalog delete`) rather than an ephemeral cache.

## Where is the Cache Stored?

The cache uses XDG Base Directory paths scoped to the CLI binary name:

| Platform | Default Location |
|----------|------------------|
| macOS | `~/.cache/scafctl/` |
| Linux | `~/.cache/scafctl/` |
| Windows | `%LOCALAPPDATA%\cache\scafctl\` |

You can view actual paths on your system with:

~~~shell
scafctl config paths
~~~

## Viewing Cache Information

### Check Cache Status

See how much disk space each cache is using:

~~~shell
scafctl cache info
~~~

Output:
~~~text
NAME               SIZE    FILES  DESCRIPTION
HTTP Cache         2.4 MB    156  HTTP response cache
Build Cache        324 B       1  Incremental build fingerprints
Plugin Cache       18.2 MB     2  Downloaded provider and auth-handler plugins
Fingerprint Cache  1.1 KB      1  Action up-to-date fingerprints
Total: 20.6 MB (160 files)
~~~

### Table, CSV, and Interactive Output

Use standard output format flags:

~~~shell
# Table format (default)
scafctl cache info -o table

# CSV for spreadsheets/scripting
scafctl cache info -o csv
~~~

Browse cache info interactively in the terminal TUI:

~~~shell
scafctl cache info -i
~~~

### JSON Output

Get cache info as JSON for scripting:

~~~shell
scafctl cache info -o json
~~~

Output:
~~~json
{
  "caches": [
    {
      "name": "HTTP Cache",
      "path": "/home/me/.cache/scafctl/http-cache",
      "size": 2516582,
      "sizeHuman": "2.4 MB",
      "fileCount": 156,
      "description": "HTTP response cache"
    },
    {
      "name": "Build Cache",
      "path": "/home/me/.cache/scafctl/build-cache",
      "size": 324,
      "sizeHuman": "324 B",
      "fileCount": 1,
      "description": "Incremental build fingerprints"
    },
    {
      "name": "Plugin Cache",
      "path": "/home/me/.cache/scafctl/plugins",
      "size": 19084083,
      "sizeHuman": "18.2 MB",
      "fileCount": 2,
      "description": "Downloaded provider and auth-handler plugins"
    },
    {
      "name": "Fingerprint Cache",
      "path": "/home/me/.cache/scafctl/fingerprints",
      "size": 1126,
      "sizeHuman": "1.1 KB",
      "fileCount": 1,
      "description": "Action up-to-date fingerprints"
    }
  ],
  "totalSize": 21602115,
  "totalHuman": "20.6 MB",
  "totalFiles": 160
}
~~~

## Clearing the Cache

### Clear All Caches

Remove all cached content (HTTP responses, build fingerprints, cached plugin binaries, and cached provider/auth-handler descriptor metadata):

~~~shell
scafctl cache clear
~~~

You will be prompted to confirm:
~~~text
? Clear all cached content? (y/N)
~~~

### Skip Confirmation

Use `-y` / `--yes` to skip the confirmation prompt in scripts or CI/CD pipelines:

~~~shell
scafctl cache clear --yes
~~~

### Clear Specific Cache Type

Clear only a specific type of cache using `--kind`:

~~~shell
# Clear only HTTP cache
scafctl cache clear --kind http --yes

# Clear only build cache
scafctl cache clear --kind build --yes

# Clear only cached plugin binaries
scafctl cache clear --kind plugins --yes

# Clear only action up-to-date fingerprints
scafctl cache clear --kind fingerprints --yes

# Clear all caches (default)
scafctl cache clear --kind all --yes
~~~

### Clear by Pattern

Clear cache entries matching a glob pattern (`*`, `?`):

~~~shell
# Clear cached HTTP entries matching "*github*"
scafctl cache clear --kind http --name "*github*" --yes

# Clear cached plugin binaries matching "github*"
scafctl cache clear --kind plugins --name "github*" --yes
~~~

### JSON Output

Get structured output for scripting:

~~~shell
scafctl cache clear --yes -o json
~~~

Output:
~~~json
{
  "removedFiles": 159,
  "removedBytes": 21600989,
  "reclaimedHuman": "20.6 MB",
  "kind": "all"
}
~~~

## Common Scenarios

### Troubleshooting Stale HTTP Data

If an HTTP provider is returning outdated data, clear the HTTP cache:

~~~shell
scafctl cache clear --kind http --yes
~~~

### Reclaiming Plugin Disk Space

Remove unused cached plugin binaries (active plugin binaries currently in use by another process are skipped safely with a warning on stderr):

~~~shell
scafctl cache clear --kind plugins --yes
~~~

### Automated Cleanup in CI/CD

~~~yaml
# GitHub Actions example
- name: Clear scafctl cache
  run: scafctl cache clear --yes

- name: Run solution
  run: scafctl run solution deploy -r env=staging
~~~

### Pre-flight Cleanup

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
#!/bin/bash
# deploy.sh

# Clear all caches for fresh data
scafctl cache clear --yes

# Run deployment
scafctl run solution deploy -r env=production
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# PowerShell equivalent
# deploy.ps1

# Clear all caches for fresh data
scafctl cache clear --yes

# Run deployment
scafctl run solution deploy -r env=production
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Command Reference

### `scafctl cache info`

Display cache information and disk usage.

| Flag | Short | Description |
|------|-------|-------------|
| `--output` | `-o` | Output format: `auto`, `table`, `json`, `yaml`, `quiet` |

### `scafctl cache clear`

Clear cached content.

| Flag | Short | Description |
|------|-------|-------------|
| `--kind` | `-k` | Cache type to clear: `all`, `http`, `build`, `plugins`, `fingerprints` |
| `--name` | `-n` | Glob pattern to match cache entries |
| `--yes` | `-y` | Skip confirmation prompt |
| `--output` | `-o` | Output format: `auto`, `table`, `json`, `yaml`, `quiet` |

## Build Cache

The build cache enables incremental builds by fingerprinting all build inputs (solution content, bundled files, plugin versions, and lock file). When inputs have not changed, subsequent `scafctl package solution` invocations skip the build pipeline and return the cached result.

### Controlling Build Cache

~~~shell
# Build with cache (default)
scafctl package solution -f my-solution.yaml

# Force a full rebuild, bypassing cache
scafctl package solution -f my-solution.yaml --no-cache

# Clear build cache
scafctl cache clear --kind build --yes
~~~

### Configuration

~~~yaml
build:
  enableCache: true                        # Enable/disable build caching (default: true)
  cacheDir: ~/.cache/scafctl/build-cache   # Build cache directory
  autoCacheRemoteArtifacts: true           # Auto-store remote catalog fetches in the local catalog
  pluginCacheDir: ~/.cache/scafctl/plugins # Plugin cache directory
~~~

## Plugin Cache & Local Catalog

- **Plugin Cache (`~/.cache/scafctl/plugins`)**: Stores downloaded provider and auth-handler binaries keyed by artifact name, registry hash, version, and platform. Clear all or matching plugin binaries with `scafctl cache clear --kind plugins [--name <pattern>] --yes`, or prune older versions with `scafctl plugins prune`.
- **Local Catalog (`~/.local/share/scafctl/catalog`)**: Stores packaged and pulled solution bundles for offline execution. When a remote solution is pulled into the local catalog, `scafctl` logs `Pulled <name>@<version> from <catalog>` to `stderr` (and logs local-catalog cache hits under `--verbose`). Inspect or remove local catalog entries with `scafctl catalog list` and `scafctl catalog delete`.

## Next Steps

- [Provider Reference](../../reference/provider-reference.md) -- Complete provider documentation
- [Provider Development](../extending/provider-development.md) -- Build custom providers
- [Configuration](config-tutorial.md) -- Manage application configuration
- [Logging & Debugging](logging-tutorial.md) -- Control log verbosity, format, and output
