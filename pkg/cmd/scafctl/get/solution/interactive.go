// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

//go:embed usage_card_schema.json
var usageCardSchemaJSON []byte

//go:embed solution_graph_schema.json
var solutionGraphSchemaJSON []byte

// renderUsageCard renders a consumer-facing UsageInfo view using kvx's static
// x-kvx-detail card renderer (width-wrapped, unclipped, ANSI-sanitized).
func renderUsageCard(w *writer.Writer, u *inspect.UsageInfo) error {
	if w == nil || u == nil {
		return nil
	}

	hints, ds, err := tui.ParseSchemaWithDisplay(usageCardSchemaJSON)
	if err != nil {
		return fmt.Errorf("parsing usage card schema: %w", err)
	}

	cardData := inspect.BuildUsageCardData(u)
	rendered, err := kvx.RenderCard(cardData, tui.TableOptions{
		NoColor:     w.NoColor(),
		Bordered:    true,
		ColumnHints: hints,
		Schema:      ds,
	})
	if err != nil {
		return fmt.Errorf("rendering usage card: %w", err)
	}

	w.Plain(rendered)
	return nil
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
	previewFn := o.buildSolutionPreviewFunc(execCtx, sol, prepared.Registry, formCfg)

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

	return o.executeSubmittedSolution(execCtx, w, sol, prepared.Registry, formCfg, res.Values)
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
	if prepared.SolutionDir != "" {
		ctx = provider.WithSolutionDirectory(ctx, prepared.SolutionDir)
	}
	if prepared.ProviderCtx != nil {
		ctx = prepared.ProviderCtx(ctx)
	}
	return ctx
}

// buildSolutionPreviewFunc returns an OnFormPreview callback wired to side-effect-free
// resolver preview and dryrun.Generate using the policy-filtered registry, redacting
// secret form values and scrubbing secrets from returned errors.
func (o *CmdOptionsVersion) buildSolutionPreviewFunc(
	ctx context.Context,
	sol *solution.Solution,
	reg execute.ProviderLookup,
	formCfg *kvx.FormDisplayConfig,
) kvx.FormPreviewFunc {
	return func(values map[string]any) (any, error) {
		previewCtx, tracker := ensureTrackedRedactionContext(ctx, formCfg, values)
		previewCtx = spec.WithCredentialResolver(previewCtx, spec.PlaceholderCredentialResolver())
		sensitiveVals := collectSecretFormValues(formCfg, values)

		lookup := reg
		if lookup == nil {
			resolvedReg, regErr := resolvePolicyFilteredRegistry(previewCtx)
			if regErr != nil {
				return nil, redact.DisplayError(fmt.Errorf("loading provider registry: %w", regErr), sensitiveVals, tracker)
			}
			lookup = resolvedReg
		}

		wf, scopedResolvers, scopeErr := resolveScopedWorkflowAndResolvers(sol, o.Action, lookup)
		if scopeErr != nil {
			return nil, redact.DisplayError(scopeErr, sensitiveVals, tracker)
		}

		resCfg := execute.ResolverExecutionConfigFromContext(previewCtx)
		resCfg.Resolvers = scopedResolvers
		resOut, resErr := execute.Resolvers(previewCtx, sol, values, lookup, resCfg)
		if resErr != nil {
			return nil, redactSolutionExecutionError(resErr, sol, formCfg, values, tracker, nil)
		}
		sensitiveVals = append(sensitiveVals, collectSensitiveResolverValues(sol, resOut.Context, resOut.Data)...)
		tracker.TrackDisplayValues(sensitiveVals)

		report, err := dryrun.Generate(previewCtx, sol, dryrun.Options{
			Registry:        lookup,
			ResolverData:    resOut.Data,
			ResolverContext: resOut.Context,
			Workflow:        wf,
		})
		if err != nil {
			return nil, redactSolutionExecutionError(err, sol, formCfg, values, tracker, sensitiveVals)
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

// executeSubmittedSolution runs the solution resolvers and optional workflow actions
// cleanly on normal stdout/stderr after the interactive form alt-screen has exited,
// enforcing runtime provider policy and scrubbing sensitive values from errors and streams.
func (o *CmdOptionsVersion) executeSubmittedSolution(
	ctx context.Context,
	w *writer.Writer,
	sol *solution.Solution,
	reg execute.ProviderLookup,
	formCfg *kvx.FormDisplayConfig,
	params map[string]any,
) error {
	execCtx, tracker := ensureTrackedRedactionContext(ctx, formCfg, params)
	sensitiveVals := collectSecretFormValues(formCfg, params)

	lookup := reg
	if lookup == nil {
		resolvedReg, err := resolvePolicyFilteredRegistry(execCtx)
		if err != nil {
			err = redact.DisplayError(err, sensitiveVals, tracker)
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
		lookup = resolvedReg
	}

	_, scopedResolvers, scopeErr := resolveScopedWorkflowAndResolvers(sol, o.Action, lookup)
	if scopeErr != nil {
		scopeErr = redact.DisplayError(scopeErr, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("%v", scopeErr)
		}
		return exitcode.WithCode(scopeErr, exitcode.InvalidInput)
	}

	resCfg := execute.ResolverExecutionConfigFromContext(execCtx)
	resCfg.Resolvers = scopedResolvers
	resOut, err := execute.Resolvers(execCtx, sol, params, lookup, resCfg)
	if err != nil {
		err = redactSolutionExecutionError(err, sol, formCfg, params, tracker, nil)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	sensitiveVals = append(sensitiveVals, collectSensitiveResolverValues(sol, resOut.Context, resOut.Data)...)
	tracker.TrackDisplayValues(sensitiveVals)

	if !sol.Spec.HasWorkflow() {
		safeData := execute.SanitizeResolverDataForResponse(sol, resOut.Context, resOut.Data, tracker)
		safeDataAny := redact.DisplayAny(safeData, sensitiveVals, tracker)
		kvxOpts := kvx.NewOutputOptions(o.IOStreams)
		kvxOpts.Ctx = execCtx
		kvxOpts.NoColor = o.CliParams != nil && o.CliParams.NoColor
		kvxOpts.AppName = o.binaryName() + " run solution"
		return kvxOpts.Write(safeDataAny)
	}

	actCfg := execute.ActionExecutionConfigFromContext(execCtx)
	actCfg.ResolverContext = resOut.Context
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
	actRes, err := execute.Actions(execCtx, sol, resOut.Data, lookup, actCfg)
	if err != nil {
		err = redactSolutionExecutionError(err, sol, formCfg, params, tracker, sensitiveVals)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.ActionFailed)
	}

	if w != nil && actRes != nil && actRes.Result != nil {
		w.Successf("Solution %q completed (%s)", sol.Metadata.Name, actRes.Result.FinalStatus)
	}
	return nil
}

// resolveScopedWorkflowAndResolvers filters sol.Spec.Workflow and computes the
// matching resolver dependency closure when targetAction is set, matching
// run/solution.go so unrelated actions' parameters are never executed.
func resolveScopedWorkflowAndResolvers(
	sol *solution.Solution,
	targetAction string,
	lookup execute.ProviderLookup,
) (*action.Workflow, []*resolver.Resolver, error) {
	if !sol.Spec.HasWorkflow() {
		if targetAction != "" {
			return nil, nil, fmt.Errorf("solution %q defines no workflow actions", sol.Metadata.Name)
		}
		return nil, nil, nil
	}

	var targetActions []string
	if targetAction != "" {
		targetActions = []string{targetAction}
	}
	wf, err := action.FilterWorkflowActions(sol.Spec.Workflow, targetActions)
	if err != nil {
		return nil, nil, err
	}
	if targetAction == "" {
		return wf, nil, nil
	}

	var descLookup provider.DescriptorLookup
	if lookup != nil {
		descLookup = lookup.DescriptorLookup()
	}
	scoped := execute.ResolversForWorkflow(sol, wf, sol.State, descLookup)
	if scoped == nil {
		// Pass an explicit empty slice so execute.Resolvers does not fall back
		// to executing all solution resolvers when the target action uses none.
		scoped = []*resolver.Resolver{}
	}
	return wf, scoped, nil
}

func resolvePolicyFilteredRegistry(ctx context.Context) (*provider.Registry, error) {
	policy, err := solutionprovider.ResolveRuntimeProviderPolicy(ctx, config.FromContext(ctx), official.RegistryFromContext(ctx))
	if err != nil {
		return nil, err
	}
	baseReg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		return nil, err
	}
	if policy != nil && policy.HasRestrictions() {
		return policy.FilterRegistry(baseReg), nil
	}
	return baseReg, nil
}

func ensureTrackedRedactionContext(ctx context.Context, formCfg *kvx.FormDisplayConfig, values map[string]any) (context.Context, *redact.Tracker) {
	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}
	tracker.TrackDisplayValues(collectSecretFormValues(formCfg, values))
	return ctx, tracker
}

func collectSensitiveResolverValues(sol *solution.Solution, resCtx *resolver.Context, resData map[string]any) []any {
	names := execute.SensitiveResolverNames(sol, resCtx)
	if len(names) == 0 {
		return nil
	}
	vals := make([]any, 0, len(names))
	for name := range names {
		if resCtx != nil {
			if r, ok := resCtx.GetResult(name); ok && r != nil && r.Value != nil {
				vals = append(vals, r.Value)
				continue
			}
		}
		if resData != nil {
			if v, ok := resData[name]; ok && v != nil {
				vals = append(vals, v)
			}
		}
	}
	return vals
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

func redactSolutionExecutionError(
	err error,
	sol *solution.Solution,
	formCfg *kvx.FormDisplayConfig,
	values map[string]any,
	tracker *redact.Tracker,
	extraSensitive []any,
) error {
	if err == nil {
		return nil
	}
	sensitiveVals := append(collectSecretFormValues(formCfg, values), extraSensitive...)
	var resExecErr *execute.ResolverExecutionError
	if errors.As(err, &resExecErr) && resExecErr != nil && resExecErr.PartialResult != nil && resExecErr.PartialResult.Context != nil {
		sensitiveVals = append(sensitiveVals, collectSensitiveResolverValues(sol, resExecErr.PartialResult.Context, resExecErr.PartialResult.Data)...)
	}
	return redact.DisplayError(err, sensitiveVals, tracker)
}
