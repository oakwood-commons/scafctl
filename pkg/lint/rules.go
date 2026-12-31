// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"fmt"
	"sort"
	"strings"
)

// RuleMeta describes a single lint rule, including its severity, category,
// and human-readable guidance. This is the authoritative source of truth
// for lint rule metadata — both the linter and the MCP server derive
// their knowledge from this registry.
type RuleMeta struct {
	// Rule is the kebab-case rule identifier used in Finding.RuleName.
	Rule string `json:"rule" yaml:"rule"`

	// Severity is one of "error", "warning", or "info".
	Severity string `json:"severity" yaml:"severity"`

	// Category groups related rules (e.g. "structure", "naming", "provider").
	Category string `json:"category" yaml:"category"`

	// Description is a short summary of what the rule checks.
	Description string `json:"description" yaml:"description"`

	// Why explains the rationale for the rule.
	Why string `json:"why" yaml:"why"`

	// Fix gives concrete instructions for resolving a finding.
	Fix string `json:"fix" yaml:"fix"`

	// Fixable reports whether findings for this rule can be resolved
	// automatically via 'validate --fix'. It is derived from the fixer registry
	// (see fix.go) rather than stored statically, so it never drifts from the
	// set of rules that actually have a registered auto-fixer. It is always
	// serialized (no omitempty) so the output schema is stable (fixable:
	// true|false) for CLI/MCP consumers.
	Fixable bool `json:"fixable" yaml:"fixable"`

	// Examples optionally provide sample YAML or commands.
	Examples []string `json:"examples,omitempty" yaml:"examples,omitempty"`
}

// KnownRules is the canonical registry of all lint rules.
// Every addFinding call in lint.go MUST use a key from this map.
var KnownRules = map[string]RuleMeta{
	"deprecated-field": {
		Rule:        "deprecated-field",
		Severity:    string(SeverityWarning),
		Category:    "deprecation",
		Description: "A field that has been marked deprecated is used. The solution still works, but the field will be removed in a future major version.",
		Why:         "Deprecated fields are retained for backward compatibility but should be migrated to their replacement. Keeping them increases the risk of breakage when the field is eventually removed.",
		Fix:         "Replace the deprecated field with the suggested replacement field. Run get_solution_schema to see the replacement, or check the field's [DEPRECATED] marker.",
		Examples: []string{
			"# Deprecated:\n- provider: http\n  onError: continue\n\n# Replacement:\n- provider: http\n  continueOnError: true",
		},
	},
	"deprecated-field-conflict": {
		Rule:        "deprecated-field-conflict",
		Severity:    string(SeverityError),
		Category:    "deprecation",
		Description: "Both a deprecated field and its replacement are set on the same object.",
		Why:         "When both are present the replacement takes precedence at runtime and the deprecated field is silently ignored, which is confusing and error-prone.",
		Fix:         "Remove the deprecated field and keep only its replacement.",
		Examples: []string{
			"# Conflict (remove onError):\n- provider: http\n  onError: continue\n  continueOnError: true",
		},
	},
	"empty-solution": {
		Rule:        "empty-solution",
		Severity:    string(SeverityError),
		Category:    "structure",
		Description: "The solution has no resolvers defined under spec.resolvers and no workflow defined under spec.workflow.",
		Why:         "A solution must have at least resolvers or a workflow to be useful. Without either, there's nothing to execute.",
		Fix:         "Add at least one resolver under spec.resolvers or define a workflow with actions under spec.workflow.actions.",
		Examples: []string{
			"spec:\n  resolvers:\n    greeting:\n      type: string\n      resolve:\n        with:\n          - provider: static\n            inputs:\n              value: Hello World",
		},
	},
	"reserved-name": {
		Rule:        "reserved-name",
		Severity:    string(SeverityError),
		Category:    "naming",
		Description: "A resolver uses a reserved name that conflicts with built-in variables.",
		Why:         "Names like '__actions', '__cwd', '__outputDir', '__error', '__item', '__index', '__request', and '_' are reserved for internal use in CEL expressions and forEach iterations.",
		Fix:         "Rename the resolver to avoid reserved names. Use descriptive names like 'user-input' or 'api-response' instead.",
		Examples:    []string{"Reserved names: __actions, __cwd, __outputDir, __error, __item, __index, __request, _"},
	},
	"hyphenated-name": {
		Rule:        "hyphenated-name",
		Severity:    string(SeverityWarning),
		Category:    "naming",
		Description: "A resolver name contains hyphens, which require bracket notation in CEL expressions.",
		Why:         "Hyphens in resolver names require quoting in CEL: _[\"my-resolver\"] instead of _.myResolver. This is more verbose and error-prone for both humans and AI agents.",
		Fix:         "Use camelCase for CEL-friendly access: myResolver instead of my-resolver. The 'validate --fix' command renames hyphenated resolvers automatically (updating every reference); 'refactor rename resolver <old> <new>' renames a single resolver.",
		Examples: []string{
			"# Hyphenated (requires quoting in CEL):\nresolvers:\n  my-service:\n    ...\n# Access: _[\"my-service\"]\n\n# camelCase (direct CEL access):\nresolvers:\n  myService:\n    ...\n# Access: _.myService",
		},
	},
	"unused-resolver": {
		Rule:        "unused-resolver",
		Severity:    string(SeverityWarning),
		Category:    "usage",
		Description: "A resolver is defined but never referenced by any other resolver, action input, when clause, or expression. Severity is context-dependent: internal: true resolvers are always WARNING; public resolvers are INFO in workflow-less solutions, toolbox workflows where every action sets explicit: true, and unbundled task/action files, and WARNING when a default workflow exists.",
		Why:         "Unused resolvers add complexity and often indicate a typo in a reference or leftover configuration. Resolvers marked 'internal: true' are excluded from default resolver output and always warn when unreferenced. Public ('internal: false') terminal resolvers, by contrast, are the intended 'run resolver <name>' query outputs in workflow-less solutions, in toolbox workflows where all actions set 'explicit: true' (with no 'finally' phase), and in unbundled task/action files ('actions.yaml', 'actions.yml', 'taskfile.yaml', 'taskfile.yml' without 'bundle.include'), so they are reported at INFO instead of WARNING. An explicit but empty 'workflow: {}' counts as having a workflow and stays at WARNING.",
		Fix:         "Remove the unused resolver, reference it in an action input (rslvr: resolverName), use it in a CEL expression (_.resolverName), or add it to dependsOn. For public query resolvers in workflow-less, all-explicit toolbox, or unbundled task/action files, no action is needed -- the INFO finding is informational; mark internal helper resolvers 'internal: true' so accidental orphans still warn.",
	},
	"unknown-resolver-reference": {
		Rule:        "unknown-resolver-reference",
		Severity:    string(SeverityError),
		Category:    "dependency",
		Description: "An unambiguous resolver reference (hard CEL access _.name / _[\"name\"], an explicit rslvr: reference, or an explicit template accessor {{ ._.name }} / {{ ._name }}) names a resolver that is not defined.",
		Why:         "The reference cannot resolve, so building the dependency graph fails at run time with \"depends on X but X wasn't present\". Reporting it at lint time surfaces the typo without executing the solution. Only unambiguous references are checked: bare Go-template accessors ({{ .field }}) are covered by template-unknown-accessor (which understands data-key and forEach-alias scope), and optional access (_.?name) by undefined-optional-reference. Engine-injected context keys are exempt: the entire `__` namespace (__actions, __item, __index, __error, __plan, ...) is reserved for the engine and is never a resolver name.",
		Fix:         "Define a resolver with the referenced name, fix the typo, or switch to optional access (_.?name, paired with .orValue(...)) if the value may legitimately be absent.",
		Examples: []string{
			"# Typo -- 'greetng' is not defined:\nresolvers:\n  greeting:\n    resolve:\n      with:\n        - provider: static\n          inputs:\n            value: \"hello\"\n  consumer:\n    resolve:\n      with:\n        - provider: cel\n          inputs:\n            expression: '_.greetng'   # -> unknown-resolver-reference",
		},
	},
	"missing-provider": {
		Rule:        "missing-provider",
		Severity:    string(SeverityError),
		Category:    "provider",
		Description: "A resolver step (resolve, transform, or validate) or action references a provider that is not built in, not an official provider, and not declared in bundle.plugins.",
		Why:         "Built-in providers are compiled into the binary and official providers resolve implicitly from the official catalog by short name. Every other provider must be declared in bundle.plugins, otherwise build and run cannot locate it. A declared entry without a source resolves through the configured catalog chain (first match); source.registry pins it to one catalog. Under --strict official providers must be declared too. settings.disableOfficialProviders and settings.disableOfficialCatalog do not change lint findings: they describe the machine, not the solution, and are enforced when the solution runs. This usually indicates a typo or a missing bundle.plugins entry.",
		Fix:         "Fix the provider name (use list_providers and list_official_providers to see available names), or declare the provider in bundle.plugins. The finding's suggestion is a paste-ready entry; add source.registry to pin the catalog or source.built: true for a locally built plugin.",
		Examples: []string{
			"# Wrong -- my-provider is not built in, not official, and not declared:\nspec:\n  resolvers:\n    data:\n      resolve:\n        with:\n          - provider: my-provider\n\n# Correct -- declare it; it resolves through the catalog chain:\nbundle:\n  plugins:\n    - name: my-provider\n      kind: provider\n      version: \"^1.0.0\"\n\n# Hardened -- pin it to one configured catalog:\nbundle:\n  plugins:\n    - name: my-provider\n      kind: provider\n      version: \"^1.0.0\"\n      source:\n        registry: ghcr.io/my-org/providers\n\n# Official providers (e.g. exec, github, hcl) need no entry:\nspec:\n  resolvers:\n    parsed:\n      resolve:\n        with:\n          - provider: hcl",
		},
	},
	"builtin-in-bundle-plugins": {
		Rule:        "builtin-in-bundle-plugins",
		Severity:    string(SeverityWarning),
		Category:    "bundle",
		Description: "A bundle.plugins entry references a built-in provider that is compiled into the binary.",
		Why:         "Built-in providers (cel, file, http, static, etc.) are always pre-registered and do not need to be declared in bundle.plugins. Declaring them is unnecessary because the plugin fetcher silently skips built-in entries before catalog resolution.",
		Fix:         "Remove the built-in provider entry from bundle.plugins. Built-in providers are always available without an explicit plugin declaration.",
		Examples: []string{
			"# Wrong -- cel is a builtin:\nbundle:\n  plugins:\n    - name: cel\n      kind: provider\n      version: \"1.0.0\"\n\n# Correct -- only declare external plugins:\nbundle:\n  plugins:\n    - name: aws-provider\n      kind: provider\n      version: \"^1.5.0\"",
		},
	},
	"call-not-found": {
		Rule:        "call-not-found",
		Severity:    string(SeverityError),
		Category:    "call",
		Description: "A resolve/transform/validate step or action sets 'call' to a name that is not defined under spec.calls.",
		Why:         "The call cannot be expanded at runtime if the referenced definition does not exist. This is usually a typo or a missing definition.",
		Fix:         "Add the definition under spec.calls, or correct the 'call' name to match an existing definition. Run get_solution_schema to see the calls section.",
		Examples: []string{
			"spec:\n  calls:\n    getUser:\n      provider: http\n      inputs:\n        uri: {tmpl: 'https://api/users/{{ .args.id }}'}\n      args:\n        id: {type: string, required: true}\n  resolvers:\n    user:\n      resolve:\n        with:\n          - call: getUser\n            args: {id: {literal: '1'}}",
		},
	},
	"call-provider-exclusive": {
		Rule:        "call-provider-exclusive",
		Severity:    string(SeverityError),
		Category:    "call",
		Description: "A step or action sets both 'call' and 'provider'. Exactly one may be set.",
		Why:         "A host either invokes a reusable call definition (which supplies the provider) or names a provider directly. Setting both is ambiguous.",
		Fix:         "Remove 'provider' when using 'call', or remove 'call' when naming a provider directly.",
	},
	"call-args-without-call": {
		Rule:        "call-args-without-call",
		Severity:    string(SeverityError),
		Category:    "call",
		Description: "A step or action sets 'args' but has no 'call'. Arguments have nowhere to bind without a call.",
		Why:         "The 'args' block only applies to a call invocation. Without 'call', the arguments are silently ignored, which is almost always a mistake.",
		Fix:         "Add a 'call' referencing a definition, or remove the 'args' block.",
	},
	"call-missing-arg": {
		Rule:        "call-missing-arg",
		Severity:    string(SeverityError),
		Category:    "call",
		Description: "A call site does not supply a required argument declared by the call definition.",
		Why:         "Required arguments must be supplied at every call site; a missing one fails at bind time.",
		Fix:         "Supply the required argument under 'args', or make the argument optional (add a default) in the definition.",
	},
	"call-unknown-arg": {
		Rule:        "call-unknown-arg",
		Severity:    string(SeverityError),
		Category:    "call",
		Description: "A call site supplies an argument name that the call definition does not declare.",
		Why:         "Unknown arguments are rejected at bind time and usually indicate a typo in the argument name.",
		Fix:         "Correct the argument name to match a declared arg, or declare the argument under the definition's 'args'.",
	},
	"call-definition-resolver-ref": {
		Rule:        "call-definition-resolver-ref",
		Severity:    string(SeverityError),
		Category:    "call",
		Description: "A call definition input references a solution resolver via _.resolverName.",
		Why:         "Call definitions are strictly isolated: their inputs may reference only their declared args plus always-available globals. Reaching into a solution resolver breaks isolation, makes the definition impossible to reason about on its own, and injects hidden dependency edges that change scheduling for every call site.",
		Fix:         "Pass the value in as a declared argument: add it under the definition's 'args' and supply it at each call site via 'args'.",
	},
	"invalid-expression": {
		Rule:        "invalid-expression",
		Severity:    string(SeverityError),
		Category:    "expression",
		Description: "A CEL expression (in a 'when' clause or 'expr' input) has a syntax error and cannot be parsed.",
		Why:         "Invalid CEL expressions will cause runtime failures. Common issues include missing quotes around strings, unbalanced parentheses, and using unknown functions.",
		Fix:         "Use validate_expression with type 'cel' to check the expression syntax. Use list_cel_functions to see available functions. Use evaluate_cel to test the expression with sample data.",
	},
	"orvalue-on-non-optional": {
		Rule:        "orvalue-on-non-optional",
		Severity:    string(SeverityError),
		Category:    "expression",
		Description: "A CEL expression calls '.orValue(...)' on a provably non-optional (concrete) value, such as '__self.orValue([])' or '_.field.orValue(\"\")'.",
		Why:         "orValue() only has an overload on CEL optional types. Calling it on a concrete value (a plain identifier or field-access chain) has no matching overload and fails at runtime, even though the expression parses and lints for syntax. This commonly happens when an optional marker ('.?') is dropped during editing or conversion.",
		Fix:         "Make the receiver optional so orValue() applies (e.g. '_.?field.orValue(\"\")' or '_[?\"field\"].orValue(\"\")'), or remove '.orValue(...)' and supply the fallback another way (e.g. a ternary or a separate resolver source).",
	},
	"invalid-template": {
		Rule:        "invalid-template",
		Severity:    string(SeverityError),
		Category:    "template",
		Description: "A Go template (in a 'tmpl' input) has a syntax error and cannot be parsed.",
		Why:         "Invalid Go templates will cause runtime failures. Common issues include unclosed actions (missing '}}'), unclosed control blocks (if/range/with without end), and unknown functions.",
		Fix:         "Use validate_expression with type 'go-template' to check the template syntax. Use evaluate_go_template to test the template with sample data.",
	},
	"invalid-function": {
		Rule:        "invalid-function",
		Severity:    string(SeverityError),
		Category:    "functions",
		Description: "A solution-author-defined template function (spec.functions) is invalid: bad name, collision with a built-in function, missing or ambiguous body (must set exactly one of cel/template), invalid body, a parameter error, or a call-graph cycle.",
		Why:         "Invalid function definitions fail solution loading. Reporting each problem as a finding lets a single lint pass surface every issue at once instead of one at a time.",
		Fix:         "Give the function a unique, non-built-in identifier name; set exactly one of cel or template; ensure parameters have valid unique names and known types; and avoid template bodies that call each other cyclically.",
	},
	"invalid-dependency": {
		Rule:        "invalid-dependency",
		Severity:    string(SeverityError),
		Category:    "dependency",
		Description: "An action's dependsOn references an action name that does not exist in the workflow.",
		Why:         "Actions with invalid dependencies cannot be scheduled for execution. This usually indicates a typo in the action name.",
		Fix:         "Check the action names in spec.workflow.actions and ensure all dependsOn references match exactly. Names are case-sensitive.",
	},
	"resolver-undefined-dependency": {
		Rule:        "resolver-undefined-dependency",
		Severity:    string(SeverityError),
		Category:    "dependency",
		Description: "A resolver's dependsOn entry references a resolver that does not exist, is empty, or is a self-reference.",
		Why:         "An undefined dependsOn target breaks dependency-graph construction. Reporting it as a finding (rather than aborting the load) lets a single lint pass surface every problem at once instead of revealing them one at a time.",
		Fix:         "Define a resolver with the referenced name, fix the typo, or remove the invalid dependsOn entry. Names are case-sensitive.",
	},
	"undefined-optional-reference": {
		Rule:        "undefined-optional-reference",
		Severity:    string(SeverityInfo),
		Category:    "dependency",
		Description: "An optional CEL reference (_.?name or _[?\"name\"]) targets a resolver that is not defined.",
		Why:         "Optional access never blocks loading -- the value simply resolves to absent -- so a typo in an optional reference passes silently and the fallback is always used. This surfaces the undefined target without failing the lint.",
		Fix:         "Define a resolver with the referenced name, or remove the optional reference if the value is intentionally always absent.",
	},
	"empty-workflow": {
		Rule:        "empty-workflow",
		Severity:    string(SeverityWarning),
		Category:    "structure",
		Description: "A workflow section is defined (spec.workflow) but contains no actions.",
		Why:         "An empty workflow serves no purpose. If you only need resolvers, remove the workflow section entirely.",
		Fix:         "Either add actions under spec.workflow.actions or remove spec.workflow entirely if you only need resolvers.",
	},
	"finally-with-foreach": {
		Rule:        "finally-with-foreach",
		Severity:    string(SeverityError),
		Category:    "validation",
		Description: "An action in the spec.workflow.finally section uses forEach, which is not supported.",
		Why:         "Finally actions are cleanup/teardown steps that must run reliably. forEach adds complexity and potential failure points that could prevent cleanup from completing.",
		Fix:         "Remove the forEach from the finally action. If you need to iterate during cleanup, move the action to spec.workflow.actions and handle cleanup differently.",
	},
	"workflow-validation": {
		Rule:        "workflow-validation",
		Severity:    string(SeverityError),
		Category:    "validation",
		Description: "The workflow has structural validation errors such as circular dependencies between actions.",
		Why:         "Circular dependencies create infinite loops that prevent the workflow from completing. The dependency graph must be a DAG (directed acyclic graph).",
		Fix:         "Use render_solution with graph_type 'action-deps' to visualize the dependency graph. Break cycles by reordering dependencies or removing unnecessary dependsOn references.",
	},
	"schema-violation": {
		Rule:        "schema-violation",
		Severity:    string(SeverityError),
		Category:    "schema",
		Description: "The solution YAML or a composed partial file violates its JSON Schema definition. This includes unknown fields, type mismatches, pattern violations, constraint violations, and disallowed sections in compose fragments.",
		Why:         "Schema violations indicate the YAML structure doesn't match what scafctl expects. This will cause parsing errors, silently ignored fields, or unexpected behavior.",
		Fix:         "Use get_solution_schema to see the expected schema. Common issues: unknown field names (typos), wrong types (string vs int), invalid metadata.name pattern (must be lowercase with hyphens, 3-60 chars), or placing root-only sections in a compose partial (partials may contribute only spec.resolvers, spec.workflow.actions, spec.workflow.finally, spec.testing, and bundle.include).",
	},
	"unknown-provider-input": {
		Rule:        "unknown-provider-input",
		Severity:    string(SeverityError),
		Category:    "provider",
		Description: "An input key passed to a provider is not declared in that provider's input schema.",
		Why:         "Unknown inputs are silently ignored, which usually indicates a typo. The intended field won't receive its value.",
		Fix:         "Use get_provider_schema with the provider name to see all valid input field names. For example, the exec provider requires 'command' (not 'cmd').",
	},
	"invalid-provider-input-type": {
		Rule:        "invalid-provider-input-type",
		Severity:    string(SeverityError),
		Category:    "provider",
		Description: "A literal input value doesn't match the type expected by the provider's schema (e.g., passing a string where an integer is required).",
		Why:         "Type mismatches cause runtime errors. The provider expects a specific type and will fail to process the wrong type.",
		Fix:         "Use get_provider_schema to check the expected type for each input. Ensure literal values match (e.g., use '42' not 'forty-two' for integer fields).",
	},
	"invalid-test-name": {
		Rule:        "invalid-test-name",
		Severity:    string(SeverityError),
		Category:    "naming",
		Description: "A test case name doesn't match the required naming pattern (lowercase with hyphens).",
		Why:         "Test names must be lowercase with hyphens (e.g., 'my-test-case') for consistency and to work correctly with filtering.",
		Fix:         "Rename the test to use only lowercase letters, numbers, and hyphens. Avoid spaces, underscores, and uppercase letters.",
	},
	"unbundled-test-file": {
		Rule:        "unbundled-test-file",
		Severity:    string(SeverityError),
		Category:    "bundling",
		Description: "A test case references a file that is not covered by the solution's bundle.include patterns when explicit file bundling is configured.",
		Why:         "When a solution opts into explicit file-bundling coverage via bundle.include, every file referenced in spec.testing.cases[*].files must also match a bundle.include pattern so the declared bundle.include rules stay explicit and consistent with test fixtures. Declaring runtime plugin dependencies in bundle.plugins without bundle.include does not opt into explicit bundle.include coverage checks.",
		Fix:         "Add the file path or a glob pattern to bundle.include that covers the test file. Example: bundle:\n  include:\n    - 'tests/**'",
	},
	"unused-template": {
		Rule:        "unused-template",
		Severity:    string(SeverityWarning),
		Category:    "usage",
		Description: "A test template (name starting with '_') is defined but not referenced by any test case via 'extends'.",
		Why:         "Unused test templates add unnecessary complexity. They may indicate a typo in an extends reference.",
		Fix:         "Either remove the unused template or reference it from a test case using 'extends: _template-name'.",
	},
	"missing-description": {
		Rule:        "missing-description",
		Severity:    string(SeverityInfo),
		Category:    "documentation",
		Description: "A resolver or action does not have a description field.",
		Why:         "Descriptions help others understand what each resolver/action does. They appear in inspect_solution output and documentation.",
		Fix:         "Add a description field: description: \"Brief explanation of what this does\"",
	},
	"long-timeout": {
		Rule:        "long-timeout",
		Severity:    string(SeverityInfo),
		Category:    "performance",
		Description: "An action has a timeout exceeding 10 minutes.",
		Why:         "Very long timeouts may indicate a misconfiguration or an action that should be broken into smaller steps. They also delay failure detection.",
		Fix:         "Consider reducing the timeout or breaking the action into smaller steps. If the long timeout is intentional, this is just an informational notice.",
	},
	"unused-finally": {
		Rule:        "unused-finally",
		Severity:    string(SeverityInfo),
		Category:    "structure",
		Description: "A finally section is defined but there are no regular actions in the workflow.",
		Why:         "Finally actions are cleanup steps that run after regular actions. Without regular actions, there's nothing to clean up after.",
		Fix:         "Either add regular actions under spec.workflow.actions or remove the spec.workflow.finally section.",
	},
	"permissive-result-schema": {
		Rule:        "permissive-result-schema",
		Severity:    string(SeverityInfo),
		Category:    "schema",
		Description: "An action's resultSchema is defined but doesn't specify a type, making it accept any value.",
		Why:         "A result schema without a type constraint doesn't provide meaningful validation of action output.",
		Fix:         "Add a 'type' field to the resultSchema: resultSchema:\n  type: object\n  properties:\n    status:\n      type: string",
	},
	"invalid-result-schema": {
		Rule:        "invalid-result-schema",
		Severity:    string(SeverityError),
		Category:    "schema",
		Description: "An action's resultSchema is not a valid JSON Schema definition.",
		Why:         "Invalid result schemas cannot be used to validate action outputs, causing runtime errors.",
		Fix:         "Ensure the resultSchema follows JSON Schema syntax. Use get_solution_schema to see the expected format.",
	},
	"undefined-required-property": {
		Rule:        "undefined-required-property",
		Severity:    string(SeverityError),
		Category:    "schema",
		Description: "A resultSchema lists a property in 'required' that is not defined in 'properties'.",
		Why:         "Requiring a property that isn't defined means the validation will always fail for that property.",
		Fix:         "Either add the missing property to 'properties' or remove it from the 'required' list.",
	},
	"schema-error": {
		Rule:        "schema-error",
		Severity:    string(SeverityWarning),
		Category:    "schema",
		Description: "Schema validation could not be performed (schema generation failed).",
		Why:         "This is an internal issue that prevents full validation. The solution may still work but hasn't been fully checked.",
		Fix:         "This usually resolves itself. If persistent, check that the solution YAML is well-formed (valid YAML syntax).",
	},
	"resolver-self-reference": {
		Rule:        "resolver-self-reference",
		Severity:    string(SeverityError),
		Category:    "expression",
		Description: "A resolver's validate or transform phase references its own name via _.resolverName instead of using __self.",
		Why:         "Using _.resolverName in a transform or validate expression creates a circular dependency, because the dependency graph interprets it as the resolver depending on itself. Use __self to access the resolver's current value in these phases.",
		Fix:         "Replace _.resolverName with __self in the expression. For example, change '_.myResolver.statusCode == 200' to '__self.statusCode == 200'.",
		Examples: []string{
			"# Wrong (causes cycle):\nvalidate:\n  with:\n    - provider: validation\n      inputs:\n        expression: \"_.myResolver.statusCode == 200\"\n\n# Correct:\nvalidate:\n  with:\n    - provider: validation\n      inputs:\n        expression: \"__self.statusCode == 200\"",
		},
	},
	"unreachable-test-path": {
		Rule:        "unreachable-test-path",
		Severity:    string(SeverityWarning),
		Category:    "testing",
		Description: "A test case references a file path in its 'files' list that does not exist on disk and does not match any file via glob expansion.",
		Why:         "Tests that reference non-existent files will fail at sandbox setup time with a confusing error. This usually indicates a typo in the path, a deleted file, or a glob pattern that doesn't match anything.",
		Fix:         "Check the file path for typos. Run 'ls' or glob expansion to verify the pattern matches files. Use directories (e.g., 'templates/') or globs (e.g., 'templates/**/*.yaml') for dynamic file sets.",
		Examples: []string{
			"# Correct patterns:\nfiles:\n  - templates/main.yaml      # exact file\n  - data/                     # entire directory\n  - configs/**/*.yaml          # recursive glob",
		},
	},
	"nil-provider-input": {
		Rule:        "nil-provider-input",
		Severity:    string(SeverityError),
		Category:    "provider",
		Description: "A provider input key has no value (dangling YAML key). This will cause resolver execution to fail at runtime with an error.",
		Why:         "A YAML key with no value (e.g., 'my-input:' on its own line) results in a nil entry. When the resolver engine evaluates provider inputs, a nil value causes resolution to fail with a descriptive runtime error.",
		Fix:         "Either provide a value for the input key or remove the dangling key entirely.",
		Examples: []string{
			"# Wrong (dangling key):\ninputs:\n  my-input:\n\n# Correct:\ninputs:\n  my-input: 'some-value'",
		},
	},
	"empty-transform-with": {
		Rule:        "empty-transform-with",
		Severity:    string(SeverityWarning),
		Category:    "structure",
		Description: "A resolver has a transform phase with an empty 'with' array. No transformations will be applied.",
		Why:         "An empty transform.with array is almost certainly unintentional. The transform phase will be silently skipped, which may cause unexpected resolver output.",
		Fix:         "Either add transform steps to the with array or remove the transform section entirely.",
	},
	"non-validation-provider": {
		Rule:        "non-validation-provider",
		Severity:    string(SeverityWarning),
		Category:    "provider",
		Description: "A validate.with step uses a provider that does not declare the validation capability.",
		Why:         "Providers without the validation capability will not produce validation results. The validate phase expects providers that return valid/invalid status. Using other providers here is almost certainly a mistake.",
		Fix:         "Use the 'validation' provider (for CEL expressions) or another provider that declares the validation capability.",
		Examples: []string{
			"validate:\n  with:\n    - provider: validation\n      inputs:\n        expression: size(__self) > 0",
		},
	},
	"resolve-foreach-missing-in": {
		Rule:        "resolve-foreach-missing-in",
		Severity:    string(SeverityError),
		Category:    "structure",
		Description: "A resolve.with step uses forEach without the required 'in' source.",
		Why:         "forEach on a resolve step is a valid fan-out (it runs the provider once per element and collects an ordered array). But unlike a transform step -- which defaults forEach.in to __self -- the resolve phase has no __self to default to, so 'in' is mandatory. Without it the executor fails at runtime with 'forEach.in is required on resolve steps'.",
		Fix:         "Add a forEach.in source that yields the array to iterate, e.g. 'in: {rslvr: urls}', 'in: {expr: _.items}', or a literal list.",
		Examples: []string{
			"# Wrong (resolve forEach with no 'in'):\nresolve:\n  with:\n    - provider: http\n      forEach:\n        item: url\n\n# Correct (resolve forEach fans out over 'in'):\nresolve:\n  with:\n    - provider: http\n      forEach:\n        item: url\n        in:\n          expr: _.urls",
		},
	},
	"empty-validate-with": {
		Rule:        "empty-validate-with",
		Severity:    string(SeverityWarning),
		Category:    "structure",
		Description: "A resolver has a validate phase with an empty 'with' array. No validations will be applied.",
		Why:         "An empty validate.with array is almost certainly unintentional. The validate phase will be silently skipped, which may cause unexpected behavior.",
		Fix:         "Either add validation rules to the with array or remove the validate section entirely.",
	},
	"missing-fallback-source": {
		Rule:        "missing-fallback-source",
		Severity:    string(SeverityWarning),
		Category:    "structure",
		Description: "All sources in a resolver's resolve.with list have 'when' conditions with no unconditional fallback.",
		Why:         "If every source has a 'when' condition and none of the conditions are met at runtime, the resolver will fail with 'no sources produced a value'. Adding an unconditional fallback (e.g. a static provider) ensures the resolver always produces a value.",
		Fix:         "Add a source without a 'when' condition as the last entry in resolve.with. A static provider with a sensible default is a common pattern.",
		Examples: []string{
			"# Problem: all sources are conditional\nresolve:\n  with:\n    - provider: http\n      when:\n        expr: '_.authenticated == true'\n    - provider: http\n      when:\n        expr: '_.fallbackEnabled == true'\n\n# Fix: add unconditional fallback\nresolve:\n  with:\n    - provider: http\n      when:\n        expr: '_.authenticated == true'\n    - provider: static\n      inputs:\n        value: default-value",
		},
	},
	"parameter-missing-default": {
		Rule:        "parameter-missing-default",
		Severity:    string(SeverityWarning),
		Category:    "structure",
		Description: "A resolver depends on an unconditional 'parameter' source that has no 'default', and there is no other unconditional source guaranteed to produce a value.",
		Why:         "The 'parameter' provider fails at runtime with 'parameter not provided' when the CLI parameter is absent and no 'default' is set. Such a resolver passes lint but fails the moment it runs without the parameter. Adding a 'default' (or an unconditional fallback source) guarantees the resolver always produces a value.",
		Fix:         "Add a 'default' input to the parameter source, or add an unconditional fallback source (e.g. a static provider) after it in resolve.with.",
		Examples: []string{
			"# Problem: parameter source with no default and no fallback\nresolve:\n  with:\n    - provider: parameter\n      inputs:\n        key: environment\n\n# Fix: add a default\nresolve:\n  with:\n    - provider: parameter\n      inputs:\n        key: environment\n        default: development",
		},
	},
	"parameter-numeric-matches": {
		Rule:        "parameter-numeric-matches",
		Severity:    string(SeverityWarning),
		Category:    "type-inference",
		Description: "A resolver reads a 'parameter' source with a bare numeric default and no explicit 'type', yet a transform or validate CEL expression calls matches() on the value.",
		Why:         "A bare YAML number in a 'parameter' default (e.g. 'default: 1' or 'default: 1.2') stays numeric under auto. Numeric values have no matches() method in CEL, so the expression fails at runtime with a type error even though the solution passes lint. Quoting the default (e.g. 'default: \"1\"') keeps it a string under auto because an authored default retains its YAML type, and declaring 'type: string' also keeps it a string; other explicit types (e.g. raw, int) do not, since they preserve or coerce the value to a non-string.",
		Fix:         "Quote the default as a string (a quoted default keeps its string type under auto) or add 'type: string' to the parameter source so matches() works. Do not use 'type: raw' here: raw preserves numeric defaults as numbers, so matches() still fails.",
		Examples: []string{
			"# Problem: bare numeric default stays an int, matches() fails\nresolve:\n  with:\n    - provider: parameter\n      inputs:\n        key: version\n        default: 1\nvalidate:\n  with:\n    - provider: validation\n      inputs:\n        expression: '__self.matches(\"^[0-9]+$\")'\n\n# Fix: quote the default so it stays a string\nresolve:\n  with:\n    - provider: parameter\n      inputs:\n        key: version\n        default: \"1\"",
		},
	},
	preferParameterDefaultRule: {
		Rule:        preferParameterDefaultRule,
		Severity:    string(SeverityWarning),
		Category:    "best-practice",
		Description: "A resolver uses an unconditional 'parameter' source immediately followed by a literal 'static' fallback source instead of setting 'default' directly on the parameter source.",
		Why:         "The 'parameter' provider natively supports a literal 'default' input for single-key and alias ('keys') reads. Writing a separate 'provider: static' step for a static literal adds unnecessary boilerplate, obscures the parameter's default value, and causes malformed supplied CLI values (such as coercion or 'file://' read errors) to silently fall through to the static value instead of failing fast. Reserve multi-step resolve.with chains for lazy or dynamic fallbacks (such as 'env', 'cel', 'http', or 'type: fetch'), or suppress this warning when fallback recovery on invalid supplied input is intentional.",
		Fix:         "Move the static literal 'inputs.value' into 'inputs.default' on the 'parameter' source and remove the redundant 'static' step (or run 'validate --fix'). Note that 'inputs.default' applies only when the parameter is omitted; keep the 'static' step with an explicit 'continueOnError' condition or '# scafctl-lint-ignore: prefer-parameter-default' if malformed CLI values should fall back.",
		Examples: []string{
			"# Redundant 2-step fallback:\nresolve:\n  with:\n    - provider: parameter\n      inputs:\n        key: region\n    - provider: static\n      inputs:\n        value: us-east-1\n\n# Preferred inline default:\nresolve:\n  with:\n    - provider: parameter\n      inputs:\n        key: region\n        default: us-east-1",
		},
	},
	"null-resolver": {
		Rule:        "null-resolver",
		Severity:    string(SeverityError),
		Category:    "structure",
		Description: "A resolver key has a null value instead of a resolver definition object.",
		Why:         "A YAML key with no value (e.g., 'my-resolver:' on its own line) results in a nil entry. Resolvers require at minimum a resolve block with provider steps.",
		Fix:         "Define the resolver with at least a resolve block, or remove the dangling key entirely.",
		Examples: []string{
			"# Wrong (null resolver):\nresolvers:\n  my-resolver:\n\n# Correct:\nresolvers:\n  my-resolver:\n    resolve:\n      with:\n        - provider: static\n          inputs:\n            value: \"...\"",
		},
	},
	"exec-command-injection": {
		Rule:        "exec-command-injection",
		Severity:    string(SeverityWarning),
		Category:    "security",
		Description: "The exec provider's 'command' input uses a dynamic expression or template, which risks command injection via shell metacharacters.",
		Why:         "When command strings are built from resolved values, shell metacharacters in those values can escape the intended command and execute arbitrary code.",
		Fix:         "Pass dynamic values via the 'args' input instead. Arguments are shell-quoted before being appended to the command, reducing injection risk.",
		Examples: []string{
			"# Wrong — dynamic value in command string:\nprovider: exec\ninputs:\n  command:\n    expr: \"'echo ' + _.userInput\"\n\n# Correct — static command, dynamic args:\nprovider: exec\ninputs:\n  command: echo\n  args:\n    - expr: \"_.userInput\"",
		},
	},
	ruleExecSourceWithoutFailOnError: {
		Rule:        ruleExecSourceWithoutFailOnError,
		Severity:    string(SeverityWarning),
		Category:    "provider",
		Description: "An exec source in a resolver's resolve.with fallback chain is followed by another source with 'failOnError' disabled (or omitted on an explicitly sourced external exec plugin).",
		Why:         "The built-in exec provider defaults 'failOnError' to true, while older explicitly sourced external exec plugins default 'failOnError' to false. When 'failOnError' evaluates to false in a multi-source resolve.with fallback chain, a failing command succeeds with empty output instead of returning an error, preventing subsequent fallback sources from running.",
		Fix:         "Remove 'failOnError: false' (or set 'failOnError: true') on the exec source's inputs (or on 'spec.calls.<name>.inputs' when using 'call:'). For explicitly sourced external exec plugins, set 'failOnError: true' inline or via 'bundle.plugins[].defaults.failOnError: true'.",
		Examples: []string{
			"# Problem: failing exec command succeeds with failOnError: false; env fallback never runs\nresolvers:\n  token:\n    resolve:\n      with:\n        - provider: exec\n          inputs:\n            command: some-cli create token\n            failOnError: false\n        - provider: env\n          inputs:\n            operation: get\n            name: FEDERATED_TOKEN\n\n# Fix: rely on the built-in default (true) or set failOnError: true\nresolvers:\n  token:\n    resolve:\n      with:\n        - provider: exec\n          inputs:\n            command: some-cli create token\n            raw: true\n        - provider: env\n          inputs:\n            operation: get\n            name: FEDERATED_TOKEN",
		},
	},
	rulePreferProviderOverExec: {
		Rule:        rulePreferProviderOverExec,
		Severity:    string(SeverityWarning),
		Category:    "provider",
		Description: "A literal exec command invokes a shell stand-in or OS-detection snippet that has a dedicated deterministic provider or workflow control-flow primitive.",
		Why:         "Deterministic built-in and official providers (http, git, github, directory, file, metadata, cosign, oci) provide typed input/output schemas, cross-platform behavior without external CLI dependencies, automatic auth/secret handling, and compatibility with the API server (where exec is disabled by default). Reserve exec strictly for external CLI toolchains without a dedicated provider (such as go, npm, golangci-lint, goreleaser, or terraform).",
		Fix:         "Replace 'provider: exec' with the suggested deterministic provider ('http' for curl/wget, 'git' for git rev-parse/status/branch/tag/clone, 'github' for gh, 'directory'/'file' for standalone mkdir/rm, 'cosign' for cosign sign/sign-blob/verify-blob in workflow.actions, 'oci' for crane/skopeo, and 'metadata' + 'when' for uname/GOHOSTOS platform branching). If shelling out is intentional for a command flag not supported by the provider, suppress the warning with '# scafctl-lint-ignore: prefer-provider-over-exec'.",
		Examples: []string{
			"# Shell stand-in (triggers prefer-provider-over-exec):\nresolvers:\n  currentBranch:\n    resolve:\n      with:\n        - provider: exec\n          inputs:\n            command: git rev-parse --abbrev-ref HEAD\n\n# Preferred deterministic provider:\nresolvers:\n  currentBranch:\n    resolve:\n      with:\n        - provider: git\n          inputs:\n            operation: branch\n            path: .\n    transform:\n      with:\n        - provider: cel\n          inputs:\n            expression: __self.currentBranch",
		},
	},
	"tmpl-underscore-prefix": {
		Rule:        "tmpl-underscore-prefix",
		Severity:    string(SeverityInfo),
		Category:    "template",
		Description: "A Go template uses '{{ ._.resolverName }}' — the underscore alias works but direct access '{{ .resolverName }}' is shorter.",
		Why:         "Go templates spread resolver data at the top level, so resolvers can be accessed directly with '{{ .resolverName }}'. The '._' alias is injected at runtime for CEL/template parity ('_.resolverName' in CEL, '._.resolverName' in templates). Both forms work, but direct access is preferred for brevity.",
		Fix:         "Replace '{{ ._.resolverName }}' with '{{ .resolverName }}'. Both work, but direct access is shorter.",
		Examples: []string{
			"# Preferred:\ntmpl: \"Deploying {{ .config.appName }}\"\n\n# Also works (via underscore alias):\ntmpl: \"Deploying {{ ._.config.appName }}\"",
		},
	},
	"template-unknown-accessor": {
		Rule:        "template-unknown-accessor",
		Severity:    string(SeverityWarning),
		Category:    "template",
		Description: "A resolve/transform Go template references a root-level accessor ('{{ .field }}' or '{{ ._.name }}') that is not a known resolver, data-input key, or forEach alias.",
		Why:         "Go templates render an unknown root accessor as empty (missingkey default) instead of failing, so a typo silently produces blank output. The template root namespace is the union of resolver values, the step's data-input keys, and any forEach item/index aliases.",
		Fix:         "Fix the typo, add a resolver (or dependsOn) with that name, or provide the value via a data input. Use '{{ ._.name }}' to force a resolver reference.",
		Examples: []string{
			"# Wrong — 'projcts' is a typo (no such resolver/data key):\nprovider: go-template\ninputs:\n  template:\n    tmpl: \"{{ range .projcts }}{{ .name }}{{ end }}\"\n\n# Correct — reference the real resolver 'projects':\nprovider: go-template\ninputs:\n  template:\n    tmpl: \"{{ range .projects }}{{ .name }}{{ end }}\"",
		},
	},
	"missing-state-load-provider": {
		Rule:        "missing-state-load-provider",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "The state.load block does not specify a provider.",
		Why:         "state.load reads state through a provider with CapabilityState (e.g., 'file' or 'github'). Without a provider there is nothing to read from.",
		Fix:         "Add a provider to the load block, e.g.:\n  state:\n    load:\n      provider: file\n      inputs:\n        path: \".state/state.json\"",
	},
	"invalid-state-load-provider": {
		Rule:        "invalid-state-load-provider",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "The state.load block references a provider that is not registered or lacks CapabilityState.",
		Why:         "State providers must implement CapabilityState. Using an unregistered or incompatible provider will fail at runtime.",
		Fix:         "Use a registered provider with CapabilityState such as 'file' or 'http'. External providers like 'github' require an installed plugin.",
	},
	"invalid-state-format": {
		Rule:        "invalid-state-format",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.save target's format is not a recognized value.",
		Why:         "format controls what shape of the state document a save target receives. Only \"full\" (the default) and \"intent\" are recognized.",
		Fix:         "Set format to \"full\" or \"intent\", or omit it (defaults to \"full\").",
		Examples: []string{
			"state:\n  save:\n    - provider: file\n      format: intent\n      inputs:\n        path: \"intent.json\"",
		},
	},
	"missing-state-save-provider": {
		Rule:        "missing-state-save-provider",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.save target specifies neither a provider nor extends: load.",
		Why:         "Each save target writes through a provider with CapabilityState. Without a provider -- its own, or the load block's via extends: load -- there is nothing to write to.",
		Fix:         "Set provider on the save target, or use extends: load to write back to the load block's provider and inputs.",
		Examples: []string{
			"state:\n  load:\n    provider: file\n    inputs:\n      path: \".state/state.json\"\n  save:\n    - extends: load",
		},
	},
	"invalid-state-save-provider": {
		Rule:        "invalid-state-save-provider",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.save target references a provider that is not registered or lacks CapabilityState.",
		Why:         "Save targets must implement CapabilityState. Using an unregistered or incompatible provider will fail at runtime.",
		Fix:         "Use a registered provider with CapabilityState such as 'file' or 'http'. External providers like 'github' require an installed plugin.",
	},
	"invalid-state-save-extends": {
		Rule:        "invalid-state-save-extends",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.save target's extends is invalid: an unsupported value, combined with provider, or used without a state.load block.",
		Why:         "extends: load copies the load block's provider and inputs (the target's own inputs are merged on top). It cannot also name a provider, and there must be a load block to copy from. \"load\" is the only supported value.",
		Fix:         "Use extends: load together with a state.load block and without provider, or remove extends and set provider and inputs on the target.",
		Examples: []string{
			"# Load from main, save to a feature branch:\nstate:\n  load:\n    provider: github\n    inputs:\n      owner: { literal: acme }\n      repo: { literal: infra }\n      path: { literal: state/app.json }\n      ref: { literal: main }\n  save:\n    - extends: load\n      inputs:\n        branch: { rslvr: featureBranch }",
		},
	},
	"invalid-state-save-checkpoint": {
		Rule:        "invalid-state-save-checkpoint",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.save target sets checkpoint: true but does not use the \"full\" format.",
		Why:         "A checkpoint writes the target before workflow actions run so that immutable values locked this run survive a later action failure. Only a full-format document carries those locks; an intent document does not.",
		Fix:         "Remove checkpoint from the target, or move checkpoint: true to a full-format save target.",
		Examples: []string{
			"state:\n  load:\n    provider: file\n    inputs:\n      path: \".state/state.json\"\n  save:\n    - extends: load\n      checkpoint: true",
		},
	},
	"invalid-state-parameter-narrowing": {
		Rule:        "invalid-state-parameter-narrowing",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.save target's parameters narrowing (include/exclude) is set, but its format is not \"intent\".",
		Why:         "Parameter narrowing only applies to the lean intent projection. Narrowing a \"full\" (or unset) target would silently drop parameters from the authoritative state document -- a value dropped from the saved record but still relied on for replay would go missing with no error.",
		Fix:         "Either remove the target's parameters narrowing, or set format: intent on that target.",
		Examples: []string{
			"state:\n  save:\n    - provider: file\n      format: intent\n      parameters:\n        include: [\"appName\", \"environment\"]\n      inputs:\n        path: \"intent.json\"",
		},
	},
	"conflicting-state-parameter-narrowing": {
		Rule:        "conflicting-state-parameter-narrowing",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.save target's parameters narrowing sets both include and exclude.",
		Why:         "include (an allowlist) and exclude (a denylist) are two different ways of expressing the same projection; setting both is ambiguous about which one wins.",
		Fix:         "Set only one of parameters.include or parameters.exclude on the target.",
	},
	"immutable-requires-state": {
		Rule:        "immutable-requires-state",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A resolver has immutable: true but the solution has no state block, or one that configures neither load nor save.",
		Why:         "Without a state block that loads and saves there is nowhere to persist the locked resolver value, and nothing to verify it against on the next run. The immutable flag has no effect.",
		Fix:         "Add a state block with a load block and a full-format save target so that the resolver value can be persisted and verified.",
		Examples: []string{
			"state:\n  enabled: true\n  load:\n    provider: file\n    inputs:\n      path: \"my-state.json\"\n  save:\n    - extends: load\n\nspec:\n  resolvers:\n    cluster_id:\n      type: string\n      immutable: true\n      resolve:\n        with:\n          - provider: parameter\n            inputs:\n              key: \"cluster_id\"\n          - provider: exec\n            inputs:\n              command: \"uuidgen\"",
		},
	},
	"state-requires-load": {
		Rule:        "state-requires-load",
		Severity:    string(SeverityWarning),
		Category:    "state",
		Description: "The solution uses immutable resolvers or action fingerprints, but state has no load block.",
		Why:         "Immutable locks and fingerprints only work across runs if the saved document is read back. Without a load block every run starts from empty state, so locks are never verified and fingerprints never match.",
		Fix:         "Add a state.load block that reads the full state document a save target writes.",
		Examples: []string{
			"state:\n  load:\n    provider: file\n    inputs:\n      path: \".state/state.json\"\n  save:\n    - extends: load",
		},
	},
	"state-requires-full-save": {
		Rule:        "state-requires-full-save",
		Severity:    string(SeverityWarning),
		Category:    "state",
		Description: "The solution uses immutable resolvers or action fingerprints, but no state.save target writes the \"full\" format.",
		Why:         "Immutable locks and fingerprints are stored only in the full state document; an intent document omits them. Without a full-format save target they are never saved, so the next run cannot verify or reuse them.",
		Fix:         "Add a full-format save target -- for example extends: load -- alongside any intent-format targets.",
		Examples: []string{
			"state:\n  load:\n    provider: file\n    inputs:\n      path: \".state/state.json\"\n  save:\n    - extends: load          # full state, including locks\n    - provider: file\n      format: intent       # lean, signable copy\n      inputs:\n        path: \"intent.json\"",
		},
	},
	"immutable-without-checkpoint": {
		Rule:        "immutable-without-checkpoint",
		Severity:    string(SeverityInfo),
		Category:    "state",
		Description: "The solution has immutable resolvers and workflow actions, but no state.save target sets checkpoint: true.",
		Why:         "Without a checkpoint, state is written only after every action succeeds. If an action fails after creating something named from a freshly minted immutable value (a generated ID, say), that value is never saved and the next run mints a new one -- orphaning what the failed run created.",
		Fix:         "If that can happen, add checkpoint: true to a full-format save target so immutable values are written before actions run. Computed immutable values that a retry reproduces exactly do not need a checkpoint.",
		Examples: []string{
			"state:\n  load:\n    provider: file\n    inputs:\n      path: \".state/state.json\"\n  save:\n    - extends: load\n      checkpoint: true",
		},
	},
	"empty-state-config": {
		Rule:        "empty-state-config",
		Severity:    string(SeverityWarning),
		Category:    "state",
		Description: "The state block configures neither load nor save.",
		Why:         "state.load is the only way state is read and state.save the only way it is written. A state block with neither does nothing.",
		Fix:         "Add a state.load block, one or more state.save targets, or both -- or remove the state block.",
	},
	"state-ref-state-dependent": {
		Rule:        "state-ref-state-dependent",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.enabled or state.load.inputs field references a state-dependent resolver -- one that reads the state snapshot (via the state provider) or transitively depends on one that does.",
		Why:         "state.enabled and load inputs are evaluated in a pre-load pass, before the state snapshot exists. A state-dependent resolver cannot run in that pass, so referencing one is a circular dependency. References to state-INDEPENDENT resolvers are fine -- the engine resolves them before loading state. Save targets are resolved after every resolver has run, so they are not restricted.",
		Fix:         "Reference only a state-independent resolver, a CEL expression over __params (e.g. expr: \"__params.appName + '-state.json'\"), or a literal. Move any state-reading logic out of the referenced resolver's pre-load path.",
	},
	"state-ref-unknown": {
		Rule:        "state-ref-unknown",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.enabled or state.load.inputs field references a resolver that is not defined in spec.resolvers.",
		Why:         "The reference cannot resolve because no resolver with that name exists. This is almost always a typo in the resolver name.",
		Fix:         "Correct the resolver name to match a defined resolver, or remove the reference.",
	},
	"state-save-state-ref": {
		Rule:        "state-save-state-ref",
		Severity:    string(SeverityError),
		Category:    "state",
		Description: "A state.save target's input or enabled condition references the state being saved (__state), creating a circular dependency.",
		Why:         "The state provider reads the state being saved, so a save target cannot depend on it. Save-target fields may otherwise reference any resolver, since every resolver has run by save time.",
		Fix:         "Use a resolver reference (rslvr:) or CEL expression (expr:) that does not depend on the state provider.",
	},
	"state-github-no-save-branch": {
		Rule:        "state-github-no-save-branch",
		Severity:    string(SeverityInfo),
		Category:    "state",
		Description: "A GitHub state.save target has no branch configured. For PR workflows, set the branch on the save target at save time.",
		Why:         "Without a branch, state is saved to the branch it was loaded from (typically main). For PR-based workflows, you likely want to save state to a feature branch derived from a resolver.",
		Fix:         "Add a branch input to the save target referencing a resolver:\n  save:\n    - extends: load\n      inputs:\n        branch: { rslvr: featureBranch }\nThis saves state to the same branch as your scaffolded files.",
	},
	"unused-suppression": {
		Rule:        "unused-suppression",
		Severity:    string(SeverityInfo),
		Category:    "suppression",
		Description: "A suppression directive (scafctl-lint-ignore/disable) did not match any lint finding.",
		Why:         "Unused suppressions indicate stale comments left after fixing an issue, or misspelled rule names. Removing them keeps the codebase clean and prevents masking future issues.",
		Fix:         "Remove the suppression comment or fix the rule name. Check for typos in the rule name after the colon.",
		Examples: []string{
			"# Line suppression:\n# scafctl-lint-ignore: exec-command-injection\n\n# Block suppression:\n# scafctl-lint-disable: exec-command-injection\n...\n# scafctl-lint-enable: exec-command-injection\n\n# File-level suppression:\n# scafctl-lint-disable-file: exec-command-injection",
		},
	},
	"explicit-on-finally": {
		Rule:        "explicit-on-finally",
		Severity:    string(SeverityWarning),
		Category:    "workflow",
		Description: "A finally action has explicit: true, which has no effect because finally actions always run.",
		Why:         "Finally actions execute unconditionally after all regular actions complete. Setting explicit: true is misleading because the action cannot be excluded from execution.",
		Fix:         "Remove explicit: true from the finally action, or move the action to workflow.actions if it should be opt-in.",
	},
	"internal-on-finally": {
		Rule:        "internal-on-finally",
		Severity:    string(SeverityWarning),
		Category:    "workflow",
		Description: "A finally action has internal: true, which has no effect because finally actions are never listed as runnable entrypoints.",
		Why:         "Finally actions execute automatically after regular actions complete and are already omitted from consumer usage and action listings. Setting internal: true on a finally action has no effect.",
		Fix:         "Remove internal: true from the finally action, or move the action to workflow.actions if it is an internal regular workflow step.",
	},
	"unused-internal-action": {
		Rule:        "unused-internal-action",
		Severity:    string(SeverityWarning),
		Category:    "workflow",
		Description: "An action in spec.workflow.actions sets both internal: true and explicit: true, and is not reachable from any default or public workflow action via dependsOn or __actions.",
		Why:         "Marking an action explicit: true excludes it from bare workflow execution, while internal: true hides it from consumer usage views and action listings. If no default or public workflow.actions entrypoint reaches it transitively via dependsOn or __actions, the step is unreachable in normal execution.",
		Fix:         "Reference the helper action from a reachable workflow.actions entrypoint via dependsOn or __actions, clear explicit: true if it belongs to the default workflow, clear internal: true if it is a public opt-in entrypoint, or remove the unused action.",
		Examples: []string{
			"# Problem: unreachable internal explicit helper\nspec:\n  workflow:\n    actions:\n      prepareStage:\n        explicit: true\n        internal: true\n        provider: message\n        inputs:\n          message: staging\n\n# Fix: reference it from a public entrypoint\nspec:\n  workflow:\n    actions:\n      prepareStage:\n        explicit: true\n        internal: true\n        provider: message\n        inputs:\n          message: staging\n      deploy:\n        explicit: true\n        dependsOn: [prepareStage]\n        provider: message\n        inputs:\n          message: deploying",
		},
	},
	"redundant-depends-on": {
		Rule:        "redundant-depends-on",
		Severity:    string(SeverityInfo),
		Category:    "dependency",
		Description: "A resolver's dependsOn entries are already inferred from value references (expr:, rslvr:, tmpl:).",
		Why:         "dependsOn is automatically inferred from value references in resolver inputs, when clauses, and expressions. Explicit entries that duplicate inferred dependencies add noise without changing behavior.",
		Fix:         "Remove redundant dependsOn entries. Only use explicit dependsOn when a resolver must run after another without referencing its value.",
		Examples: []string{
			"# Redundant (inferred from expr):\nimageRef:\n  dependsOn: [registry, namespace]\n  resolve:\n    with:\n      - provider: cel\n        inputs:\n          expression:\n            expr: _.registry + \"/\" + _.namespace\n\n# Correct (no explicit dependsOn needed):\nimageRef:\n  resolve:\n    with:\n      - provider: cel\n        inputs:\n          expression:\n            expr: _.registry + \"/\" + _.namespace",
		},
	},
	"transform-shape-mismatch": {
		Rule:        "transform-shape-mismatch",
		Severity:    string(SeverityWarning),
		Category:    "provider",
		Description: "A transform step accesses provider-specific fields (e.g., __self.body) but the resolve chain includes a fallback that produces a different shape.",
		Why:         "When a resolve chain has both a provider returning a structured object (e.g., http returns {statusCode, body, headers}) and a static fallback returning a scalar or array, transform steps accessing provider-specific fields will fail at runtime when the fallback path is taken.",
		Fix:         "Add a 'when' condition to the transform step to guard against the shape mismatch, e.g.:\n  when:\n    expr: 'type(__self) == map_type && has(__self.body)'",
		Examples: []string{
			"# Problem: transform assumes http shape but static fallback is []\nresolve:\n  with:\n    - provider: http\n      when:\n        expr: 'has(_.credentials)'\n      inputs:\n        url: https://api.example.com/data\n    - provider: static\n      inputs:\n        value: []\ntransform:\n  with:\n    - provider: cel\n      inputs:\n        expression: '__self.body.items'\n\n# Fix: add a when guard on the transform step\ntransform:\n  with:\n    - provider: cel\n      when:\n        expr: 'type(__self) != list_type'\n      inputs:\n        expression: '__self.body.items'",
		},
	},
	"fingerprint-without-sources": {
		Rule:        "fingerprint-without-sources",
		Severity:    string(SeverityWarning),
		Category:    "workflow",
		Description: "An action has a fingerprint block but no sources defined. Fingerprinting requires sources to function.",
		Why:         "The fingerprint system hashes source files to determine whether an action is up-to-date. Without sources, there are no files to hash and the fingerprint block has no effect.",
		Fix:         "Either add sources patterns to the action or remove the fingerprint block.",
		Examples: []string{
			"# Correct:\nactions:\n  build:\n    sources:\n      - 'src/**/*.go'\n    fingerprint:\n      scope: files\n    provider: exec\n    inputs:\n      command: go build",
		},
	},
	"missing-template-dependency": {
		Rule:        "missing-template-dependency",
		Severity:    string(SeverityWarning),
		Category:    "dependency",
		Description: "A go-template render-tree resolver reads external template files that reference resolvers not listed in its dependsOn and not otherwise reachable in its dependency graph.",
		Why:         "When a go-template render-tree step renders external template files, the DAG cannot auto-detect which resolver names are used inside those files. Discovery is role-based, not extension-based: any file reached via bundle.include or a directory provider is treated as a go-template source (e.g. .tpl, .tmpl, .gotmpl, but also .tf, .yaml, or any other extension), so references inside non-standard extensions are still detected. Files matched by the render-tree step's literal rawGlobs patterns are excluded, since raw entries are copied verbatim and never parsed for resolver references. Missing dependencies cause 'map has no entry for key' runtime errors because the template executes before its data dependencies are resolved.",
		Fix:         "Add the missing resolver names to the dependsOn list of the render-tree resolver, or of the resolver that consumes the rendered output. If a flagged file is meant to be copied verbatim, add its path to the render-tree step's rawGlobs so it is excluded from dependency scanning.",
		Examples: []string{
			"# Template file (templates/main.tf) uses {{ .appName }} and {{ .region }}\n# Ensure both are in dependsOn:\nresolvers:\n  rendered:\n    dependsOn: [appName, region, templateSource]\n    resolve:\n      with:\n        - provider: go-template\n          inputs:\n            operation: render-tree\n            entries:\n              rslvr: templateSource\n            data:\n              rslvr: _",
		},
	},
	"resolver-cycle": {
		Rule:        "resolver-cycle",
		Severity:    string(SeverityError),
		Category:    "dependency",
		Description: "The resolver dependency graph contains a circular dependency.",
		Why:         "Circular dependencies between resolvers create infinite loops that prevent the DAG from being scheduled. The dependency graph must be acyclic. Only resolution-phase references (resolve, transform, when) form edges; cross-resolver validation references are evaluated in a deferred phase after resolution and never create resolution cycles.",
		Fix:         "Break the cycle by reordering dependencies, removing unnecessary references, or extracting cycle-causing logic into a separate resolver.",
		Examples: []string{
			"# Problem: resolverA.resolve reads _.resolverB while resolverB.resolve reads _.resolverA\n# Fix: remove one direction or introduce an independent resolver both can read\nresolvers:\n  shared:\n    resolve:\n      with:\n        - provider: parameter\n          inputs:\n            key: shared\n  resolverA:\n    dependsOn: [shared]\n    resolve:\n      with:\n        - provider: cel\n          inputs:\n            expression:\n              expr: '_.shared'\n  resolverB:\n    dependsOn: [shared]\n    resolve:\n      with:\n        - provider: cel\n          inputs:\n            expression:\n              expr: '_.shared'",
		},
	},
	"deferred-validation-not-fail-fast": {
		Rule:        "deferred-validation-not-fail-fast",
		Severity:    string(SeverityInfo),
		Category:    "structure",
		Description: "A resolver has a cross-resolver validation rule that runs in the deferred (post-resolution) validation phase.",
		Why:         "scafctl uses a two-phase validation model. Inline rules reference only the owning resolver and run during resolution so they fail fast. A rule that references another resolver is deferred: it runs after all resolvers resolve and before actions, so it cannot fail fast. Mixing a cheap self-only check into a deferred rule delays the feedback the author would otherwise get immediately.",
		Fix:         "Keep cheap self-only checks (required, regex, length) as separate inline validation rules so they still fail fast. Reserve deferred rules for genuine cross-resolver invariants. Use a rule-level 'when:' guard for conditional cross-checks.",
		Examples: []string{
			"# Inline rule fails fast; deferred rule enforces the cross-resolver invariant\nresolvers:\n  region:\n    resolve:\n      with:\n        - provider: parameter\n          inputs:\n            key: region\n    validate:\n      with:\n        - provider: validation   # inline: self-only, fails fast\n          inputs:\n            expression:\n              expr: '__self != \"\"'\n            message: 'region is required'\n        - provider: validation   # deferred: references another resolver\n          inputs:\n            expression:\n              expr: '_.region != _.backupRegion'\n            message: 'region must differ from backupRegion'",
		},
	},
	"invalid-fingerprint-scope": {
		Rule:        "invalid-fingerprint-scope",
		Severity:    string(SeverityError),
		Category:    "workflow",
		Description: "The fingerprint.scope value is not a recognized option.",
		Why:         "An unrecognized scope silently defaults to 'all', which may not be the intended behavior. Valid values are 'all' and 'files'.",
		Fix:         "Set fingerprint.scope to 'all' (check both files and inputs) or 'files' (check files only).",
		Examples: []string{
			"# Correct:\nactions:\n  build:\n    sources:\n      - 'src/**/*.go'\n    fingerprint:\n      scope: files\n    provider: exec\n    inputs:\n      command: go build",
		},
	},
	"invalid-credential-ref": {
		Rule:        "invalid-credential-ref",
		Severity:    string(SeverityError),
		Category:    "security",
		Description: "A 'scrt:' or 'tkn:' credential ValueRef has an invalid secret name, references a reserved internal secret namespace, or specifies malformed token options.",
		Why:         "Invalid secret names, reserved 'scafctl.*' internal secret references, malformed auth handler names, invalid profiles, or non-positive minValidFor durations fail at runtime when credentials are resolved.",
		Fix:         "Use a valid user secret name in 'scrt:' (not starting with 'scafctl.') and valid 'handler', 'profile', and positive Go duration 'minValidFor' fields in 'tkn:'.",
		Examples: []string{
			"# Valid credential references:\ninputs:\n  env:\n    NPM_TOKEN:\n      scrt: npm-token\n    GH_TOKEN:\n      tkn: github\n    GCP_TOKEN:\n      tkn:\n        handler: gcp\n        scope: https://www.googleapis.com/auth/cloud-platform\n        minValidFor: 5m",
		},
	},
	"unmarked-sensitive-credential-resolver": {
		Rule:        "unmarked-sensitive-credential-resolver",
		Severity:    string(SeverityError),
		Category:    "security",
		Description: "A resolver materializes or shapes a credential via 'scrt:' or 'tkn:' using a value-shaping provider ('static', 'cel', 'go-template') without setting 'sensitive: true'.",
		Why:         "Non-sensitive resolvers scrub tracked secrets and credential-shaped outputs to '[REDACTED]' at runtime before downstream steps and workflow actions execute. Marking the resolver 'sensitive: true' preserves the raw credential in memory for downstream steps while redacting it across display, dry-run, snapshot, and state outputs. Resolvers using external I/O providers (such as 'http' or 'exec') that only consume credentials in inputs to fetch non-sensitive data are not flagged.",
		Fix:         "Add 'sensitive: true' to the resolver definition (or run 'validate --fix'), or move the 'scrt:' / 'tkn:' reference directly onto the consuming workflow action input.",
		Examples: []string{
			"resolvers:\n  authHeader:\n    sensitive: true\n    resolve:\n      with:\n        - provider: static\n          inputs:\n            value:\n              tkn: github",
		},
	},
	"persisted-sensitive-resolver": {
		Rule:        "persisted-sensitive-resolver",
		Severity:    string(SeverityWarning),
		Category:    "security",
		Description: "A resolver combines 'persist: true' or 'immutable: true' with 'sensitive: true' or credential-shaping steps.",
		Why:         "State documents are stored in plaintext files or remote backends and must never persist live credentials. The state manager replaces sensitive and credential-backed values with '[REDACTED]' before saving, so persisting or locking them cannot replay or verify the real credential. Non-sensitive external I/O resolvers (such as 'http' or 'exec') that only consume credentials in inputs to fetch public data are allowed.",
		Fix:         "Remove 'persist: true' and 'immutable: true' from resolvers that set 'sensitive: true' or materialize/shape 'scrt:' / 'tkn:' credentials.",
		Examples: []string{
			"resolvers:\n  apiToken:\n    sensitive: true\n    resolve:\n      with:\n        - provider: static\n          inputs:\n            value:\n              scrt: api-token",
		},
	},
	"no-default-action": {
		Rule:        "no-default-action",
		Severity:    string(SeverityWarning),
		Category:    "workflow",
		Description: "Every action in spec.workflow.actions sets 'explicit: true' in a file-bundled or non-task solution, leaving no default workflow action.",
		Why:         "Running 'run solution <name>' (or 'run solution -f ./solution.yaml') without '--action' excludes 'explicit: true' actions unless a non-explicit action depends on them. When every action is explicit, a bare 'run solution' executes zero actions, surprising consumers who expect a default workflow. Unbundled task/action files ('actions.yaml', 'actions.yml', 'taskfile.yaml', 'taskfile.yml' without 'bundle.include') are exempt, even when they declare 'bundle.plugins', because their tasks are invoked selectively via 'run action <name>'.",
		Fix:         "Omit 'explicit: true' (or set 'explicit: false') on at least one primary workflow action so bare 'run solution' executes the default workflow, or name repo task-runner files 'actions.yaml' when all tasks are meant to be invoked selectively.",
		Examples: []string{
			"# Problem: bare 'run solution' runs zero actions\nspec:\n  workflow:\n    actions:\n      deploy:\n        explicit: true\n        provider: exec\n        inputs:\n          command: ./deploy.sh\n\n# Fix: keep the primary action default and mark only auxiliary tasks explicit\nspec:\n  workflow:\n    actions:\n      deploy:\n        provider: exec\n        inputs:\n          command: ./deploy.sh\n      teardown:\n        explicit: true\n        provider: exec\n        inputs:\n          command: ./teardown.sh",
		},
	},
	ruleSolutionSourceUnresolved: {
		Rule:        ruleSolutionSourceUnresolved,
		Severity:    string(SeverityInfo),
		Category:    "provider",
		Description: "A 'solution' provider step specifies a literal 'inputs.source' file path or catalog reference that cannot be resolved offline during lint.",
		Why:         "Lint runs strictly offline without network requests or out-of-tree filesystem reads. When a literal child solution path is missing, escapes the parent solution directory, uses an HTTP(S) URL, or names a catalog artifact not present in the local catalog, child parameter and target validation is skipped and surfaced at INFO so authors know the child contract was not verified.",
		Fix:         "Ensure a local 'inputs.source' file exists within the parent solution directory tree, or build/pull catalog child solutions into the local catalog ('build solution' or 'catalog pull') before linting. Dynamic 'expr', 'tmpl', 'rslvr', 'scrt', or 'tkn' sources are skipped automatically.",
		Examples: []string{
			"# Local child solution within the parent directory tree:\n- provider: solution\n  inputs:\n    source: ./sub/child.yaml\n\n# Catalog child solution resolved from the local catalog:\n- provider: solution\n  inputs:\n    source: deploy-app@1.0.0",
		},
	},
	"invalid-default-output-dir": {
		Rule:        "invalid-default-output-dir",
		Severity:    string(SeverityError),
		Category:    "workflow",
		Description: "spec.workflow.defaultOutputDir must be '.' or a relative subpath inside the working directory (never an absolute path, '~' home expansion, empty/whitespace, '..' traversal, or a secret/sensitive resolver reference).",
		Why:         "defaultOutputDir provides an anti-tarbomb default output directory for catalog and local solutions. Allowing absolute paths, '~', or parent directory traversal ('..') from solution definitions would write outside the caller's working directory, and directory names are visible filesystem metadata on disk so embedding secrets (scrt:/tkn:) or sensitive resolvers would expose secret values.",
		Fix:         "Set spec.workflow.defaultOutputDir to a non-sensitive relative folder name (for example 'my-output' or './output'), or '.' to explicitly opt into writing directly to the working directory.",
		Examples: []string{
			"# Problem:\nspec:\n  workflow:\n    defaultOutputDir: /tmp/output\n\n# Fix:\nspec:\n  workflow:\n    defaultOutputDir: my-output",
		},
	},
	"redundant-output-dir-var": {
		Rule:        "redundant-output-dir-var",
		Severity:    string(SeverityWarning),
		Category:    "workflow",
		Description: "A file or directory action prepends or injects __outputDir inside a 'path' or 'basePath' input.",
		Why:         "file and directory action paths already resolve relative to the effective output directory automatically. Prepending __outputDir is redundant in CLI/MCP runs and fails on the multi-tenant API server where __outputDir is empty (producing '/...' paths).",
		Fix:         "Use a relative path or '.' directly in 'path' or 'basePath' (for example 'basePath: .' paired with 'spec.workflow.defaultOutputDir: ./output'). Reserve __outputDir for exec commands, message summaries, and workflow.outputs.",
		Examples: []string{
			"# Redundant:\nactions:\n  writeFiles:\n    provider: file\n    inputs:\n      operation: write-tree\n      basePath:\n        expr: '__outputDir + \"/sub\"'\n\n# Fix:\nactions:\n  writeFiles:\n    provider: file\n    inputs:\n      operation: write-tree\n      basePath: sub",
		},
	},
	"missing-default-output-dir": {
		Rule:        "missing-default-output-dir",
		Severity:    string(SeverityWarning),
		Category:    "workflow",
		Description: "A standalone or bundled solution uses file 'write-tree' without setting spec.workflow.defaultOutputDir.",
		Why:         "Multi-file tree generation without spec.workflow.defaultOutputDir either scatters files directly into the caller's working directory when --output-dir is omitted (if basePath is '.') or double-nests when --output-dir is supplied (if basePath is './output'). Task/action files (actions.yaml, actions.yml, taskfile.yaml, taskfile.yml) are exempt.",
		Fix:         "Set spec.workflow.defaultOutputDir to an isolated subfolder (for example 'defaultOutputDir: ./output' or 'defaultOutputDir: my-app') with 'basePath: .', or set 'defaultOutputDir: .' to opt into writing directly to the working directory.",
		Examples: []string{
			"spec:\n  workflow:\n    defaultOutputDir: ./output\n    actions:\n      writeTree:\n        provider: file\n        inputs:\n          operation: write-tree\n          basePath: .\n          entries:\n            rslvr: rendered",
		},
	},
	ruleSolutionInputUnknown: {
		Rule:        ruleSolutionInputUnknown,
		Severity:    string(SeverityWarning),
		Category:    "provider",
		Description: "A 'solution' provider step passes a literal key in 'inputs.inputs' that is not a declared parameter of the statically resolved child solution.",
		Why:         "Keys under 'inputs.inputs' are injected into the child solution's parameter namespace. Passing a key that no 'parameter' resolver in the child reads is silently ignored by the child -- typically indicating a misspelled parameter name or a stale override while the child falls back to its default value.",
		Fix:         "Check the child solution's declared parameters (via 'get_solution_usage' or 'inspect_solution') and fix the key name in 'inputs.inputs', or declare a matching 'parameter' resolver in the child solution. Whole-map dynamic 'expr', 'tmpl', 'rslvr', 'scrt', or 'tkn' inputs and child solutions using 'all: true' parameter reads are exempt.",
		Examples: []string{
			"# Problem: child declares 'environment', not 'targetEnv'\n- provider: solution\n  inputs:\n    source: ./child.yaml\n    inputs:\n      targetEnv: prod\n\n# Fix: match the child's declared parameter key\n- provider: solution\n  inputs:\n    source: ./child.yaml\n    inputs:\n      environment: prod",
		},
	},
	ruleSolutionInputMissing: {
		Rule:        ruleSolutionInputMissing,
		Severity:    string(SeverityError),
		Category:    "provider",
		Description: "A statically resolved child solution declares a required parameter with no default or guaranteed fallback, and the parent 'solution' step omits it from 'inputs.inputs'.",
		Why:         "Parent CLI parameters never leak into a child solution; the child receives only what the parent passes in 'inputs.inputs'. When an executed child resolver reads an unconditional 'parameter' source with no 'default' and no unconditional fallback step, omitting that key fails at runtime with 'parameter not provided' (downgraded to WARNING when the step explicitly sets 'propagateErrors: false'). Selective 'inputs.resolvers' and 'inputs.actions' scoping is honored so parameters consumed only by unselected child resolvers or actions are not flagged.",
		Fix:         "Supply the required parameter key under 'inputs.inputs' on the parent 'solution' step, or add a 'default' (or unconditional fallback source) to the 'parameter' resolver in the child solution.",
		Examples: []string{
			"# Problem: child requires 'clusterName' (no default), parent omits it\n- provider: solution\n  inputs:\n    source: ./deploy-child.yaml\n    inputs:\n      region: us-east-1\n\n# Fix: supply every required child parameter\n- provider: solution\n  inputs:\n    source: ./deploy-child.yaml\n    inputs:\n      clusterName: prod-us-east-1\n      region: us-east-1",
		},
	},
	ruleSolutionTargetUnknown: {
		Rule:        ruleSolutionTargetUnknown,
		Severity:    string(SeverityError),
		Category:    "provider",
		Description: "A 'solution' provider step lists a literal name in 'inputs.actions' or 'inputs.resolvers' that does not exist in the statically resolved child solution.",
		Why:         "Targeting a non-existent action name/alias in 'inputs.actions' (or targeting actions on a workflow-less child solution) fails child workflow execution (downgraded to WARNING when the step explicitly sets 'propagateErrors: false'), and targeting a non-existent resolver name in 'inputs.resolvers' always fails before 'propagateErrors' is consulted (remaining an ERROR). Validating literal target lists offline catches typos before runtime.",
		Fix:         "Update 'inputs.actions' to reference valid action names or aliases declared under the child solution's 'spec.workflow.actions', and update 'inputs.resolvers' to reference valid resolver names declared under the child solution's 'spec.resolvers'.",
		Examples: []string{
			"# Problem: child workflow defines 'deploy' (alias 'd'), not 'deply'\nworkflow:\n  actions:\n    runDeploy:\n      provider: solution\n      inputs:\n        source: ./child.yaml\n        actions:\n          - deply\n\n# Fix: use a valid child action name or alias\nworkflow:\n  actions:\n    runDeploy:\n      provider: solution\n      inputs:\n        source: ./child.yaml\n        actions:\n          - deploy",
		},
	},
	ruleWriteOperationInResolver: {
		Rule:        ruleWriteOperationInResolver,
		Severity:    string(SeverityError),
		Category:    "provider",
		Description: "A resolver step (resolve, transform, or validate) invokes a literal write operation on a provider whose descriptor marks that operation as mutating.",
		Why:         "Resolvers execute for real during 'run solution --dry-run', 'render solution', and 'validate resolver' (only 'spec.workflow.actions' is skipped under '--dry-run'). Running write operations inside 'spec.resolvers' causes external side effects during dry runs and is rejected at runtime.",
		Fix:         "Move mutating provider steps to 'spec.workflow.actions' (and reference any prerequisite resolver values via 'rslvr:', 'expr:', or 'tmpl:'), keeping only read operations in 'spec.resolvers'.",
		Examples: []string{
			"# Problem: write operation inside a resolver\nspec:\n  resolvers:\n    cleanup:\n      resolve:\n        with:\n          - provider: file\n            inputs:\n              operation: delete\n              path: ./tmp/out.txt\n\n# Fix: move mutating step to workflow.actions\nspec:\n  workflow:\n    actions:\n      cleanup:\n        provider: file\n        inputs:\n          operation: delete\n          path: ./tmp/out.txt",
		},
	},
	ruleHTTPMutatingInResolver: {
		Rule:        ruleHTTPMutatingInResolver,
		Severity:    string(SeverityWarning),
		Category:    "provider",
		Description: "A resolver step sends an HTTP PUT, PATCH, DELETE, GraphQL mutation POST, or generic REST POST request using the 'http' provider.",
		Why:         "Resolvers execute during '--dry-run', 'render solution', and 'validate resolver'. Mutating HTTP requests inside 'spec.resolvers' cause external side effects before workflow actions run. Read-only GraphQL 'query' POST requests are allowed without warning; intentional read-only POST search or RPC endpoints can suppress the warning with '# scafctl-lint-ignore: http-mutating-in-resolver'.",
		Fix:         "Move mutating HTTP requests to 'spec.workflow.actions', or add '# scafctl-lint-ignore: http-mutating-in-resolver' when a resolver POST endpoint is intentionally read-only.",
		Examples: []string{
			"# Mutating HTTP method in a resolver -> move to workflow.actions\nspec:\n  workflow:\n    actions:\n      removeItem:\n        provider: http\n        inputs:\n          url: https://api.example.com/items/1\n          method: DELETE\n\n# Read-only GraphQL query POST in a resolver -> allowed without warning\nspec:\n  resolvers:\n    viewer:\n      resolve:\n        with:\n          - provider: http\n            inputs:\n              url: https://api.example.com/graphql\n              method: POST\n              body:\n                query: \"{ viewer { login } }\"",
		},
	},
	ruleUnreachableEnvFallback: {
		Rule:        ruleUnreachableEnvFallback,
		Severity:    string(SeverityWarning),
		Category:    "provider",
		Description: "A non-final 'env' source in resolve.with performs an unguarded 'get' operation before a fallback source.",
		Why:         "The 'env' provider's 'get' operation returns {value: \"\", exists: false} without an error when an environment variable is unset (unless validation rejects it), so subsequent resolve.with fallback steps never run.",
		Fix:         "Set 'inputs.default' directly on the 'env' step (with 'raw: true' if a plain string is expected), guard the step with 'when', or select the fallback value in 'transform'.",
		Examples: []string{
			"# Problem: static fallback is never reached when DATABASE_URL is unset\nresolve:\n  with:\n    - provider: env\n      inputs:\n        operation: get\n        name: DATABASE_URL\n    - provider: static\n      inputs:\n        value: postgres://localhost/dev\n\n# Fix: pass default on the env source with raw: true\nresolve:\n  with:\n    - provider: env\n      inputs:\n        operation: get\n        name: DATABASE_URL\n        default: postgres://localhost/dev\n        raw: true",
		},
	},
}

// ListRules returns all known lint rules sorted by severity (error > warning > info)
// then alphabetically by rule name.
func ListRules() []RuleMeta {
	rules := make([]RuleMeta, 0, len(KnownRules))
	for _, r := range KnownRules {
		r.Fixable = Fixable(r.Rule)
		rules = append(rules, r)
	}

	severityOrder := map[string]int{
		string(SeverityError):   0,
		string(SeverityWarning): 1,
		string(SeverityInfo):    2,
	}
	sort.Slice(rules, func(i, j int) bool {
		si, sj := severityOrder[rules[i].Severity], severityOrder[rules[j].Severity]
		if si != sj {
			return si < sj
		}
		return rules[i].Rule < rules[j].Rule
	})

	return rules
}

// GetRule looks up a rule by name. Returns the RuleMeta and true if found.
func GetRule(name string) (RuleMeta, bool) {
	r, ok := KnownRules[name]
	if ok {
		r.Fixable = Fixable(r.Rule)
	}
	return r, ok
}

// summaryTiers lists the severity tiers in display order alongside their
// human-readable heading. It is the single ordering used by RuleSummaryText so
// the generated help block always presents errors, then warnings, then info.
var summaryTiers = []struct {
	severity string
	heading  string
}{
	{string(SeverityError), "Errors"},
	{string(SeverityWarning), "Warnings"},
	{string(SeverityInfo), "Info"},
}

// RuleSummaryText renders a compact, drift-proof summary of every lint rule in
// KnownRules, grouped by severity tier (errors, then warnings, then info) and
// by category within each tier. It is derived entirely from the authoritative
// registry via ListRules(), so the tier labels can never diverge from the rule
// definitions -- unlike a hand-maintained catalog.
//
// The output is intended for embedding in 'validate solution' Long help text
// (and the deprecated 'lint' shim). It lists rule names only (not descriptions)
// to stay scannable; readers are pointed at 'validate rules [name]' for full detail. Output is
// deterministic: tiers follow summaryTiers, categories and rule names are
// sorted alphabetically.
func RuleSummaryText() string {
	// Bucket rules by severity, then by category. ListRules() already sorts by
	// severity then rule name, so per-category name slices come out sorted.
	byTier := make(map[string]map[string][]string)
	counts := make(map[string]int)
	total := 0
	for _, r := range ListRules() {
		if byTier[r.Severity] == nil {
			byTier[r.Severity] = make(map[string][]string)
		}
		byTier[r.Severity][r.Category] = append(byTier[r.Severity][r.Category], r.Rule)
		counts[r.Severity]++
		total++
	}

	var b strings.Builder
	fmt.Fprintf(&b, "LINT RULES (%d total):", total)

	for _, tier := range summaryTiers {
		categories := byTier[tier.severity]
		if len(categories) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n  %s (%d):", tier.heading, counts[tier.severity])

		catNames := make([]string, 0, len(categories))
		for cat := range categories {
			catNames = append(catNames, cat)
		}
		sort.Strings(catNames)

		for _, cat := range catNames {
			fmt.Fprintf(&b, "\n    %-16s %s", cat+":", strings.Join(categories[cat], ", "))
		}
	}

	return b.String()
}
