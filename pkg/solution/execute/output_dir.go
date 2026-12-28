// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// OutputDirPerm is the directory permission mode used whenever scafctl creates
// an action output directory across CLI, MCP, and shared execution paths.
const OutputDirPerm os.FileMode = 0o750

// ResolveUserOutputDir resolves a caller-, config-, or MCP-supplied output
// directory string to an absolute path, expanding leading "~", "~/", and "~\\"
// outside runmode.API. Relative paths resolve against the working directory on
// ctx (or process CWD), never against SolutionDirectory. When dryRun is false,
// the directory is created with OutputDirPerm.
func ResolveUserOutputDir(ctx context.Context, rawOutputDir string, dryRun bool) (string, error) {
	if rawOutputDir == "" {
		return "", nil
	}

	expanded := rawOutputDir
	if runmode.FromContext(ctx) != runmode.API {
		var err error
		expanded, err = provider.ExpandHomeDir(rawOutputDir)
		if err != nil {
			return "", fmt.Errorf("failed to resolve output directory %q: %w", rawOutputDir, err)
		}
	}

	var absDir string
	if filepath.IsAbs(expanded) || scafpath.HasWindowsDrivePrefix(expanded) || strings.HasPrefix(expanded, "/") || strings.HasPrefix(expanded, "\\") {
		absDir = filepath.Clean(expanded)
	} else {
		wd, err := provider.GetWorkingDirectory(ctx)
		if err != nil {
			return "", fmt.Errorf("failed to resolve output directory %q: %w", rawOutputDir, err)
		}
		absDir = filepath.Clean(filepath.Join(wd, expanded))
	}

	if !dryRun {
		if err := os.MkdirAll(absDir, OutputDirPerm); err != nil {
			return "", fmt.Errorf("failed to create output directory %q: %w", absDir, err)
		}
	}

	return absDir, nil
}

// ValidateDefaultOutputDir rejects credentials (scrt:/tkn:) and sensitive or
// credential-backed resolver references in workflow.DefaultOutputDir before any
// expression/template evaluation occurs, because output directory names are
// visible filesystem metadata on disk.
func ValidateDefaultOutputDir(
	sol *solution.Solution,
	workflow *action.Workflow,
	extraSensitiveNames ...map[string]bool,
) error {
	if workflow == nil || workflow.DefaultOutputDir == nil {
		return nil
	}
	vr := workflow.DefaultOutputDir
	if vr.ContainsCredentialRef() {
		return errors.New(action.ErrMsgDefaultOutputDirSensitive)
	}

	forbidden := collectForbiddenOutputDirResolvers(sol, extraSensitiveNames...)
	if len(forbidden) == 0 {
		return nil
	}

	col := newActionRefCollector()
	scanActionValueRef(vr, gotmpl.ResolverDepsInput{}, col)
	if col.wholeNamespace {
		return errors.New(action.ErrMsgDefaultOutputDirSensitive)
	}
	for raw := range col.hard {
		root, _, _ := strings.Cut(strings.TrimPrefix(raw, "_."), ".")
		if forbidden[root] {
			return errors.New(action.ErrMsgDefaultOutputDirSensitive)
		}
	}
	for raw := range col.opt {
		root, _, _ := strings.Cut(strings.TrimPrefix(raw, "_."), ".")
		if forbidden[root] {
			return errors.New(action.ErrMsgDefaultOutputDirSensitive)
		}
	}
	for varName := range vr.ReferencedVariables() {
		if varName == "__dynamic_root" || varName == "__dynamic_resolvers" || forbidden[varName] {
			return errors.New(action.ErrMsgDefaultOutputDirSensitive)
		}
	}
	return nil
}

func collectForbiddenOutputDirResolvers(sol *solution.Solution, extraSensitiveNames ...map[string]bool) map[string]bool {
	forbidden := make(map[string]bool)
	for _, extra := range extraSensitiveNames {
		for name, sens := range extra {
			if sens {
				forbidden[name] = true
			}
		}
	}
	if sol == nil {
		return forbidden
	}

	callHasCred := make(map[string]bool, len(sol.Spec.Calls))
	callProviders := make(map[string]string, len(sol.Spec.Calls))
	for cname, c := range sol.Spec.Calls {
		if c == nil {
			continue
		}
		callProviders[cname] = c.Provider
		for _, vr := range c.Inputs {
			if vr.ContainsCredentialRef() {
				callHasCred[cname] = true
				break
			}
		}
	}

	for name, r := range sol.Spec.Resolvers {
		if r == nil {
			continue
		}
		if r.Sensitive || resolverShapesCredentialRef(r, callHasCred, callProviders) {
			forbidden[name] = true
		}
	}
	if len(forbidden) > 0 && len(sol.Spec.Resolvers) > 0 {
		forbidden = resolver.SensitiveTransitiveDependents(sol.Spec.ResolversToSlice(), nil, sol.Spec.Calls, forbidden)
	}
	return forbidden
}

func isOutputDirValueShaperProvider(name string) bool {
	switch name {
	case "static", "cel", "go-template", "parameter":
		return true
	default:
		return false
	}
}

func resolverShapesCredentialRef(r *resolver.Resolver, callHasCred map[string]bool, callProviders map[string]string) bool {
	if r == nil {
		return false
	}
	checkStep := func(callName, providerName string, inputs, args map[string]*spec.ValueRef, forEach *spec.ForEachClause) bool {
		effectiveProvider := providerName
		if callName != "" {
			effectiveProvider = callProviders[callName]
		}
		if !isOutputDirValueShaperProvider(effectiveProvider) {
			return false
		}
		if callName != "" && callHasCred[callName] {
			return true
		}
		for _, vr := range inputs {
			if vr.ContainsCredentialRef() {
				return true
			}
		}
		for _, vr := range args {
			if vr.ContainsCredentialRef() {
				return true
			}
		}
		return forEach != nil && forEach.In != nil && forEach.In.ContainsCredentialRef()
	}
	if r.Resolve != nil {
		for i := range r.Resolve.With {
			step := &r.Resolve.With[i]
			if checkStep(step.Call, step.Provider, step.Inputs, step.Args, step.ForEach) {
				return true
			}
		}
	}
	if r.Transform != nil {
		for i := range r.Transform.With {
			step := &r.Transform.With[i]
			if checkStep(step.Call, step.Provider, step.Inputs, step.Args, step.ForEach) {
				return true
			}
		}
	}
	return false
}

// EvaluateDefaultOutputDir evaluates workflow.DefaultOutputDir (if set),
// rejects secrets and sensitive resolvers, enforces path containment within
// baseDir (rejecting "~", absolute/rooted paths, empty/whitespace values, and
// ".." traversal), and creates the directory with OutputDirPerm unless dryRun is true.
func EvaluateDefaultOutputDir(
	ctx context.Context,
	sol *solution.Solution,
	workflow *action.Workflow,
	resolverData map[string]any,
	baseDir string,
	dryRun bool,
	extraSensitiveNames ...map[string]bool,
) (string, error) {
	if workflow == nil || workflow.DefaultOutputDir == nil {
		return "", nil
	}

	if err := ValidateDefaultOutputDir(sol, workflow, extraSensitiveNames...); err != nil {
		return "", err
	}

	if baseDir == "" {
		wd, err := provider.GetWorkingDirectory(ctx)
		if err != nil {
			return "", fmt.Errorf("determining base working directory for workflow.defaultOutputDir: %w", err)
		}
		baseDir = wd
	}
	baseClean := filepath.Clean(baseDir)

	if sol != nil && sol.Spec.HasFunctions() {
		if _, hasBinder := provider.TemplateFuncBinderFromContext(ctx); !hasBinder {
			binder, err := sol.TemplateFuncBinder()
			if err != nil {
				return "", fmt.Errorf("compiling spec.functions for workflow.defaultOutputDir: %w", err)
			}
			if binder != nil {
				ctx = provider.WithTemplateFuncBinder(ctx, binder)
			}
		}
	}

	rawVal, err := evalDefaultOutputDirRef(ctx, workflow.DefaultOutputDir, resolverData, baseClean)
	if err != nil {
		return "", err
	}

	strVal, ok := rawVal.(string)
	if !ok {
		return "", fmt.Errorf("workflow.defaultOutputDir must evaluate to a string, got %T", rawVal)
	}

	trimmed := strings.TrimSpace(strVal)
	displayVal := strVal
	if tracker := redact.FromContext(ctx); tracker != nil {
		displayVal = tracker.RedactString(displayVal)
	}
	if trimmed == "" {
		return "", fmt.Errorf("workflow.defaultOutputDir must not be empty or whitespace")
	}
	if strings.HasPrefix(trimmed, "~") {
		return "", fmt.Errorf("workflow.defaultOutputDir %q cannot use ~ home expansion", displayVal)
	}
	if filepath.IsAbs(trimmed) || scafpath.HasWindowsDrivePrefix(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") {
		return "", fmt.Errorf("workflow.defaultOutputDir %q must be a relative path within the working directory", displayVal)
	}

	slashNorm := strings.ReplaceAll(trimmed, "\\", "/")
	if slices.Contains(strings.Split(slashNorm, "/"), "..") {
		return "", fmt.Errorf("workflow.defaultOutputDir %q cannot contain '..' traversal segments", displayVal)
	}

	cleanedRel := filepath.Clean(filepath.FromSlash(slashNorm))
	if !filepath.IsLocal(cleanedRel) {
		return "", fmt.Errorf("workflow.defaultOutputDir %q escapes working directory", displayVal)
	}

	resolved := filepath.Clean(filepath.Join(baseClean, cleanedRel))
	if err := provider.ValidatePathContainment(baseClean, resolved); err != nil {
		return "", fmt.Errorf("workflow.defaultOutputDir %q resolves outside working directory %q: %w", displayVal, baseClean, err)
	}

	if !dryRun {
		if err := os.MkdirAll(resolved, OutputDirPerm); err != nil {
			return "", fmt.Errorf("creating default output directory %q: %w", resolved, err)
		}
	}

	return resolved, nil
}

// ResolveEffectiveOutputDir resolves the action output directory according to
// the shared precedence chain: userOutputDir (--output-dir / MCP output_dir /
// action.outputDir / API sandbox) > workflow.defaultOutputDir > unset ("").
//
// When both userOutputDir and workflow.defaultOutputDir are unset, "" is
// returned so callers leave OutputDirectoryFromContext unset (preserving
// backward-compatible CWD path behavior), while __outputDir binds to baseDir.
func ResolveEffectiveOutputDir(
	ctx context.Context,
	userOutputDir string,
	sol *solution.Solution,
	workflow *action.Workflow,
	resolverData map[string]any,
	baseDir string,
	dryRun bool,
	extraSensitiveNames ...map[string]bool,
) (string, error) {
	if userOutputDir != "" {
		resolveCtx := ctx
		if baseDir != "" {
			resolveCtx = provider.WithWorkingDirectory(ctx, baseDir)
		}
		return ResolveUserOutputDir(resolveCtx, userOutputDir, dryRun)
	}
	return EvaluateDefaultOutputDir(ctx, sol, workflow, resolverData, baseDir, dryRun, extraSensitiveNames...)
}

func evalDefaultOutputDirRef(
	ctx context.Context,
	vr *spec.ValueRef,
	resolverData map[string]any,
	baseDir string,
) (any, error) {
	if vr == nil {
		return nil, nil
	}

	effectiveCwd := baseDir
	if runmode.FromContext(ctx) == runmode.API {
		effectiveCwd = ""
	}
	reqMeta := spec.ResolveRequestMetadata(ctx, resolverData)

	if vr.Resolver != nil {
		return vr.Resolve(ctx, resolverData, nil)
	}

	if vr.Expr != nil {
		additionalVars := map[string]any{
			celexp.VarCwd:     effectiveCwd,
			celexp.VarRequest: reqMeta,
		}
		val, err := celexp.EvaluateExpression(ctx, string(*vr.Expr), resolverData, additionalVars)
		if err != nil {
			return nil, fmt.Errorf("evaluating workflow.defaultOutputDir expression: %w", err)
		}
		return val, nil
	}

	if vr.Tmpl != nil {
		var tmplData map[string]any
		if resolverData != nil {
			tmplData = maps.Clone(resolverData)
		} else {
			tmplData = make(map[string]any)
		}
		tmplData[celexp.VarCwd] = effectiveCwd
		tmplData[celexp.VarRequest] = reqMeta
		opts := gotmpl.TemplateOptions{
			Content:    string(*vr.Tmpl),
			Data:       tmplData,
			MissingKey: gotmpl.MissingKeyError,
		}
		if binder, ok := provider.TemplateFuncBinderFromContext(ctx); ok && binder != nil {
			opts.Funcs = binder.Bind(ctx)
			opts.FuncsFingerprint = binder.Fingerprint()
		}
		res, err := gotmpl.Execute(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("evaluating workflow.defaultOutputDir template: %w", err)
		}
		return res.Output, nil
	}

	return vr.Resolve(ctx, resolverData, nil)
}
