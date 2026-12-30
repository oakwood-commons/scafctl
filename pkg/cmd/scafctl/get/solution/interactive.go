// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

//go:embed usage_card_schema.json
var usageCardSchemaJSON []byte

//go:embed solution_graph_schema.json
var solutionGraphSchemaJSON []byte

// configureUsageKvxPayload selects the card projection and schema only for
// interactive auto/card formats without CEL filtering so explicit non-card
// formats (such as tree or table) retain the full UsageInfo document.
func configureUsageKvxPayload(u *inspect.UsageInfo, kvxOpts *kvx.OutputOptions, interactive bool, expression, where string) (any, error) {
	if kvxOpts != nil && interactive && (kvx.IsAutoFormat(kvxOpts.Format) || kvxOpts.Format == kvx.OutputFormatCard) && expression == "" && where == "" {
		hints, _, err := usageCardColumnHints()
		if err != nil {
			return nil, err
		}
		kvxOpts.DisplaySchemaJSON = usageCardSchemaJSON
		kvxOpts.ColumnHints = hints
		return inspect.BuildUsageCardData(u), nil
	}
	return u, nil
}

// renderUsageCard renders a consumer-facing UsageInfo view using kvx's static
// x-kvx-detail card renderer without an outer box border.
func renderUsageCard(w *writer.Writer, u *inspect.UsageInfo) error {
	return renderUsageCardWithBorder(w, u, false)
}

func renderUsageCardWithBorder(w *writer.Writer, u *inspect.UsageInfo, bordered bool) error {
	if w == nil || u == nil {
		return nil
	}

	hints, ds, err := usageCardColumnHints()
	if err != nil {
		return err
	}

	cardData := inspect.BuildUsageCardData(u)
	rendered, err := kvx.RenderCard(cardData, tui.TableOptions{
		NoColor:     w.NoColor(),
		Bordered:    bordered,
		Borderless:  !bordered,
		ColumnHints: hints,
		Schema:      ds,
	})
	if err != nil {
		return fmt.Errorf("rendering usage card: %w", err)
	}

	w.Plain(rendered)
	return nil
}

func usageCardColumnHints() (map[string]tui.ColumnHint, *tui.DisplaySchema, error) {
	hints, ds, err := tui.ParseSchemaWithDisplay(usageCardSchemaJSON)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing usage card schema: %w", err)
	}
	hints = mergeNestedItemColumnHints(usageCardSchemaJSON, hints)

	applyHint := func(col string, maxWidth, priority int, flex bool) {
		h := hints[col]
		h.MaxWidth = maxWidth
		h.Priority = priority
		if flex {
			h.Flex = true
		}
		hints[col] = h
	}
	applyHint("name", 24, 10, false)
	applyHint("type", 12, 8, false)
	applyHint("status", 26, 9, false)
	applyHint("parameters", 22, 6, false)
	applyHint("description", 44, 7, true)
	applyHint("command", 56, 10, true)
	applyHint("url", 60, 9, true)

	return hints, ds, nil
}

// mergeNestedItemColumnHints extracts Title Case DisplayName hints from
// properties.<array>.items.properties in schemaJSON so nested inline tables in
// x-kvx-detail cards render Title Case column headers instead of raw field keys.
func mergeNestedItemColumnHints(schemaJSON []byte, base map[string]tui.ColumnHint) map[string]tui.ColumnHint {
	var doc struct {
		Properties map[string]struct {
			Items struct {
				Properties map[string]struct {
					Title string `json:"title"`
				} `json:"properties"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schemaJSON, &doc); err != nil {
		return base
	}
	merged := make(map[string]tui.ColumnHint, len(base))
	for k, v := range base {
		merged[k] = v
	}
	for _, propName := range slices.Sorted(maps.Keys(doc.Properties)) {
		prop := doc.Properties[propName]
		for _, col := range slices.Sorted(maps.Keys(prop.Items.Properties)) {
			colSpec := prop.Items.Properties[col]
			if colSpec.Title == "" {
				continue
			}
			h := merged[col]
			if h.DisplayName == "" {
				h.DisplayName = colSpec.Title
				merged[col] = h
			}
		}
	}
	return merged
}

// runInteractiveSolutionForm prepares the solution through prepare.SolutionFromLoader
// (enforcing runtime provider policy, plugins, bundles, and SolutionDirectory),
// launches kvx's x-kvx-form TUI with dry-run preview (Alt+d), and executes the
// submitted solution/action cleanly on normal stdout/stderr after TUI exit.
func (o *CmdOptionsVersion) runInteractiveSolutionForm(
	ctx context.Context,
	w *writer.Writer,
	invPrefix string,
	runCmdOpts []inspect.RunCommandOption,
) error {
	// Capture the caller's original working directory before prepareForInteractive
	// potentially switches into a temporary bundle extraction directory.
	if originalCwd, wdErr := provider.GetWorkingDirectory(ctx); wdErr == nil && originalCwd != "" {
		ctx = provider.WithInvokingDirectory(ctx, originalCwd)
	}

	prepared, err := o.prepareForInteractive(ctx)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		code := prepare.ErrorExitCode(err)
		if existing := exitcode.GetCode(err); existing != exitcode.GeneralError {
			code = existing
		}
		return exitcode.WithCode(err, code)
	}
	defer prepared.Cleanup()

	sol := prepared.Solution
	execCtx := enrichPreparedContext(ctx, prepared)

	usage, uErr := inspect.BuildUsage(execCtx, sol, o.File, invPrefix, runCmdOpts...)
	if uErr != nil {
		if w != nil {
			w.Errorf("%v", uErr)
		}
		return exitcode.WithCode(uErr, exitcode.InvalidInput)
	}

	bin := o.binaryName()
	schemaOpts := []formschema.Option{
		formschema.WithBinaryName(bin),
	}
	if o.Action != "" {
		schemaOpts = append(schemaOpts, formschema.WithAction(o.Action))
	}
	if o.All {
		schemaOpts = append(schemaOpts, formschema.WithIncludeInternal(true))
	}

	schemaJSON, err := formschema.BuildKvxFormSchemaJSON(usage, formschema.KvxFormConfig{
		Target: o.Action,
	}, schemaOpts...)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	_, parsedDS, _ := tui.ParseSchemaWithDisplay(schemaJSON)
	var formCfg *kvx.FormDisplayConfig
	if parsedDS != nil {
		formCfg = parsedDS.Form
	}

	noColor := o.CliParams != nil && o.CliParams.NoColor
	basePreviewFn := o.buildSolutionPreviewFunc(execCtx, sol, prepared.Registry, formCfg)
	previewFn := func(values map[string]any) (any, error) {
		merged, mErr := formschema.MergeFormValuesValidated(nil, values, usage.Params, nil)
		if mErr != nil {
			return nil, exitcode.WithCode(mErr, exitcode.InvalidInput)
		}
		return basePreviewFn(merged)
	}

	inReader := o.stdin()
	outWriter := io.Discard
	if o.IOStreams != nil && o.IOStreams.Out != nil {
		outWriter = o.IOStreams.Out
	}
	res, err := kvx.RunForm(nil, schemaJSON,
		kvx.WithContext(execCtx),
		kvx.WithWriter(w),
		kvx.WithIO(inReader, outWriter),
		kvx.WithNoColor(noColor),
		kvx.WithAppName(invPrefix+" get solution"),
		kvx.WithOnFormPreview(previewFn),
	)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	if res == nil || !res.Submitted {
		return nil
	}

	submitted, mErr := formschema.MergeFormValuesValidated(nil, res.Values, usage.Params, nil)
	if mErr != nil {
		if w != nil {
			w.Errorf("%v", mErr)
		}
		return exitcode.WithCode(mErr, exitcode.InvalidInput)
	}
	return o.executeSubmittedSolution(execCtx, w, sol, prepared.Registry, formCfg, submitted)
}

func (o *CmdOptionsVersion) prepareForInteractive(ctx context.Context) (*prepare.Result, error) {
	loader, c, err := o.selectSource(ctx)
	if err != nil {
		return nil, err
	}
	prepareOpts, err := prepare.OptionsFromContext(ctx, prepare.NewCLIWiring(o.CliParams))
	if err != nil {
		return nil, err
	}
	return prepare.SolutionFromLoader(ctx, loader, c, prepareOpts...)
}

func enrichPreparedContext(ctx context.Context, prepared *prepare.Result) context.Context {
	if prepared == nil {
		return ctx
	}
	if prepared.BundleDir != "" {
		ctx = provider.WithWorkingDirectory(ctx, "")
	}
	if prepared.SolutionDir != "" {
		ctx = provider.WithSolutionDirectory(ctx, prepared.SolutionDir)
	}
	if prepared.ProviderCtx != nil {
		ctx = prepared.ProviderCtx(ctx)
	}
	return ctx
}

func resolveInteractiveWorkingDir(ctx context.Context) string {
	if inv, ok := provider.InvokingDirectoryFromContext(ctx); ok && inv != "" {
		return inv
	}
	if wd, err := provider.GetWorkingDirectory(ctx); err == nil {
		return wd
	}
	return ""
}

func (o *CmdOptionsVersion) targetActions() []string {
	if o.Action == "" {
		return nil
	}
	return []string{o.Action}
}

// buildSolutionPreviewFunc returns an OnFormPreview callback wired to side-effect-free
// state pre-load, resolver preview, and dryrun.Generate using the policy-filtered
// registry, redacting secret form values and scrubbing secrets from returned errors.
// State is loaded read-only for preview and never checkpointed or saved.
func (o *CmdOptionsVersion) buildSolutionPreviewFunc(
	ctx context.Context,
	sol *solution.Solution,
	reg execute.ProviderLookup,
	formCfg *kvx.FormDisplayConfig,
) kvx.FormPreviewFunc {
	return func(values map[string]any) (any, error) {
		sensitiveVals := collectSecretFormValues(formCfg, values)
		previewCtx, tracker := execute.EnsureRedactionTracker(ctx, sensitiveVals)
		previewCtx = spec.WithCredentialResolver(previewCtx, spec.PlaceholderCredentialResolver())

		lookup := reg
		if lookup == nil {
			resolvedReg, regErr := prepare.PolicyFilteredRegistry(previewCtx)
			if regErr != nil {
				return nil, redact.DisplayError(fmt.Errorf("loading provider registry: %w", regErr), sensitiveVals, tracker)
			}
			lookup = resolvedReg
		}

		workDir := resolveInteractiveWorkingDir(previewCtx)
		resCfg := execute.ResolverExecutionConfigFromContext(previewCtx)
		previewCtx, stateSession, stateErr := execute.LoadState(previewCtx, sol, values, lookup, execute.StateLoadOptions{
			Subcommand:     "get solution",
			WorkingDir:     workDir,
			DryRun:         true,
			ResolverConfig: resCfg,
		})
		if stateErr != nil {
			return nil, execute.RedactExecutionError(stateErr, sol, sensitiveVals, tracker)
		}

		wf, scopedResolvers, scopeErr := execute.ScopeWorkflowAndResolvers(sol, o.targetActions(), stateSession.Config, lookup)
		if scopeErr != nil {
			return nil, redact.DisplayError(scopeErr, sensitiveVals, tracker)
		}

		resCfg.Resolvers = scopedResolvers
		resCfg.SeededResults = stateSession.Seed
		resOut, resErr := execute.Resolvers(previewCtx, sol, stateSession.MergedParams, lookup, resCfg)
		if resErr != nil {
			return nil, execute.RedactExecutionError(resErr, sol, sensitiveVals, tracker)
		}
		sensitiveVals = append(sensitiveVals, execute.CollectSensitiveResolverValues(sol, resOut.Context, resOut.Data)...)
		tracker.TrackDisplayValues(sensitiveVals)

		actionCfg := execute.ActionExecutionConfigFromContext(previewCtx)
		if actionCfg.OutputDir != "" {
			resolveCtx := previewCtx
			if workDir != "" {
				resolveCtx = provider.WithWorkingDirectory(previewCtx, workDir)
			}
			absOutDir, outErr := execute.ResolveUserOutputDir(resolveCtx, actionCfg.OutputDir, true)
			if outErr != nil {
				return nil, redact.DisplayError(outErr, sensitiveVals, tracker)
			}
			if absOutDir != "" {
				previewCtx = provider.WithOutputDirectory(previewCtx, absOutDir)
			}
		}

		report, err := dryrun.Generate(previewCtx, sol, dryrun.Options{
			Registry:        lookup,
			ResolverData:    resOut.Data,
			ResolverContext: resOut.Context,
			Workflow:        wf,
			StateData:       stateSession.Data,
			Cwd:             workDir,
		})
		if err != nil {
			return nil, execute.RedactExecutionError(err, sol, sensitiveVals, tracker)
		}

		reportAny, err := kvx.StructToMap(report)
		if err != nil {
			return nil, redact.DisplayError(err, sensitiveVals, tracker)
		}
		reportAny = redact.DisplayAny(reportAny, sensitiveVals, tracker)
		if reportMap, ok := reportAny.(map[string]any); ok && formCfg != nil {
			reportMap["parameters"] = kvx.RedactFormSecrets(formCfg, values)
			return reportMap, nil
		}
		return reportAny, nil
	}
}

// executeSubmittedSolution runs the full solution lifecycle cleanly on normal
// stdout/stderr after the interactive form alt-screen has exited: loading state,
// executing scoped resolvers, verifying immutable locks before any side-effecting
// actions, running workflow actions (with checkpointing), and saving state on
// success while enforcing runtime provider policy and scrubbing sensitive values.
func (o *CmdOptionsVersion) executeSubmittedSolution(
	ctx context.Context,
	w *writer.Writer,
	sol *solution.Solution,
	reg execute.ProviderLookup,
	formCfg *kvx.FormDisplayConfig,
	params map[string]any,
) error {
	sensitiveVals := collectSecretFormValues(formCfg, params)
	execCtx, tracker := execute.EnsureRedactionTracker(ctx, sensitiveVals)

	lookup := reg
	if lookup == nil {
		resolvedReg, err := prepare.PolicyFilteredRegistry(execCtx)
		if err != nil {
			err = redact.DisplayError(err, sensitiveVals, tracker)
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
		lookup = resolvedReg
	}

	workDir := resolveInteractiveWorkingDir(execCtx)
	resCfg := execute.ResolverExecutionConfigFromContext(execCtx)
	subcommand := "run solution"
	if !sol.Spec.HasWorkflow() {
		subcommand = "run resolver"
	}
	execCtx, stateSession, stateErr := execute.LoadState(execCtx, sol, params, lookup, execute.StateLoadOptions{
		Subcommand:     subcommand,
		WorkingDir:     workDir,
		ResolverConfig: resCfg,
	})
	if stateErr != nil {
		code := exitcode.GeneralError
		var missingLocksErr *state.MissingLocksError
		if errors.As(stateErr, &missingLocksErr) {
			code = exitcode.InvalidInput
		}
		stateErr = execute.RedactExecutionError(stateErr, sol, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("%v", stateErr)
		}
		return exitcode.WithCode(stateErr, code)
	}

	_, scopedResolvers, scopeErr := execute.ScopeWorkflowAndResolvers(sol, o.targetActions(), stateSession.Config, lookup)
	if scopeErr != nil {
		scopeErr = redact.DisplayError(scopeErr, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("%v", scopeErr)
		}
		return exitcode.WithCode(scopeErr, exitcode.InvalidInput)
	}

	resCfg.Resolvers = scopedResolvers
	resCfg.SeededResults = stateSession.Seed
	resOut, err := execute.Resolvers(execCtx, sol, stateSession.MergedParams, lookup, resCfg)
	if err != nil {
		err = execute.RedactExecutionError(err, sol, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	sensitiveVals = append(sensitiveVals, execute.CollectSensitiveResolverValues(sol, resOut.Context, resOut.Data)...)
	tracker.TrackDisplayValues(sensitiveVals)

	// Verify immutable values against loaded locks before any side-effecting
	// actions run or state is persisted.
	if err := stateSession.VerifyImmutables(resOut.Context, scopedResolvers); err != nil {
		err = execute.RedactExecutionError(fmt.Errorf("state: %w", err), sol, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	if !sol.Spec.HasWorkflow() {
		if _, saveErr := stateSession.Save(execCtx, sol, resOut.Context, scopedResolvers, stateSession.MergedParams, resOut.Data, nil); saveErr != nil {
			saveErr = execute.RedactExecutionError(fmt.Errorf("state save: %w", saveErr), sol, sensitiveVals, tracker)
			if w != nil {
				w.Errorf("%v", saveErr)
			}
			return exitcode.WithCode(saveErr, exitcode.GeneralError)
		}
		safeData := execute.SanitizeResolverDataForResponse(sol, resOut.Context, resOut.Data, tracker)
		safeDataAny := redact.DisplayAny(safeData, sensitiveVals, tracker)
		kvxOpts := kvx.NewOutputOptions(o.IOStreams)
		kvxOpts.Ctx = execCtx
		kvxOpts.NoColor = o.CliParams != nil && o.CliParams.NoColor
		kvxOpts.AppName = o.binaryName() + " run solution"
		return kvxOpts.Write(safeDataAny)
	}

	stateSkip, cpErr := stateSession.Checkpoint(execCtx, sol, resOut.Context, scopedResolvers, stateSession.MergedParams, resOut.Data)
	if cpErr != nil {
		cpErr = execute.RedactExecutionError(fmt.Errorf("state checkpoint: %w", cpErr), sol, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("%v", cpErr)
		}
		return exitcode.WithCode(cpErr, exitcode.GeneralError)
	}

	actionCtx := execCtx
	if workDir != "" {
		actionCtx = provider.WithWorkingDirectory(actionCtx, workDir)
	}
	actCfg := execute.ActionExecutionConfigFromContext(actionCtx)
	actCfg.ResolverContext = resOut.Context
	actCfg.Cwd = workDir
	if o.IOStreams != nil {
		outW := redact.NewStreamWriterWithValues(o.IOStreams.Out, tracker, sensitiveVals)
		errW := redact.NewStreamWriterWithValues(o.IOStreams.ErrOut, tracker, sensitiveVals)
		defer func() {
			_ = outW.Flush()
			_ = errW.Flush()
		}()
		actCfg.IOStreams = &provider.IOStreams{
			Out:    outW,
			ErrOut: errW,
		}
	}
	if o.Action != "" {
		actCfg.TargetActions = []string{o.Action}
	}
	actRes, err := execute.Actions(actionCtx, sol, resOut.Data, lookup, actCfg)
	if err != nil {
		err = execute.RedactExecutionError(err, sol, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.ActionFailed)
	}

	if _, saveErr := stateSession.Save(execCtx, sol, resOut.Context, scopedResolvers, stateSession.MergedParams, resOut.Data, stateSkip); saveErr != nil {
		saveErr = execute.RedactExecutionError(fmt.Errorf("state save: %w", saveErr), sol, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("%v", saveErr)
		}
		return exitcode.WithCode(saveErr, exitcode.GeneralError)
	}

	if w != nil && actRes != nil && actRes.Result != nil {
		w.Successf("Solution %q completed (%s)", sol.Metadata.Name, actRes.Result.FinalStatus)
	}
	return nil
}

func collectSecretFormValues(formCfg *kvx.FormDisplayConfig, values map[string]any) []any {
	if formCfg == nil || len(values) == 0 {
		return nil
	}
	var secrets []any
	for _, f := range formCfg.Fields {
		if !f.IsSecret() {
			continue
		}
		if v, ok := values[f.Name]; ok && v != nil {
			secrets = append(secrets, v)
		}
	}
	return secrets
}
