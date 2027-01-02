---
title: "Auto-Discovery Resolution Chain"
weight: 10
aliases:
  - "/docs/design/auto-discovery-resolution/"
---

# Auto-Discovery Resolution Chain

## Overview

When no `-f` flag is provided, scafctl automatically searches for solution files
using a unified resolution chain. This design introduces risk-based ambiguity
handling and adds `taskfile.yaml`/`taskfile.yml` as discoverable file names.

## Problem Statement

1. **Inconsistent discovery** -- Each CLI command implemented its own discovery
   logic with slightly different behavior, making it hard to predict which file
   would be used.
2. **Silent ambiguity** -- When multiple solution files existed in a project
   (e.g., `solution.yaml` and `actions.yaml`), the first match was used with
   no feedback to the user.
3. **Destructive command risk** -- Commands like `build` that publish artifacts
   should not silently pick an ambiguous file -- the consequences of choosing
   wrong are harder to reverse.
4. **Missing taskfile support** -- Projects using `taskfile.yaml` as their
   solution filename had to always specify `-f`.

## Design

### Unified Resolution Chain

All commands pick the solution source with `Router.Select()` from
`pkg/solution/load`, which implements this chain:

1. **Explicit flag** -- If `-f` is provided, use it directly (no discovery).
2. **Unambiguous positional argument** -- If the first positional arg is a URL,
   registry reference, or versioned name (`app@1.2.3`), or -- under
   `ArgsAreNamesOrCatalog` when `--catalog` or `--version` is explicitly passed
   -- a bare name, use it. Malformed reference syntax (`my-app@`, `oci://`,
   unsupported schemes) fails immediately with `source.ErrInvalidRef`.
3. **Auto-discovery** -- Search configured folders and file names in priority
   order, returning all matches.
4. **Catalog fallback** -- With `ArgsAreNamesOrCatalog`, a valid catalog bare
   name (`catalog.IsValidName`) in the first positional argument is used as a
   catalog reference when nothing is discovered. CamelCase or underscore
   resolver names (`wifToken`, `git_version`) are not valid catalog names and
   surface `ErrNoSolutionFound` directly.

~~~go
router := load.NewRouterFromContext(ctx, lgr,
    load.CLIRouterOptions(stdin, noCache, settings.DiscoveryModeResolver)...)
sel, err := router.Select(ctx, file, args, load.ArgsAreNamesOrCatalog)
if err != nil {
    return err
}
ms, err := router.SelectionLoader(sel).Load(ctx, sel.Source)
~~~

`SelectionLoader` reuses the matches found by `Select`, so discovery runs once.

### Discovery Risk Levels

The `DiscoveryRisk` type (set with `load.WithDiscoveryRisk`, or passed to
`Selection.DiscoveredPath`) controls how multi-match ambiguity is handled:

| Risk Level | Behavior | Commands |
|------------|----------|----------|
| `DiscoveryRiskLow` | Use first match, emit warning about others to stderr | `run`, `validate`, `test`, `render`, `plugins install`, `lock update` |
| `DiscoveryRiskHigh` | Return `load.ErrAmbiguousSolution` listing all matches, require `-f` | `package solution`, `validate --fix`, `refactor rename` |

This ensures read-only or easily-reversible commands remain convenient while
destructive operations require explicit intent.

### File Name Search Order

The search combines folder prefixes with file names in this order:

**Folder prefixes** (checked in order):
1. `scafctl/` -- conventional project subfolder
2. `.scafctl/` -- hidden project subfolder
3. *(current directory)* -- root

**File names** (checked in order per folder):
1. `solution.yaml`
2. `solution.yml`
3. `scafctl.yaml`
4. `scafctl.yml`
5. `solution.json`
6. `scafctl.json`
7. `taskfile.yaml`
8. `taskfile.yml`

This produces 24 candidate paths checked in priority order (3 folders x 8 names).
Additional bare solution file names configured via `discovery.additionalFileNames`
in `config.yaml` (or `RootOptions.SolutionDiscoveryFileNames` for embedders) are
appended without duplicates after these 8 built-in names per folder so standard
names such as `solution.yaml` continue to take priority.

Action file names (`actions.yaml`, `actions.yml`, `discovery.actionFiles`, or
embedder-configured `ActionDiscoveryFileNames`) are not included in the default
solution candidate list:

- **`DiscoveryModeSolution`** (the zero-value default; used by `run solution`
  and `package solution`) -- Searches only the 24 solution/taskfile candidate
  paths (plus any configured `additionalFileNames`). Sets `AlternatePath` to the
  highest-priority valid action file across all discovery folders when one
  exists.
- **`DiscoveryModeAction`** (`run action`, `run resolver --action`,
  `validate resolver --action`, `get schema --action`) -- Searches action files
  first across all folders, with solution files as fallback (taskfiles
  excluded). With `WithWalkParents(true)` (used by `run action`,
  `run resolver --action`, `validate resolver --action`, and
  `get schema --action` when `--cwd` is not set), walks parent directories up
  to the `.git` boundary looking for action files.
- **`DiscoveryModeResolver`** -- Searches the solution/taskfile candidate paths
  first across all folders; only when zero solution files exist in that
  directory does it fall back to searching action files across the 3 folders.
  When both a solution file and an action file exist, only the solution file is
  returned as a match and `AlternatePath` records the action file, so coexisting
  `solution.yaml` and `actions.yaml` files never trigger `ErrAmbiguousSolution`
  or multi-match warnings.
  - **With parent walk (`WithWalkParents(true)` when `--cwd` is not set)**:
    `validate`, `test`, `render`, `plugins install`, and `get schema` search
    the current directory first and, if neither file is found, walk parent
    directories up to the `.git` boundary (stopping at the first ancestor with
    either a solution file or an action file and recording `ProjectRoot`).
  - **Current directory only**: `validate --fix`, `lock update`, `refactor
    rename`, `get solution .`, `doctor`, `run resolver`, and `validate
    resolver`.

### Action File and Taskfile Content Check

`actions.yaml`/`actions.yml` (including custom `discovery.actionFiles`) and
`taskfile.yaml`/`taskfile.yml` are shared with other tools (go-task, Ansible,
Argo, Drone), so auto-discovery (and directory/glob expansion for action and
taskfile names in `validate -f <dir|glob>`) parses each candidate into a
`yaml.Node` and applies these rules in order:

1. Keep the file if its YAML is broken (so syntax errors surface); skip it if it
   is empty or its root is not a mapping (e.g., a YAML list).
2. Keep it if `apiVersion` starts with `scafctl.io/` or `scafctl/`, or `kind` is
   `Solution` in any casing.
3. Skip it if it has any other `apiVersion`.
4. If only `kind` is set, keep it when `compose`, `spec.workflow`, or
   `spec.resolvers` is present.
5. If neither `apiVersion` nor `kind` is set, keep it when a `spec` or `compose`
   key is present (even if empty).

These rules are never applied to `solution.yaml`, `<binary>.yaml`, or
`additionalFileNames` so mistyped headers on solution files are always reported,
and an explicit `-f <file>` target is always used without content filtering.
When nothing else is discovered (or when `run action` cannot find a named action
after skipping an action file), the error names the skipped file; otherwise
skips are logged under `--verbose`.

### Discover vs Load

| Method | Behavior |
|--------|----------|
| `DiscoverLoader.Discover()` | Returns all matches in priority order, or `ErrNoSolutionFound` |
| `DiscoverLoader.Load()` | Discovers and loads one match, applying the risk level |

Candidate paths are resolved against the context working directory (`--cwd`).

### MCP Server Integration

The MCP server's `discoverSolutionFiles()` calls `findSolutionFiles()`, which
runs `DiscoverLoader.Discover()` in the working directory and in each MCP client
workspace root and deduplicates the results. This reports all discoverable
solutions to AI clients, enabling them to present the full set of available
solutions in a workspace.

## Behavior Examples

Verbose discovery diagnostics (`Using ...` and multi-match details) are emitted
via `writer.Verbosef` when `--verbose` is enabled. Authoring commands using
`DiscoveryModeResolver` also emit concise stderr notices via
`load.ReportDiscoveryNotice` (suppressed by `--quiet`) whenever auto-discovery
falls back to an action file or parent directory (`Using <path>`) or chooses a
solution file alongside a coexisting action file
(`Also found <alt>; use -f <alt> to target it.`).

### Single match (common case)

~~~
$ scafctl validate --verbose
Using solution.yaml
...
~~~

### Action file fallback or subdirectory walk

~~~
$ scafctl validate
Using actions.yaml
...

$ (cd pkg/sub && scafctl validate)
Using ../../actions.yaml
...
~~~

### Coexisting solution.yaml and actions.yaml

~~~
$ scafctl validate
Also found actions.yaml; use -f actions.yaml to target it.
...
~~~

### Multiple solution matches, low-risk command

~~~
$ scafctl validate --verbose
Using solution.yaml
WARNING: Multiple solution files found (also: taskfile.yaml); using first match
...
~~~

### Multiple matches, high-risk command

~~~
$ scafctl package solution
Error: multiple solution files found: solution.yaml, taskfile.yaml; use -f/--file to specify which one
~~~

## API

~~~go
package load

type DiscoveryRisk int

const (
    DiscoveryRiskLow  DiscoveryRisk = iota  // warn on ambiguity
    DiscoveryRiskHigh                       // error on ambiguity
)

type Discovery struct {
    Path          string
    IsActionFile  bool
    AlternatePath string
    ProjectRoot   string
    SkippedPaths  []string
}

func NewDiscoverLoader(files *FileLoader, binaryName string, opts ...DiscoverOption) *DiscoverLoader
func WithDiscoveryMode(mode settings.DiscoveryMode) DiscoverOption
func WithCustomActionFiles(names []string) DiscoverOption
func WithAdditionalSolutionFiles(names []string) DiscoverOption
func WithDiscoveryRisk(risk DiscoveryRisk) DiscoverOption
func WithWalkParents(walk bool) DiscoverOption
func DiscoveryOptionsFromContext(ctx context.Context) []DiscoverOption
func DiscoverFirst(ctx context.Context, risk DiscoveryRisk, opts ...DiscoverOption) (Discovery, error)
func DiscoverPath(ctx context.Context, risk DiscoveryRisk, opts ...DiscoverOption) (string, error)
func HasExplicitWorkingDirectory(ctx context.Context) bool
func HasSkippedFiles(err error) bool
func FormatSkippedFiles(baseDir string, skipped []string, binaryName string) string
func ReportDiscoveryNotice(ctx context.Context, d *Discovery)

func (l *DiscoverLoader) Discover(ctx context.Context) ([]Discovery, error)
func (l *DiscoverLoader) Load(ctx context.Context, c source.Classification) (*MaterializedSolution, error)

func (r *Router) Select(ctx context.Context, explicit string, args []string, policy ArgPolicy, opts ...source.Option) (Selection, error)
func (r *Router) SelectionLoader(s Selection) Loader
func (s Selection) DiscoveredPath(risk DiscoveryRisk) (string, error)
func (s Selection) DiscoveredProjectRoot() string
func (s Selection) SkippedPaths() []string
~~~

## Testing

- Unit tests in `pkg/solution/sniff_test.go`, `pkg/solution/load/discover_test.go`,
  and `pkg/solution/load/router_test.go` cover the content-sniffing rules,
  resolution chain, parent-directory walking, risk levels, and edge cases.
- Integration tests in `tests/integration/cli_test.go`,
  `tests/integration/cli_action_discovery_test.go`, and
  `tests/integration/cli_actions_discovery_test.go` verify end-to-end discovery
  across solution files, `actions.yaml`, `taskfile.yaml`, parent-directory
  walks, and skipped foreign files.
