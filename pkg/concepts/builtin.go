// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package concepts

// builtinConcepts defines the canonical set of scafctl domain concepts.
var builtinConcepts = []Concept{
	// --- Resolvers ---
	{
		Name:     "resolver",
		Title:    "Resolver",
		Category: "resolvers",
		Summary:  "A named unit that resolves a value through one or more provider steps (resolve → transform → validate).",
		Explanation: `A resolver is the primary data-gathering primitive in scafctl. Each resolver has a name, an optional type hint, and a pipeline of phases:

1. **resolve** — one or more provider steps that produce the initial value (e.g., prompt user, read file, call API).
2. **transform** — optional steps that reshape or enrich the resolved value.
3. **validate** — optional steps that enforce constraints on the value. Validation runs in two phases: rules that reference only the owning resolver (via __self) run **inline** during resolution and fail fast; rules that reference another resolver (via _.other, in the expression, inputs, when, or message) are **deferred** and run after every resolver has resolved, just before actions. The phase is chosen automatically, and deferred references do not add edges to the resolution dependency graph — so two resolvers can validate against each other without forming a false ordering cycle.

Resolvers can depend on each other via 'dependsOn' or implicit CEL references (_.otherResolver). The dependency graph must be a DAG — circular references in resolve/transform/when are rejected at lint time (cross-resolver validation references do not count).`,
		Examples: []string{
			"spec:\n  resolvers:\n    region:\n      type: string\n      resolve:\n        with:\n          - provider: parameter\n            inputs:\n              key: region\n              default: us-east-1",
		},
		SeeAlso: []string{"provider", "cel-expression", "depends-on"},
	},
	{
		Name:     "depends-on",
		Title:    "dependsOn",
		Category: "resolvers",
		Summary:  "Declares explicit ordering between resolvers or actions.",
		Explanation: `The 'dependsOn' field creates an explicit edge in the dependency graph. scafctl also infers implicit dependencies from CEL expressions (_.resolverName), but dependsOn is useful when:

- A resolver has a side effect that another resolver needs (e.g., writing a temp file).
- You want to force ordering without a data dependency.
- The implicit detection doesn't cover your case (e.g., dynamic resolver references in templates).

For actions, dependsOn controls execution order within the workflow DAG.`,
		Examples: []string{
			"resolvers:\n  setup:\n    resolve:\n      with:\n        - provider: exec\n          inputs:\n            command: setup.sh\n  main:\n    dependsOn: [setup]\n    resolve:\n      with:\n        - provider: file\n          inputs:\n            path: output.json",
		},
		SeeAlso: []string{"resolver", "action", "dag"},
	},
	{
		Name:     "call",
		Title:    "Parameterized Call",
		Category: "resolvers",
		Summary:  "A reusable, argument-driven provider request defined once under spec.calls and invoked from many resolve, transform, validate, or action steps.",
		Explanation: `A call decouples a request's shape from its inputs. Instead of duplicating a full provider configuration (URL, headers, body, auth, retry) for every distinct set of inputs, you declare it once as a definition and invoke it from many call sites.

There are two halves:

1. **Call definition** (spec.calls.<name>) — declares typed 'args', a 'provider', and provider 'inputs' that reference those arguments via the 'args' namespace: _.args.x in CEL and {{ .args.x }} in Go templates.
2. **Call site** (call: + args:) — a resolve, transform, validate, or action step that invokes a definition and supplies argument values as standard ValueRefs (literals, rslvr, expr, or tmpl).

A host step must set exactly one of 'provider' or 'call'. Arguments are typed with optional defaults and a 'required' flag; supplied values are coerced to the declared type before the definition's inputs resolve. Set 'dedup: true' on a definition to collapse identical invocations within a single run (in-memory only, never persisted). Bare 'args.x' in CEL is not supported — always use the _. prefix.`,
		Examples: []string{
			"spec:\n  calls:\n    greet:\n      provider: cel\n      args:\n        salutation:\n          type: string\n          default: Hello\n        name:\n          type: string\n          required: true\n      inputs:\n        expression: '_.args.salutation + \", \" + _.args.name + \"!\"'\n  resolvers:\n    english:\n      resolve:\n        with:\n          - call: greet\n            args:\n              name: World",
		},
		SeeAlso: []string{"resolver", "action", "provider", "cel-expression"},
	},
	// --- Providers ---
	{
		Name:     "provider",
		Title:    "Provider",
		Category: "providers",
		Summary:  "A pluggable executor that performs a specific operation (e.g., read file, call API, prompt user).",
		Explanation: `Providers are the execution engines in scafctl. Each provider has a name, a typed input schema, and produces output. Providers are referenced by name in resolver steps and action definitions.

Built-in providers (always available): cel, debug, directory, env, exec, file, git, go-template, http, identity, message, metadata, oci, parameter, secret, sleep, solution, state, static, and validation. Official plugin providers (auto-fetched on first use): cosign, github, hcl, and kubeconfig. Custom providers can be added via the plugin system.

**Provider selection hierarchy:**
1. **Deterministic built-in and official providers first** (http, git, github, directory, file, env, metadata, parameter, cel, validation, oci, cosign) -- typed schemas, cross-platform behavior, and API-server compatibility.
2. **Native workflow and resolver control flow** (when, forEach, dependsOn, validate) instead of shell if/case blocks, for loops, or OS-detection scripts.
3. **exec strictly as the fallback relief valve** for external CLIs without a dedicated provider (go, npm, golangci-lint, goreleaser, terraform); disabled by default on the API server.

Use 'list_providers' to see all available providers and 'get_provider_schema' to see a provider's input/output schema.`,
		SeeAlso: []string{"resolver", "action", "go-template-provider", "authoring-workflow"},
	},
	{
		Name:     "go-template-provider",
		Title:    "Go Template Provider",
		Category: "providers",
		Summary:  "Renders Go templates with access to resolver data and custom functions.",
		Explanation: `The go-template provider evaluates Go templates using the standard text/template engine augmented with sprig functions and scafctl extensions.

Template data is available as the root context '.', which contains all resolved values. Custom functions include: slugify, toDnsString, where, selectField, cel, toYaml, fromYaml, toHcl, and all sprig functions.

Common pitfall: Go templates are strongly typed at render time. Passing a string where a map is expected (or vice versa) produces 'can't evaluate field X of type string' errors. Use the cel() function for complex data manipulation.`,
		Examples: []string{
			"resolve:\n  with:\n    - provider: go-template\n      inputs:\n        template: |\n          name: {{ .appName | slugify }}\n          replicas: {{ .replicas }}",
		},
		SeeAlso: []string{"provider", "cel-expression", "template-functions"},
	},
	{
		Name:     "template-functions",
		Title:    "Template Functions",
		Category: "providers",
		Summary:  "Custom functions available in Go templates beyond standard sprig.",
		Explanation: `scafctl extends Go templates with these custom functions:

- **slugify** / **toDnsString** — Convert a string to a DNS-safe label (RFC 1123). Lowercases, replaces non-alphanumeric chars with hyphens, trims, truncates to 63 chars.
- **where** — Filter a list of maps: {{ where "status" "active" .items }}
- **selectField** — Project a single field from a list: {{ selectField "name" .items }}  
- **cel** — Evaluate a CEL expression inline: {{ cel "_.items.filter(x, x.active)" . }}
- **toYaml** / **fromYaml** / **mustToYaml** / **mustFromYaml** — YAML serialization.
- **toHcl** — Convert data to HCL format.

Plus all sprig v3 functions (https://masterminds.github.io/sprig/).`,
		SeeAlso: []string{"go-template-provider", "cel-expression"},
	},
	// --- Actions & Workflow ---
	{
		Name:     "action",
		Title:    "Action",
		Category: "actions",
		Summary:  "A workflow step that performs a side effect using a provider (e.g., create file, deploy resource).",
		Explanation: `Actions are defined under spec.workflow.actions and execute after all resolvers complete. Each action specifies a provider and inputs, and can optionally declare dependencies on other actions via 'dependsOn'.

Actions support: conditional execution (when), opt-in execution (explicit: true), error continuation (continueOnError), retry policies, forEach iteration, timeouts, result schemas, and aliases. The workflow engine executes actions as a DAG, running independent actions in parallel.

- **Default vs opt-in (explicit: true) and internal helpers (internal: true)** -- Actions run by default (explicit: false) on a bare 'run solution' invocation. Setting 'explicit: true' makes an action opt-in: it is excluded from bare runs unless targeted selectively via '--action <name>', 'run action <name>', or the MCP 'run_solution' tool's 'actions' parameter, or pulled in via 'dependsOn' by a selected action. Setting 'internal: true' marks an action as an internal DAG helper step: it executes normally in the workflow DAG (or when named directly on the CLI for debugging) while staying omitted from consumer-facing 'get solution --usage' and 'run action --list' views unless '--all' (or 'all: true' on 'get_solution_usage') is passed.
- **Error continuation (continueOnError)** -- When an action sets 'continueOnError: true' (or a truthy CEL condition over __error) and fails, independent DAG branches continue executing, while any downstream action that declares 'dependsOn' on the failed action is skipped with status/reason 'dependency-failed'.
- **Aliases** -- Actions can declare an 'alias' field for shorter CLI selection and expression references (for example, 'alias: config' allows 'config.results.endpoint' instead of '__actions.fetchConfiguration.results.endpoint').
- **Output directory resolution** -- Actions with 'file' or 'directory' resolve relative paths against the effective output directory automatically (--output-dir / output_dir > action.outputDir > spec.workflow.defaultOutputDir > caller CWD). Do not prepend __outputDir to file/directory 'path' or 'basePath' inputs; reserve __outputDir for exec commands, message summaries, and workflow.outputs.

Cleanup actions go under spec.workflow.finally and always execute (even if earlier actions fail).`,
		Examples: []string{
			"spec:\n  workflow:\n    actions:\n      create-config:\n        provider: file\n        inputs:\n          path: output/config.yaml\n          content:\n            tmpl: |\n              region: {{ .region }}\n      teardown:\n        explicit: true\n        provider: exec\n        inputs:\n          command: ./scripts/cleanup.sh",
		},
		SeeAlso: []string{"provider", "depends-on", "workflow"},
	},
	{
		Name:     "workflow",
		Title:    "Workflow",
		Category: "actions",
		Summary:  "The action execution engine that runs actions as a DAG after resolver resolution.",
		Explanation: `The workflow section (spec.workflow) defines actions that execute after resolvers have been resolved. Actions form a DAG based on their dependsOn declarations and are executed with maximum parallelism.

Key sections:
- **defaultOutputDir** -- Optional relative path (e.g. './output' or 'my-app', or '.' for CWD) declaring an anti-tarbomb default output folder when '--output-dir' and 'action.outputDir' are unset. Containment validation restricts it to '.' or a relative subpath within the caller's working directory. Precedence: '--output-dir' / MCP 'output_dir' > config 'action.outputDir' > 'spec.workflow.defaultOutputDir' > caller CWD (~ is expanded on user/config inputs, never on defaultOutputDir).
- **actions** -- The main action definitions, executed as a DAG. Bare 'run solution' runs all non-explicit actions (plus any 'explicit: true' dependencies they require). Passing '--action <name>' (or MCP 'run_solution' 'actions') narrows execution to the named actions, their transitive 'dependsOn' closure, and the resolvers they reference (including resolvers referenced by 'defaultOutputDir').
- **finally** -- Cleanup actions that always run after main actions complete, even when main actions fail.

Failure propagation:
- By default, a failed action aborts unstarted branches before running 'finally'.
- When a failed action has 'continueOnError: true', independent branches continue running, while downstream actions that depend on the failed action via 'dependsOn' are skipped ('dependency-failed').

The workflow engine provides special variables: __actions (results of completed actions), __outputDir (effective output directory, empty on the multi-tenant API server), __error (failure info), __item/__index (forEach iteration).`,
		SeeAlso: []string{"action", "depends-on", "dag"},
	},
	// --- CEL ---
	{
		Name:     "cel-expression",
		Title:    "CEL Expression",
		Category: "expressions",
		Summary:  "Common Expression Language expressions used for conditions, filtering, and dynamic values.",
		Explanation: `CEL (Common Expression Language) is used throughout scafctl for:

- **when** conditions on resolvers and actions
- **expr** fields in ValueRef inputs (dynamic values)
- **validation** expressions in the validation provider
- **forEach** iteration sources

The root variable '_' contains all resolved values. Special variables include __self (current resolver value in transform/validate), __actions (workflow results), __item/__index (forEach).

Use list_cel_functions to see all available CEL functions and evaluate_cel to test expressions.`,
		Examples: []string{
			"when: \"_.environment == 'production'\"\n\n# In inputs:\ninputs:\n  value:\n    expr: \"_.items.filter(x, x.status == 'active')\"",
		},
		SeeAlso: []string{"resolver", "action", "template-functions"},
	},
	// --- forEach ---
	{
		Name:     "foreach",
		Title:    "forEach (Array Iteration)",
		Category: "resolvers",
		Summary:  "Iterate over an array in resolve or transform steps, executing a provider once per element.",
		Explanation: `forEach is supported on both resolve.with and transform.with steps. It is NOT supported on validate.with.

When forEach is present, the provider executes once per element and results are collected into an output array preserving order.

Key difference between phases:
- On resolve steps, forEach.in is REQUIRED (there is no resolved __self value to iterate yet).
- On transform steps, forEach.in defaults to __self (the current value).

Fields:
- item: Variable alias for current element (default: __item always available)
- index: Variable alias for current 0-based index (default: __index always available)
- in: ValueRef for source array (required on resolve, defaults to __self on transform)
- concurrency: Max parallel iterations (0 = unlimited)
- keepSkipped: Retain nil entries for items skipped by when condition (default: false)
- onError: Error handling (fail or continue). Actions only; resolvers ignore this.

Context variables __item and __index are always injected. Custom aliases (item, index fields) are added alongside them.

Filtering: Combine forEach with a step-level 'when' condition to filter arrays. Items where when is false are removed from the output unless keepSkipped is true.`,
		Examples: []string{
			"# Resolve: fan-out HTTP requests\nresolve:\n  with:\n    - provider: http\n      forEach:\n        in:\n          rslvr: urls\n        item: url\n      inputs:\n        url:\n          expr: \"url\"",
			"# Transform: double each number\ntransform:\n  with:\n    - provider: cel\n      forEach:\n        item: num\n      inputs:\n        expression: \"num * 2\"",
		},
		SeeAlso: []string{"resolver", "action", "cel-expression"},
	},
	// --- Testing ---
	{
		Name:     "functional-testing",
		Title:    "Functional Testing",
		Category: "testing",
		Summary:  "Built-in test framework for validating solutions via spec.testing.cases.",
		Explanation: `scafctl includes a functional test framework that runs solution commands in isolated sandboxes and validates results with CEL assertions.

Test cases are defined in spec.testing.cases (or composed from separate files). Each test specifies: command, args, expected exit code, assertions (CEL expressions over output), and file dependencies.

Key features:
- **Sandbox isolation** — each test runs in a temporary directory with only declared files.
- **CEL assertions** — validate output structure and values.
- **Tags** — organize and filter tests (e.g., --tag smoke).
- **Templates** — share common config via extends and test templates (names starting with _).
- **File dependencies** — declare which files the test needs via the files list (supports paths, globs, directories).
- **Shared config (config)** — suite-level env, setup, cleanup, and files via spec.testing.config.

## Test templates and inheritance

Template cases reduce duplication across tests that share files, env vars, or other config. A template is a regular test case whose name starts with '_'. Templates are NOT executed as tests.

Rules:
- Template names must start with '_' (e.g., '_files-base', '_common-env').
- Templates are defined alongside regular cases in spec.testing.cases.
- A test inherits from templates via the 'extends' field, which must be an array: extends: [_files-base].
- Multiple templates can be listed: extends: [_files-base, _common-env] — applied left-to-right.
- Inherited fields are merged; the child test's own fields take precedence.
- Templates can extend other templates (up to 10 levels deep).
- Template cases do not need a command field — they exist only for inheritance.`,
		Examples: []string{
			"spec:\n  testing:\n    cases:\n      smoke-test:\n        description: Verify basic rendering\n        command: [render, solution]\n        exitCode: 0\n        files: [templates/]\n        assertions:\n          - expression: \"size(__output) > 0\"\n            message: Output should not be empty",
			"# Template case (not executed, used for inheritance)\nspec:\n  testing:\n    cases:\n      _files-base:\n        files:\n          - templates/README.md.tpl\n          - templates/docs/guide.md.tpl\n\n      resolve-defaults:\n        extends: [_files-base]\n        command: [run, resolver]\n        args: [-o, json]\n        exitCode: 0\n\n      render-check:\n        extends: [_files-base]\n        command: [render, solution]\n        args: [-r, appName=demo]\n        exitCode: 0",
		},
		SeeAlso: []string{"test-sandbox", "test-assertions", "test-scaffold"},
	},
	{
		Name:     "test-sandbox",
		Title:    "Test Sandbox",
		Category: "testing",
		Summary:  "Isolated temporary directory where each test case executes.",
		Explanation: `Each test runs in its own sandbox — a temporary directory containing only:

1. The solution file itself.
2. Compose files referenced by the solution.
3. Bundle files.
4. Test-specific files declared in the test's 'files' list.

The files list supports three entry types:
- **Plain paths**: 'templates/main.yaml' — copies a single file.
- **Globs**: 'templates/**/*.yaml' — copies all matching files (uses doublestar).
- **Directories**: 'templates/' or 'templates' — recursively copies all files.

Files not declared in the list are NOT available in the sandbox. If a test fails with "file not found", check that the file is listed in the test's files array.`,
		SeeAlso: []string{"functional-testing", "test-scaffold"},
	},
	{
		Name:     "test-scaffold",
		Title:    "Test Scaffold",
		Category: "testing",
		Summary:  "Auto-generate starter test cases from a solution's structure.",
		Explanation: `The scaffold generator analyzes a solution's resolvers, validation rules, and workflow actions to produce starter test cases. It generates:

- A smoke test for resolver resolution with defaults.
- A smoke test for solution rendering.
- A lint test.
- Per-resolver output tests with basic assertions.
- Validation failure tests for resolvers with validation rules.
- Per-action execution tests.

The scaffold also auto-populates the 'files' list based on static analysis of provider inputs (e.g., file provider paths, template references).

Use the CLI test init command or 'generate_test_scaffold' (MCP) to generate.`,
		SeeAlso: []string{"functional-testing", "test-sandbox"},
	},
	{
		Name:     "test-assertions",
		Title:    "Test Assertions",
		Category: "testing",
		Summary:  "CEL expressions that validate test output.",
		Explanation: `Each test case can include assertions — CEL expressions evaluated against the test's output. The special variable __output contains the parsed command output (typically JSON or YAML).

Assertions have two fields:
- **expression** — a CEL expression that must evaluate to true.
- **message** — a human-readable failure message.

For commands that output JSON (e.g., -o json), __output is the parsed object. For plain text output, __output is the raw string.`,
		Examples: []string{
			"assertions:\n  - expression: \"__output.region == 'us-east-1'\"\n    message: Region should default to us-east-1\n  - expression: \"size(__output.items) > 0\"\n    message: Should have at least one item",
		},
		SeeAlso: []string{"functional-testing", "cel-expression"},
	},
	// --- Composition ---
	{
		Name:     "compose",
		Title:    "Solution Composition",
		Category: "structure",
		Summary:  "Merge partial YAML files into a solution using the compose field.",
		Explanation: `The top-level 'compose' field lists relative paths to partial YAML files that are deep-merged into the solution at load time. This enables splitting large solutions into logical modules:

- Separate resolver definitions from workflow actions.
- Keep test cases in their own file.
- Share common configurations across solutions.

Compose files are merged in order — later files override earlier ones for conflicting keys. Array fields are replaced, not concatenated.`,
		Examples: []string{
			"# solution.yaml\napiVersion: scafctl.io/v1\ncompose:\n  - resolvers.yaml\n  - actions.yaml\n  - tests.yaml\nmetadata:\n  name: my-solution",
		},
		SeeAlso: []string{"bundle"},
	},
	{
		Name:     "bundle",
		Title:    "Bundling",
		Category: "structure",
		Summary:  "Package a solution and its file dependencies for catalog publishing.",
		Explanation: `Bundling creates a self-contained archive of a solution and all files it needs. The bundle.include field specifies which files to include (supports globs).

scafctl automatically discovers file dependencies through static analysis of provider inputs (e.g., file paths in the file provider, local sub-solution paths in the solution provider). Use 'bundle.include' to explicitly add files that cannot be detected statically (such as templates or dynamic paths).

**Bundle root boundary** -- All bundled files must reside inside the bundle root directory (the solution file's directory by default, or '--base-dir' / 'base_dir' when overridden). Parent-relative paths ('../...') or symlinks resolving outside the bundle root are rejected during discovery with 'path escapes bundle root' (or 'symlink escapes bundle root').

**Verification** -- Call the 'package_solution' MCP tool (defaults to 'dry_run: true') or run 'scafctl package solution --dry-run' to verify static file discovery, 'bundle.include' glob matches, and bundle root boundaries before publishing. The lint rule 'unbundled-test-file' also warns when test files are not covered by bundle.include patterns.`,
		Examples: []string{
			"bundle:\n  include:\n    - templates/**\n    - configs/*.yaml\n    - tests/**",
		},
		SeeAlso: []string{"compose", "catalog"},
	},
	// --- DAG ---
	{
		Name:     "dag",
		Title:    "Directed Acyclic Graph (DAG)",
		Category: "architecture",
		Summary:  "The dependency graph model used for resolver and action execution ordering.",
		Explanation: `scafctl uses DAGs (Directed Acyclic Graphs) to determine execution order for both resolvers and actions:

- **Resolver DAG** — built from dependsOn declarations and implicit CEL references (_.resolverName). Resolvers with no dependencies execute first, in parallel.
- **Action DAG** — built from dependsOn declarations on actions. Independent actions execute in parallel.

Circular dependencies are detected at lint time (workflow-validation rule) and rejected. Use 'render_solution' with graph_type 'resolver-deps' or 'action-deps' to visualize the DAG.`,
		SeeAlso: []string{"depends-on", "resolver", "action"},
	},
	// --- Catalog ---
	{
		Name:     "catalog",
		Title:    "Solution Catalog",
		Category: "catalog",
		Summary:  "An OCI-backed local and remote registry system for packaging, publishing, discovering, and running reusable solutions and plugins.",
		Explanation: `Catalogs store versioned solution and plugin artifacts (name@version) locally and in remote OCI registries. scafctl includes a built-in 'official' remote catalog at 'oci://ghcr.io/oakwood-commons' alongside your local catalog and any custom registries configured in config.yaml.

Key operations:
- **package solution** ('scafctl package solution' / MCP 'package_solution') -- compose, bundle, verify, and store a solution into the local catalog (use '--dry-run' or 'dry_run: true' to preview without storing).
- **catalog push / catalog pull** ('scafctl catalog push', 'scafctl catalog pull') -- push locally built artifacts to a remote OCI registry or pull remote artifacts into the local catalog.
- **catalog list / catalog search / catalog inspect** -- list local catalog entries, search configured catalogs, and inspect artifact metadata.
- **run solution <name>** ('scafctl run solution <name>' or '<name>@<version>') -- execute a solution directly by catalog name without '-f'.
- **solution provider** -- reference a catalog solution as a nested dependency (source: 'solution-name@version').`,
		SeeAlso: []string{"bundle", "compose"},
	},
	// --- State ---
	{
		Name:     "state",
		Title:    "State Persistence",
		Category: "state",
		Summary:  "Opt-in persistence that saves and replays CLI parameters across solution runs.",
		Explanation: `State persistence lets a solution replay its inputs between executions. When enabled, the CLI parameters ('-r key=value' values) used on each run are saved and automatically replayed on the next run, so the solution produces the same resolver values without re-supplying inputs.

**Configuration** -- add a top-level 'state' block to the solution. Reading and writing are configured separately:
- **enabled** -- literal bool, CEL expression, or template controlling activation. May reference state-independent resolver outputs (rslvr:/expr:/tmpl: with '_.<name>').
- **load** -- where state is READ from before resolvers run: a provider (e.g., file, http) and its inputs. Load never writes.
- **save** -- the list of places state is WRITTEN after a successful run. It is the ONLY write mechanism: nothing is saved unless a save target says so. Each target names its own provider and inputs, or uses 'extends: load' to write back to the load block's provider and inputs (its own inputs merged on top, so it can load from one location and save to another -- e.g. a GitHub target loading from main and committing to a feature branch).

Both are optional: load + save persists across runs; load only is a read-only replay; save only starts from empty state each run; neither does nothing (lint 'empty-state-config').

**Dynamic configuration** -- 'enabled' and 'load.inputs' may reference resolver outputs (rslvr:/expr:/tmpl: with '_.<name>'), so the state file path or the enable flag can be computed from resolved values. Because these fields are evaluated *before* state is loaded, scafctl first runs a minimal "Phase A" -- just the referenced resolvers and their transitive dependencies -- evaluates the fields, loads state, then reuses those Phase-A results in the main run (they are not executed twice). Only *state-independent* resolvers may be referenced: a resolver that reads state (via the 'state' provider) or depends on one that does would be circular and is rejected at load time (lint rules 'state-ref-state-dependent' and 'state-ref-unknown'). Save targets are evaluated after resolvers run and may reference any resolver.

**Lifecycle**:
1. Before resolvers run, the state manager calls the load provider with 'state_load' to read any existing state, then merges the saved parameters with the current CLI parameters (CLI values win on conflict).
2. Resolvers execute normally -- the parameter provider returns the merged (replayed) values -- and immutable values are verified against their locks.
3. For run solution / run action, save targets marked 'checkpoint: true' are written before workflow actions run, so immutable values locked this run survive a later action failure.
4. After a successful run, every enabled save target is written with 'state_save': the merged parameter set plus the locked values of any resolvers marked 'immutable: true'.

**Immutable resolvers** -- mark a resolver 'immutable: true' to lock its resolved value in state after the first run. On later runs the resolver still executes, but its value is compared against the stored value and execution fails if they differ. Use this for non-deterministic values (e.g., UUIDs) that must stay stable across runs. Locks live only in a full-format document, so a solution with immutable resolvers needs a load block and a full-format save target (lint 'state-requires-load' and 'state-requires-full-save').

**Providers** -- file (local JSON; relative paths resolve against the current working directory), http (remote REST API). External providers (e.g., github) can be installed as plugins. Each implements CapabilityState with state_load, state_save, and state_delete operations.

**Save format and parameter narrowing** -- a save target's 'format' controls what shape of the state document it receives: 'full' (default) saves everything (resolvers, fingerprints, command); 'intent' saves a lean, deterministic projection (schemaVersion, metadata.solution/version, parameters, attestation) with no timestamps -- suitable for committing and signing. An intent target's 'parameters.include' / 'parameters.exclude' narrow which parameters it carries, so run-control parameters stay out of a committed intent.

**CLI overrides** -- each flag replaces exactly one half of the configuration. '--state-file PATH' replaces the load block with a read of an existing file; the declared save targets still run, and an 'extends: load' target keeps writing to the load location the solution declared, so the file passed in is never overwritten. '--state-output PATH' replaces every save target with one full-format file. Both force state on for the run (a notice says so when the solution's 'enabled' could have turned it off), and relative paths resolve against the invoking working directory. '--no-state-output' disables saving (immutable values are still verified). '--no-state' disables state entirely. Replaying a document that has parameters but no immutable locks (such as an intent document) through a solution with immutable resolvers fails unless '--allow-missing-locks' is given, because those values would be re-derived and any saved locks replaced.`,
		Examples: []string{
			"# Persist state in a local file; parameters replay automatically\nstate:\n  enabled: true\n  load:\n    provider: file\n    inputs:\n      path: \"my-app-state.json\"\n  save:\n    - extends: load   # write back to the same file (full format)\n\nspec:\n  resolvers:\n    # Locked after the first run -- value is saved and verified on later runs\n    deployment_id:\n      type: string\n      immutable: true\n      resolve:\n        with:\n          - provider: parameter\n            inputs:\n              key: \"deployment_id\"\n    # Mutable -- replayed from saved parameters, overridable via -r\n    region:\n      type: string\n      resolve:\n        with:\n          - provider: parameter\n            inputs:\n              key: \"region\"\n              default: \"us-west-2\"",
			"# Dynamic state config: enable flag and file path come from resolver outputs.\n# app_name/persist_state run in Phase A, then are reused in the main run.\nstate:\n  enabled:\n    rslvr: persist_state\n  load:\n    provider: file\n    inputs:\n      path:\n        expr: \"'state/' + _.app_name + '.json'\"\n  save:\n    - extends: load\n\nspec:\n  resolvers:\n    app_name:\n      type: string\n      resolve:\n        with:\n          - provider: parameter\n            inputs: { key: app_name }\n    persist_state:\n      type: bool\n      resolve:\n        with:\n          - provider: parameter\n            inputs: { key: persist }",
			"# Full state locally, plus a lean signable intent with a run-control param narrowed out.\nstate:\n  enabled: true\n  load:\n    provider: file\n    inputs:\n      path: \".scafctl/state.json\"\n  save:\n    - extends: load\n    - provider: file\n      format: intent\n      parameters:\n        exclude: [\"mode\"]\n      inputs:\n        path: \"intent/sandbox.json\"",
			"# GitHub: load from main, save to the PR branch.\nstate:\n  load:\n    provider: github\n    inputs:\n      owner: { literal: acme }\n      repo: { literal: infra }\n      path: { literal: state/app.json }\n      ref: { literal: main }\n  save:\n    - extends: load\n      inputs:\n        branch: { rslvr: featureBranch }",
		},
		SeeAlso: []string{"resolver", "provider", "cel-expression"},
	},
	// --- Context / authoring ---
	{
		Name:     "context-variables",
		Title:    "Context Variables",
		Category: "context",
		Summary:  "The special variables injected into CEL and Go-template evaluation (_, __self, __item, __plan, __execution, __actions, __cwd, __outputDir, __request, __params, __error, and the Go-template __file* path parts) and the phase each is available in.",
		Explanation: `Beyond the CEL and template functions, scafctl injects a set of *context variables* into expression evaluation. Which variables exist depends on the phase — a variable available in an action is not necessarily available in a resolver. No function list covers these; use the 'list_context_variables' tool for the full, machine-readable matrix (optionally filtered by phase).

**CEL context variables**
- **_** -- map of resolved resolver values (_.region). Available in resolve inputs/when, transform, validate, and action when/inputs, and in the state 'enabled'/'load.inputs' fields (where it holds the Phase-A resolver outputs). Referencing _.other also creates an implicit dependency edge.
- **__self** — the current resolver's in-progress value: the resolved value in transform, the final value in validate, and the current candidate value in a resolve-phase 'until' condition. Not available in a plain resolve provider input.
- **__item / __index** — the current element / zero-based index inside a forEach iteration (resolve or transform).
- **__plan** — pre-execution resolver topology injected before any resolver runs, so a resolver's when/inputs can read __plan["name"].phase, .dependsOn, and .dependencyCount.
- **__execution** — resolver execution metadata available to ACTIONS: __execution.resolvers.<name>.{status,phase,duration,provider,providerVersion,providerSource}, __execution.providerSummary, and __execution.summary.
- **__actions** — results of completed actions, available to downstream ACTIONS: __actions.<name>.{results,status,provider,providerVersion,providerSource}.
- **__cwd** -- the caller's original invoking working directory, captured before any bundle extraction or directory switch. Available in resolver phases (resolve, transform, validate, forEach) and actions, in both CEL (__cwd) and Go templates ({{ .__cwd }}). Useful when a packaged catalog solution's resolver inspects files in the caller's directory while relative bundle asset paths still resolve against the extracted bundle directory, or when --output-dir redirects action output. Empty when running on the multi-tenant API server.
- **__outputDir** -- the effective target output directory during ACTION and workflow OUTPUT phases (--output-dir / output_dir > action.outputDir > spec.workflow.defaultOutputDir > caller CWD), in both CEL (__outputDir) and Go templates ({{ .__outputDir }}). Empty when running on the multi-tenant API server. Do not prepend __outputDir to file/directory 'path' or 'basePath' inputs, which resolve against it automatically.
- **__request** -- sanitized inbound HTTP request metadata on the API server, with a portable CLI/unauthenticated default (authenticated: false, empty strings, and empty {} maps for headers and claims). Exposes .authenticated, .callerType ("user", "app", or ""), .method, .path, .requestId, .clientIp, .headers (lowercase map of headers listed in apiServer.requestContext.allowedHeaders), and .claims (verified OIDC claims, with email/name gated behind apiServer.requestContext.includePII: true). Available across resolver phases, forEach, actions, and error conditions in both CEL (__request) and Go templates ({{ .__request }}).
- **__params** -- CLI parameters (-r key=value), available in state configuration expressions only (state.enabled, state.load.inputs, and save target inputs and enabled), in CEL and Go templates. Load-time fields see the raw CLI parameters; save targets see the merged (replayed plus CLI) set. Unlike _ (resolver outputs), __params is always populated.
- **__error** — the error bound in failure contexts (continueOnError conditions and messages.error). Its shape is context-dependent: in RESOLVER contexts it is a string (__error.contains("...")); in ACTION contexts it is a structured map with message, type, statusCode, exitCode, attempt, and maxAttempts (e.g. __error.message.contains("..."), __error.statusCode == 503, or __error.type == "exec").

**Go-template availability** -- most of these (_, __self, __item, __index, __actions, __cwd, __outputDir, __request, __execution) are injected into BOTH CEL and Go-template evaluation, so {{ ._.region }}, {{ .__self }}, {{ .__outputDir }}, {{ .__request.authenticated }}, and {{ .__item }} also work. __plan, __params, and __error are CEL-only; the __file* path parts below are Go-template only.

**Go-template file-generation variables** (available in the file provider's outputPath during directory -> render-tree -> write-tree generation): __filePath, __fileName, __fileStem, __fileExtension, __fileDir -- injected without a leading dot and accessed in templates as {{ .__fileStem }} etc., used to rename or restructure output files (e.g. strip a .tpl suffix).

Decision guide: prefer _.other to reference another resolver (it also wires the dependency); use __self only to talk about the value currently being built.`,
		Examples: []string{
			"# __self in a transform, __plan in a resolver when\nresolvers:\n  name:\n    resolve:\n      with:\n        - provider: parameter\n          inputs: { key: name, default: world }\n    transform:\n      with:\n        - provider: cel\n          inputs: { expression: \"__self.trim()\" }\n  gated:\n    when: '__plan[\"name\"].phase == 1'\n    resolve:\n      with:\n        - provider: static\n          inputs: { value: ok }",
		},
		SeeAlso: []string{"cel-expression", "resolver", "action", "foreach", "go-template-provider"},
	},
	{
		Name:     "phase-execution",
		Title:    "Resolver Phase Execution",
		Category: "context",
		Summary:  "How the resolve, transform, and validate phases actually execute at runtime — ordering, fallback, and fatality — which the schema shape does not describe.",
		Explanation: `A resolver runs up to three phases with distinct runtime behavior:

**resolve** — the 'with' steps are tried in order and the FIRST step that produces a value wins and stops the chain; a step that fails is treated as a fallback and evaluation continues to the next step. An optional 'until' condition (which can read __self) can stop earlier. This makes 'with' a lazy fallback chain across multiple sources (for example: parameter first, environment variable second, static default last; when there is no intermediate source, set 'default' directly on the parameter step).

**transform** — steps run SEQUENTIALLY, each seeing the previous value via __self. Transform steps default to FAIL on error (a broken transform is fatal to that resolver).

**validate** — all inline rules are evaluated and their failures are AGGREGATED (you see every failure, not just the first). Validation is NON-FATAL by default: the value is still returned and dependents still run, with failures reported as diagnostics. Rules that reference only the owning resolver (via __self) run inline; rules that reference another resolver (via _.other) are deferred until after all resolvers resolve and do NOT add edges to the resolution DAG (so two resolvers can validate against each other without a false cycle).

**forEach** — 'in' is required on a resolve step but defaults to __self on a transform step; the body runs once per element with __item and __index bound.

**DAG** — resolvers are topologically sorted into phases from explicit dependsOn plus implicit CEL/template references; cycles in resolve/transform/when are rejected at lint.`,
		Examples: []string{
			"# resolve = first-success fallback chain across multiple sources\nresolvers:\n  region:\n    resolve:\n      with:\n        - provider: parameter\n          inputs: { key: region }\n        - provider: env\n          inputs: { name: AWS_REGION }\n        - provider: static\n          inputs: { value: us-east-1 }",
		},
		SeeAlso: []string{"resolver", "foreach", "dag", "cel-expression"},
	},
	{
		Name:     "cel-cost-model",
		Title:    "CEL Cost Model",
		Category: "context",
		Summary:  "How scafctl bounds CEL evaluation cost, the per-solution override, and the anti-patterns that blow the budget.",
		Explanation: `Every CEL expression is evaluated under a cost limit to guard against runaway or malicious expressions. The default limit is 1,000,000 cost units. When an expression exceeds the limit, evaluation fails with a diagnostic showing the actual cost versus the limit.

**Overriding** — a solution may raise or lower its own limit via spec.options.cel.costLimit (0 = use the global default). The EFFECTIVE limit is min(solution, global): a solution can lower the ceiling but cannot exceed the operator-configured global. When global limiting is disabled (global = 0), solution overrides are ignored.

**Anti-patterns** (conceptual — cost grows with data size):
- Nested comprehensions over large lists (list.filter(...).map(...) where both are large) are roughly O(n*m); narrow the list before joining.
- Repeated re-computation of the same sub-expression; use cel.bind to compute once.

Keep expressions small and push heavy shaping into transform steps or dedicated resolvers. See 'list_cel_functions' for the available functions.`,
		Examples: []string{
			"spec:\n  options:\n    cel:\n      costLimit: 2000000\n  resolvers:\n    example:\n      resolve:\n        with:\n          - provider: cel\n            inputs: { expression: \"_.items.filter(i, i.active).size()\" }",
		},
		SeeAlso: []string{"cel-expression", "authoring-workflow"},
	},
	{
		Name:     "template-dependency-inference",
		Title:    "Go-Template Dependency Inference",
		Category: "context",
		Summary:  "How scafctl decides whether a Go-template accessor is a resolver reference, a data-input key, or a forEach alias — and why unknown accessors silently render empty.",
		Explanation: `A Go template's root namespace is the UNION of three sources:

1. Resolver values — every resolver in the solution.
2. The step's 'data' input keys — variables passed explicitly to the template.
3. forEach aliases — the item/index bindings when the step iterates.

Accessor rules:
- {{ ._.name }} is ALWAYS a resolver reference (and creates a dependency edge).
- {{ .field }} is a resolver dependency only when there is no matching 'data' key and it is not a forEach alias.
- When 'data' is present with statically-known keys, matching keys resolve to the data value; unknown keys still resolve against resolver data.
- When the data keys are not statically knowable, the whole root is treated as the data context.
- {{ .__* }} accessors are special context variables, never dependencies.

Because Go templates default to rendering a missing key as empty, a typo'd accessor silently blanks out rather than erroring. The 'template-unknown-accessor' lint rule (WARNING) flags a root accessor that is neither a resolver, a data key, nor an alias. Use 'extract_resolver_refs' to see the inferred references and 'explain_lint_rule template-unknown-accessor' for details.`,
		Examples: []string{
			"# .env comes from data; ._.region is a resolver reference\nresolve:\n  with:\n    - provider: go-template\n      inputs:\n        data: { env: prod }\n        template: \"{{ .env }}-{{ ._.region }}\"",
		},
		SeeAlso: []string{"go-template-provider", "depends-on", "resolver"},
	},
	{
		Name:     "snapshot-masking",
		Title:    "Snapshot Masking",
		Category: "context",
		Summary:  "How golden/snapshot functional tests normalize volatile output via built-in presets and custom masks so runs stay deterministic.",
		Explanation: `Snapshot tests compare a solution's output against a stored golden file. Because output often contains volatile regions (timestamps, UUIDs, sandbox paths), scafctl masks those regions before comparison.

**Built-in presets** — 'timestamp', 'uuid', and 'sandbox' are enabled by default. Additional presets ('email', 'ipv4', 'mac') are opt-in. Toggle presets in a test case with masks: [{use: <name>}], and disable a default with {use: <name>, disabled: true}.

**Custom masks** — provide {name, pattern, placeholder, path} to normalize solution-specific volatile content.

**Snapshot source** — snapshotSource: stdout (default) compares captured output; snapshotSource: files compares the rendered file tree (required when a mask is scoped with 'path').

**Updating goldens** — run tests with --update-snapshots to regenerate the stored baselines after an intentional change.

In the test report, a case shown as PASS* is a RELAXED pass: it passed but masks loosened snapshot fidelity, so a masked region was not compared literally. See 'functional-testing' and 'get_solution_schema' for the full spec.testing.cases shape.`,
		Examples: []string{
			"spec:\n  testing:\n    cases:\n      render:\n        description: renders with volatile ids masked\n        command: [run, resolver]\n        snapshotSource: files\n        masks:\n          - name: build-id\n            pattern: \"build-[0-9]+\"\n            placeholder: \"build-<ID>\"",
		},
		SeeAlso: []string{"functional-testing", "test-assertions", "test-sandbox"},
	},
	{
		Name:     "authoring-workflow",
		Title:    "Authoring Workflow",
		Category: "context",
		Summary:  "The recommended MCP tool loop and provider selection hierarchy for authoring a solution: scaffold -> select deterministic providers & verify shapes -> preview -> lint -> test -> run.",
		Explanation: `When authoring a solution with AI assistance, drive the scafctl MCP tools in this order rather than hand-writing YAML and guessing:

1. **Scaffold** -- 'scaffold_solution' generates a valid skeleton to start from.
2. **Select providers & verify shapes ("what")** -- 'get_solution_schema' and 'explain_kind' for the spec; 'list_providers' and 'get_provider_schema' for provider inputs/outputs. Never guess field or provider names, and follow this selection order:
   - **Deterministic built-in and official providers first** (http, git, github, directory, file, env, metadata, parameter, cel, validation, oci, cosign) -- typed schemas, cross-platform, and API-compatible.
   - **Native workflow control flow** (when, forEach, dependsOn, validate) instead of shell if/case blocks, for loops, or uname/GOHOSTOS OS-detection snippets.
   - **exec strictly as the fallback relief valve** for external CLIs without a dedicated provider (go, npm, golangci-lint, goreleaser, terraform); disabled by default on the API server.
3. **Check expressions in isolation** -- 'validate_expression', 'evaluate_cel', and 'evaluate_go_template' before wiring them in.
4. **Preview** -- 'preview_resolvers' (use the resolver argument to focus on one) to confirm resolved values; 'preview_action' or 'dry_run_solution' to preview the action graph without side effects.
5. **Lint** -- 'lint_solution' to validate structure (including 'prefer-provider-over-exec' warnings on shell stand-ins); 'list_lint_rules' and 'explain_lint_rule' to resolve findings.
6. **Test** -- 'generate_test_scaffold' then 'run_solution_tests' for functional tests.
7. **Run** -- 'get_run_command' for the exact CLI invocation.

For the runtime evaluation environment these tools operate against, see 'context-variables' and 'phase-execution'. These tools are the source of truth for schemas, functions, and providers -- reference them rather than relying on static copies, which drift.`,
		SeeAlso: []string{"resolver", "provider", "functional-testing", "context-variables", "phase-execution"},
	},
	// --- Security ---
	{
		Name:     "network-policy",
		Title:    "Network Policy (SSRF Protection)",
		Category: "security",
		Summary:  "Which destination addresses a solution's HTTP requests may reach, enforced when the connection is opened.",
		Explanation: `Every solution-controlled HTTP request scafctl makes -- the http provider, parameter fetches, ` + "`fetch:`" + ` flag values, and solution URLs -- is checked against a destination-address policy. (Some internal scafctl subsystems -- catalog enumeration and OAuth2 handlers, for example -- use their own plain HTTP clients for scafctl's own outbound calls and are not gated by this policy.)

Private, loopback, link-local and CGNAT addresses are blocked by default. This prevents a solution from probing internal services or reading cloud instance credentials.

**The check runs at dial time, against the resolved address**, not against the text of the URL. A hostname that resolves into private space is therefore blocked too, as is a redirect that lands there. There is no window between the check and the connection, so DNS rebinding does not defeat it.

Configuration (in the application config file, not the solution):

- ` + "`httpClient.allowedPrivateCIDRs`" + ` -- the preferred control. Lists the ranges that may be reached, as CIDR blocks ("10.42.0.0/16") or bare addresses ("10.42.7.9"). Everything else stays blocked.
- ` + "`httpClient.allowPrivateIPs`" + ` -- opens every private range at once. Blunt; prefer the list above. When both are set, allowedPrivateCIDRs WINS and narrows access to just the listed ranges.
- ` + "`httpClient.trustedProxy`" + ` -- controls whether ambient proxy routing (` + "`HTTP_PROXY`/`HTTPS_PROXY`" + `) is enabled. When unset, CLI invocations (including local stdio MCP) default to true so workstation proxies work out of the box, while API servers (` + "`serve`" + `), remote HTTP/SSE MCP, and direct library usage default to false (fail closed) because a proxied request is dialed to the proxy rather than the target. Set false to disable proxy routing in CLI mode, or true on a server only once the configured proxy is known to enforce an equivalent policy itself.
- ` + "`httpClient.trustProxyResolution`" + ` -- once proxy routing is active, controls whether a proxied target that cannot resolve locally via DNS may proceed. Uses the same mode default when unset: true in CLI/stdio MCP mode, false (fail closed) in server and library modes.

**Cloud metadata addresses can never be permitted via direct policy settings.** 169.254.169.254, 169.254.170.23 (EKS Pod Identity), and 100.100.100.200 (Alibaba) are blocked under every ` + "`allowPrivateIPs`" + `/` + "`allowedPrivateCIDRs`" + ` configuration, because reaching them yields instance credentials. When proxy routing is active (` + "`httpClient.trustedProxy`" + `, optionally with ` + "`httpClient.trustProxyResolution`" + `), the metadata guarantee for proxied requests depends on that proxy enforcing its own egress policy rather than on this client.

A blocked request reports 'blocked by SSRF policy' and names the setting that would permit it. If a solution fails this way, the destination was reaching private address space -- decide whether that was intended before widening the policy.`,
		Examples: []string{
			"# config.yaml -- reach one internal range, nothing else\nhttpClient:\n  allowedPrivateCIDRs:\n    - 10.42.0.0/16",
		},
		SeeAlso: []string{"provider", "catalog"},
	},
	{
		Name:     "credentials",
		Title:    "Credentials (scrt: and tkn: ValueRefs)",
		Category: "security",
		Summary:  "Inject host secrets and auth-handler tokens into any provider input with automatic stream, output, error, and dry-run redaction.",
		Explanation: `Any ValueRef input across resolvers, workflow actions, reusable calls (spec.calls), state backends, and standalone 'run provider' calls can bind a credential directly without shelling out to child CLI processes:

- ` + "`scrt: <name>`" + ` reads a user secret from the encrypted host secret store. Reserved internal namespaces (` + "`scafctl.*`" + ` and custom embedder prefixes) are denied so auth session state stays isolated.
- ` + "`tkn: <handler>`" + ` (shorthand) or ` + "`tkn: { handler, scope, profile, hostname, minValidFor }`" + ` mints a fresh access token from a registered or auto-fetched official auth handler (` + "`github`" + `, ` + "`gcp`" + `, ` + "`entra`" + `, ` + "`openshift`" + `, etc.).

Both forms work on top-level inputs (such as ` + "`password`" + `) and inline inside nested maps and arrays (such as ` + "`exec`" + ` ` + "`inputs.env`" + ` or ` + "`http`" + ` ` + "`inputs.headers`" + `).

**Automatic defense-in-depth redaction:**
1. **Late-bound action deferral:** Action inputs containing ` + "`scrt:`" + ` or ` + "`tkn:`" + ` are deferred until the action actually executes. ` + "`render solution`" + `, ` + "`--dry-run`" + `, and ` + "`preview_action`" + ` emit symbolic summaries (` + "`scrt:npm-token`" + `, ` + "`tkn:github`" + `) without touching keyrings or minting tokens.
2. **Stream, output, and error scrubbing:** Resolved secret values (including individual lines of multi-line PEM keys) are scrubbed to ` + "`[REDACTED]`" + ` across streaming terminal output (even when split across chunk boundaries), provider warnings/metadata, action ` + "`inputs`" + ` and ` + "`results`" + `, non-sensitive resolver outputs, fingerprint hashes, and error messages.
3. **CI log masking:** When ` + "`GITHUB_ACTIONS=true`" + `, ` + "`::add-mask::`" + ` commands are emitted before provider execution.
4. **Sensitive resolvers:** When a resolver legitimately transforms and forwards a credential to downstream steps, mark the resolver ` + "`sensitive: true`" + ` (enforced by the ` + "`unmarked-sensitive-credential-resolver`" + ` lint warning).`,
		Examples: []string{
			"spec:\n  workflow:\n    actions:\n      publish:\n        provider: exec\n        inputs:\n          command: npm publish\n          env:\n            NPM_TOKEN:\n              scrt: npm-token\n            GH_TOKEN:\n              tkn: github\n      deploy-cluster:\n        provider: exec\n        inputs:\n          command: oc whoami\n          env:\n            OC_TOKEN:\n              tkn:\n                handler: openshift\n                hostname: prod-east\n                minValidFor: 5m",
		},
		SeeAlso: []string{"provider", "action", "resolver", "network-policy"},
	},
}
