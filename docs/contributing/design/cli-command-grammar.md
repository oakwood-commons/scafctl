---
title: "CLI Command Grammar"
weight: 10
aliases:
  - "/docs/design/cli-command-grammar/"
---

# CLI Command Grammar Decision

## Status

Implemented (ratified rule set). New and modified CLI commands must follow these
rules, which are summarized in `.github/skills/cli-authoring/SKILL.md` and
enforced automatically by `pkg/cmd/scafctl/root_contract_test.go` and
`pkg/cmd/scafctl/root_shorthand_test.go`.

Tracks issue #649 and the follow-up CLI standardization wave. Builds on the
information-command taxonomy (`docs/design/information-command-taxonomy.md`),
which introduced `get`/`explain`/`inspect`; this document supersedes the
`inspect` verb by folding instance detail into `get` (Rule 3) and folds
standalone `lint` into `validate` (Rule 2).

## Problem

scafctl's command surface mixes command shapes with no documented rule, so users
cannot predict how to invoke a command, and new features have no obvious home.
A full survey (issue #649) found:

- **Two orderings coexist with no stated rule.** Workflow/inspection commands are
  verb-first (`run solution`, `render solution`, `get solution`), while
  subsystem-management commands are noun-first (`config get`, `auth login`,
  `catalog list`). A mixed grammar is fine -- best-in-class CLIs do it -- but the
  split was never defined, so the seams are inconsistent.
- **Artifact nouns straddle both lanes.** `solution`, `bundle`, and `snapshot`
  are user artifacts, yet they appear inconsistently: `solution` is `<verb>
  solution` under six verbs AND a top-level `solution diff` group; `bundle` and
  `snapshot` are top-level noun groups (`bundle diff/verify/extract`,
  `snapshot diff/show`). So `diff` is spelled three different ways
  (`solution diff` vs `bundle diff` vs `snapshot diff`) and a user cannot predict
  whether the artifact comes first or second.
- **Overlapping check-verbs proliferate.** `validate` (root), `verify` (under
  `bundle`), and `lint` all "check something" and read as synonyms, so a user
  cannot tell which one gates their build; the surface was never rationalized.
- **Inconsistent terminology.** Go templates are called `template` in one place
  (`eval template`) and `go-template` in another (`get go-template-functions`).
- **Inconsistent verb ergonomics.** Some operation verbs act directly
  (`lint [name]`); others require an explicit sub-verb or noun.
- **Hyphenated command tokens** (`get cel-functions`,
  `get go-template-functions`) pack two concepts into one token instead of
  expressing hierarchy by nesting.
- **Inconsistent no-args UX.** Some commands show help on bare invocation, some
  error (`run provider`), some act on an implicit target.

## Prior art

The verb-first / noun-first split is standard and tracks command *class*:

| Tool | Operations on objects | Subsystem management |
|------|------------------------|----------------------|
| kubectl | `get`/`describe`/`explain`/`diff <resource>` (verb-first) | `config view`, `auth can-i` (noun-first) |
| docker | `container run`, `image ls` (noun-first, migrated with aliases) | same |
| gh | `pr create`, `repo view` (noun-first) | `auth login` |
| helm | `install`/`upgrade` (verb-first) | `repo add` (noun-first) |
| git | `commit`/`diff` (flat verbs) | `remote add`, `stash list` |

The takeaway: a mixed grammar is fine **when the split is by command class and is
consistent within each class**. The fix is to codify the split with a test that
predicts which lane any noun belongs in -- and repair the seams -- not to force a
single global ordering (massive, low-value churn).

## Decision

### The lane test: is the noun an OBJECT or a SUBSYSTEM?

Every noun in the CLI is either an **object** you act on or a **subsystem** you
operate within. This single distinction chooses the lane:

- **Object -> verb-first.** A noun is an *object* when you *do things to it*: it
  is typically an artifact the user made (a solution, a bundle, a snapshot, a
  provider definition), usually a single instance, and the verbs that act on it
  (`diff`, `validate`, `get`, `extract`) **generalize across several objects**.
  The operation is the point; the object is its target. Read it as `<verb>
  <object>` -- "diff solution", "validate solution", "get snapshot".

- **Subsystem -> noun-first.** A noun is a *subsystem* when it is a bounded
  management context / a place with its own vocabulary: *the* catalog, *the*
  cache, *the* config -- a standing store or service, not an artifact -- whose
  verbs (`login`, `push`, `prune`, `set`) are **specific to it and do not
  generalize** to other nouns. You are not "doing X to the config"; you are
  "using config's own commands." Read it as `<subsystem> <verb>` -- "auth login",
  "catalog push".

**The tests, applied:**

| Test | Object (verb-first) | Subsystem (noun-first) |
|------|---------------------|------------------------|
| Is it a file/artifact the user made? | solution, bundle, snapshot -- yes | config, auth, catalog -- no |
| One instance, or a standing store/service? | one bundle, one snapshot | *the* catalog, *the* cache, *the* config |
| Do its verbs generalize to other nouns? | `diff`/`validate`/`get`/`extract` do | `catalog push`, `auth login` do not |
| Does `<verb> <it>` read naturally? | "diff solution" yes | "login auth" no, "list catalog" no |
| Fundamentally a management/admin surface? | no | yes |

`solution`, `bundle`, and `snapshot` all pass the object tests -- they are
artifacts, single instances, and share the same verbs -- so they are **objects,
verb-first**, and the top-level `solution`/`bundle`/`snapshot` groups are retired.
`catalog`, `config`, `auth`, `kube`, `cache`, `secrets`, `state`, `plugins`,
`mcp`, `eval`, `lock`, `refactor`, `credential-helper`, and `git-credential` all
pass the subsystem tests -- standing surfaces with bespoke verbs -- so they stay
**noun-first**. You would never say "diff catalog" or "login auth"; you *use*
those subsystems, you do not act *on* them.

### Lane 1 -- Operation verbs on objects: `<verb> <object> [name] [flags]`

Verbs that *do something to an object* are verb-first. The same verb works across
many objects (it is polymorphic), which is what makes the grammar predictable:
learn the verb once, apply it to any object.

- **Polymorphic operation verbs:** `run`, `render`, `get`, `explain`,
  `validate`, `diff`, `extract`, `new`, `package`.
- **Objects:** `solution`, `bundle`, `snapshot`, `provider`, `resolver`,
  `action`, `schema`, `plugin`, ... A new object type slots straight in
  (`diff <newthing>`, `validate <newthing>`).
- **Single-target verbs** default to the solution -- the way `go test`,
  `cargo build`, and `git commit` work. These are `render`, `validate`, and
  `test`: `scafctl render` renders the solution, `scafctl validate` validates
  it, and `scafctl test` tests it. A positional names a specific target; `-f`
  always points at a file. A single-target verb may host closely-related
  sub-verbs (`test list`, `validate rules`, `validate schema`), git-stash-style.
  (`lint` is retained only as a hidden deprecated compatibility shim forwarding
  to `validate`.)
- **Multi-noun verbs** span several objects, so the object is **explicit** and a
  bare invocation shows help (it lists the objects): `scafctl run` shows help;
  `scafctl run solution` runs a solution; `scafctl diff snapshot <a> <b>` diffs
  two snapshots.

Examples of the polymorphism this buys:

- `diff solution|bundle|snapshot` -- one verb, one spelling, every artifact.
- `validate solution|bundle|schema` -- one gate verb; each object defines what
  "correct" means for it (see Rule 2).
- `get solution|snapshot|bundle` -- list many, or one in full via arg + `-o`/
  `--detail`; a single verb for instances at any depth (see Rule 3).
- `extract bundle` (and future `extract <object>`) -- pull contents out of any
  extractable artifact.

### Lane 2 -- Subsystem management: `<subsystem> <verb> [args] [flags]`

Subsystems -- bounded management contexts with no single primary action -- are
noun-first. The subsystem is a group; its children are verbs.

- Subsystems: `config`, `auth`, `catalog`, `secrets`, `state`, `plugins`,
  `cache`, `mcp`, `kube`, `eval`, `lock` (`vendor` retained as a hidden
  deprecated shim), `refactor`, `credential-helper`, `git-credential`.
- Children are verbs: `list`, `get`, `set`, `delete`, `login`, `push`, `pull`,
  `install`, `update`, `prune`, `rename`, ...
- A bare subsystem shows help via `cmdutil.MakeHelpOnlyGroup` (it has no default
  action, and unknown subcommands fail non-zero).
- **Root-only protocol requirement:** `credential-helper` and `git-credential`
  must remain direct children of `Root()` (never nested under another group).
  For standalone root binaries (`Use == "" || Use == BinaryName`), `Root()`
  rewrites `docker-credential-<bin>` / `git-credential-<bin>` `argv[0]` aliases
  directly to those top-level commands. When `Root()` is mounted as a
  subcommand (`Use != BinaryName`), `Root()` skips `argv[0]` alias rewriting;
  `credential-helper install` creates a forwarding shim script for
  Docker/Podman and `git-credential install` writes `<bin> <prefix>
  git-credential` into `~/.gitconfig` using `CommandPrefix`.

### Lane 3 -- Meta / self commands: `<verb> [flags]` (flat, top-level)

Commands that operate on *the tool itself or the user's environment* -- not on an
object (Lane 1), not on a subsystem (Lane 2) -- are flat top-level verbs.

- Verbs: `version`, `update` (alias `upgrade`), `doctor` (alias `diagnose`),
  `explore`, `completion`, `options`, plus single-purpose server entrypoints
  `serve` and `lsp`.
- Prior art: `brew doctor`, `gh extension upgrade`, `rustup update`,
  `kubectl completion`.
- Keep this lane small; if a command grows sub-verbs or a managed resource, it
  belongs in Lane 2.

**Deciding the lane:** run the object-vs-subsystem test. If the noun is an object
you act on, it is Lane 1 (verb-first). If it is a subsystem you operate within, it
is Lane 2 (noun-first). If the command targets the tool/environment itself, it is
Lane 3. Within Lane 1, a verb with a single natural target defaults to the
solution (`render`, `validate`, `test`); a verb spanning several objects requires
the object explicitly (`run`, `get`, `diff`, ...).

### Rules that apply across lanes

1. **Verbs act; be natural and discoverable.** Prefer what a developer would
   naturally type (`scafctl test`, not `scafctl test run`). When the exact
   command is not obvious, it must be discoverable by walking the help tree.
2. **One gate verb: `validate` (absorbing `lint`; there is no `verify`).**
   "validate", "verify", and "lint" are near-synonyms in plain English; shipping
   all three forces users to guess which one gates their CI. So the checking
   surface is unified under `validate`:
   - **`validate [solution]` / `validate solution`** is **the** pass/fail gate:
     it loads solutions, validates JSON Schema conformance, expressions,
     templates, dependencies, provider inputs, and authoring rules (`--strict`
     makes warnings fatal and requires official providers to be declared;
     `--fix` / `--fix-dry-run --diff` apply or preview auto-fixes).
   - **`validate rules [name]`** lists all validation rules (0 args) or explains
     a single rule in detail (1 positional arg).
   - **`validate resolver`** executes resolvers and checks solution structure;
     **`validate schema`** validates arbitrary JSON/YAML data against a JSON
     Schema.
   - **`lint` is a hidden deprecated shim:** `lint`, `lint solution`,
     `lint rules`, `lint rule`, and `lint explain` forward to `validate` while
     emitting a deprecation notice on `stderr`.
   - **Built-artifact completeness is not a verb.** Checking that a *built bundle*
     is complete (all files, globs, plugins present) rides on the two lifecycle
     transitions where it matters, automatically:
     - **Producer side -- `package`:** building an artifact completeness-checks
       its output; the build **fails** if the bundle is incomplete.
     - **Consumer side -- `catalog pull`:** after pulling a solution into the
       local catalog, `catalog pull` verifies bundle completeness (warning by
       default, failing with `--strict`, or skippable with `--no-verify`) -- the
       way `npm`, `apt`, and `docker pull` check what they fetch without a
       separate check verb. `plugins install` verifies cached plugin artifacts
       separately rather than running solution bundle completeness checks.
     A `--strict` flag on `catalog pull` makes incomplete pulled solution
     bundles fail (useful in CI).
   - **Why this is enough.** To know an object is good, a user runs **one**
     command at the stage they are at: `validate` on source; nothing extra on a
     bundle (it is checked when produced and when acquired). A typical CI gate is
     two lines that both do real work -- `validate solution` then
     `package solution` -- with no dedicated "checking" commands to learn.
3. **Two information verbs, not three: `get` (data) and `explain` (schema); no
   `inspect`.** "get", "inspect", and "describe" all read as "show me the thing,"
   so scafctl keeps only the two that answer genuinely different questions:
   - **`get <object>`** returns *instances* -- at any depth. `get solution` lists
     many; `get solution my-app` shows that one; `get solution my-app -o yaml`
     (or `--usage`) shows it in full or as consumer usage. "List vs. detail" is
     a *depth* axis expressed by the positional arg and output flags, not a
     separate verb -- the way `kubectl get pods` / `kubectl get pod x -o yaml`
     and `gh pr list` / `gh pr view` already work.
   - **Positional key-value lookup (`0` args = list/all, `1` arg = detail/key):**
     Key-value and rule inspection commands follow the same positional shape
     (`config get [key]`, `state get [key]`, `validate rules [name]`), never
     requiring a flag-only `--key`. The sole security exception is `secrets`:
     `secrets list` lists names/metadata without decrypting, while `secrets get
     <name>` requires an explicit positional `<name>` so bare invocation never
     dumps secret values.
   - **`explain <kind>`** documents the *schema/type* of a kind (its fields and
     docs), independent of any instance (kubectl `explain`). This is a different
     question -- definition, not data.
   - There is no top-level `inspect`/`describe` verb: it would duplicate `get`'s
     job on a depth axis `get` already covers. If a "resolved/computed" view is
     needed, it is a **flag on `get`** or `render`, not a new verb.
4. **One term per concept.** Go templates are `template` everywhere
   (`eval template`, `get template functions`); help text may clarify "Go
   template," but the command word is `template`. CEL is `cel`. Do not mix
   `template` and `go-template` as command tokens.
5. **`package` builds; `plugins` manages.** `package solution` and
   `package plugin` are the polymorphic *build-into-catalog* verb. The `plugins`
   subsystem manages the *local plugin cache* (`plugins install/remove/update/
   prune/list/search`). They are different concerns (build vs. cache management),
   so both are correct; use `plugin` (singular) for the object, `plugins` for the
   management group.
6. **Ambiguity rule for sub-verbs.** A positional argument to an operation verb is
   a **target** unless it exactly matches a known subcommand; `-f` always forces a
   file target. So `scafctl test list` runs the `list` sub-verb, while
   `scafctl test -f ./list` tests the file `./list`.
7. **Do not hyphenate two separately-meaningful tokens; nest instead.**
   `get cel functions`, not `get cel-functions`. A hyphen is acceptable only for a
   single established compound term (`credential-helper`). Hyphenated *flag* names
   are always fine.
8. **Bare invocation never errors with a raw cobra message.** A subsystem, a
   multi-noun verb, or a single-target verb with no discoverable target shows help
   or a clear, actionable error -- not `requires at least 1 arg`.
9. **Reserved shorthands, confirmation safety, and `stderr` stream discipline
   (`clig.dev`).** Across the entire command tree (enforced by
   `pkg/cmd/scafctl/root_contract_test.go` and `root_shorthand_test.go`):
   - `-f` (`--file`), `-o` (`--output` format selector), `-i` (`--interactive`),
     `-e` (`--expression`), `-w` (`--where`), `-c` (`--catalog`), `-k`
     (`--kind`), and `-y` (`--yes`) are globally reserved. File destinations use
     long-only `--output-file`; safety-lock/overwrite overrides use long-only
     `--force` / `--force-refresh`.
   - Destructive commands confirm via `input.Confirm` on `stderr` and skip
     prompts only on `-y`/`--yes`. `--quiet` (`-q`) never implies `--yes`;
     non-TTY, `--no-input`, `CI`, `TERM=dumb`, and structured `-o` fail fast
     with a `--yes (-y)` hint.
   - Primary data writes to `stdout`; warnings, errors, `Hint:` sublines,
     prompts, progress indicators, and empty-state notices write to `stderr`.
   - Commands registering `--output` embed `flags.KvxOutputFlags` (outside the
     locked legacy allowlist in `root_contract_test.go`).

## Seam fixes (bringing existing commands into line)

| Seam | Former Path | Current Standard | Rationale |
|------|-------------|------------------|-----------|
| artifact straddle -- diff | `solution diff` / `bundle diff` / `snapshot diff` (three spellings) | `diff solution` / `diff bundle` / `diff snapshot` | `diff` is one polymorphic operation verb; retires the top-level `solution`/`bundle`/`snapshot` groups. |
| artifact straddle -- detail | `snapshot show <f>` | `get snapshot <f>` (with `-o`) | Snapshot is an object; showing its detail is `get` at depth, not a separate verb (Rule 3). |
| artifact straddle -- completeness | `bundle verify <ref>` (standalone check-verb) | folded into `package` (producer) and `catalog pull` (consumer solution verification, `--strict` / `--no-verify`); `verify` retired | Completeness is a guarantee of building/acquiring a solution bundle, not a verb users invoke; kills the `validate`/`verify` synonym clash (Rule 2). |
| artifact straddle -- extract | `bundle extract <ref>` | `extract bundle <ref>` | Extraction as a polymorphic verb, ready for `extract <other object>`. |
| snapshot creation | `snapshot save` | `render solution --snapshot --snapshot-file <f>` | Creating a snapshot is a *render output*, not an action on an existing snapshot; render already executes-and-captures. |
| validation & lint unification | `lint [name]` + `lint rules` + `lint explain <rule>` | `validate [solution]` + `validate rules [name]` (`lint` retained as hidden deprecated shim) | One pass/fail gate verb; rule list and detail collapse into `validate rules [name]` (Rule 2, Rule 3). |
| lockfile & vendoring | `vendor update` | `lock update` (`vendor` retained as hidden deprecated shim) | Names the artifact being managed (`solution.lock`). |
| test ergonomics | `test [ref]` + `test functional/init/list` | `test [solution]` (acts, runs functional) + `test list` + `test init` | `test` acts by default like `go test`; `functional` folds into the default. |
| `auth handlers` dual-mode | `auth handlers [name]` (lists) + install/remove | `get auth-handler [name]` (`auth handlers` hidden deprecated shim); lifecycle unified under `plugins install` / `plugins remove` | Inspection belongs under `get`; plugin binary cache lifecycle belongs under `plugins` (Rule 3, Rule 5). |
| `serve` + openapi | `serve` + `serve openapi` | `serve` (starts server); export moves to `get openapi` (`serve openapi` hidden deprecated shim) | Exporting the spec is a `get` of an artifact, not a sub-mode of the server. |
| terminology | `eval template` vs `get go-template-functions` | `eval template` + `get template function` (plural alias `functions`) | One term (`template`) per concept (Rule 4); de-hyphenate (Rule 7). |
| hyphenated `get cel-functions` | verb + hyphenated token | `get cel function` (nested; plural alias `functions`) | Rule 7. |
| `run provider` no-args | `requires at least 1 arg` | Show help (or a clear error) | Rule 8. |
| schema/data validation | (did not exist) | `validate schema --schema <s> --data <d>` | The concrete driver for #649; lands in the operation-verb lane. |

Note the two "validate" surfaces are reconciled by the lanes: `validate <object>`
(solution/resolver/schema) is the operation-verb form; `eval validate` (CEL/
template syntax) stays under the `eval` sandbox subsystem because it validates
ad-hoc expressions, not domain artifacts.

## Future fit

New commands must slot in without debate. Likely capabilities map onto the lanes
via the object-vs-subsystem test. Illustrative, not a commitment to build.

| Anticipated capability | Lane / form | Prior art |
|------------------------|-------------|-----------|
| Self-update (implemented) | Lane 3: `update` (alias `upgrade`) | `brew upgrade`, `rustup update` |
| Setup diagnostics (implemented) | Lane 3: `doctor` (alias `diagnose`) | `brew doctor`, `npm doctor` |
| Inspect a provider (implemented) | Lane 1: `get provider <name>` | `kubectl get -o yaml` |
| Drift / replay (#242) | Lane 1: `diff solution` (against a snapshot), `replay solution` | `terraform plan` |
| Format a solution file | Lane 1 single-target: `fmt` (defaults to solution) | `gofmt`, `terraform fmt` |
| Edit in `$EDITOR` | Lane 1 single-target: `edit` | `kubectl edit` |
| Live-follow output | Flag, not a verb: long-only `--watch` on operation verbs (`-w` is reserved for `--where`) | `kubectl get --watch` |
| Plugins search (implemented) | Lane 2: `plugins search` | `brew search` |
| MCP inspector (#419) | Lane 2: `mcp tools` / `mcp call` / `mcp ping` | -- |
| Schema/UI generation (implemented) | Lane 1: `get schema` | -- |

**Open question -- `pipeline` (#60):** catalog-regression testing does not fit
cleanly. Options: a `test` sub-verb (`test catalog`), a Lane 2 subsystem
(`pipeline run`/`test`), or fold into `catalog` (`catalog test`). Decide when that
feature is designed.

## Consequences

- **CLI-path migrations follow the deprecation runway** (see
  [Stability & Versioning](../../concepts/stability.md)). In `v0.x` Beta, each moved core
  command or flag ships with a working hidden forwarding alias or deprecated-flag
  shim (writing a deprecation notice to `stderr`) for at least one `0.MINOR`
  release before removal in a subsequent `0.MINOR.0` (noted with `!` /
  `BREAKING CHANGE:`); beginning at `v1.0.0`, that runway expands to at least one
  major version.
- New commands have an unambiguous home: run the object-vs-subsystem test, then
  pick the verb (Lane 1) or subsystem+verb (Lane 2).
- The top-level `solution`, `bundle`, and `snapshot` groups are retired; their
  operations become polymorphic verbs (`diff`/`get`/`extract <object>`), and
  solution bundle completeness folds into `package` / `catalog pull` (`verify`
  retired). This resolves the #648 placement question.
- Operation verbs are natural to type and consistent across objects -- learn
  `diff` once, use it on every artifact.

## Migration Status

All phased seam cutovers from #649 and the CLI standardization wave have landed
on `main`:

1. **Grammar doc** (this document) -- ratified rule set.
2. **`diff <object>`** -- polymorphic `diff solution|bundle|snapshot`; top-level
   `solution`/`bundle`/`snapshot` groups retired.
3. **`extract` / `get` for artifacts** -- `extract bundle` and `get snapshot`;
   top-level `inspect` retired.
4. **Retire `verify`** -- solution bundle completeness folded into `package`
   and `catalog pull` (`--strict` / `--no-verify`).
5. **`validate` as the single gate** -- `validate` (`solution`, `resolver`,
   `schema`, `rules`) absorbed `lint` (`lint` retained as a hidden deprecated
   shim).
6. **`lock update`** -- replaced `vendor update` (`vendor` retained as a hidden
   deprecated shim).
7. **`test`, `get auth-handler`, and `get openapi`** -- `test` defaults to
   `test functional`; `get auth-handler` and `get openapi` replace `auth
   handlers` and `serve openapi` (both retained as hidden deprecated shims).
8. **Terminology + nesting** -- `get cel function` and `get template function`
   (with plural `functions` aliases).
9. **Snapshot creation** -- `render solution --snapshot --snapshot-file <f>`
   (also available via `run resolver --snapshot`).
10. **Contract tests & skill** -- `.github/skills/cli-authoring/SKILL.md` and
    `pkg/cmd/scafctl/root_contract_test.go` guard shorthand reservations,
    `KvxOutputFlags` standardization, `BinaryName` embeddability, root
    credential helpers, and clean help formatting.
