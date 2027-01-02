// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package refactor performs source-preserving refactorings on solution files.
//
// Refactorings are expressed as a set of TextEdits (a Range plus replacement
// text). Applying edits replaces only the exact bytes of each occurrence, so
// comments, key order, and formatting are preserved verbatim -- there is no YAML
// round-trip. The same edits drive a CLI rewrite (Apply to bytes) and an LSP
// WorkspaceEdit (map each TextEdit to an LSP edit).
//
// Correctness is guarded, not best-effort: RenameResolver refuses to produce
// edits when the reference index is incomplete (refindex.Unresolved() > 0),
// because a missed reference would silently break the solution. It is safer to
// abort a rename than to perform a partial one.
package refactor

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/authorfuncs"
	"github.com/oakwood-commons/scafctl/pkg/refindex"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/oakwood-commons/scafctl/pkg/tmplfiles"
)

// ErrMissingSolutionDir is returned by RenameSymbolWithTemplates when
// IncludeTemplates is true and SolutionDir is empty.
var ErrMissingSolutionDir = errors.New("include-templates requires a resolvable solution directory")

// ErrComposeRoot is returned by RenameSymbolWithTemplates when the solution
// declares compose entries, because renaming only the root file would leave
// references in composed files unchanged.
var ErrComposeRoot = errors.New("solution uses compose to split across multiple files; renaming in a split solution would leave references in other files unchanged")

// ErrComposedFile is returned by RenameSymbolWithTemplates when the document
// has no apiVersion, kind, or metadata (a composed partial file), because
// renaming a single partial file would leave references in the root and
// sibling files unchanged.
var ErrComposedFile = errors.New("file has no apiVersion, kind, or metadata and appears to be a composed partial; renaming a single file would leave references in other files unchanged")

// ResolverNamePattern is the canonical pattern a resolver name must match. It
// mirrors the pattern enforced on resolver names and rslvr references in the
// spec struct tags.
const ResolverNamePattern = `^[a-zA-Z_][a-zA-Z0-9_-]*$`

var resolverNameRe = regexp.MustCompile(ResolverNamePattern)

// TextEdit is a single replacement of a source Range with NewText.
type TextEdit struct {
	// Range is the half-open span of source to replace.
	Range sourcepos.Range
	// NewText is the replacement text.
	NewText string
}

// FileEdits groups all text edits targeting a single file alongside its
// original bytes so callers can compute rewritten buffers without re-reading
// disk.
type FileEdits struct {
	Path     string
	Original []byte
	Edits    []TextEdit
}

// RenameOptions configures symbol renaming across external template files.
type RenameOptions struct {
	// IncludeTemplates enables discovering and rewriting byte-exact references
	// in in-tree external Go template files. Ignored for SymbolCall because
	// spec.calls are only referenced structurally in YAML, never in templates.
	IncludeTemplates bool
	// SolutionDir is the base directory used to resolve relative external
	// template paths. Required when IncludeTemplates is true.
	SolutionDir string
}

// RenameResult is the outcome of a rename: the names involved, the flat union
// of edits across all files, per-file edit groupings, and any external
// discovery caveats.
type RenameResult struct {
	OldName    string
	NewName    string
	Edits      []TextEdit
	Files      []FileEdits
	Incomplete bool
	Reasons    []string
}

// Apply applies the result's edits to raw and returns the rewritten bytes
// (single-file convenience helper).
func (r *RenameResult) Apply(raw []byte) ([]byte, error) {
	return Apply(raw, r.Edits)
}

// ApplyAll computes rewritten file buffers for every affected file in memory.
// If any file has out-of-bounds or overlapping edits, it returns an error
// before any caller touches disk.
func (r *RenameResult) ApplyAll() (map[string][]byte, error) {
	if len(r.Files) == 0 {
		return map[string][]byte{}, nil
	}
	files := make(map[string][]byte, len(r.Files))
	edits := r.Edits
	if len(edits) == 0 {
		for _, fe := range r.Files {
			edits = append(edits, fe.Edits...)
		}
	}
	for _, fe := range r.Files {
		files[fe.Path] = fe.Original
	}
	return ApplyMulti(files, edits)
}

// RenameResolver computes the edits to rename a resolver and every reference to
// it (dependsOn entries, rslvr values, CEL _.name uses, explicit template
// ._.name uses, and the definition key). It is RenameSymbol for resolvers; see
// RenameSymbol for the refusal conditions.
func RenameResolver(sol *solution.Solution, oldName, newName string) (*RenameResult, error) {
	return RenameSymbol(sol, refindex.SymbolResolver, oldName, newName)
}

// RenameAction computes the edits to rename an action and every reference to it
// (dependsOn entries, __actions.name CEL uses, and .__actions.name template
// uses, plus the definition). It refuses (producing no edits) under the same
// conditions as RenameResolver.
func RenameAction(sol *solution.Solution, oldName, newName string) (*RenameResult, error) {
	return RenameSymbol(sol, refindex.SymbolAction, oldName, newName)
}

// RenameCall computes the edits to rename a spec.calls definition and every
// call: reference to it (in resolver with/transform/validate steps and workflow
// actions), plus the definition key. It refuses (producing no edits) under the
// same conditions as RenameResolver.
func RenameCall(sol *solution.Solution, oldName, newName string) (*RenameResult, error) {
	return RenameSymbol(sol, refindex.SymbolCall, oldName, newName)
}

// RenameFunction computes the edits to rename a spec.functions definition and
// every {{ name ... }} invocation of it across templates (including other
// function bodies), plus the definition key. It refuses (producing no edits)
// under the same conditions as RenameResolver.
func RenameFunction(sol *solution.Solution, oldName, newName string) (*RenameResult, error) {
	return RenameSymbol(sol, refindex.SymbolFunction, oldName, newName)
}

// validateNewName checks that name is a valid new name for a symbol of the given
// kind. Author functions are Go-template identifiers with a stricter grammar (no
// hyphens, no reserved "__" prefix, no collision with a built-in/extension
// function) than resolver/action/call names, so they are validated with the same
// rule the loader enforces. A rename to an invalid name would produce a broken
// solution, so this guard is what keeps the rename all-or-nothing.
func validateNewName(kind refindex.SymbolKind, name string) error {
	if kind == refindex.SymbolFunction {
		return authorfuncs.ValidateFunctionName(name)
	}
	if !resolverNameRe.MatchString(name) {
		return fmt.Errorf("%q is not a valid %s name (must match %s)", name, kind, ResolverNamePattern)
	}
	return nil
}

// isComposedFile reports whether sol lacks apiVersion, kind, and metadata,
// identifying a composed partial YAML file rather than a standalone solution.
// When sol has already passed through ApplyDefaults (such as via
// LoadFromBytesLenient), it inspects the raw source bytes so defaulted header
// fields do not mask a composed partial.
func isComposedFile(sol *solution.Solution) bool {
	if sol.APIVersion == "" && sol.Kind == "" && sol.Metadata.IsZero() {
		return true
	}
	if !hasOnlyDefaultEnvelope(sol) {
		return false
	}
	raw := sol.RawContent()
	if len(raw) == 0 {
		return false
	}
	var rawSol solution.Solution
	if err := rawSol.UnmarshalFromBytes(raw); err != nil {
		return false
	}
	return rawSol.APIVersion == "" && rawSol.Kind == "" && rawSol.Metadata.IsZero()
}

func hasOnlyDefaultEnvelope(sol *solution.Solution) bool {
	if sol.APIVersion != solution.DefaultAPIVersion || sol.Kind != solution.SolutionKind {
		return false
	}
	if sol.Metadata.Version == nil || !sol.Metadata.Version.Equal(solution.DefaultVersion()) {
		return false
	}
	m := sol.Metadata
	m.Version = nil
	return m.IsZero()
}

// RenameSymbol computes the edits to rename a symbol of the given kind and every
// reference to it within the single solution file. See
// RenameSymbolWithTemplates for the refusal conditions and multi-file options.
func RenameSymbol(sol *solution.Solution, kind refindex.SymbolKind, oldName, newName string) (*RenameResult, error) {
	return RenameSymbolWithTemplates(sol, kind, oldName, newName, RenameOptions{})
}

// RenameSymbolWithTemplates computes the edits to rename a symbol of the given
// kind and every reference to it, optionally extending to discovered in-tree
// external template files when opts.IncludeTemplates is true.
//
// It returns an error, producing NO edits, when:
//   - sol is nil;
//   - sol declares compose entries (root of a multi-file solution);
//   - sol has no apiVersion, kind, or metadata (a composed partial file);
//   - newName is not a valid name;
//   - newName equals oldName;
//   - opts.IncludeTemplates is true and opts.SolutionDir is empty;
//   - oldName is not defined in the solution;
//   - newName already names a symbol of the same kind (collision); or
//   - the reference index is incomplete for oldName (some references in the
//     solution or in-tree external templates could not be located), which would
//     make a rename partial and unsafe.
//
// For SymbolCall, spec.calls only exist in YAML (call:) and never in Go
// templates, so external template scanning is a no-op.
func RenameSymbolWithTemplates(sol *solution.Solution, kind refindex.SymbolKind, oldName, newName string, opts RenameOptions) (*RenameResult, error) {
	if sol == nil {
		return nil, fmt.Errorf("rename %s: nil solution", kind)
	}
	if len(sol.Compose) > 0 {
		return nil, fmt.Errorf("rename %s: %w", kind, ErrComposeRoot)
	}
	if isComposedFile(sol) {
		return nil, fmt.Errorf("rename %s: %w", kind, ErrComposedFile)
	}
	if err := validateNewName(kind, newName); err != nil {
		return nil, fmt.Errorf("rename %s: %w", kind, err)
	}
	if oldName == newName {
		return nil, fmt.Errorf("rename %s: new name equals old name %q", kind, oldName)
	}
	if opts.IncludeTemplates && opts.SolutionDir == "" {
		return nil, fmt.Errorf("rename %s: %w", kind, ErrMissingSolutionDir)
	}

	var (
		idx     *refindex.Index
		buffers map[string][]byte
		disc    tmplfiles.Discovery
		err     error
	)
	if opts.IncludeTemplates && kind != refindex.SymbolCall {
		idx, buffers, disc, err = refindex.BuildWithTemplates(sol, refindex.BuildOptions{
			IncludeTemplates: true,
			SolutionDir:      opts.SolutionDir,
		})
	} else {
		idx, buffers, disc, err = refindex.BuildWithTemplates(sol, refindex.BuildOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("rename %s: %w", kind, err)
	}

	if _, ok := idx.Definition(kind, oldName); !ok {
		return nil, fmt.Errorf("rename %s: %s %q is not defined", kind, kind, oldName)
	}
	if _, ok := idx.Definition(kind, newName); ok {
		return nil, fmt.Errorf("rename %s: %s %q already exists", kind, kind, newName)
	}

	// Refuse a partial rewrite: if any reference to oldName could not be located
	// byte-exact, a rename might miss it and silently break the solution. This is
	// symbol-scoped -- unlocatable references to OTHER symbols do not block this
	// rename, but references whose target could not be determined at all do.
	if n := idx.UnresolvedFor(kind, oldName); n > 0 {
		return nil, fmt.Errorf("rename %s: %d reference(s) to %q could not be located; aborting to avoid a partial rename", kind, n, oldName)
	}

	occ := idx.Occurrences(kind, oldName)
	grouped := make(map[string][]TextEdit)
	for _, r := range occ {
		f := r.Range.Start.File
		grouped[f] = append(grouped[f], TextEdit{Range: r.Range, NewText: newName})
	}

	// Order files deterministically: solution file first, then external files
	// sorted alphabetically by path.
	solPath := sol.GetPath()
	orderedPaths := make([]string, 0, len(grouped))
	if _, hasSol := grouped[solPath]; hasSol {
		orderedPaths = append(orderedPaths, solPath)
	}
	var otherPaths []string
	for p := range grouped {
		if p == solPath {
			continue
		}
		otherPaths = append(otherPaths, p)
	}
	sort.Strings(otherPaths)
	orderedPaths = append(orderedPaths, otherPaths...)

	fileEdits := make([]FileEdits, 0, len(orderedPaths))
	flatEdits := make([]TextEdit, 0, len(occ))
	for _, p := range orderedPaths {
		pe := grouped[p]
		fileEdits = append(fileEdits, FileEdits{
			Path:     p,
			Original: buffers[p],
			Edits:    pe,
		})
		flatEdits = append(flatEdits, pe...)
	}

	return &RenameResult{
		OldName:    oldName,
		NewName:    newName,
		Edits:      flatEdits,
		Files:      fileEdits,
		Incomplete: disc.Incomplete,
		Reasons:    disc.Reasons,
	}, nil
}

// ApplyMulti applies edits grouped by Range.Start.File against files and
// returns a new map containing the rewritten bytes for every key in files.
// Files with no edits are copied unchanged; input buffers are never mutated.
// Returns an error if any edit targets a file missing from files, spans across
// two different files, is out of bounds, or overlaps another edit.
func ApplyMulti(files map[string][]byte, edits []TextEdit) (map[string][]byte, error) {
	byFile := make(map[string][]TextEdit)
	for _, e := range edits {
		if e.Range.End.File != "" && e.Range.End.File != e.Range.Start.File {
			return nil, fmt.Errorf("apply: edit spans multiple files (%q to %q)", e.Range.Start.File, e.Range.End.File)
		}
		if _, ok := files[e.Range.Start.File]; !ok {
			return nil, fmt.Errorf("apply: no buffer for %q", e.Range.Start.File)
		}
		byFile[e.Range.Start.File] = append(byFile[e.Range.Start.File], e)
	}

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	out := make(map[string][]byte, len(files))
	for _, p := range paths {
		applied, err := Apply(files[p], byFile[p])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out[p] = applied
	}
	return out, nil
}

// Apply applies edits to raw and returns the rewritten bytes. Edits are applied
// left-to-right against the original byte offsets (resolved via a LineIndex);
// overlapping edits are rejected. The input is not mutated.
func Apply(raw []byte, edits []TextEdit) ([]byte, error) {
	if len(edits) == 0 {
		return append([]byte(nil), raw...), nil
	}

	li := sourcepos.NewLineIndex(raw, "")

	type span struct {
		start, end int
		text       string
	}
	spans := make([]span, 0, len(edits))
	for _, e := range edits {
		start := li.Offset(e.Range.Start)
		end := li.Offset(e.Range.End)
		if start < 0 || end > len(raw) || start > end {
			return nil, fmt.Errorf("apply: edit range %s is out of bounds", e.Range)
		}
		spans = append(spans, span{start: start, end: end, text: e.NewText})
	}

	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end < spans[j].end
	})

	var buf bytes.Buffer
	buf.Grow(len(raw))
	last := 0
	for _, sp := range spans {
		if sp.start < last {
			return nil, fmt.Errorf("apply: overlapping edits at byte %d", sp.start)
		}
		buf.Write(raw[last:sp.start])
		buf.WriteString(sp.text)
		last = sp.end
	}
	buf.Write(raw[last:])
	return buf.Bytes(), nil
}
