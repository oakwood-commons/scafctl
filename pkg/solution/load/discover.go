// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package load

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/telemetry"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

var (
	// ErrNoSolutionFound is returned when auto-discovery finds no solution file.
	ErrNoSolutionFound = errors.New("no solution path provided and no solution file found in default locations")
	// ErrAmbiguousSolution is returned when auto-discovery finds several
	// solution files and the loader is configured with DiscoveryRiskHigh.
	ErrAmbiguousSolution = errors.New("multiple solution files found")
)

// DiscoveryRisk controls how DiscoverLoader handles multiple matches.
type DiscoveryRisk int

const (
	// DiscoveryRiskLow loads the first match. Suitable for run, lint, test.
	DiscoveryRiskLow DiscoveryRisk = iota
	// DiscoveryRiskHigh fails with ErrAmbiguousSolution when more than one
	// solution file is found. Suitable for build, push, refactor.
	DiscoveryRiskHigh
)

// Discovery describes a solution file found by auto-discovery.
type Discovery struct {
	Path          string   `json:"path" yaml:"path" doc:"Absolute path of the discovered solution file" maxLength:"4096" example:"/work/solution.yaml"`
	IsActionFile  bool     `json:"isActionFile" yaml:"isActionFile" doc:"True when the discovered file is an action file"`
	AlternatePath string   `json:"alternatePath,omitempty" yaml:"alternatePath,omitempty" doc:"A complementary solution or action file found alongside the discovered one" maxLength:"4096" example:"/work/actions.yaml"`
	ProjectRoot   string   `json:"projectRoot,omitempty" yaml:"projectRoot,omitempty" doc:"Enclosing project root directory when a file is discovered in a parent directory" maxLength:"4096" example:"/work"`
	SkippedPaths  []string `json:"skippedPaths,omitempty" yaml:"skippedPaths,omitempty" doc:"Candidate action or task files skipped because their content is not a solution or action file" maxItems:"100"`
}

type noSolutionFoundError struct {
	msg     string
	skipped []string
}

func (e *noSolutionFoundError) Error() string { return e.msg }

func (e *noSolutionFoundError) Unwrap() error { return ErrNoSolutionFound }

// HasSkippedFiles reports whether err wraps ErrNoSolutionFound and skipped one
// or more candidate files whose content belongs to another tool.
func HasSkippedFiles(err error) bool {
	var nse *noSolutionFoundError
	return errors.As(err, &nse) && len(nse.skipped) > 0
}

// FormatSkippedFiles formats a human-readable suffix naming candidate files
// skipped because their content does not match binaryName.
func FormatSkippedFiles(baseDir string, skipped []string, binaryName string) string {
	if len(skipped) == 0 {
		return ""
	}
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}
	rel := make([]string, 0, len(skipped))
	seen := make(map[string]struct{}, len(skipped))
	for _, p := range skipped {
		disp := displayRelativePath(baseDir, p)
		if _, dup := seen[disp]; dup {
			continue
		}
		seen[disp] = struct{}{}
		rel = append(rel, disp)
	}
	return fmt.Sprintf("skipped %s (not a %s file)", strings.Join(rel, ", "), binaryName)
}

// HasExplicitWorkingDirectory reports whether ctx carries an explicit working
// directory override (such as --cwd or a directory positional target), which
// disables parent-directory auto-discovery walks.
func HasExplicitWorkingDirectory(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	cwd, ok := provider.WorkingDirectoryFromContext(ctx)
	return ok && cwd != ""
}

// DiscoverLoader finds a solution file in default locations and loads it via a
// FileLoader. Candidate paths are resolved against the context working
// directory (--cwd).
// Supported kinds: KindAutoDiscover.
type DiscoverLoader struct {
	files                   *FileLoader
	binaryName              string
	statFunc                fs.StatFunc
	evalSymlinks            func(string) (string, error)
	mode                    settings.DiscoveryMode
	risk                    DiscoveryRisk
	walkParents             bool
	customActionFiles       []string
	additionalSolutionFiles []string
	actionFileNames         []string
	alwaysKeepNames         []string
	folders                 []string
	fileNames               []string
	fallbackFileNames       []string
}

var _ Loader = (*DiscoverLoader)(nil)

// DiscoverOption configures a DiscoverLoader.
type DiscoverOption func(*DiscoverLoader)

// WithStatFunc overrides the function used to check whether candidate files
// exist. Defaults to os.Stat.
func WithStatFunc(statFunc fs.StatFunc) DiscoverOption {
	return func(l *DiscoverLoader) {
		l.statFunc = statFunc
	}
}

// WithDiscoveryMode selects which file names are searched and how matches are
// ordered. Defaults to settings.DiscoveryModeSolution.
func WithDiscoveryMode(mode settings.DiscoveryMode) DiscoverOption {
	return func(l *DiscoverLoader) {
		l.mode = mode
	}
}

// WithCustomActionFiles replaces the default action file names in
// settings.DiscoveryModeAction and the action-file fallback in
// settings.DiscoveryModeResolver. Matches are treated as action files.
func WithCustomActionFiles(names []string) DiscoverOption {
	return func(l *DiscoverLoader) {
		l.customActionFiles = slices.Clone(names)
	}
}

// WithAdditionalSolutionFiles appends additional bare solution file names
// (deduplicated) after settings.SolutionFileNamesFor(binaryName) across
// discovery modes so standard solution file names continue to work.
func WithAdditionalSolutionFiles(names []string) DiscoverOption {
	return func(l *DiscoverLoader) {
		l.additionalSolutionFiles = slices.Clone(names)
	}
}

// WithDiscoveryRisk sets how multiple matches are handled. Defaults to
// DiscoveryRiskLow.
func WithDiscoveryRisk(risk DiscoveryRisk) DiscoverOption {
	return func(l *DiscoverLoader) {
		l.risk = risk
	}
}

// WithWalkParents enables walking parent directories when auto-discovery finds
// no matches in the starting directory. In settings.DiscoveryModeAction only
// action file names are searched in ancestor directories; in
// settings.DiscoveryModeResolver each ancestor directory searches solution file
// names first and then action file names. Walk-up stops after checking a
// directory containing a .git entry or upon reaching the filesystem root. Has
// no effect in settings.DiscoveryModeSolution.
func WithWalkParents(walk bool) DiscoverOption {
	return func(l *DiscoverLoader) {
		l.walkParents = walk
	}
}

// NewDiscoverLoader returns a DiscoverLoader that searches the default folders
// and file names for binaryName (see settings.SolutionFoldersFor and
// settings.FileNamesForMode) and loads the chosen match with files.
// A nil files uses NewFileLoader(); an empty binaryName uses
// settings.CliBinaryName.
func NewDiscoverLoader(files *FileLoader, binaryName string, opts ...DiscoverOption) *DiscoverLoader {
	if files == nil {
		files = NewFileLoader()
	}
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}
	l := &DiscoverLoader{
		files:        files,
		binaryName:   binaryName,
		statFunc:     os.Stat,
		evalSymlinks: filepath.EvalSymlinks,
	}
	for _, opt := range opts {
		opt(l)
	}
	l.folders = settings.SolutionFoldersFor(binaryName)
	l.actionFileNames = settings.ActionOnlyFileNames(l.customActionFiles)
	nonTaskBuiltins := make([]string, 0, len(settings.SolutionFileNamesFor(binaryName)))
	for _, name := range settings.SolutionFileNamesFor(binaryName) {
		if !settings.IsTaskFile(name) {
			nonTaskBuiltins = append(nonTaskBuiltins, name)
		}
	}
	l.alwaysKeepNames = settings.AppendAdditionalFileNames(nonTaskBuiltins, l.additionalSolutionFiles)
	if l.mode == settings.DiscoveryModeResolver {
		l.fileNames = settings.AppendAdditionalFileNames(settings.SolutionFileNamesFor(binaryName), l.additionalSolutionFiles)
		l.fallbackFileNames = l.actionFileNames
	} else {
		l.fileNames = settings.AppendAdditionalFileNames(
			settings.FileNamesForMode(l.mode, binaryName, l.customActionFiles),
			l.additionalSolutionFiles,
		)
	}
	return l
}

// Discover returns every solution file found, in priority order: folder
// order first, then file name order. In settings.DiscoveryModeAction, action
// files are moved ahead of solution files. In settings.DiscoveryModeResolver,
// solution files are searched first across all folders and action files are
// searched only when no solution file exists. AlternatePath is set on the
// first result only. Action files and taskfiles (taskfile.yaml/yml) whose
// content belongs to another tool are skipped. Returns ErrNoSolutionFound
// when nothing matches.
func (l *DiscoverLoader) Discover(ctx context.Context) ([]Discovery, error) {
	_, span := telemetry.Tracer(telemetry.TracerSolution).Start(
		ctx, "solution.load.Discover",
		trace.WithAttributes(attribute.String("solution.discovery.mode", l.mode.String())),
	)
	defer span.End()

	// Search from the logical working directory (--cwd), not the process
	// working directory. --cwd never calls os.Chdir; it only sets this context
	// value, and everything else that resolves paths (resolvers, __cwd, state)
	// reads from it. Using os.Stat on relative paths would
	// make `--cwd X` discover a solution from wherever the shell happens to be.
	// The returned paths are absolute so callers don't have to know which base
	// directory was used.
	base, err := provider.AbsFromContext(ctx, ".")
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, fmt.Errorf("resolving discovery base directory: %w", err)
	}

	log := logger.FromContext(ctx).WithValues("base", base, "mode", l.mode.String())
	log.V(1).Info("searching for solution files", "folders", l.folders, "fileNames", l.fileNames)

	seen := make(map[string]struct{})
	var skipped []string
	matchDir := base

	found := l.searchFolders(ctx, base, l.fileNames, seen, &skipped)
	if len(found) == 0 && len(l.fallbackFileNames) > 0 {
		log.V(1).Info("no solution files found; falling back to action files", "folders", l.folders, "fileNames", l.fallbackFileNames)
		found = l.searchFolders(ctx, base, l.fallbackFileNames, seen, &skipped)
	}
	if len(found) == 0 && l.walkParents {
		switch l.mode {
		case settings.DiscoveryModeAction:
			found, matchDir = l.walkParentActionFiles(ctx, base, seen, &skipped)
		case settings.DiscoveryModeResolver:
			found, matchDir = l.walkParentResolverFiles(ctx, base, seen, &skipped)
		case settings.DiscoveryModeSolution:
		}
	}

	if len(found) == 0 {
		msgFmt := "%s in %s (searched: %s)"
		if l.walkParents && (l.mode == settings.DiscoveryModeAction || l.mode == settings.DiscoveryModeResolver) {
			msgFmt = "%s in %s or parent directories (searched: %s)"
		}
		msg := fmt.Sprintf(msgFmt, ErrNoSolutionFound.Error(), base, strings.Join(l.candidates(), ", "))
		if len(skipped) > 0 {
			msg += "; " + FormatSkippedFiles(base, skipped, l.binaryName)
		}
		err := &noSolutionFoundError{msg: msg, skipped: slices.Clone(skipped)}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if l.mode == settings.DiscoveryModeAction {
		slices.SortStableFunc(found, func(a, b Discovery) int {
			switch {
			case a.IsActionFile == b.IsActionFile:
				return 0
			case a.IsActionFile:
				return -1
			default:
				return 1
			}
		})
	}
	if l.walkParents && found[0].IsActionFile && found[0].ProjectRoot == "" {
		l.assignDiscoveryFolderRoot(base, found)
	}
	found[0].AlternatePath = l.alternatePath(ctx, matchDir, found)
	if len(skipped) > 0 {
		found[0].SkippedPaths = skipped
	}

	span.SetAttributes(
		attribute.String("solution.path", found[0].Path),
		attribute.Int("solution.discovery.matches", len(found)),
	)
	if found[0].ProjectRoot != "" {
		span.SetAttributes(attribute.String("solution.discovery.project_root", found[0].ProjectRoot))
	}
	log.V(1).Info("found solution files", "paths", discoveryPaths(found))
	return found, nil
}

// walkParentActionFiles walks upward from the symlink-resolved base directory
// looking exclusively for action file names across l.folders. It returns
// matches from the nearest ancestor directory with ProjectRoot set to that
// directory (or its enclosing directory when matched directly inside a
// configured discovery folder without a .git boundary), stopping after checking
// a directory containing a .git entry, upon context cancellation, or at the
// filesystem root. If symlink resolution fails, it refuses lexical traversal
// and returns nil.
func (l *DiscoverLoader) walkParentActionFiles(ctx context.Context, base string, seen map[string]struct{}, skipped *[]string) ([]Discovery, string) {
	actionNames := l.effectiveActionFileNames()
	if len(actionNames) == 0 {
		return nil, ""
	}
	return l.walkParentDirs(ctx, base, func(dir string) []Discovery {
		return l.searchFolders(ctx, dir, actionNames, seen, skipped)
	})
}

// walkParentResolverFiles walks upward from the symlink-resolved base directory
// searching solution file names first and then action file names in each
// ancestor directory, stopping at the first ancestor directory that matches
// either, after checking a .git boundary, upon context cancellation, or at the
// filesystem root.
func (l *DiscoverLoader) walkParentResolverFiles(ctx context.Context, base string, seen map[string]struct{}, skipped *[]string) ([]Discovery, string) {
	return l.walkParentDirs(ctx, base, func(dir string) []Discovery {
		matches := l.searchFolders(ctx, dir, l.fileNames, seen, skipped)
		if len(matches) == 0 && len(l.fallbackFileNames) > 0 {
			matches = l.searchFolders(ctx, dir, l.fallbackFileNames, seen, skipped)
		}
		return matches
	})
}

func (l *DiscoverLoader) walkParentDirs(ctx context.Context, base string, searchDir func(dir string) []Discovery) ([]Discovery, string) {
	log := logger.FromContext(ctx).WithValues("base", base, "mode", l.mode.String())
	resolvedBase, err := l.evalSymlinks(base)
	if err != nil {
		log.V(1).Info("skipping parent discovery after symlink resolution error", "error", err)
		return nil, ""
	}
	dir := filepath.Clean(resolvedBase)
	for ctx.Err() == nil {
		if l.hasGitBoundary(dir) {
			log.V(1).Info("reached .git boundary during parent discovery", "dir", dir)
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
		matches := searchDir(dir)
		if len(matches) > 0 {
			projectRoot := l.projectRootForMatch(dir, matches[0].Path)
			for i := range matches {
				matches[i].ProjectRoot = projectRoot
			}
			log.V(1).Info("discovered file in parent directory", "projectRoot", projectRoot, "path", matches[0].Path)
			return matches, dir
		}
	}
	return nil, ""
}

// assignDiscoveryFolderRoot sets ProjectRoot to the enclosing project directory
// when action discovery begins directly inside a configured discovery folder
// (such as .scafctl or scafctl) that does not itself mark a .git boundary.
func (l *DiscoverLoader) assignDiscoveryFolderRoot(base string, found []Discovery) {
	resolvedBase, err := l.evalSymlinks(base)
	if err != nil {
		return
	}
	dir := filepath.Clean(resolvedBase)
	cleanBase := filepath.Clean(base)
	matchDir := filepath.Dir(found[0].Path)
	if matchDir != dir && matchDir != cleanBase {
		return
	}
	if root := l.projectRootForMatch(dir, filepath.Join(dir, filepath.Base(found[0].Path))); root != dir {
		for i := range found {
			if found[i].IsActionFile {
				found[i].ProjectRoot = root
			}
		}
	}
}

// projectRootForMatch returns the project root directory for a file
// discovered while evaluating dir. When the file lives directly inside a
// non-empty configured discovery folder (e.g. .scafctl/ or scafctl/) that has
// no .git boundary of its own, the enclosing parent directory is the project
// root rather than the configuration folder itself.
func (l *DiscoverLoader) projectRootForMatch(dir, matchPath string) string {
	if !l.hasGitBoundary(dir) && filepath.Dir(matchPath) == dir && l.isDiscoveryFolder(filepath.Base(dir)) {
		parent := filepath.Dir(dir)
		if parent != dir {
			return parent
		}
	}
	return dir
}

func (l *DiscoverLoader) isDiscoveryFolder(name string) bool {
	if name == "" {
		return false
	}
	return slices.Contains(l.folders, name)
}

// hasGitBoundary reports whether dir contains a .git directory or file
// (git worktrees and submodules store .git as a regular file).
func (l *DiscoverLoader) hasGitBoundary(dir string) bool {
	_, err := l.statFunc(filepath.Join(dir, ".git"))
	return err == nil
}

// searchFolders searches l.folders x fileNames under base, skipping duplicate
// candidate paths and non-solution action/task files.
func (l *DiscoverLoader) searchFolders(ctx context.Context, base string, fileNames []string, seen map[string]struct{}, skipped *[]string) []Discovery {
	log := logger.FromContext(ctx).WithValues("base", base, "mode", l.mode.String())
	var found []Discovery
	for _, folder := range l.folders {
		if ctx != nil && ctx.Err() != nil {
			return found
		}
		for _, name := range fileNames {
			path := filepath.Join(base, folder, name)
			if _, dup := seen[path]; dup || !l.isFile(path) {
				continue
			}
			seen[path] = struct{}{}
			if l.shouldSniff(name) && !l.mayBeSolution(path) {
				log.V(1).Info("skipping file that is not a solution", "path", path)
				if w := writer.FromContext(ctx); w != nil {
					w.Verbosef("Skipping %s: not a %s file; continuing discovery", path, l.binaryName)
				}
				if skipped != nil {
					*skipped = append(*skipped, path)
				}
				continue
			}
			found = append(found, Discovery{
				Path:         path,
				IsActionFile: l.isActionFile(name) && !slices.Contains(l.alwaysKeepNames, name),
			})
		}
	}
	return found
}

// Load discovers the solution file and loads it with the FileLoader. With
// DiscoveryRiskHigh, more than one match fails with ErrAmbiguousSolution.
// The result's Source is the loaded local file; Discovery and OtherMatches
// describe what auto-discovery found.
func (l *DiscoverLoader) Load(ctx context.Context, c source.Classification) (*MaterializedSolution, error) {
	if c.Kind != source.KindAutoDiscover {
		return nil, fmt.Errorf("discover loader: %w: %s", ErrUnsupportedKind, c.Kind)
	}

	found, err := l.Discover(ctx)
	if err != nil {
		return nil, err
	}
	return l.loadFound(ctx, found)
}

// loadFound loads the first of found, a non-empty result of Discover.
func (l *DiscoverLoader) loadFound(ctx context.Context, found []Discovery) (*MaterializedSolution, error) {
	if l.risk == DiscoveryRiskHigh && len(found) > 1 {
		return nil, ambiguous(found)
	}

	m, err := l.files.Load(ctx, source.Classification{Kind: source.KindLocalFile, Ref: found[0].Path})
	if err != nil {
		return nil, err
	}
	m.Discovery = &found[0]
	if len(found) > 1 {
		m.OtherMatches = discoveryPaths(found[1:])
	}
	return m, nil
}

// DiscoveryOptionsFromContext extracts custom action and additional solution
// discovery options from ctx. Embedder-supplied slices on settings.Run take
// precedence over config.Config.Discovery when both are present, while slices
// marked as config-derived refresh from config.FromContext(ctx) when available.
func DiscoveryOptionsFromContext(ctx context.Context) []DiscoverOption {
	var (
		actionFiles, solutionFiles           []string
		actionFromConfig, solutionFromConfig bool
	)
	if s, ok := settings.FromContext(ctx); ok && s != nil {
		actionFiles = s.ActionDiscoveryFileNames
		actionFromConfig = s.ActionDiscoveryFromConfig
		solutionFiles = s.SolutionDiscoveryFileNames
		solutionFromConfig = s.SolutionDiscoveryFromConfig
	}
	if cfg := config.FromContext(ctx); cfg != nil {
		if len(actionFiles) == 0 || actionFromConfig {
			actionFiles = cfg.Discovery.ActionFiles
		}
		if len(solutionFiles) == 0 || solutionFromConfig {
			solutionFiles = cfg.Discovery.AdditionalFileNames
		}
	}
	var opts []DiscoverOption
	if len(actionFiles) > 0 {
		opts = append(opts, WithCustomActionFiles(actionFiles))
	}
	if len(solutionFiles) > 0 {
		opts = append(opts, WithAdditionalSolutionFiles(solutionFiles))
	}
	return opts
}

// DiscoverFirst returns the primary Discovery result auto-discovery finds from
// the context working directory (--cwd), applying risk and reporting verbose
// discovery diagnostics. Returns an error wrapping ErrNoSolutionFound when
// nothing is found.
func DiscoverFirst(ctx context.Context, risk DiscoveryRisk, opts ...DiscoverOption) (Discovery, error) {
	defaults := DiscoveryOptionsFromContext(ctx)
	found, err := NewDiscoverLoader(nil, settings.BinaryNameFromContext(ctx), append(defaults, opts...)...).Discover(ctx)
	if err != nil {
		return Discovery{}, err
	}
	if risk == DiscoveryRiskHigh && len(found) > 1 {
		return Discovery{}, ambiguous(found)
	}
	reportDiscovery(ctx, found[0], discoveryPaths(found[1:]))
	return found[0], nil
}

// DiscoverPath returns the path of the solution file auto-discovery finds
// from the context working directory (--cwd), for commands that need the file
// itself rather than the loaded solution. It searches the default folders and
// file names for the binary name and custom discovery file names in ctx unless
// overridden by opts. With DiscoveryRiskHigh, more than one match fails with
// ErrAmbiguousSolution; with DiscoveryRiskLow the first match wins. The choice
// is reported in verbose mode, as ReportDiscovery does. Returns an error
// wrapping ErrNoSolutionFound when nothing is found.
func DiscoverPath(ctx context.Context, risk DiscoveryRisk, opts ...DiscoverOption) (string, error) {
	d, err := DiscoverFirst(ctx, risk, opts...)
	if err != nil {
		return "", err
	}
	return d.Path, nil
}

// ReportDiscoveryNotice writes human-readable stderr notices for authoring
// commands when auto-discovery fell back to an action file or parent directory
// ("Using <path>") or skipped a coexisting action file in favor of a solution
// file ("Also found <alt>; use -f <alt> to target it."). Respects --quiet and
// never writes to stdout.
func ReportDiscoveryNotice(ctx context.Context, d *Discovery) {
	if d == nil {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil || w.IsQuiet() {
		return
	}
	baseDir := resolveDisplayBaseDir(ctx)
	if d.IsActionFile || d.ProjectRoot != "" {
		w.PlainStderrf("Using %s", displayRelativePath(baseDir, d.Path))
	}
	if d.AlternatePath != "" && !d.IsActionFile {
		alt := displayRelativePath(baseDir, d.AlternatePath)
		w.PlainStderrf("Also found %s; use -f %s to target it.", alt, alt)
	}
}

func resolveDisplayBaseDir(ctx context.Context) string {
	if ctx != nil {
		if inv, ok := provider.InvokingDirectoryFromContext(ctx); ok && inv != "" {
			return inv
		}
		if wd, err := provider.GetWorkingDirectory(ctx); err == nil && wd != "" {
			return wd
		}
	}
	wd, _ := os.Getwd()
	return wd
}

const maxRelativeParentHops = 4

func displayRelativePath(baseDir, targetPath string) string {
	if baseDir == "" || targetPath == "" {
		return filepath.ToSlash(targetPath)
	}
	cleanBase := filepath.Clean(baseDir)
	cleanTarget := filepath.Clean(targetPath)

	evalBase, bErr := filepath.EvalSymlinks(cleanBase)
	evalTarget, tErr := filepath.EvalSymlinks(cleanTarget)
	if bErr == nil && tErr == nil {
		if rel, relErr := filepath.Rel(evalBase, evalTarget); relErr == nil && rel != "." {
			slashRel := filepath.ToSlash(rel)
			if withinParentHopBudget(slashRel) && sharesNonRootAncestor(evalBase, evalTarget, rel) {
				if joinedEval, jErr := filepath.EvalSymlinks(filepath.Join(cleanBase, rel)); jErr == nil && joinedEval == evalTarget {
					return slashRel
				}
			}
		}
		return filepath.ToSlash(cleanTarget)
	}

	if rel, err := filepath.Rel(cleanBase, cleanTarget); err == nil && rel != "." {
		slashRel := filepath.ToSlash(rel)
		if withinParentHopBudget(slashRel) && sharesNonRootAncestor(cleanBase, cleanTarget, rel) {
			return slashRel
		}
	}
	return filepath.ToSlash(cleanTarget)
}

func withinParentHopBudget(slashRel string) bool {
	prefix := strings.Repeat("../", maxRelativeParentHops+1)
	return slashRel != strings.TrimSuffix(prefix, "/") && !strings.HasPrefix(slashRel, prefix)
}

func sharesNonRootAncestor(baseDir, targetPath, rel string) bool {
	slashRel := filepath.ToSlash(rel)
	if !strings.HasPrefix(slashRel, "../") && slashRel != ".." {
		return true
	}
	anc := baseDir
	for _, seg := range strings.Split(slashRel, "/") {
		if seg != ".." {
			break
		}
		anc = filepath.Dir(anc)
	}
	if filepath.Dir(anc) == anc && filepath.Dir(targetPath) != anc {
		return false
	}
	return true
}

// ReportDiscovery writes verbose auto-discovery details to the writer in ctx:
// the other matches that were not loaded, then the chosen path. No-op when
// the source was explicit or ctx has no writer.
func ReportDiscovery(ctx context.Context, ms *MaterializedSolution) {
	if ms == nil || ms.Discovery == nil {
		return
	}
	reportDiscovery(ctx, *ms.Discovery, ms.OtherMatches)
}

// ReportCatalogStatus writes catalog pull or local-catalog status for ms to
// stderr via the writer in ctx. Fresh remote pulls emit a status line on stderr
// unless quiet mode is active; local-catalog hits distinguish locally built
// artifacts from cached remote artifacts and emit only under verbose mode.
// No-op when ms was not served from a catalog or ctx has no writer.
func ReportCatalogStatus(ctx context.Context, ms *MaterializedSolution) {
	if ms == nil || ms.Served == nil {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil || w.IsQuiet() {
		return
	}
	if ms.Pulled {
		if ms.Served.Remote != "" {
			w.PlainStderrf("Pulled %s@%s from %s", ms.Served.Name, ms.Served.VersionOrDigest(), ms.Served.Remote)
		} else {
			w.PlainStderrf("Pulled %s@%s", ms.Served.Name, ms.Served.VersionOrDigest())
		}
		return
	}
	if ms.Served.Built {
		w.Verbosef("Using built solution %s@%s from local catalog", ms.Served.Name, ms.Served.VersionOrDigest())
		return
	}
	w.Verbosef("Using cached solution %s@%s from local catalog", ms.Served.Name, ms.Served.VersionOrDigest())
}

// reportDiscovery writes the verbose lines for the chosen path and the other
// matches. No-op when ctx has no writer.
func reportDiscovery(ctx context.Context, d Discovery, others []string) {
	w := writer.FromContext(ctx)
	if w == nil {
		return
	}
	if len(others) > 0 {
		w.Verbosef("Multiple solution files found (also: %s); using first match", strings.Join(others, ", "))
	}
	if d.ProjectRoot != "" {
		w.Verbosef("Using %s (project root: %s)", d.Path, d.ProjectRoot)
	} else {
		w.Verbosef("Using %s", d.Path)
	}
}

// ReportSource writes the verbose "Loading solution from" line for c to the
// writer in ctx. Auto-discovered sources are skipped: ReportDiscovery reports
// the chosen path once loaded. No-op when ctx has no writer.
func ReportSource(ctx context.Context, c source.Classification) {
	w := writer.FromContext(ctx)
	if w == nil {
		return
	}
	switch c.Kind {
	case source.KindStdin:
		w.Verbose("Loading solution from stdin")
	case source.KindAutoDiscover:
	case source.KindUnknown, source.KindURL, source.KindRemoteRef, source.KindCatalogQualified,
		source.KindBareName, source.KindLocalFile:
		w.Verbosef("Loading solution from: %s", c.Ref)
	}
}

// ambiguous returns the ErrAmbiguousSolution error for several matches.
func ambiguous(found []Discovery) error {
	return fmt.Errorf("%w: %s; use -f/--file to specify which one",
		ErrAmbiguousSolution, strings.Join(discoveryPaths(found), ", "))
}

// isFile reports whether path exists and is not a directory.
func (l *DiscoverLoader) isFile(path string) bool {
	info, err := l.statFunc(path)
	return err == nil && info != nil && !info.IsDir()
}

// shouldSniff reports whether name is an action file or taskfile whose content
// should be inspected before accepting it during auto-discovery. Built-in
// non-taskfile solution names and configured additional solution names are
// never sniffed so mistyped headers on solution.yaml are always reported.
func (l *DiscoverLoader) shouldSniff(name string) bool {
	if slices.Contains(l.alwaysKeepNames, name) {
		return false
	}
	return settings.IsTaskFile(name) || l.isActionFile(name)
}

// mayBeSolution reports whether the file at path may be a solution or action
// file. Unreadable or unparseable YAML files are kept so loading surfaces the
// underlying error, while empty, non-mapping, or foreign-tool files are
// skipped.
func (l *DiscoverLoader) mayBeSolution(path string) bool {
	data, err := l.files.readFile(path)
	if err != nil {
		return true
	}
	return solution.MayBeSolutionYAML(data)
}

// effectiveActionFileNames returns the active action file names for this loader.
func (l *DiscoverLoader) effectiveActionFileNames() []string {
	if len(l.actionFileNames) > 0 {
		return l.actionFileNames
	}
	return settings.ActionOnlyFileNames(l.customActionFiles)
}

// isActionFile reports whether name is an active default or custom action file name.
func (l *DiscoverLoader) isActionFile(name string) bool {
	return slices.Contains(l.effectiveActionFileNames(), name)
}

// alternatePath returns a complementary file for the first match: in action
// mode, the highest-priority solution file; in solution and resolver modes,
// the highest-priority valid action file across all discovery folders under
// searchDir.
func (l *DiscoverLoader) alternatePath(ctx context.Context, searchDir string, found []Discovery) string {
	switch l.mode {
	case settings.DiscoveryModeAction:
		if !found[0].IsActionFile {
			return ""
		}
		for _, d := range found[1:] {
			if !d.IsActionFile {
				return d.Path
			}
		}
	case settings.DiscoveryModeSolution, settings.DiscoveryModeResolver:
		if found[0].IsActionFile || searchDir == "" {
			return ""
		}
		log := logger.FromContext(ctx).WithValues("base", searchDir, "mode", l.mode.String())
		for _, folder := range l.folders {
			if ctx != nil && ctx.Err() != nil {
				return ""
			}
			for _, name := range l.effectiveActionFileNames() {
				path := filepath.Join(searchDir, folder, name)
				if path == found[0].Path || !l.isFile(path) {
					continue
				}
				if l.shouldSniff(name) && !l.mayBeSolution(path) {
					log.V(1).Info("skipping alternate action file that is not a solution", "path", path)
					continue
				}
				return path
			}
		}
	}
	return ""
}

// candidates lists every relative path searched, for error messages.
func (l *DiscoverLoader) candidates() []string {
	out := make([]string, 0, len(l.folders)*(len(l.fileNames)+len(l.fallbackFileNames)))
	seen := make(map[string]struct{}, cap(out))
	appendPass := func(names []string) {
		for _, folder := range l.folders {
			for _, name := range names {
				p := filepath.Join(folder, name)
				if _, dup := seen[p]; dup {
					continue
				}
				seen[p] = struct{}{}
				out = append(out, p)
			}
		}
	}
	appendPass(l.fileNames)
	appendPass(l.fallbackFileNames)
	return out
}

func discoveryPaths(found []Discovery) []string {
	paths := make([]string, len(found))
	for i, d := range found {
		paths[i] = d.Path
	}
	return paths
}
