---
name: cli-authoring
description: "Authoring and reviewing scafctl CLI commands under pkg/cmd/scafctl/: command grammar lanes, positional vs flag args, reserved shorthands (-f/-o/-i/-e/-w/-c/-k/-y), confirmation and --no-input/non-TTY rules, KvxOutputFlags, writer/errfmt/EmptyState/single-width glyphs, TTY progress guards, and BinaryName/subtree embeddability. Load before adding, modifying, or reviewing any CLI command."
---

# CLI Authoring Guide (`pkg/cmd/scafctl/`)

Thin wiring only: CLI command packages parse flags, call shared domain packages
(`pkg/...`), and render output. Never put business logic in `pkg/cmd/scafctl/`.

## 1. Command Grammar & Lanes

Pick a command's home using the object-vs-subsystem test (full rationale in
`docs/contributing/design/cli-command-grammar.md`):

- **Lane 1 -- Object (verb-first):** `<verb> <object> [name] [flags]` for
  polymorphic operations on user artifacts (`run`, `render`, `get`, `explain`,
  `validate`, `diff`, `extract`, `new`, `package`). Single-target verbs default
  to the solution (`render`, `validate`, `test`).
- **Lane 2 -- Subsystem (noun-first):** `<subsystem> <verb> [args] [flags]` for
  bounded management surfaces (`auth`, `cache`, `catalog`, `config`,
  `credential-helper`, `eval`, `git-credential`, `kube`, `lock`, `mcp`,
  `plugins`, `refactor`, `secrets`, `state`).
- **Lane 3 -- Meta / self (flat root):** `version`, `update`, `doctor`,
  `options`, `completion`, `explore`, `serve`, `lsp`. Keep this lane small.

Cross-lane rules:

- **Bare groups show help, unknown subcommands fail:** Wrap non-runnable group
  parents with `cmdutil.MakeHelpOnlyGroup(cmd)` so bare invocation prints help
  (exit 0) while an unknown subcommand fails non-zero.
- **One validation gate:** `validate` is the pass/fail gate (`validate rules`
  lists/explains rules). `lint` and `vendor` are hidden deprecated shims; do not
  introduce synonym check verbs (`verify`).
- **Two info verbs:** `get <object>` for instances (list or detail); `explain
  <kind>` for schemas. Do not add a top-level `inspect` verb.
- **Nested tokens, one term:** Nest distinct concepts (`get cel function`,
  `get template function`), never hyphenated pairs (`get cel-functions`). Use
  `template` (not `go-template`) as the command token.
- **Root-only protocol commands:** `credential-helper` and `git-credential`
  must remain direct children of `Root()` so `docker-credential-<bin>` /
  `git-credential-<bin>` `argv[0]` rewriting and `~/.gitconfig` entries work.

## 2. Positional vs Flag Arguments

- **0 args = list/all; 1 arg = detail/key:** Support optional positional
  `<name>` or `<key>` (`get solution [name]`, `get provider [name]`, `config get
  [key]`, `state get [key]`, `validate rules [name]`). Never require a flag-only
  `--key` when a single positional identifies the target.
- **Secrets security exception:** `secrets list` lists names/metadata without
  decrypting; `secrets get <name>` requires an explicit positional `<name>` so
  bare invocation never dumps all secret values.
- **Local file vs catalog reference:** `-f`/`--file` is strictly a local file
  path (or `-` for stdin); positional targets on solution commands are catalog,
  OCI, or URL refs. Commands whose positionals name actions or resolvers (`run
  action`, `run resolver`, `validate resolver`) accept `-s`/`--solution` for
  catalog/remote refs.
- **Never accept plaintext secrets via CLI flags on new commands:** Flags leak
  in shell history and process listings. Use masked TTY prompts
  (`input.ReadPassword`), stdin piping, `--password-stdin`, or `-f`/`--file`.

## 3. Reserved Flag Shorthands

Enforced across the entire command tree by `pkg/cmd/scafctl/root_contract_test.go`
and `pkg/cmd/scafctl/root_shorthand_test.go`:

| Shorthand | Reserved For | Rule |
|---|---|---|
| `-f` | `--file` | Input file path only. Never bind to `--force` / `--force-refresh` (keep those long-only). |
| `-o` | `--output` | Output format selector only. Never a file path (use long-only `--output-file`). |
| `-i` | `--interactive` | Interactive TUI viewer or interactive form mode. |
| `-e` | `--expression` | CEL expression output filter/projection (`KvxOutputFlags`). |
| `-w` | `--where` | Per-item CEL boolean filter (`KvxOutputFlags` / `explore`). |
| `-c` | `--catalog` | Target or source catalog name/URL (or include-catalog toggle). |
| `-k` | `--kind` | Artifact or cache kind filter. |
| `-y` | `--yes` | Skip interactive confirmation prompts. |

Global persistent shorthands on `Root()`: `-C` (`--cwd`), `-D` (`--debug`,
leaving `-d` free for command-local `--description`/`--data`), `-q` (`--quiet`).

## 4. Structured Output (`KvxOutputFlags`)

Every command emitting structured data or registering `--output` must embed
`flags.KvxOutputFlags`:

- **Default / collection commands:** Register with
  `flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)` (adds `-o`, `-i`,
  `-e`, `-w` and chains format validation in `PreRunE`).
- **Machine-default commands** (piped by default, e.g. `config schema`, `run
  provider`): Use `flags.AddKvxOutputFlagsToStructWithDefault(cmd, &opts.KvxOutputFlags, "json")`.
- **Single-object / scalar commands** where `-i`/`-e`/`-w` do not apply (e.g.
  `eval cel`, `config validate`, `mcp init`): Use
  `flags.AddKvxOutputFormatFlagToStruct` or
  `flags.AddKvxOutputFormatFlagToStructWithFormats`.
- **Rendering:** Build options via `flags.ToKvxOutputOptions` (or
  `ToKvxOutputOptionsFromCmd`) and write via `kvxOpts.Write` or
  `cmdutil.WriteKvxResult`. For mutating commands, call
  `flags.ValidateMutatingOutputOptions(kvxOpts)` before performing side effects.
- **Array display schemas & column caps:** Array-of-objects commands attach a
  `go:embed`-ed `<cmd>_schema.json` via `kvx.WithOutputDisplaySchemaJSON` and
  cap every visible column in `ColumnHints` with `MaxWidth` (plus `Flex: true`
  on the expanding column). Load `.github/skills/kvx-rendering/SKILL.md` before
  editing array views or debugging `-i` rendering.
- **Detail cards under `-i` (lossless drillable vs lossy summary):** kvx
  v0.20.0 supports native recursive drill-down (`Enter`/`l` into nested fields,
  breadcrumbs, `Esc` back, `/`, `f`, `y`/`Y`) inside `x-kvx-detail` cards:
  - **Lossless drillable detail cards** (e.g. `explain <kind>`): keep the
    `x-kvx-detail` schema under plain `-i` (`auto` format, no `-e`) and load
    full nested depth (`recursiveStructuredDepth`) so users can drill cleanly
    through nested cards without `-R`.
  - **Lossy summary cards** (e.g. `state show`, or compacted provider
    operations that strip nested `inputSchema`/`outputSchema`): bypass card
    projection and `x-kvx-detail` schemas under `-i` (unless the command
    explicitly supports `-i -o card`, such as `get provider`) so interactive
    exploration receives the full unprojected document.
  - **Explicit non-card interactive formats (`-i -o tree`, `-i -o table`):**
    always bypass `x-kvx-detail` schemas and card-specific formatting so the
    generic kvx explorer renders the complete raw document.
- **Allowlist lock:** Only the allowlisted legacy/protocol commands in
  `pkg/cmd/scafctl/root_contract_test.go` (`secrets get`, `secrets export`,
  `get openapi`, `serve openapi`, `render` / `render solution`, `eval refs`) may
  register `--output` outside `flags.KvxOutputFlags`. Do not add new exceptions.

## 5. Human Output, Glyphs, Streams, `EmptyState`, & `errfmt`

- **Use `writer.FromContext(ctx)` exclusively:** Never call `fmt.Fprintf` on
  `os.Stdout`/`os.Stderr` or `ioStreams` for human status messages. `writer`
  automatically enforces `--quiet` and `--no-color` (`NO_COLOR` env).
- **Stream purity:** Primary command data goes to `stdout`. Warnings, errors,
  remediation hints, interactive prompts, progress indicators, and empty-state
  notices go to `stderr`. `Root()` enables `writer.WithHumanToStderr()` whenever
  a structured `-o` format targets `stdout`.
- **Single-width glyphs & alignment:** Status glyphs live centrally in
  `pkg/terminal/output` (single-width checkmark/`[ok]`, `!`/`[warn]`,
  cross/`[fail]`, `i`/`[info]`, `*`/`[debug]`, and step/verbose triangle
  indicator). Do not hardcode emojis, duplicate icons, or trailing newlines
  inside `w.Successf`/`w.Warningf`/`w.Errorf` messages. Use `w.Subline` /
  `w.Sublinef` for indented secondary lines beneath headlines.
- **Empty list discipline:**
  - Serializing structured formats (`-o json|yaml|csv|toml`): pass a non-nil
    empty slice to the shared kvx renderer (emits `[]` rather than `null` in
    JSON/YAML, and format-appropriate empty output in CSV/TOML) and return
    `nil`. `-o quiet` intentionally suppresses all `stdout` output.
  - Human modes: call `w.EmptyState(msg, nextCmdHint)` (writes to `stderr`,
    respects `--quiet`, avoids rendering empty tables).
- **Error formatting (`errfmt`) & exit codes:**
  - Wrap errors with `fmt.Errorf("context: %w", err)` and attach a typed code
    from `pkg/exitcode` via `exitcode.WithCode(err, exitcode.<Const>)` (or
    `prepare.ErrorExitCode(err)` for solution-loading failures).
  - Emit errors via `w.WriteError(err)` or `w.Errorf("context: %v", err)` so
    `pkg/terminal/errfmt` deduplicates redundant wrapper prefixes and appends
    `Hint:` sublines (suppressed under `--quiet`, full chain preserved under
    `--debug`). Avoid double-printing errors already emitted by a progress
    callback or leaf handler.
- **Deprecated commands:** Mark `Hidden: true`, set
  `Annotations[cmdinfo.DeprecationAnnotationKey]`, and emit warnings to `stderr`
  via `w.WarnStderrf` (never `cobra.Command.Deprecated`, which can pollute
  `stdout`).

## 6. Confirmation, `--no-input`, TTY Guards, & `--progress`

- **Use `input.FromContext(ctx)`:** `Confirm`, `ReadPassword`, and `ReadLine`
  write prompts to `stderr` and enforce non-interactive guards automatically.
- **`-y`/`--yes` vs `--force`:** Destructive commands gate confirmation on
  `-y`/`--yes`; long-only `--force` overrides safety locks or overwrites
  existing targets.
- **Fail fast when non-interactive:** `--quiet` (`-q`) never implies `--yes`.
  When stdin/stdout is not a TTY, or `--no-input`, `<ENV_PREFIX>_NO_INPUT=1`,
  `CI`, `TERM=dumb`, or a structured `-o` format is active, `Confirm` fails fast
  with an actionable `--yes (-y)` hint.
- **TTY progress guards:** Resolve `--progress` mode through
  `output.ResolveProgressMode` and `output.NewLiveRenderer` (see
  `pkg/cmd/scafctl/run/progress.go`), passing `output.ProgressResolveOptions`
  with caller-detected `IsTTY` (`output.IsTerminalWriter(errOut)`), `IsCI`,
  `Quiet`, `Interactive`, `StructuredOutput`, and `Verbose` so `auto` mode
  disables ANSI cursor controls on non-TTY/CI/quiet/structured/verbose runs
  (explicit `--progress=tty` forces TTY rendering). For ephemeral single-line
  status, capture and invoke the returned cleanup (`done :=
  w.TransientStep(msg); defer done()`) so the temporary line is erased on TTY
  (falls back to `Verbose` otherwise).

## 7. Cobra Help & Embedder Contract

scafctl is embedded both as a white-label root CLI (`BinaryName: "mycli"`) and
as a mounted subcommand tree (`parent.AddCommand(cli)` with `BinaryName: "acme",
Use: "platform"`):

- **No hardcoded `"scafctl"`:** Resolve the binary name from
  `cliParams.BinaryName` / `settings.BinaryNameFromContext(ctx)` (falling back
  to `settings.CliBinaryName`), and use `settings.InvocationPrefix(bin,
  cliParams.CommandPrefix)` or `cmd.CommandPath()` in hints and runtime messages
  so mounted subtrees display `<parent> <subcmd>` accurately. Use
  `cmdutil.ReplaceBinaryName` for help strings that also contain format-fixed
  tokens (`.scafctl/`, `scafctl.io`, `scafctl.yaml`, `.scafctlignore`).
- **Env vars & paths:** Derive env prefixes via `settings.SafeEnvPrefix(bin)`
  and filesystem paths via `pkg/paths` (never hardcode `SCAFCTL_` or
  `~/.scafctl`).
- **`RootOptions` surface:** Wire new CLI-level capabilities as documented fields
  on `RootOptions` with safe defaults when unset.
- **Help hygiene:** Set `SilenceUsage: true` on runnable commands; keep `Use`,
  `Short`, `Long`, `Example`, and flag usage strings free of `fmt` errors
  (`%!(`) and literal binary-name leaks.

## 8. Verification Before Opening a PR

Run the CLI contract and command test suites with `-race`:

~~~bash
go test -race ./pkg/cmd/scafctl/...
~~~

This executes `root_contract_test.go`, `root_shorthand_test.go`,
`root_binaryname_test.go`, and `root_embed_test.go` against the live command
tree.
