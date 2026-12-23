// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package errexplain provides structured error explanation and pattern matching
// for scafctl errors. It converts raw error messages into categorized explanations
// with root cause analysis and actionable suggestions.
//
// This is a shared domain package used by CLI, MCP, and future API consumers.
package errexplain

import (
	"fmt"
	"regexp"
	"strings"
)

// Explanation is the structured response for an error explanation.
type Explanation struct {
	Category    string   `json:"category" yaml:"category" doc:"Error classification category" maxLength:"64" example:"resolver_execution"`
	Summary     string   `json:"summary" yaml:"summary" doc:"Short description of what went wrong" maxLength:"512" example:"Resolver myApi failed during the resolve phase"`
	RootCause   string   `json:"rootCause" yaml:"rootCause" doc:"Detailed root cause analysis" maxLength:"2048" example:"connection refused"`
	Suggestions []string `json:"suggestions" yaml:"suggestions" doc:"Actionable steps to fix the error" maxItems:"20"`
	RelatedDocs []string `json:"relatedDocs,omitempty" yaml:"relatedDocs,omitempty" doc:"Related documentation links" maxItems:"10"`
	Example     string   `json:"example,omitempty" yaml:"example,omitempty" doc:"Example fix or command" maxLength:"2048" example:"Add a transform step to convert the type"`
}

// pattern defines a pattern matcher for a known error type.
type pattern struct {
	name  string
	regex *regexp.Regexp
	build func(matches []string, fullError string) Explanation
}

// Explain parses an error message and returns a structured explanation if a
// known pattern matches. If no pattern matches, it returns a generic explanation.
func Explain(errText string) *Explanation {
	for _, p := range knownPatterns() {
		matches := p.regex.FindStringSubmatch(errText)
		if matches != nil {
			exp := p.build(matches, errText)
			return &exp
		}
	}

	generic := Explanation{
		Category:  "unknown",
		Summary:   "Could not categorize this error automatically",
		RootCause: errText,
		Suggestions: []string{
			"Use lint_solution to check for configuration issues",
			"Use inspect_solution to review the solution structure",
			"Use preview_resolvers with verbose=true to see detailed execution output",
			"Check that all referenced providers and resolvers exist",
		},
	}
	return &generic
}

// knownPatterns returns all recognized error patterns.
func knownPatterns() []pattern {
	return []pattern{
		{
			name:  "execution-error",
			regex: regexp.MustCompile(`resolver "([^"]+)" failed in (\w+) phase \(step (\d+)(?:, provider (\w+))?\): (.+)`),
			build: func(m []string, _ string) Explanation {
				resolverName := m[1]
				phase := m[2]
				providerName := m[4]
				cause := m[5]
				exp := Explanation{
					Category:  "resolver_execution",
					Summary:   fmt.Sprintf("Resolver %q failed during the %s phase", resolverName, phase),
					RootCause: cause,
					Suggestions: []string{
						fmt.Sprintf("Check the %s phase configuration for resolver %q", phase, resolverName),
						"Use inspect_solution to view the full resolver definition",
						"Use lint_solution to check for configuration issues",
					},
				}
				if providerName == "http" {
					exp.Suggestions = append(exp.Suggestions,
						"HTTP provider returns {statusCode, body, headers} - access response data via body.<field>",
						"Check that the URL is reachable and returns the expected format",
					)
				}
				if providerName == "cel" {
					exp.Suggestions = append(exp.Suggestions,
						"Use evaluate_cel to test the expression independently",
						"Use list_cel_functions to discover available functions",
					)
				}
				return exp
			},
		},
		{
			name:  "type-coercion",
			regex: regexp.MustCompile(`resolver "([^"]+)": type coercion from (\w+) to (\w+) failed after (\w+) phase: (.+)`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "type_coercion",
					Summary:   fmt.Sprintf("Cannot convert %s to %s for resolver %q", m[2], m[3], m[1]),
					RootCause: m[5],
					Suggestions: []string{
						fmt.Sprintf("Add a transform step to convert %s to %s before the resolver returns", m[2], m[3]),
						"Check that the provider output matches the declared resolver type",
						"If using the CEL provider, ensure the expression returns the correct type",
						fmt.Sprintf("Example transform: {\"provider\": \"cel\", \"inputs\": {\"expression\": \"%s(value)\"}}", m[3]),
					},
				}
			},
		},
		{
			name:  "validation-failed",
			regex: regexp.MustCompile(`resolver "([^"]+)" validation failed(?:: (.+)| with (\d+) errors?)`),
			build: func(m []string, _ string) Explanation {
				resolverName := m[1]
				exp := Explanation{
					Category:  "validation",
					Summary:   fmt.Sprintf("Resolver %q produced a value that failed validation", resolverName),
					RootCause: "The resolved value did not satisfy the validation rules defined in the validate phase",
					Suggestions: []string{
						fmt.Sprintf("Use inspect_solution to view the validation rules for resolver %q", resolverName),
						"Use preview_resolvers to see the actual resolved values",
						"Add or adjust validation rules to match the expected value format",
					},
				}
				if m[2] != "" {
					exp.RootCause = m[2]
				}
				return exp
			},
		},
		{
			name:  "circular-dependency",
			regex: regexp.MustCompile(`circular dependency detected: (.+)`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "dependency",
					Summary:   "Circular dependency in resolver graph",
					RootCause: fmt.Sprintf("The following resolvers form a cycle: %s", m[1]),
					Suggestions: []string{
						"Break the cycle by removing one of the dependsOn entries",
						"Consider merging the interdependent resolvers into one",
						"Use a transform step to combine data instead of circular references",
						"Use lint_solution to visualize the dependency graph",
					},
				}
			},
		},
		{
			name:  "state-ref-state-dependent",
			regex: regexp.MustCompile(`(state\.[^\s]+) references state-dependent resolver\(s\) \[([^\]]+)\]`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "state",
					Summary:   fmt.Sprintf("State field %q references a state-dependent resolver", m[1]),
					RootCause: fmt.Sprintf("The resolver(s) [%s] read state (or depend on one that does), so they cannot run before state is loaded -- a circular dependency", m[2]),
					Suggestions: []string{
						fmt.Sprintf("Reference only state-independent resolvers from %s (ones that do not use the state provider)", m[1]),
						"Move the state read into a downstream resolver instead of the state.enabled / state.load.inputs field",
						"If you need the value at save time, reference it from a state.save target, which is evaluated after resolvers run",
						"Use lint_solution to see the state-ref-state-dependent finding and the offending references",
					},
				}
			},
		},
		{
			name:  "state-ref-unknown",
			regex: regexp.MustCompile(`(state\.[^\s]+) references unknown resolver\(s\) \[([^\]]+)\]`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "state",
					Summary:   fmt.Sprintf("State field %q references a resolver that does not exist", m[1]),
					RootCause: fmt.Sprintf("No resolver named [%s] is defined in the solution -- usually a typo", m[2]),
					Suggestions: []string{
						"Check the resolver name spelling against spec.resolvers",
						fmt.Sprintf("Ensure the referenced resolver is defined before using it in %s", m[1]),
						"Use inspect_solution to list the available resolver names",
					},
				}
			},
		},
		{
			name:  "state-schema-version-unsupported",
			regex: regexp.MustCompile(`unsupported state schema version: file version (\d+) is newer than supported version (\d+)`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "state",
					Summary:   fmt.Sprintf("State file schema version %s is newer than this build supports (%s)", m[1], m[2]),
					RootCause: fmt.Sprintf("The state file was written by a newer version of scafctl (schema version %s), which this build (max %s) cannot safely read", m[1], m[2]),
					Suggestions: []string{
						"Upgrade scafctl to a version that supports this state schema",
						"Do not hand-edit the schemaVersion field to a lower number -- the file layout may be incompatible",
						"If you must use this build, recreate the state with it (delete the newer state file first, losing its data)",
					},
				}
			},
		},
		{
			name:  "state-schema-version-incompatible",
			regex: regexp.MustCompile(`incompatible state schema version: file version (\d+) is older than the minimum supported version (\d+)`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "state",
					Summary:   fmt.Sprintf("State file schema version %s is older than the minimum supported version (%s)", m[1], m[2]),
					RootCause: fmt.Sprintf("The state file uses an old schema (version %s) whose layout was dropped by a breaking change; the minimum this build can read is version %s", m[1], m[2]),
					Suggestions: []string{
						"Delete the state file and recreate it -- the old layout cannot be safely migrated in place",
						"If the state is backed by a remote store, remove the stale object before the next run",
						"Back up any values you need from the old file before deleting it, since they will be regenerated",
					},
				}
			},
		},
		{
			name:  "cel-undeclared-ref",
			regex: regexp.MustCompile(`undeclared reference to '([^']+)'`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "cel_expression",
					Summary:   fmt.Sprintf("CEL expression references undefined variable %q", m[1]),
					RootCause: fmt.Sprintf("The variable %q is not available in the current CEL evaluation context", m[1]),
					Suggestions: []string{
						"Check that the referenced resolver exists and is declared as a dependency",
						"Available variables in CEL expressions: resolvers (resolved values), params (input parameters), metadata (solution metadata)",
						"Use evaluate_cel with the data parameter to test the expression with sample data",
						"Use list_cel_functions to see available functions",
					},
				}
			},
		},
		{
			name:  "cel-no-overload",
			regex: regexp.MustCompile(`found no matching overload for '([^']+)'`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "cel_expression",
					Summary:   fmt.Sprintf("CEL function %q called with wrong argument types", m[1]),
					RootCause: "The function exists but the argument types don't match any known signature",
					Suggestions: []string{
						fmt.Sprintf("Use list_cel_functions to check the signature of %q", m[1]),
						"Ensure input types match - e.g., string functions need string arguments",
						"Use type() to inspect the actual type of a value in CEL",
					},
				}
			},
		},
		{
			name:  "no-such-key",
			regex: regexp.MustCompile(`no such key: (\w+)`),
			build: func(m []string, full string) Explanation {
				exp := Explanation{
					Category:  "data_access",
					Summary:   fmt.Sprintf("Attempted to access non-existent key %q", m[1]),
					RootCause: "The data structure does not contain the referenced key",
					Suggestions: []string{
						"Use preview_resolvers to inspect the actual data shape returned by the provider",
						"Check for typos in the key name",
						"Use has() in CEL to safely check if a key exists before accessing it",
					},
				}
				if strings.Contains(full, "http") || strings.Contains(full, "statusCode") {
					exp.Suggestions = append(exp.Suggestions,
						"HTTP provider returns {statusCode, body, headers} - access response fields via body.<field>",
					)
				}
				return exp
			},
		},
		{
			name:  "phase-timeout",
			regex: regexp.MustCompile(`phase (\d+) timed out(?: with (\d+) resolvers? still waiting)?`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "timeout",
					Summary:   fmt.Sprintf("Phase %s timed out", m[1]),
					RootCause: "One or more resolvers in this execution phase took too long to complete",
					Suggestions: []string{
						"Increase the resolver timeout from the default 30s",
						"Check if the provider target (API, command) is responsive",
						"For HTTP providers, verify the endpoint is reachable",
						"Consider breaking slow resolvers into smaller steps",
					},
				}
			},
		},
		{
			name:  "value-size",
			regex: regexp.MustCompile(`resolver "([^"]+)" value size (\d+) bytes exceeds maximum (\d+) bytes`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "value_size",
					Summary:   fmt.Sprintf("Resolver %q produced a value exceeding the size limit", m[1]),
					RootCause: fmt.Sprintf("Value is %s bytes but the maximum is %s bytes", m[2], m[3]),
					Suggestions: []string{
						"Add a transform step to filter or reduce the data before returning",
						"Use CEL expressions like size(), filter(), or map() to trim results",
						"Consider fetching only the fields you need from the source",
					},
				}
			},
		},
		{
			name:  "foreach-type",
			regex: regexp.MustCompile(`resolver "([^"]+)" transform step (\d+): forEach requires array input, got (\w+)`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "type_mismatch",
					Summary:   fmt.Sprintf("forEach in resolver %q expected an array but got %s", m[1], m[3]),
					RootCause: fmt.Sprintf("Transform step %s uses forEach which requires an array input, but the current value is type %s", m[2], m[3]),
					Suggestions: []string{
						"Add a transform step before forEach to convert the value to an array",
						"Use [value] to wrap a single value into an array if needed",
						"Check that the resolve phase returns an array for this resolver",
					},
				}
			},
		},
		{
			name:  "aggregated-execution",
			regex: regexp.MustCompile(`(\d+) resolver\(s\) failed`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "multiple_failures",
					Summary:   fmt.Sprintf("%s resolvers failed during execution", m[1]),
					RootCause: "Multiple resolvers encountered errors. Failures may cascade if resolvers depend on each other.",
					Suggestions: []string{
						"Fix the resolver errors starting from those with no dependencies (earliest phase)",
						"Use preview_resolvers to see which resolvers succeeded and which failed",
						"Skipped resolvers are typically caused by their dependencies failing - fix their dependencies first",
						"Use lint_solution to check for configuration issues across all resolvers",
					},
				}
			},
		},
		{
			name:  "directory-not-found",
			regex: regexp.MustCompile(`directory "?([^"]+)"? does not exist`),
			build: func(m []string, fullError string) Explanation {
				dir := m[1]
				exp := Explanation{
					Category:  "path_resolution",
					Summary:   fmt.Sprintf("Directory %q was not found on disk", dir),
					RootCause: "The referenced directory does not exist. If this solution was auto-pulled from a catalog, relative paths cannot be resolved because catalog content is stored as OCI blobs, not as files on disk.",
					Suggestions: []string{
						"If the solution was loaded from a catalog, run 'catalog pull <name>' first to extract files locally",
						"Check that the path is correct relative to the solution file location",
						"Ensure the solution is bundled with its static content when publishing to a catalog",
						"Use an absolute path or set the working directory with --cwd",
					},
				}
				if strings.Contains(fullError, "catalog:") {
					exp.RootCause = "The solution was loaded from a catalog without a bundle. " +
						"Relative directory paths cannot be resolved because catalog content is stored as OCI blobs, not as files on disk."
				}
				return exp
			},
		},
		{
			name:  "state-missing-params",
			regex: regexp.MustCompile(`state configuration requires parameters \[([^\]]+)\] that were not supplied`),
			build: func(m []string, _ string) Explanation {
				params := m[1]
				return Explanation{
					Category:  "state_configuration",
					Summary:   fmt.Sprintf("State configuration needs CLI parameters: %s", params),
					RootCause: "The state configuration uses __params references in CEL or Go template expressions, but those parameters were not supplied via -r flags",
					Suggestions: []string{
						fmt.Sprintf("Supply the missing parameters with -r flags: %s", formatParamHints(params)),
						"State is loaded before resolvers run, so __params (CLI -r flags) are the only data source",
						"Check the state.enabled and state.load.inputs sections of your solution YAML for __params references",
						"If this is a replay run, the state file path must be deterministic from CLI params alone",
					},
				}
			},
		},
		{
			name:  "plugin-protocol-version",
			regex: regexp.MustCompile(`protocol version (-?\d+) reported by (.+?) is not supported: (provider|auth handler) plugins must report version (\d+) or later \(this application implements version (\d+)\)`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "plugin_protocol",
					Summary:   fmt.Sprintf("%s reports protocol version %s, which this application does not support", upperFirst(m[2]), m[1]),
					RootCause: fmt.Sprintf("%s plugins must report protocol version %s or later and this application implements version %s, so the plugin was built with an older scafctl-plugin-sdk than this application still supports", upperFirst(m[3]), m[4], m[5]),
					Suggestions: []string{
						fmt.Sprintf("Rebuild the plugin with a newer scafctl-plugin-sdk so that it reports protocol version %s or later", m[4]),
						"If the plugin comes from a catalog, install a newer release of it and check which scafctl-plugin-sdk release that build used",
						"The plugin binary is named in the error above; confirm it is the build you meant to load",
					},
				}
			},
		},
		{
			name:  "plugin-handshake-version",
			regex: regexp.MustCompile(`handshake version (\d+) announced by (.+?) does not match the version (\d+) this application requires of (provider|auth handler) plugins`),
			build: func(m []string, _ string) Explanation {
				return Explanation{
					Category:  "plugin_handshake",
					Summary:   fmt.Sprintf("%s speaks handshake version %s, but this application requires version %s of %s plugins", upperFirst(m[2]), m[1], m[3], m[4]),
					RootCause: "The handshake version is fixed for each kind of plugin and is checked before any other communication, so a mismatch means the plugin was built for a different plugin generation than this application",
					Suggestions: []string{
						"Rebuild the plugin with a scafctl-plugin-sdk release that matches this application",
						"If the plugin was built with a newer scafctl-plugin-sdk than this application supports, upgrade the application instead",
						"The plugin binary is named in the error above; confirm it is the build you meant to load",
					},
				}
			},
		},
	}
}

// upperFirst upper-cases the first letter of s.
func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// formatParamHints converts a comma-separated param list into -r flag format.
func formatParamHints(params string) string {
	parts := strings.Split(params, ", ")
	hints := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			hints = append(hints, fmt.Sprintf("-r %s=<value>", p))
		}
	}
	return strings.Join(hints, " ")
}
