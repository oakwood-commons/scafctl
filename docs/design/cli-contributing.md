---
title: "CLI Contributing"
weight: 12
---

# CLI Implementation Guide

This document describes how to implement CLI commands in scafctl. It provides patterns, code examples, and best practices based on the existing codebase. For the concise authoring checklist and conventions, see `.github/skills/cli-authoring/SKILL.md`; for the full command grammar specification, see [`docs/design/cli-command-grammar.md`](cli-command-grammar.md).

---

## Table of Contents

1. [Architecture Overview](#architecture-overview)
2. [Package Structure](#package-structure)
3. [Creating a New Command](#creating-a-new-command)
4. [Command Components](#command-components)
5. [Terminal Output](#terminal-output)
6. [Data Output with kvx](#data-output-with-kvx)
7. [Flags and Parameters](#flags-and-parameters)
8. [Context Management](#context-management)
9. [Testing Commands](#testing-commands)
10. [Common Patterns](#common-patterns)
11. [Checklist](#checklist)
12. [Global Flags](#global-flags)

---

## Architecture Overview

The scafctl CLI follows a `<verb> <noun> [target] [flags]` command grammar (see [`docs/design/cli-command-grammar.md`](cli-command-grammar.md)):

```text
scafctl <verb> <kind> [name[@version]] [flags]
```

The CLI is built using [Cobra](https://github.com/spf13/cobra) and organized into six command groups plus additional utility commands:

~~~text
root (scafctl)
|-- Core Commands:
|   |-- new solution                          # Scaffold a new solution
|   |-- refactor rename {action|call|function|resolver}
|   |-- render [solution]                     # Dry-run render, graph, or snapshot
|   |-- run {solution|action|resolver|provider}
|   |-- test [functional|init|list]           # Run or scaffold functional tests
|   `-- validate [solution|resolver|schema|rules]  # (hidden deprecated shim: lint)
|-- Inspection Commands:
|   |-- diff {solution|bundle|snapshot}       # Compare solutions, bundles, or snapshots
|   |-- eval {cel|template|validate|refs}     # Evaluate or validate expressions
|   |-- explain <kind>                        # Explain solution/spec kinds or concepts
|   |-- explore [command...]                  # Browse CLI command hierarchy
|   `-- get {solution|provider|auth-handler|command|example|openapi|schema|snapshot|cel function|template function}
|-- Packaging & Distribution Commands:
|   |-- catalog {attach|delete|index|inspect|list|load|login|logout|prune|pull|push|remote|save|search|tags}
|   |-- extract bundle                        # Extract bundle contents
|   |-- lock update                           # Update lockfile dependencies (hidden shim: vendor)
|   `-- package {solution|plugin}             # Package artifacts ('build' alias retained)
|-- Configuration & Security Commands:
|   |-- auth {alias|diagnose|login|logout|migrate|oauth2|profile|status|switch|token}
|   |-- cache {clear|info}                    # Manage local caches
|   |-- config {get|init|paths|reset|schema|set|unset|validate|view}
|   |-- credential-helper {erase|get|install|list|store|uninstall}  # Root-only protocol
|   |-- git-credential {erase|get|install|store|uninstall}            # Root-only protocol
|   |-- kube {list|login|logout|status}       # Manage Kubernetes contexts/auth
|   |-- secrets {delete|exists|export|get|import|list|rotate|set}
|   `-- state {clear|delete|fingerprints|get|list|set|show}
|-- Plugin Commands:
|   |-- mcp {init|list|serve}                 # Manage and run MCP server
|   `-- plugins {install|list|prune|remove|search|update}
|-- Server Commands:
|   |-- lsp [document-selectors]              # Start language server
|   `-- serve                                 # Start HTTP API server
`-- Additional Commands:
    |-- completion {bash|fish|powershell|zsh} # Shell completion scripts
    |-- doctor                                # Environment diagnostics ('diagnose' alias)
    |-- options                               # List global flags
    |-- update                                # Self-update binary ('upgrade' alias)
    `-- version                               # Print version information
~~~

> **Note**: Singular and plural forms are supported for listing where applicable (e.g., `get solution` and `get solutions`, `get provider` and `get providers`).

---

## Package Structure

Shared CLI helpers live under `pkg/cmd/cmdutil/` and `pkg/cmd/flags/`, and commands live under `pkg/cmd/scafctl/`:

~~~text
pkg/cmd/
|-- cmdutil/                         # Shared Cobra, kvx, and solution-target helpers
|   |-- cmdutil.go                   # MakeHelpOnlyGroup
|   |-- kvx.go                       # ReplaceBinaryName, kvx rendering helpers
|   |-- solution_target.go           # Solution target resolution helpers
|   `-- verifyrender.go              # Render verification helpers
|-- flags/                           # Shared flag helpers
|   |-- args.go                      # Positional argument helpers
|   |-- catalog.go                   # Catalog flag helpers
|   `-- output.go                    # KvxOutputFlags and AddKvxOutput* helpers
`-- scafctl/
    |-- root.go                      # Root(opts *RootOptions) and global flags
    |-- execute.go                   # Top-level Execute entrypoint
    |-- defaults.go                  # Default RootOptions values
    |-- root_test.go                 # Root command unit tests
    |-- root_contract_test.go        # Reserved shorthands, output standardization, group contracts
    |-- root_shorthand_test.go       # No shorthand collisions, -D vs -d contract
    |-- root_binaryname_test.go      # BinaryName embedder propagation tests
    |-- root_embed_test.go           # Embedder RootOptions integration tests
    |-- root_authpage_test.go
    |-- root_coverage_test.go
    |-- root_secret_scope_test.go
    |-- root_update_test.go
    |-- embedder_credentials_test.go
    |-- aliassave/                   # Shared save/alias helpers
    |-- auth/                        # 'auth' command group
    |-- cache/                       # 'cache' command group
    |-- catalog/                     # 'catalog' command group
    |-- config/                      # 'config' command group
    |-- credentialhelper/            # 'credential-helper' command group
    |-- diff/                        # 'diff' command group
    |-- doctor/                      # 'doctor' command
    |-- eval/                        # 'eval' command group
    |-- explain/                     # 'explain' command
    |-- extract/                     # 'extract' command group
    |-- get/                         # 'get' command group
    |-- gitcredential/               # 'git-credential' command group
    |-- kube/                        # 'kube' command group
    |-- lint/                        # Hidden deprecated 'lint' shim (forwards to validate)
    |-- lsp/                         # 'lsp' command
    |-- mcp/                         # 'mcp' command group
    |-- new/                         # 'new' command group
    |-- options/                     # 'options' command
    |-- packagecmd/                  # 'package' command group ('build' alias)
    |-- plugins/                     # 'plugins' command group
    |-- refactor/                    # 'refactor' command group
    |-- render/                      # 'render' command group
    |-- run/                         # 'run' command group
    |-- secrets/                     # 'secrets' command group
    |-- serve/                       # 'serve' command
    |-- state/                       # 'state' command group
    |-- test/                        # 'test' command group
    |-- update/                      # 'update' command
    |-- validate/                    # 'validate' command group
    |-- vendor/                      # 'lock' command group (+ hidden 'vendor' shim)
    `-- version/                     # 'version' command
~~~

### Naming Conventions

| File | Purpose |
|------|---------|
| `<verb>.go` | Parent command (e.g., `run.go`, `get.go`) |
| `<kind>.go` | Subcommand implementation (e.g., `solution.go`) |
| `<kind>_test.go` | Unit tests for the subcommand |
| `common.go` | Shared code within a verb package |
| `params.go` | Parameter/flag parsing logic |

---

## Creating a New Command

### Step 1: Create the Command Package

For a new verb `foo`:

~~~go
// pkg/cmd/scafctl/foo/foo.go
package foo

import (
    "fmt"

    "github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
    "github.com/oakwood-commons/scafctl/pkg/settings"
    "github.com/oakwood-commons/scafctl/pkg/terminal"
    "github.com/spf13/cobra"
)

// CommandFoo creates the 'foo' command.
func CommandFoo(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
    binName := settings.CliBinaryName
    if cliParams != nil && cliParams.BinaryName != "" {
        binName = cliParams.BinaryName
    }

    cCmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
        Use:     "foo",
        Aliases: []string{"f"},
        Short:   fmt.Sprintf("Does foo things with %s", binName),
        Long: `Longer description of what foo does.

SUBCOMMANDS:
  bar    Do bar things`,
        SilenceUsage: true,
    })

    // Add subcommands
    cCmd.AddCommand(CommandBar(cliParams, ioStreams, fmt.Sprintf("%s/%s", path, cCmd.Use)))

    return cCmd
}
~~~

### Step 2: Create the Subcommand

~~~go
// pkg/cmd/scafctl/foo/bar.go
package foo

import (
    "context"

    "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
    "github.com/oakwood-commons/scafctl/pkg/logger"
    "github.com/oakwood-commons/scafctl/pkg/settings"
    "github.com/oakwood-commons/scafctl/pkg/terminal"
    "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
    "github.com/oakwood-commons/scafctl/pkg/terminal/output"
    "github.com/oakwood-commons/scafctl/pkg/terminal/writer"
    "github.com/spf13/cobra"
)

// BarOptions holds configuration for the bar command.
type BarOptions struct {
    IOStreams  *terminal.IOStreams
    CliParams  *settings.Run
    BinaryName string

    // Command-specific flags
    File    string
    Verbose bool

    // kvx output flags (for data-returning commands)
    flags.KvxOutputFlags
}

// CommandBar creates the 'foo bar' subcommand.
func CommandBar(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
    options := &BarOptions{}
    binName := settings.CliBinaryName
    if cliParams != nil && cliParams.BinaryName != "" {
        binName = cliParams.BinaryName
    }

    // Keep construction-time help examples free of hardcoded command prefixes so
    // they stay accurate both for renamed roots and mounted subtrees (where
    // CommandPrefix is resolved after parent.AddCommand). In RunE hints, use
    // settings.InvocationPrefixFromContext(ctx) or cCmd.CommandPath().
    cCmd := &cobra.Command{
        Use:     "bar",
        Aliases: []string{"b"},
        Short:   "Do bar things",
        Long: `Detailed description of the bar command.

Examples (relative to Usage above):
  # Basic usage
  -f config.yaml

  # With verbose output
  -f config.yaml --verbose`,
        RunE: func(cCmd *cobra.Command, args []string) error {
            ctx := settings.IntoContext(cCmd.Context(), cliParams)

            // Get logger from parent context
            lgr := logger.FromContext(cCmd.Context())
            if lgr != nil {
                ctx = logger.WithLogger(ctx, lgr)
            }

            // Get or create writer
            w := writer.FromContext(cCmd.Context())
            if w == nil {
                w = writer.New(ioStreams, cliParams)
            }
            ctx = writer.WithWriter(ctx, w)

            // Attach streams and params
            options.IOStreams = ioStreams
            options.CliParams = cliParams
            options.BinaryName = binName

            // Validate arguments if needed
            if err := output.ValidateCommands(args); err != nil {
                w.WriteError(err)
                return err
            }

            return options.Run(ctx)
        },
        SilenceUsage: true,
    }

    // Add flags
    cCmd.Flags().StringVarP(&options.File, "file", "f", "", "Path to config file")
    cCmd.Flags().BoolVar(&options.Verbose, "verbose", false, "Enable verbose output")

    // Add kvx output flags (-o, -i, -e, -w)
    flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)

    return cCmd
}

// Run executes the bar command.
func (o *BarOptions) Run(ctx context.Context) error {
    lgr := logger.FromContext(ctx)
    lgr.V(1).Info("running bar command", "file", o.File, "verbose", o.Verbose)

    // Your command logic here...
    results := map[string]any{
        "status": "success",
        "file":   o.File,
    }

    return o.writeOutput(ctx, results)
}

// writeOutput writes results using kvx infrastructure.
func (o *BarOptions) writeOutput(ctx context.Context, data any) error {
    kvxOpts := flags.ToKvxOutputOptions(
        &o.KvxOutputFlags,
        kvx.WithIOStreams(o.IOStreams),
        kvx.WithOutputContext(ctx),
        kvx.WithOutputNoColor(o.CliParams.NoColor),
        kvx.WithOutputAppName(o.BinaryName+" foo bar"),
    )

    return kvxOpts.Write(data)
}
~~~

### Step 3: Register with Root Command

```go
// pkg/cmd/scafctl/root.go

import (
    // ... existing imports
    "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/foo"
)

func Root(opts *RootOptions) (*cobra.Command, func()) {
    // ... existing setup

    addSubcommand(groupCore, foo.CommandFoo(cliParams, ioStreams, binaryName))

    return cCmd, cleanup
}
```

---

## Command Components

### Options Struct

Every command should have an options struct that holds:

1. **IOStreams** and **CliParams** - Required for output handling
2. **Command-specific flags** - With JSON/YAML tags and doc annotations
3. **KvxOutputFlags** (optional) - For commands returning structured data

```go
type CommandOptions struct {
    IOStreams  *terminal.IOStreams
    CliParams  *settings.Run
    
    // Flags with proper tags (see Struct Tags section below)
    File       string   `json:"file,omitempty" yaml:"file,omitempty" doc:"Path to file" example:"/path/to/file" maxLength:"4096"`
    Timeout    time.Duration `json:"timeout,omitempty" yaml:"timeout,omitempty" doc:"Operation timeout" example:"30s"`
    Items      []string `json:"items,omitempty" yaml:"items,omitempty" doc:"List of items" maxItems:"100"`
    
    // For data-returning commands
    flags.KvxOutputFlags
    
    // For testing dependency injection
    getter SomeInterface
}
```

### Struct Tags

Always add JSON/YAML tags and [Huma validation tags](https://huma.rocks/features/request-validation/#validation-tags):

| Field Type | Required Tags |
|------------|---------------|
| All fields | `doc` |
| Strings | `maxLength`, `example`, `pattern` (optional), `patternDescription` (optional) |
| Integers | `maximum`, `example` |
| Arrays | `maxItems` (no `example`) |
| Objects/maps | No `example` tag |

### Run Method

The `Run` method contains the main command logic:

```go
func (o *CommandOptions) Run(ctx context.Context) error {
    lgr := logger.FromContext(ctx)
    lgr.V(1).Info("starting command", "file", o.File)

    // 1. Load/validate input
    data, err := o.loadData(ctx)
    if err != nil {
        return fmt.Errorf("failed to load data: %w", err)
    }

    // 2. Execute main logic
    result, err := o.process(ctx, data)
    if err != nil {
        return fmt.Errorf("processing failed: %w", err)
    }

    // 3. Write output
    return o.writeOutput(ctx, result)
}
```

---

## Terminal Output

### Using Writer

The `writer` package provides centralized terminal output. **Never use `fmt.Fprintf` directly**.

```go
import "github.com/oakwood-commons/scafctl/pkg/terminal/writer"

func (o *Options) Run(ctx context.Context) error {
    w := writer.FromContext(ctx)
    if w == nil {
        return fmt.Errorf("writer not initialized in context")
    }
    
    // Success message (respects --quiet and --no-color)
    w.Success("Operation completed")
    w.Successf("Created %d items", count)
    
    // Warning message (respects --quiet and --no-color)
    w.Warning("This is deprecated")
    w.Warningf("File %s not found, using default", path)
    
    // Error message (always shown on stderr; WriteError and error-wrapping Errorf
    // also run wrapper deduplication and append Hint: sublines unless --quiet)
    w.Error("Something went wrong")
    w.Errorf("Failed to open %s: %v", path, err)
    w.WriteError(err)
    w.Hintf("run '%s doctor' to inspect configuration", bin)
    
    // Info message (respects --quiet and --no-color)
    w.Info("Processing started")
    w.Infof("Found %d files", count)
    
    // Debug message (respects --quiet and log level)
    w.Debug("Internal state")
    w.Debugf("Value: %v", value)
    
    // Plain output (respects --quiet only)
    w.Plainln("Raw output line")
    w.Plainlnf("Count: %d", n)
    
    // Error with exit
    w.ErrorWithExit("Fatal error")          // exits with code 1
    w.WriteErrorWithExit(err)               // formats err + hints, exits with code 1
    w.ErrorWithCode(2, "Validation failed") // exits with specified code
    w.WriteErrorWithCode(2, err)            // formats err + hints, exits with specified code
    
    return nil
}
```

### Writer Methods

| Method | Respects `--quiet` | Respects `--no-color` | Output Stream |
|--------|-------------------|----------------------|---------------|
| `Success` / `Successf` | yes | yes | stdout (`stderr` when structured `-o` / `WithHumanToStderr`) |
| `Info` / `Infof` | yes | yes | stdout (`stderr` when structured `-o` / `WithHumanToStderr`) |
| `Subline` / `Sublinef` | yes | yes | stdout (`stderr` when structured `-o` / `WithHumanToStderr`) |
| `Step` / `Stepf` | yes | yes | stderr |
| `TransientStep` | yes | yes | stderr (TTY; falls back to `Verbose` otherwise) |
| `Warning` / `Warningf` | yes | yes | stderr |
| `Error` / `Errorf` | no (`Hint:` yes) | yes | stderr |
| `WriteError` / `WriteErrorWithExit` / `WriteErrorWithCode` | no (`Hint:` yes) | yes | stderr |
| `Hint` / `Hintf` | yes | yes | stderr |
| `Verbose` / `Verbosef` | yes | yes | stderr (when `--verbose`) |
| `Debug` / `Debugf` | yes | yes | stdout (`stderr` when structured `-o` / `WithHumanToStderr`) |
| `Plain` / `Plainln` | yes | no | stdout (`stderr` when `WithHumanToStderr`) |

### Creating Writer in Tests

```go
func TestCommand(t *testing.T) {
    streams, outBuf, errBuf := terminal.NewTestIOStreams()
    cliParams := settings.NewCliParams()
    
    // Create writer with test exit function
    var exitCode int
    w := writer.New(streams, cliParams, writer.WithExitFunc(func(code int) {
        exitCode = code
    }))
    
    ctx := writer.WithWriter(context.Background(), w)
    
    // Run command...
    
    // Verify output
    assert.Contains(t, outBuf.String(), "expected output")
    assert.Equal(t, 1, exitCode)
}
```

---

## Data Output with kvx

For commands that return structured data, use the **kvx** package for flexible output:

### Adding kvx Flags

```go
import "github.com/oakwood-commons/scafctl/pkg/cmd/flags"

type Options struct {
    // ... other fields
    BinaryName string
    flags.KvxOutputFlags // Embeds Output, Interactive, Expression, Where
}

func CommandFoo(...) *cobra.Command {
    options := &Options{}

    cCmd := &cobra.Command{...}

    // Add -o/--output, -i/--interactive, -e/--expression, -w/--where flags
    flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)

    return cCmd
}
```

For scalar or single-object commands that only need `-o/--output` (without `-i`, `-e`, or `-w`), use `flags.AddKvxOutputFormatFlagToStruct` or `flags.AddKvxOutputFormatFlagToStructWithFormats`.

### Writing kvx Output

```go
import (
    "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
    "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
)

func (o *Options) writeOutput(ctx context.Context, data any) error {
    kvxOpts := flags.ToKvxOutputOptions(
        &o.KvxOutputFlags,
        kvx.WithIOStreams(o.IOStreams),
        kvx.WithOutputContext(ctx),
        kvx.WithOutputNoColor(o.CliParams.NoColor),
        kvx.WithOutputAppName(o.BinaryName+" foo bar"),
        kvx.WithOutputHelp("Results", []string{
            "Navigate: up/down arrows",
            "Search: /",
            "Quit: q",
        }),
    )

    return kvxOpts.Write(data)
}
```

### Output Formats

| Format | Flag | Description |
|--------|------|-------------|
| `auto` | `-o auto` | Automatic format selection (default: table/card on terminals, plain text when piped) |
| `table` | `-o table` | Table view |
| `json` | `-o json` | JSON output for piping |
| `yaml` | `-o yaml` | YAML output for piping |
| `quiet` | `-o quiet` | No output, exit code only |

### Interactive Mode

Enable with `-i` or `--interactive`:

```bash
scafctl run solution -f config.yaml -i
```

### Display Schemas for Array Output

`kvx.OutputOptions` has **two distinct schema slots**, and they do different things:

| Option | Slot | Effect |
|--------|------|--------|
| `kvx.WithOutputSchemaJSON` | column-hint schema | Tunes the **table** view only (column titles, widths). |
| `kvx.WithOutputDisplaySchemaJSON` | display schema | Drives the **interactive TUI** (`-i`): a card list plus a sectioned detail pane. |

**Rule of thumb:** a command that emits an **array of objects** should attach a
**display schema** by default so `-i` renders a rich card/detail view instead of
falling back to a plain KEY/VALUE table. A command that emits a **single object**
or a scalar (for example `auth token`) does not need one -- a KEY/VALUE table
renders fine, and the author may add a schema only if they want to.

Prefer a `go:embed`-ed `<cmd>_schema.json` file. The schema is a JSON Schema whose
root `type` is `array`, decorated with `x-kvx-*` vendor extensions:

- `x-kvx-icon`, `x-kvx-collectionTitle` -- collection-level chrome.
- `x-kvx-list` -- card rendering (`titleField`, `subtitleField`, `badgeFields`,
  `splitPreview: "auto"` for wide-terminal master-detail previews at >= 110 cols).
- `x-kvx-detail` -- detail pane (`titleField`, `hiddenFields`, `sections[]` with a
  per-section `layout` of `inline`, `paragraph`, `tags`, `table`, or `code` for
  wrapped YAML/snippet blocks). Also powers non-interactive single-object cards
  via `kvx.RenderCard` (`tui.FormatCard`) and `kvx.ShouldDisableColor`.
- `items` -- a standard JSON Schema object describing each element; properties may
  declare `x-kvx-format` (`status`, `duration`, `relative-time`, `bytes`) for
  theme-aware semantic cell styling.

Commands whose interactive payloads contain JWTs or embedded JSON/YAML strings
(for example `auth token -i` and `run resolver -i`) can attach
`kvx.WithOutputAutoDecode(kvx.AutoDecodeLazy)` so navigating into those scalars
decodes them on demand.

The canonical example is `get provider`:

```go
//go:embed provider_schema.json
var providerSchemaJSON []byte

func (o *Options) writeOutput(ctx context.Context, data any) error {
    kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
        kvx.WithOutputContext(ctx),
        kvx.WithOutputAppName(o.BinaryName+" get provider"),
        kvx.WithOutputDisplaySchemaJSON(providerSchemaJSON), // interactive card/detail
        kvx.WithIOStreams(o.IOStreams),
    )
    return kvxOpts.Write(data)
}
```

See `pkg/cmd/scafctl/get/provider/provider.go` and its `provider_schema.json` for
the full schema. You can attach **both** slots -- a column-hint schema for the table
and a display schema for `-i` -- when you want to tune both views.

### CEL Filtering

Use `-e` or `--expression` to filter/transform output:

```bash
# Select specific field
scafctl run solution -f config.yaml -e '_.database'

# Filter array
scafctl run solution -f config.yaml -e '_.items.filter(x, x.enabled)'

# Compute values
scafctl run solution -f config.yaml -e 'size(_.results)'
```

---

## Flags and Parameters

### Flag Naming Conventions

Keep flag names and single-letter shorthands consistent across every command. Eight single-letter shorthands are globally reserved across the entire command tree (enforced by `pkg/cmd/scafctl/root_contract_test.go` and `pkg/cmd/scafctl/root_shorthand_test.go`):

| Flag | Shorthand | Purpose |
|------|-----------|---------|
| `--file` | `-f` | Input file path (solution file, data context file, secret file, or state file) -- reserved globally |
| `--output` | `-o` | Output **format** (`auto`, `table`, `json`, `yaml`, `quiet`, etc.) -- reserved globally; never a file path |
| `--interactive` | `-i` | Launch interactive kvx TUI mode -- reserved globally |
| `--expression` | `-e` | CEL expression to filter/transform output -- reserved globally |
| `--where` | `-w` | Per-item CEL boolean filter for list data -- reserved globally |
| `--catalog` | `-c` | Target or source catalog name/URL -- reserved globally |
| `--kind` | `-k` | Resource or artifact kind -- reserved globally |
| `--yes` | `-y` | Skip interactive confirmation prompts (`--quiet` never auto-confirms) -- reserved globally |
| `--output-file` | *(none)* | Destination file path when writing command output to disk |
| `--force` / `--force-refresh` | *(none)* | Override safety locks or overwrite existing targets -- always long-only (never `-f`) |
| `--description` / `--data` | `-d` | Command-local description (`new solution`) or inline data context (`eval`) |
| `--debug` | `-D` | Global debug logging shorthand on the root command (leaves `-d` free for subcommands) |

### Standard Flags

```go
// String flag
cCmd.Flags().StringVarP(&options.File, "file", "f", "", "Path to file")

// Bool flag
cCmd.Flags().BoolVar(&options.Verbose, "verbose", false, "Enable verbose")

// Duration flag
cCmd.Flags().DurationVar(&options.Timeout, "timeout", 30*time.Second, "Timeout")

// String slice (repeatable)
cCmd.Flags().StringArrayVarP(&options.Params, "param", "p", nil, "Parameters")

// Int flag
cCmd.Flags().Int64Var(&options.MaxSize, "max-size", 1024*1024, "Max size in bytes")
```

### Key-Value Flags

For `key=value` parameters, use the flags package:

```go
import "github.com/oakwood-commons/scafctl/pkg/flags"

// In command setup
cCmd.Flags().StringArrayVarP(&options.Params, "param", "p", nil, 
    "Parameters (key=value or @file.yaml)")

// In Run method
params, err := flags.ParseKeyValueCSV(options.Params)
if err != nil {
    return fmt.Errorf("invalid parameters: %w", err)
}
```

Supported formats:
- `key=value` - Simple key-value
- `key=val1,key=val2` - Multiple values (becomes array)
- `@file.yaml` - Load from file
- `@-` - Read parameters from stdin (YAML or JSON)
- `"key=value with spaces"` - Quoted values

### Validating Input Keys Against a Schema

When a command accepts dynamic `key=value` inputs and has a known set of valid keys
(e.g. from a provider's JSON Schema or a solution's parameter resolvers), use
`flags.ValidateInputKeys` for early detection of typos:

```go
import "github.com/oakwood-commons/scafctl/pkg/flags"

// After parsing inputs and looking up valid keys
validKeys := []string{"url", "method", "headers", "body", "timeout"}
if err := flags.ValidateInputKeys(inputs, validKeys, `provider "http"`); err != nil {
    // Error: provider "http" does not accept input "urll" — did you mean "url"?
    return err
}
```

This uses Levenshtein distance to suggest the closest valid key when a typo is detected.

### Hidden Flags

```go
cCmd.Flags().String("internal-flag", "", "For internal use")
if err := cCmd.Flags().MarkHidden("internal-flag"); err != nil {
    return nil
}
```

---

## Context Management

### Setting Up Context

```go
func RunE(cCmd *cobra.Command, args []string) error {
    // 1. Create base context with settings
    ctx := settings.IntoContext(context.Background(), cliParams)

    // 2. Attach logger from parent (or create new)
    lgr := logger.FromContext(cCmd.Context())
    if lgr != nil {
        ctx = logger.WithLogger(ctx, lgr)
    }

    // 3. Attach writer
    w := writer.FromContext(cCmd.Context())
    if w == nil {
        w = writer.New(ioStreams, cliParams)
    }
    ctx = writer.WithWriter(ctx, w)

    return options.Run(ctx)
}
```

### Accessing Context Values

```go
func (o *Options) Run(ctx context.Context) error {
    // Logger
    lgr := logger.FromContext(ctx)
    lgr.V(1).Info("message", "key", value)

    // Writer
    w := writer.FromContext(ctx)
    if w == nil {
        return fmt.Errorf("writer not initialized in context")
    }
    w.Success("Done")

    // Settings
    settings := settings.FromContext(ctx)
}
```

---

## Testing Commands

### Basic Command Test

```go
func TestCommandFoo(t *testing.T) {
    t.Parallel()

    streams, _, _ := terminal.NewTestIOStreams()
    cliParams := settings.NewCliParams()

    cmd := CommandFoo(cliParams, streams, "")

    // Verify command setup
    assert.Equal(t, "foo", cmd.Use)
    assert.NotEmpty(t, cmd.Short)

    // Verify flags
    flags := cmd.Flags()
    assert.NotNil(t, flags.Lookup("file"))
    assert.NotNil(t, flags.Lookup("output"))
}
```

### Testing Command Execution

```go
func TestFooOptions_Run(t *testing.T) {
    t.Parallel()

    // Create test streams
    var stdout, stderr bytes.Buffer
    streams := &terminal.IOStreams{
        In:           io.NopCloser(bytes.NewReader(nil)),
        Out:          &stdout,
        ErrOut:       &stderr,
        ColorEnabled: false,
    }

    // Create test context
    lgr := logger.Get(0)
    ctx := logger.WithLogger(context.Background(), lgr)
    
    cliParams := settings.NewCliParams()
    w := writer.New(streams, cliParams)
    ctx = writer.WithWriter(ctx, w)

    // Set up options with test dependencies
    options := &FooOptions{
        IOStreams: streams,
        CliParams: cliParams,
        File:      "/path/to/file",
        KvxOutputFlags: flags.KvxOutputFlags{
            Output: "json",
        },
        // Inject mock dependencies
        getter: &mockGetter{...},
    }

    // Run and verify
    err := options.Run(ctx)
    require.NoError(t, err)

    // Check output
    assert.Contains(t, stdout.String(), `"status":"success"`)
}
```

### Testing with Exit Capture

```go
func TestErrorWithExit(t *testing.T) {
    streams, _, errBuf := terminal.NewTestIOStreams()
    cliParams := settings.NewCliParams()

    var exitCode int
    w := writer.New(streams, cliParams, writer.WithExitFunc(func(code int) {
        exitCode = code
    }))

    w.ErrorWithExit("fatal error")

    assert.Equal(t, 1, exitCode)
    assert.Contains(t, errBuf.String(), "fatal error")
}
```

### Testing Flag Defaults

```go
func TestCommandFoo_FlagDefaults(t *testing.T) {
    t.Parallel()

    streams, _, _ := terminal.NewTestIOStreams()
    cliParams := settings.NewCliParams()

    cmd := CommandFoo(cliParams, streams, "")
    flags := cmd.Flags()

    file, err := flags.GetString("file")
    require.NoError(t, err)
    assert.Empty(t, file)

    timeout, err := flags.GetDuration("timeout")
    require.NoError(t, err)
    assert.Equal(t, 30*time.Second, timeout)

    output, err := flags.GetString("output")
    require.NoError(t, err)
    assert.Equal(t, "auto", output)
}
```

### Mock Dependency Injection

```go
// In options struct
type FooOptions struct {
    // ... flags
    
    // For testing
    loader load.Loader
}

// In Run method
func (o *FooOptions) Run(ctx context.Context) error {
    router := load.NewRouterFromContext(ctx, *logger.FromContext(ctx))
    sel, err := router.Select(ctx, o.File, o.Args, load.ArgsAreNames)
    if err != nil {
        return err
    }

    loader := o.loader
    if loader == nil {
        loader = router.SelectionLoader(sel)  // Production default
    }
    
    ms, err := loader.Load(ctx, sel.Source)
    // ...
}

// In tests
type fakeLoader struct {
    sol *solution.Solution
}

func (f fakeLoader) Load(context.Context, source.Classification) (*load.MaterializedSolution, error) {
    return &load.MaterializedSolution{Solution: f.sol}, nil
}

func TestWithMock(t *testing.T) {
    options := &FooOptions{
        loader: fakeLoader{sol: testSolution},
    }
    // ...
}
```

---

## Common Patterns

### Exit Codes

All commands use the centralized `pkg/exitcode` constants and `exitcode.WithCode(err, code)` (never magic numbers):

| Code | Constant | Meaning |
|------|----------|---------|
| `0` | `exitcode.Success` | Command completed successfully |
| `1` | `exitcode.GeneralError` | Runtime execution failure (resolver, provider, or state) |
| `2` | `exitcode.ValidationFailed` | Input, schema, lint, or resolver validation failure |
| `3` | `exitcode.InvalidInput` | Invalid CLI flags/args, malformed ref, undeclared provider, or bad lock/bundle |
| `4` | `exitcode.FileNotFound` | Solution, schema, state, or artifact file not found or unreadable |
| `5` | `exitcode.RenderFailed` | Template or solution rendering failure |
| `6` | `exitcode.ActionFailed` | Action or workflow execution failure |
| `7` | `exitcode.ConfigError` | Host configuration or policy error (unconfigured catalog, allowlist, signatures) |
| `8` | `exitcode.CatalogError` | Catalog or plugin acquisition failure (offline, auth rejected, digest/signature) |
| `9` | `exitcode.TimeoutError` | A deadline expired: a resolver, action, or plugin call took longer than allowed |
| `10` | `exitcode.PermissionDenied` | Filesystem or OS permission denied (`fs.ErrPermission`) |
| `11` | `exitcode.TestFailed` | One or more functional tests failed |
| `12` | `exitcode.PartialSuccess` | Workflow finished with `continueOnError` failures (`--detailed-exit-code` only) |
| `130` | `exitcode.Interrupted` | Execution interrupted by `SIGINT` or `SIGTERM` (`128 + SIGINT`) |

`exitcode.GetCode` reports `9` for a general (`1`) or action (`6`) failure whose cause is an expired deadline (`context.DeadlineExceeded` or a gRPC `DeadlineExceeded` status), whatever ran out of time -- a resolver, an action, a plugin call, or a network request a provider made -- so a script can tell "too slow" from "broke". Every other explicit code is kept, `context.Canceled` still exits `130`, and a real action failure still exits `6`. See [Plugin Failure Modes](./plugin-failure-modes.md).

Commands that select, load, or prepare a solution map setup failures through `prepare.ErrorExitCode(err)` so configuration (`7`), invalid input/declaration (`3`), catalog/plugin acquisition (`8`), permission (`10`), and missing-file (`4`) errors stay consistent across `run`, `render`, `lint`, `validate`, and `plugins install`:

~~~go
res, err := prepare.Solution(ctx, solOpts...)
if err != nil {
    w.WriteError(err)
    return exitcode.WithCode(err, prepare.ErrorExitCode(err))
}
~~~

`w.WriteError(err)` (and `w.Errorf("%v", err)` / `w.Errorf("context: %v", err)` when the trailing argument is an `error`) routes the full Go `%w` error chain through the CLI error presenter (`pkg/terminal/errfmt`, customizable via `RootOptions.ErrorFormatter`). For human `stderr` output it collapses duplicate `*fs.PathError` / `*os.LinkError` path suffixes and redundant pass-through wrappers, appends actionable `Hint:` sublines using the configured invocation prefix (`settings.InvocationPrefix`), suppresses `Hint:` under `--quiet`, and preserves the full wrapped chain when `--debug` is active.

### Shared RunE Factory

For consistent command setup across related subcommands:

```go
// common.go
type runCommandConfig struct {
    cliParams     *settings.Run
    ioStreams     *terminal.IOStreams
    runner        interface{ Run(context.Context) error }
    getOutputFn   func() string
    setIOStreamFn func(*terminal.IOStreams, *settings.Run)
}

func makeRunEFunc(cfg runCommandConfig) func(*cobra.Command, []string) error {
    return func(cCmd *cobra.Command, args []string) error {
        ctx := settings.IntoContext(context.Background(), cfg.cliParams)

        lgr := logger.FromContext(cCmd.Context())
        if lgr != nil {
            ctx = logger.WithLogger(ctx, lgr)
        }

        w := writer.FromContext(cCmd.Context())
        if w == nil {
            w = writer.New(cfg.ioStreams, cfg.cliParams)
        }
        ctx = writer.WithWriter(ctx, w)

        cfg.setIOStreamFn(cfg.ioStreams, cfg.cliParams)

        if err := output.ValidateCommands(args); err != nil {
            w.Error(err.Error())
            return err
        }

        return cfg.runner.Run(ctx)
    }
}
```

### Reading from File or Stdin

```go
func (o *Options) loadData(ctx context.Context) ([]byte, error) {
    // Handle stdin
    if o.File == "-" {
        data, err := io.ReadAll(o.IOStreams.In)
        if err != nil {
            return nil, fmt.Errorf("failed to read from stdin: %w", err)
        }
        return data, nil
    }

    // Handle file
    if o.File != "" {
        data, err := os.ReadFile(o.File)
        if err != nil {
            return nil, fmt.Errorf("failed to read file: %w", err)
        }
        return data, nil
    }

    // Auto-discovery
    return o.autoDiscover(ctx)
}
```

### Progress Reporting

For long-running operations, use `output.ResolveProgressMode` and `output.LiveRenderer`:

```go
mode, err := output.ResolveProgressMode(o.Progress, output.ProgressResolveOptions{
    IsTTY:            output.IsTerminalWriter(o.IOStreams.ErrOut),
    Quiet:            o.CliParams.IsQuiet,
    Interactive:      o.Interactive,
    StructuredOutput: o.isStructuredOutput(),
    Verbose:          o.Verbose,
})
if err != nil {
    return err
}
renderer := output.NewLiveRenderer(o.IOStreams.ErrOut,
    output.WithProgressMode(mode),
    output.WithNoColor(o.CliParams.NoColor),
    output.WithTotal(totalItems),
)
renderer.Start()
defer renderer.Stop()

renderer.Emit(output.ProgressEvent{Kind: output.ProgressEventItemStart, Name: itemName})
renderer.Emit(output.ProgressEvent{Kind: output.ProgressEventItemComplete, Name: itemName})
```

---

## Checklist

Before submitting a new command:

- [ ] Reviewed `.github/skills/cli-authoring/SKILL.md` and [`docs/design/cli-command-grammar.md`](cli-command-grammar.md)
- [ ] Parent command groups with no default action use `cmdutil.MakeHelpOnlyGroup`
- [ ] Options struct has proper JSON/YAML tags and Huma validation tags
- [ ] Command has `Use`, `Aliases`, `Short`, `Long`, and examples (using `cmdutil.ReplaceBinaryName` or `cliParams.BinaryName`)
- [ ] `SilenceUsage: true` is set
- [ ] Reserved shorthands (`-f`, `-o`, `-i`, `-e`, `-w`, `-c`, `-k`, `-y`) are respected
- [ ] Logger is retrieved from context: `logger.FromContext(ctx)`
- [ ] Writer is used for all terminal output (no `fmt.Fprintf`); errors go through `w.WriteError` / `errfmt` and empty results use `w.EmptyState` (or `[]` for structured output)
- [ ] Destructive confirmations use `input.Confirm` with `-y`/`--yes` and `--no-input` support
- [ ] Errors are wrapped with context: `fmt.Errorf("context: %w", err)`
- [ ] Data output uses kvx for structured data (`flags.KvxOutputFlags`)
- [ ] No hardcoded `"scafctl"` binary name; embedders can override `BinaryName` via `RootOptions`
- [ ] Unit tests cover command setup, flag defaults, and main execution paths with dependency injection
- [ ] `go test -race ./pkg/cmd/scafctl/...` passes
- [ ] `./dist/scafctl run action lint-changed` passes
- [ ] Command is registered in parent command or `Root(opts *RootOptions)` with the appropriate group

---

## Quick Reference

### Imports

```go
import (
    "github.com/oakwood-commons/scafctl/pkg/cmd/flags"       // Shared flag helpers
    "github.com/oakwood-commons/scafctl/pkg/logger"          // Logging
    "github.com/oakwood-commons/scafctl/pkg/settings"        // CLI settings
    "github.com/oakwood-commons/scafctl/pkg/terminal"        // IOStreams
    "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"    // Data output
    "github.com/oakwood-commons/scafctl/pkg/terminal/output" // Validation helpers
    "github.com/oakwood-commons/scafctl/pkg/terminal/writer" // Terminal writer
    "github.com/spf13/cobra"                                 // CLI framework
)
```

### Minimal Command Template

```go
package mycommand

import (
    "context"

    "github.com/oakwood-commons/scafctl/pkg/logger"
    "github.com/oakwood-commons/scafctl/pkg/settings"
    "github.com/oakwood-commons/scafctl/pkg/terminal"
    "github.com/oakwood-commons/scafctl/pkg/terminal/writer"
    "github.com/spf13/cobra"
)

type Options struct {
    IOStreams *terminal.IOStreams
    CliParams *settings.Run
    Name      string `json:"name" yaml:"name" doc:"Name" example:"example" maxLength:"255"`
}

func Command(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
    opts := &Options{}
    
    cmd := &cobra.Command{
        Use:          "mycommand",
        Short:        "Does something",
        SilenceUsage: true,
        RunE: func(cmd *cobra.Command, args []string) error {
            ctx := settings.IntoContext(context.Background(), cliParams)
            
            if lgr := logger.FromContext(cmd.Context()); lgr != nil {
                ctx = logger.WithLogger(ctx, lgr)
            }
            
            w := writer.FromContext(cmd.Context())
            if w == nil {
                w = writer.New(ioStreams, cliParams)
            }
            ctx = writer.WithWriter(ctx, w)
            
            opts.IOStreams = ioStreams
            opts.CliParams = cliParams
            
            return opts.Run(ctx)
        },
    }
    
    cmd.Flags().StringVarP(&opts.Name, "name", "n", "", "Name to use")
    
    return cmd
}

func (o *Options) Run(ctx context.Context) error {
    w := writer.FromContext(ctx)
    if w == nil {
        return fmt.Errorf("writer not initialized in context")
    }
    w.Successf("Hello, %s!", o.Name)
    return nil
}
```

---

## Implementation Status

All core, inspection, packaging/distribution, configuration/security, plugin, and server commands are implemented. For the live command reference and grammar contract, see [`docs/design/cli.md`](cli.md) and [`docs/design/cli-command-grammar.md`](cli-command-grammar.md).

---

## Global Flags

Global flags are available on all commands. Users can view them via `scafctl options`.
They are defined as persistent flags on the root command in `root.go` and are **hidden from `--help` output** -- instead, every command's help footer says:

```text
Use "scafctl options" for a list of global command-line options (applies to all commands).
```

| Flag | Short | Type | Default | Description |
|------|-------|------|---------|-------------|
| `--allow-providers` | | stringSlice | `[]` | Restrict execution to the listed built-in or plugin providers |
| `--auth-profile` | | string | `""` | Override the auth profile for all auth operations (e.g. `work`, `personal`) |
| `--config` | | string | `$XDG_CONFIG_HOME/scafctl/config.yaml` | Path to config file (or `~/.config/scafctl/config.yaml`) |
| `--cwd` | `-C` | string | `""` | Change the working directory before executing the command (similar to `git -C`) |
| `--debug` | `-D` | bool | `false` | Enable debug logging (shorthand for `--log-level debug`) |
| `--deny-providers` | | stringSlice | `[]` | Block the listed built-in or plugin providers from executing (overrides `--allow-providers`) |
| `--log-file` | | string | `""` | Write logs to a file instead of stderr |
| `--log-format` | | string | `console` | Log format: `console` (colored) or `json` (structured) |
| `--log-level` | | string | `none` | Log level: `none`, `error`, `warn`, `info`, `debug`, `trace`, or numeric V-level |
| `--no-color` | | bool | `false` | Disable colored output |
| `--no-input` | | bool | `false` | Disable interactive prompts and forms |
| `--otel-endpoint` | | string | `""` | OpenTelemetry OTLP exporter endpoint (overrides `OTEL_EXPORTER_OTLP_ENDPOINT`) |
| `--otel-insecure` | | bool | `false` | Disable TLS for OTLP connection (development only) |
| `--quiet` | `-q` | bool | `false` | Do not print additional information |
| `--verbose` | | bool | `false` | Enable verbose output across all commands |

### Adding Global Flags

Global flags are defined as persistent flags in `root.go`. The custom usage template ensures
they are hidden from all `--help` output and only shown via `scafctl options`:

```go
func Root(opts *RootOptions) (*cobra.Command, func()) {
    // ...
    cCmd.PersistentFlags().StringVar(&cliParams.MinLogLevel, "log-level", "none", "Set the log level (none, error, warn, info, debug, trace, or a numeric V-level)")
    cCmd.PersistentFlags().StringVar(&configPath, "config", configPath, fmt.Sprintf("Path to config file (default: $XDG_CONFIG_HOME/%s/config.yaml or ~/.config/%s/config.yaml)", binaryName, binaryName))
    // ... existing flags
    return cCmd, cleanup
}
```

### Command Groups

Top-level commands are organized into named groups using Cobra's `AddGroup()` API.
Groups are defined in `root.go` and each command is registered via the `addSubcommand()` helper:

| Group ID | Title | Commands |
|----------|-------|----------|
| `core` | Core Commands | `new`, `run`, `render`, `test`, `validate` (hidden shim: `lint`), `refactor` |
| `inspect` | Inspection Commands | `get`, `explore`, `explain`, `eval`, `diff` |
| `artifact` | Packaging & Distribution Commands | `package` (`build` alias), `extract`, `lock` (hidden shim: `vendor`), `catalog` |
| `config` | Configuration & Security Commands | `config`, `secrets`, `state`, `auth`, `kube`, `cache`, `credential-helper`, `git-credential` |
| `plugin` | Plugin Commands | `plugins`, `mcp` |
| `server` | Server Commands | `serve`, `lsp` |

Commands without a group (`completion`, `doctor` / `diagnose`, `help`, `options`, `update` / `upgrade`, `version`) appear under **Additional Commands**.

When adding a new top-level command, assign it to the appropriate group:

```go
addSubcommand(groupCore, myCmd.CommandMyCmd(cliParams, ioStreams, binaryName))
```
