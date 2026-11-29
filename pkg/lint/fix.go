// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/refactor"
	"github.com/oakwood-commons/scafctl/pkg/refindex"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/pmezard/go-difflib/difflib"
	"gopkg.in/yaml.v3"
)

// ErrNotFixable signals that a specific finding cannot be auto-fixed in the
// current solution (for example, the camelCase target of a hyphenated-name
// rename collides with an existing resolver, or a reference could not be
// located byte-exact). A fixer wraps it so callers can distinguish a per-finding
// skip (recorded as an un-applied FixOutcome) from a hard failure that aborts
// the whole fix run.
var ErrNotFixable = errors.New("finding is not auto-fixable")

// Fix is the outcome a Fixer computes for a single finding: the source edits
// that resolve it plus a short human-readable summary of what changed.
type Fix struct {
	// Edits are source-preserving text edits that resolve the finding. They are
	// applied against the exact bytes the fixer was given (no YAML round-trip),
	// so comments, key order, and formatting are preserved verbatim.
	Edits []refactor.TextEdit
	// Detail is a short human summary, e.g. `renamed "my-svc" -> "mySvc"`.
	Detail string
}

// Fixer computes the edits that resolve a single finding. It returns a wrapped
// ErrNotFixable when this specific finding cannot be auto-fixed; the caller
// records that as a skip, not a hard failure. Any other error aborts the whole
// fix run so a partially-fixed file is never persisted.
//
// IMPORTANT: implementations must treat f as an IDENTIFIER ONLY (e.g. use
// f.RuleName / f.Location to decide what to fix) and must recompute every edit
// offset from the passed sol. The finding's byte ranges are computed from the
// ORIGINAL source, whereas sol is re-parsed from the already-partially-fixed
// bytes on each iteration (see ComputeFixPlan); reusing f's offsets would
// produce corrupt edits after a preceding fix shifts the source.
type Fixer func(sol *solution.Solution, f *Finding) (*Fix, error)

const unmarkedSensitiveCredentialResolverRule = "unmarked-sensitive-credential-resolver"

// defaultFixers maps a rule name to its Fixer. Rules opt into auto-fixing by
// registering here (see fix_hyphenated.go). Keeping the mapping in the domain
// layer lets CLI, MCP, and future API consumers share one source of truth for
// which rules are fixable.
var defaultFixers = map[string]Fixer{
	preferParameterDefaultRule:              fixPreferParameterDefault,
	unmarkedSensitiveCredentialResolverRule: fixUnmarkedSensitiveCredentialResolver,
}

// fixUnmarkedSensitiveCredentialResolver resolves an unmarked-sensitive-credential-resolver
// finding by setting 'sensitive: true' on the offending resolver mapping node
// using byte-exact source edits that preserve surrounding comments and key order.
func fixUnmarkedSensitiveCredentialResolver(sol *solution.Solution, f *Finding) (*Fix, error) {
	if sol == nil || f == nil {
		return nil, fmt.Errorf("cannot auto-fix nil solution or finding: %w", ErrNotFixable)
	}
	name, ok := resolverNameFromLocation(f.Location)
	if !ok {
		return nil, fmt.Errorf("cannot determine resolver name from location %q: %w", f.Location, ErrNotFixable)
	}
	res, exists := sol.Spec.Resolvers[name]
	if !exists || res == nil {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: resolver not found: %w", name, ErrNotFixable)
	}
	if res.Sensitive {
		return &Fix{}, nil
	}

	raw := sol.RawContent()
	if len(raw) == 0 {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: empty source content: %w", name, ErrNotFixable)
	}
	nodes, err := refindex.NodeMap(raw)
	if err != nil {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
	}
	sm, err := sourcepos.BuildSourceMap(raw, "")
	if err != nil {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
	}

	resPath := "spec." + f.Location
	if _, present := nodes[resPath]; !present {
		resPath = f.Location
	}
	resNode, nodeOK := nodes[resPath]
	resKeyPos, posOK := sm.Get(resPath)
	if !nodeOK || !posOK || resNode == nil || resNode.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: resolver mapping not found: %w", name, ErrNotFixable)
	}
	if resNode.Style&yaml.FlowStyle != 0 {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: resolver is written in flow style: %w", name, ErrNotFixable)
	}
	if resNode.Anchor != "" {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: resolver mapping defines YAML anchor %q: %w", name, resNode.Anchor, ErrNotFixable)
	}

	sensitivePath := resPath + ".sensitive"
	if sensNode, hasSensitive := nodes[sensitivePath]; hasSensitive {
		if sensNode == nil || sensNode.Kind != yaml.ScalarNode || sensNode.Anchor != "" {
			return nil, fmt.Errorf("cannot auto-fix resolver %q: 'sensitive' uses a YAML anchor or alias: %w", name, ErrNotFixable)
		}
		edit, editErr := refactor.ReplaceMappingKeyAndValue(raw, sensitivePath, "sensitive", "true")
		if editErr != nil {
			return nil, fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, editErr, ErrNotFixable)
		}
		if err := validateFixPreview(raw, edit); err != nil {
			return nil, fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
		}
		return &Fix{
			Edits:  []refactor.TextEdit{edit},
			Detail: fmt.Sprintf("set 'sensitive: true' on resolver %q", name),
		}, nil
	}

	if len(resNode.Content) > 0 && resNode.Content[0].Line <= resKeyPos.Line {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: unsupported inline mapping layout: %w", name, ErrNotFixable)
	}

	childIndent := (resKeyPos.Column - 1) + 2
	if len(resNode.Content) > 0 && resNode.Content[0].Column > resKeyPos.Column {
		childIndent = resNode.Content[0].Column - 1
	}

	li := sourcepos.NewLineIndex(raw, "")
	eol := "\n"
	if bytes.Contains(raw, []byte("\r\n")) {
		eol = "\r\n"
	}
	var pos sourcepos.Position
	var newText string
	if resKeyPos.Line >= li.Len() {
		pos = li.Position(len(raw))
		newText = eol + strings.Repeat(" ", childIndent) + "sensitive: true" + eol
	} else {
		insertByte := li.Offset(sourcepos.Position{Line: resKeyPos.Line + 1, Column: 1})
		pos = li.Position(insertByte)
		newText = strings.Repeat(" ", childIndent) + "sensitive: true" + eol
	}

	edit := refactor.TextEdit{
		Range:   sourcepos.Range{Start: pos, End: pos},
		NewText: newText,
	}
	if err := validateFixPreview(raw, edit); err != nil {
		return nil, fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
	}

	return &Fix{
		Edits:  []refactor.TextEdit{edit},
		Detail: fmt.Sprintf("added 'sensitive: true' to resolver %q", name),
	}, nil
}

func validateFixPreview(raw []byte, edit refactor.TextEdit) error {
	preview, err := refactor.Apply(raw, []refactor.TextEdit{edit})
	if err != nil {
		return err
	}
	var checkDoc yaml.Node
	return yaml.Unmarshal(preview, &checkDoc)
}

// fixerOrder orders property-level fixers ahead of symbol-renaming fixers so
// in-place mapping edits apply while the original symbol location still matches,
// before a rename rewrites the symbol across the file.
func fixerOrder(ruleName string) int {
	if ruleName == hyphenatedNameRule {
		return 1
	}
	return 0
}

// RegisterFixer attaches a fixer to a rule name. It is intended to be called
// from package init blocks. Registering a second fixer for the same rule
// overwrites the first.
func RegisterFixer(ruleName string, fx Fixer) {
	defaultFixers[ruleName] = fx
}

// Fixable reports whether the named rule has a registered auto-fixer.
func Fixable(ruleName string) bool {
	_, ok := defaultFixers[ruleName]
	return ok
}

// FixableRuleNames returns the sorted names of all rules that have a registered
// auto-fixer.
func FixableRuleNames() []string {
	names := make([]string, 0, len(defaultFixers))
	for name := range defaultFixers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// FixOutcome records what happened to one fixable finding during a fix run.
type FixOutcome struct {
	RuleName string `json:"ruleName" yaml:"ruleName" doc:"Lint rule that produced the finding" maxLength:"128" example:"hyphenated-name"`
	Location string `json:"location" yaml:"location" doc:"Logical path of the finding" maxLength:"512" example:"resolvers.my-svc"`
	Applied  bool   `json:"applied" yaml:"applied" doc:"Whether the fix was applied" example:"true"`
	Detail   string `json:"detail" yaml:"detail" doc:"Summary of the fix or skip reason" maxLength:"2048" example:"renamed \"my-svc\" -> \"mySvc\""`
}

// FixPlan is the aggregate outcome of a fix run: per-finding outcomes plus the
// rewritten file bytes. NewContent always holds the final bytes (equal to the
// original when nothing changed), so a diff preview and the applied write are
// derived from the same source and can never drift.
type FixPlan struct {
	Outcomes   []FixOutcome `json:"outcomes" yaml:"outcomes" doc:"Per-finding fix outcomes" maxItems:"1000"`
	NewContent []byte       `json:"-" yaml:"-"`
	Changed    bool         `json:"changed" yaml:"changed" doc:"Whether any fix was applied" example:"true"`
}

// AppliedCount returns the number of outcomes whose fix was applied.
func (p *FixPlan) AppliedCount() int {
	n := 0
	for _, o := range p.Outcomes {
		if o.Applied {
			n++
		}
	}
	return n
}

// SkippedCount returns the number of outcomes whose fix was skipped.
func (p *FixPlan) SkippedCount() int {
	return len(p.Outcomes) - p.AppliedCount()
}

// UnifiedDiff renders a git-style unified diff between original and the plan's
// rewritten content, labelled with path. It returns an empty string when
// nothing changed.
func (p *FixPlan) UnifiedDiff(path string, original []byte) (string, error) {
	if !p.Changed {
		return "", nil
	}
	// Normalize separators to "/" so the a/ and b/ header paths are valid unified
	// diff headers on every platform (on Windows path can contain backslashes,
	// which produce non-standard headers that common patch tooling rejects).
	headerPath := filepath.ToSlash(path)
	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        splitDiffLines(string(original)),
		B:        splitDiffLines(string(p.NewContent)),
		FromFile: "a/" + headerPath,
		ToFile:   "b/" + headerPath,
		Context:  3,
	})
}

// splitDiffLines splits s into newline-terminated lines for difflib. Unlike
// difflib.SplitLines it does NOT append a trailing "\n" to the last element:
// that helper turns a file ending in "\n" into a spurious empty final line,
// which makes the emitted hunk claim one more line than the file actually has.
// GNU patch(1) rejects that phantom trailing context line ("Hunk #N FAILED"),
// even though BSD patch tolerates it -- so the extra line breaks the
// --diff -> patch round-trip on Linux CI. Dropping the trailing empty element
// keeps hunk line counts exact and the diff cleanly appliable.
func splitDiffLines(s string) []string {
	lines := strings.SplitAfter(s, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

// LoadComposedFromBytes parses raw solution bytes leniently with filePath
// recorded on the solution and composes any referenced partials relative to
// filepath.Dir(filePath). When filePath is empty or raw declares no compose
// entries, the parsed primary solution is returned directly.
func LoadComposedFromBytes(raw []byte, filePath string) (*solution.Solution, error) {
	sol := &solution.Solution{}
	if filePath != "" {
		sol.SetPath(filePath)
	}
	if err := sol.LoadFromBytesLenient(raw); err != nil {
		return nil, err
	}
	if len(sol.Compose) > 0 && filePath != "" {
		composed, err := bundler.Compose(sol, filepath.Dir(filePath))
		if err != nil {
			return nil, err
		}
		composed.SetPath(filePath)
		return composed, nil
	}
	return sol, nil
}

func isComposedPartFinding(findingFile string, parts []solution.ComposedPart) bool {
	if findingFile == "" || len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if part.Path != "" && sameSourceFile(findingFile, part.Path) {
			return true
		}
	}
	return false
}

// ComputeFixPlan lints the solution parsed from raw and applies every registered
// fixer to the fixable findings, producing a FixPlan. It never writes to disk --
// IO stays in the command layer.
//
// Fixes are applied iteratively: each fixer runs against a solution freshly
// parsed (and composed, when compose entries are present) from the current
// already-partially-fixed bytes, so byte offsets stay valid across successive
// renames and off-file references or collisions in composed partials fail safe
// as skipped outcomes rather than corrupting the primary file. A fixer's wrapped
// ErrNotFixable is recorded as a skipped outcome and the run continues; any
// other error aborts the run so a partially-fixed file is never returned.
func ComputeFixPlan(raw []byte, filePath string, registry *provider.Registry) (*FixPlan, error) {
	plan := &FixPlan{}

	sol, err := LoadComposedFromBytes(raw, filePath)
	if err != nil {
		return nil, fmt.Errorf("parse solution: %w", err)
	}
	var reg providerLookup
	if registry != nil {
		reg = registry
	}
	result := Solution(sol, filePath, reg)
	parts := sol.ComposedParts()

	// Findings originate from ranging over Go maps (e.g. spec.resolvers), so
	// their order is nondeterministic across runs. Collect the fixable ones and
	// sort by rule then location so the applied edits -- and therefore the
	// resulting bytes and any --diff preview -- are stable and reproducible, and
	// interacting renames (e.g. target-name collisions) resolve identically
	// every run.
	fixable := make([]*Finding, 0, len(result.Findings))
	for _, f := range result.Findings {
		if _, ok := defaultFixers[f.RuleName]; ok {
			fixable = append(fixable, f)
		}
	}
	sort.SliceStable(fixable, func(i, j int) bool {
		oi, oj := fixerOrder(fixable[i].RuleName), fixerOrder(fixable[j].RuleName)
		if oi != oj {
			return oi < oj
		}
		if fixable[i].RuleName != fixable[j].RuleName {
			return fixable[i].RuleName < fixable[j].RuleName
		}
		return compareFixLocations(fixable[i].Location, fixable[j].Location)
	})

	current := append([]byte(nil), raw...)
	for _, f := range fixable {
		if isComposedPartFinding(f.SourceFile, parts) {
			plan.Outcomes = append(plan.Outcomes, FixOutcome{
				RuleName: f.RuleName,
				Location: f.Location,
				Applied:  false,
				Detail:   fmt.Sprintf("defined in composed file %s: %v", f.SourceFile, ErrNotFixable),
			})
			continue
		}

		fx := defaultFixers[f.RuleName]

		// Re-parse (and compose) the current bytes so the fixer computes edits
		// against up-to-date offsets and full composed symbols after any
		// preceding rename.
		cur, err := LoadComposedFromBytes(current, filePath)
		if err != nil {
			return nil, fmt.Errorf("re-parse solution before fixing %s at %s: %w", f.RuleName, f.Location, err)
		}

		fix, err := fx(cur, f)
		if err != nil {
			if errors.Is(err, ErrNotFixable) {
				plan.Outcomes = append(plan.Outcomes, FixOutcome{
					RuleName: f.RuleName,
					Location: f.Location,
					Applied:  false,
					Detail:   err.Error(),
				})
				continue
			}
			return nil, fmt.Errorf("compute fix for %s at %s: %w", f.RuleName, f.Location, err)
		}
		if fix == nil || len(fix.Edits) == 0 {
			continue
		}

		next, err := refactor.Apply(current, fix.Edits)
		if err != nil {
			return nil, fmt.Errorf("apply fix for %s at %s: %w", f.RuleName, f.Location, err)
		}
		current = next
		plan.Outcomes = append(plan.Outcomes, FixOutcome{
			RuleName: f.RuleName,
			Location: f.Location,
			Applied:  true,
			Detail:   fix.Detail,
		})
	}

	plan.NewContent = current
	plan.Changed = !bytes.Equal(raw, current)
	return plan, nil
}
