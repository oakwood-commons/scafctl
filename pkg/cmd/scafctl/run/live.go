// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/scafctl/pkg/action"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/graphview"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// shouldStreamLiveGraph reports whether this invocation should launch the
// live-streaming interactive graph TUI (-o graph -i). Plain -i and other
// interactive formats run with inline stderr progress first and open the
// interactive kvx viewer once execution completes.
func (o *sharedResolverOptions) shouldStreamLiveGraph() bool {
	if !o.Interactive {
		return false
	}
	if o.CliParams != nil && o.CliParams.IsQuiet {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(o.Output), string(kvx.OutputFormatGraph))
}

type liveSessionConfig struct {
	initialSnapshot any
	kvxOpts         *kvx.OutputOptions
	tuiRunner       func(*kvx.OutputOptions, any) error
	// execute runs the concurrent workload. Call markCompleted immediately
	// before delivering the final payload to kvx so any TUI exit after the
	// final snapshot is delivered is treated as a normal completion rather than
	// an early user interruption.
	execute func(execCtx context.Context, markCompleted func()) (postTUI func(), execErr error)
}

// runLiveInteractiveSession executes cfg.execute concurrently with the
// interactive kvx TUI. If the user quits the TUI while execution is still
// running, the execution context is cancelled, teardown completes cleanly, and
// exitcode.Interrupted (130) is returned. If execution finishes before the user
// exits the TUI, final results remain interactive until exit, after which
// postTUI runs and the execution's own error/exit code is returned.
func runLiveInteractiveSession(ctx context.Context, cfg liveSessionConfig) error {
	execCtx, execCancel := context.WithCancel(ctx)
	defer execCancel()

	type execOutcome struct {
		err     error
		postTUI func()
	}
	execDone := make(chan execOutcome, 1)
	var execFinished atomic.Bool

	go func() {
		postTUI, err := cfg.execute(execCtx, func() {
			execFinished.Store(true)
		})
		if execCtx.Err() == nil {
			execFinished.Store(true)
		}
		execDone <- execOutcome{err: err, postTUI: postTUI}
	}()

	var tuiErr error
	if cfg.tuiRunner != nil {
		tuiErr = cfg.tuiRunner(cfg.kvxOpts, cfg.initialSnapshot)
	} else {
		tuiErr = cfg.kvxOpts.Write(cfg.initialSnapshot)
	}

	finishedBeforeExit := execFinished.Load()
	if !finishedBeforeExit {
		execCancel()
	}

	outcome := <-execDone

	if tuiErr != nil {
		return tuiErr
	}
	if !finishedBeforeExit {
		return exitcode.WithCode(context.Canceled, exitcode.Interrupted)
	}
	if outcome.postTUI != nil {
		outcome.postTUI()
	}
	return outcome.err
}

// quietExecutionContext returns a derived context whose CLI writer discards all
// output, holds nil Stdin, and silences console slog stderr output so concurrent
// execution cannot write raw bytes onto an active alt-screen TUI or share stdin
// with Bubble Tea.
func quietExecutionContext(ctx context.Context, cliParams *settings.Run) context.Context {
	binName := settings.CliBinaryName
	noColor := true
	if cliParams != nil {
		if cliParams.BinaryName != "" {
			binName = cliParams.BinaryName
		}
		noColor = cliParams.NoColor
	}
	discardStreams := terminal.NewIOStreams(nil, io.Discard, io.Discard, false)
	quietWriter := writer.New(discardStreams, &settings.Run{
		BinaryName: binName,
		IsQuiet:    true,
		NoColor:    noColor,
	})
	ctx = writer.WithWriter(ctx, quietWriter)
	return logger.WithLogger(ctx, logger.GetNoopLogger())
}

// applyFinalLiveExpression applies an optional -e/--expression CEL projection
// to the completed graph payload before pushing it to the live kvx viewer.
func applyFinalLiveExpression(ctx context.Context, data any, expr string) (any, error) {
	if strings.TrimSpace(expr) == "" {
		return data, nil
	}
	root, err := core.LoadObject(data)
	if err != nil {
		return nil, fmt.Errorf("failed to prepare final data for expression: %w", err)
	}
	return kvx.EvaluateWithScafctlCEL(ctx, expr, root)
}

type workflowLiveExecInput struct {
	sol              *solution.Solution
	reg              providerLookup
	workflow         *action.Workflow
	resolvers        []*resolver.Resolver
	params           map[string]any
	lookup           resolver.DescriptorLookup
	stateMgr         *state.Manager
	stateData        *state.Data
	stateSeed        map[string]*resolver.ExecutionResult
	fpCacheFile      string
	originalCwd      string
	validationPolicy settings.ValidationErrorPolicy
	actionCfg        config.ActionConfigValues
	ciDialect        output.CIDialect
	appName          string
}

func (o *SolutionOptions) executeWorkflowLiveInteractive(
	ctx context.Context,
	actionCtx context.Context,
	in workflowLiveExecInput,
) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)
	runTracker := redact.FromContext(ctx)
	if runTracker == nil {
		runTracker = redact.FromContext(actionCtx)
	}
	if runTracker == nil {
		runTracker = redact.NewTracker()
	}
	if ctxTracker := redact.FromContext(ctx); ctxTracker == nil || ctxTracker.Root() != runTracker.Root() {
		ctx = redact.WithTracker(ctx, runTracker)
	}
	if actTracker := redact.FromContext(actionCtx); actTracker == nil || actTracker.Root() != runTracker.Root() {
		actionCtx = redact.WithTracker(actionCtx, runTracker)
	}

	title := in.sol.Metadata.Name
	if strings.TrimSpace(title) == "" {
		title = "Workflow"
	}

	var preBuiltActionGraph *action.Graph
	var resGraph *resolver.Graph
	var adapter *graphview.LiveActionAdapter

	liveOpts := graphview.LiveOptions{
		Title:          title,
		Where:          o.Where,
		ValidationWarn: in.validationPolicy == settings.ValidationWarn,
		RedactString: func(s string) string {
			return o.redactDisplayString(ctx, s)
		},
		RedactValue: func(v any) any {
			return redact.DisplayAny(v, o.humanDisplaySensitiveValues(), redact.FromContext(ctx))
		},
	}

	if len(in.resolvers) > 0 {
		resGraph, _ = resolver.BuildGraph(in.resolvers, in.lookup)
		adapter = graphview.NewLiveActionAdapter(nil, liveOpts)
		adapter.SetResolverGraph(resGraph)
		adapter.SetWorkflowPreview(in.workflow)
	} else {
		var buildErr error
		preBuiltActionGraph, buildErr = action.BuildGraph(ctx, in.workflow, map[string]any{}, &action.BuildGraphOptions{
			SkipInputMaterialization: true,
			Registry:                 in.reg,
			Calls:                    in.sol.Spec.Calls,
			PluginAliases:            in.sol.PluginAliasMap(),
		})
		if buildErr != nil {
			return o.exitWithCode(ctx, o.redactDisplayError(ctx, fmt.Errorf("failed to build action graph: %w", buildErr)), exitcode.InvalidInput)
		}
		adapter = graphview.NewLiveActionAdapter(preBuiltActionGraph, liveOpts)
	}

	// Validate --where up front so invalid expressions fail fast before
	// launching the interactive graph TUI.
	if o.Where != "" {
		if initView, ok := adapter.InitialSnapshot().(*graphview.View); ok {
			if _, err := graphview.FilterWhere(initView, o.Where); err != nil {
				return o.exitWithCode(ctx, err, exitcode.InvalidInput)
			}
		}
	}

	ioStreams := o.IOStreams
	if ioStreams == nil && w != nil {
		ioStreams = w.IOStreams()
	}
	noColor := (o.CliParams != nil && o.CliParams.NoColor) || (w != nil && w.NoColor())
	appName := in.appName
	if appName == "" {
		appName = o.effectiveBinaryName(ctx) + " run solution"
	}

	flagsCopy := o.KvxOutputFlags
	flagsCopy.Expression = ""
	flagsCopy.Where = ""

	kvxOpts := cmdflags.ToKvxOutputOptions(&flagsCopy,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputFormat(kvx.OutputFormatGraph),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputUpdates(adapter.Updates()),
		kvx.WithOutputDisplaySchemaJSON(graphview.SchemaJSON()),
		kvx.WithOutputSummaryFooter(graphview.LiveNavigationHint),
		kvx.WithOutputHelp(appName, []string{
			"Live Execution Graph",
			"",
			graphview.LiveNavigationHint,
			"Navigate: ↑↓ arrows or Tab | Inspect node: Enter",
			"Filter: type or / | Back: ← | Quit: q or F10",
		}),
	)

	initialSnapshot := adapter.InitialSnapshot()

	return runLiveInteractiveSession(ctx, liveSessionConfig{
		initialSnapshot: initialSnapshot,
		kvxOpts:         kvxOpts,
		tuiRunner:       o.liveTUIRunner,
		execute: func(execCtx context.Context, markCompleted func()) (func(), error) {
			defer adapter.Close()
			adapter.Start()
			finishLive := func(payload any) {
				markCompleted()
				adapter.Finish(payload)
			}

			execResCtx := quietExecutionContext(execCtx, o.CliParams)
			execActCtx, actCancel := context.WithCancel(quietExecutionContext(actionCtx, o.CliParams))
			stopCancel := context.AfterFunc(execCtx, actCancel)
			defer func() {
				stopCancel()
				actCancel()
			}()

			start := time.Now()
			resolverData, resolverCtx, resErr := o.executeResolvers(
				execResCtx,
				in.sol,
				in.resolvers,
				in.params,
				in.reg,
				withSeededResults(in.stateSeed),
				withResolverProgressCallback(adapter.ResolverCallback()),
				withSuppressResolverStreams(true),
			)
			if execCtx.Err() != nil {
				return nil, execCtx.Err()
			}
			if resErr != nil {
				validationOnly := execute.IsValidationOnlyFailure(resErr)
				if in.validationPolicy == settings.ValidationWarn && validationOnly {
					o.validationWarn = resErr
					o.validationWarnResolvers = o.buildWarnResolverOutputMap(execResCtx, o.BinaryName, resolverCtx, resolverData, in.sol)
				} else {
					code := exitcode.GeneralError
					if validationOnly {
						code = exitcode.ValidationFailed
					}
					redactedErr := o.redactDisplayError(execResCtx, resErr)
					resolverOut := o.buildRedactedResolverOutputMap(execResCtx, resolverCtx, resolverData, in.sol)
					var failPayload any
					if resGraph != nil && resolverCtx != nil {
						failView, fvErr := adapter.FinalWorkflowResolverFailureView(resGraph, resolverCtx, resolverOut, graphview.ExecutionOptions{
							SensitiveNames: execute.SensitiveResolverNames(in.sol, resolverCtx),
							ShowSensitive:  o.ShowSensitive,
							RedactString: func(s string) string {
								return o.redactDisplayString(execResCtx, s)
							},
						}, redactedErr.Error())
						if fvErr != nil || failView == nil || failView.Summary["status"] != "failed" {
							failPayload = graphview.NewFailureGraphView(title, redactedErr.Error())
						} else {
							projected, exprErr := applyFinalLiveExpression(execResCtx, failView, o.Expression)
							if exprErr != nil {
								exprErr = o.redactDisplayError(execResCtx, exprErr)
								failPayload = graphview.NewFailureGraphView(title, exprErr.Error())
							} else {
								failPayload = projected
							}
						}
					} else {
						failPayload = graphview.NewFailureGraphView(title, redactedErr.Error())
					}
					finishLive(failPayload)
					return func() {
						if origW := writer.FromContext(ctx); origW != nil {
							origW.WriteError(redactedErr)
						}
					}, exitcode.WithCode(redactedErr, code)
				}
			}

			resolverElapsed := time.Since(start)
			if len(in.resolvers) > 0 {
				resolverOut := o.buildRedactedResolverOutputMap(execResCtx, resolverCtx, resolverData, in.sol)
				adapter.SetResolverResults(resGraph, resolverCtx, resolverOut, graphview.ExecutionOptions{
					SensitiveNames: execute.SensitiveResolverNames(in.sol, resolverCtx),
					ShowSensitive:  o.ShowSensitive,
					ValidationWarn: o.validationWarn != nil,
					RedactString: func(s string) string {
						return o.redactDisplayString(execResCtx, s)
					},
				})
			}

			var stateSkip map[string]bool
			if in.stateMgr != nil && in.stateData != nil {
				if immErr := o.verifyImmutables(execResCtx, in.stateMgr, in.stateData, resolverCtx, in.resolvers); immErr != nil {
					redactedImm := o.redactDisplayError(execResCtx, immErr)
					finishLive(graphview.NewFailureGraphView(title, redactedImm.Error()))
					return func() {
						if origW := writer.FromContext(ctx); origW != nil {
							origW.WriteError(redactedImm)
						}
					}, redactedImm
				}
				stateSkip = deferredValidationFailures(resolverCtx)
				if cpErr := in.stateMgr.Checkpoint(execResCtx, in.stateData, resolverCtx, in.resolvers, in.params, resolverData, buildStateSolutionMeta(in.sol), stateSkip); cpErr != nil {
					wrapped := o.redactDisplayError(execResCtx, fmt.Errorf("state checkpoint: %w", cpErr))
					finishLive(graphview.NewFailureGraphView(title, wrapped.Error()))
					return func() {
						if origW := writer.FromContext(ctx); origW != nil {
							origW.WriteError(wrapped)
						}
					}, exitcode.WithCode(wrapped, exitcode.GeneralError)
				}
			}

			graph := preBuiltActionGraph
			if graph == nil {
				var graphErr error
				graph, graphErr = action.BuildGraph(execResCtx, in.workflow, resolverData, &action.BuildGraphOptions{
					SkipInputMaterialization: true,
					Registry:                 in.reg,
					Calls:                    in.sol.Spec.Calls,
					PluginAliases:            in.sol.PluginAliasMap(),
				})
				if graphErr != nil {
					redactedErr := o.redactDisplayError(execResCtx, fmt.Errorf("failed to build action graph: %w", graphErr))
					finishLive(graphview.NewFailureGraphView(title, redactedErr.Error()))
					return func() {
						if origW := writer.FromContext(ctx); origW != nil {
							origW.WriteError(redactedErr)
						}
					}, exitcode.WithCode(redactedErr, exitcode.InvalidInput)
				}
				adapter.LoadActionGraph(graph)
			}

			displayTracker := o.displayRedactionTracker()
			execActCtx = action.WithDisplayTracker(execActCtx, displayTracker)
			execActCtx = action.WithDisplayValues(execActCtx, o.humanDisplaySensitiveValues())
			resolverExecutionData := execute.BuildExecutionData(resolverCtx, in.resolvers, resolverElapsed)

			funcBinder, funcBinderErr := in.sol.TemplateFuncBinder()
			if funcBinderErr != nil {
				wrapped := fmt.Errorf("compiling spec.functions: %w", funcBinderErr)
				finishLive(graphview.NewFailureGraphView(title, wrapped.Error()))
				return func() {
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(wrapped)
					}
				}, exitcode.WithCode(wrapped, exitcode.GeneralError)
			}

			fpChecker := fingerprint.NewChecker(in.stateData)
			if outDir, hasOutDir := provider.OutputDirectoryFromContext(execActCtx); (!hasOutDir || outDir == "") && in.workflow != nil && in.workflow.DefaultOutputDir != nil {
				resolvedOutDir, defErr := execute.EvaluateDefaultOutputDir(execActCtx, in.sol, in.workflow, resolverData, in.originalCwd, false, execute.SensitiveResolverNames(in.sol, resolverCtx))
				if defErr != nil {
					redactedDefErr := o.redactDisplayError(execActCtx, defErr)
					finishLive(graphview.NewFailureGraphView(title, redactedDefErr.Error()))
					return func() {
						if origW := writer.FromContext(ctx); origW != nil {
							origW.WriteError(redactedDefErr)
						}
					}, exitcode.WithCode(redactedDefErr, exitcode.InvalidInput)
				}
				if resolvedOutDir != "" {
					execActCtx = provider.WithOutputDirectory(execActCtx, resolvedOutDir)
				}
			}
			effectiveOutDir, _ := provider.OutputDirectoryFromContext(execActCtx)
			actionExecutor := action.NewExecutor(
				action.WithRegistry(in.reg),
				action.WithPluginAliases(in.sol.PluginAliasMap()),
				action.WithResolverData(resolverData),
				action.WithSensitiveResolvers(execute.SensitiveResolverNames(in.sol, resolverCtx)),
				action.WithExecutionData(resolverExecutionData),
				action.WithProgressCallback(adapter),
				action.WithPerActionStreams(adapter.StreamFactory()),
				action.WithDefaultTimeout(in.actionCfg.DefaultTimeout),
				action.WithGracePeriod(in.actionCfg.GracePeriod),
				action.WithMaxConcurrency(in.actionCfg.MaxConcurrency),
				action.WithCwd(in.originalCwd),
				action.WithOutputDir(effectiveOutDir),
				action.WithFingerprintChecker(fpChecker),
				action.WithNoCache(o.SkipFingerprint),
				action.WithCalls(in.sol.Spec.Calls),
			)
			if funcBinder != nil {
				action.WithTemplateFuncBinder(funcBinder)(actionExecutor)
			}

			result, execErr := actionExecutor.Execute(execActCtx, in.workflow)
			if execCtx.Err() != nil {
				return nil, execCtx.Err()
			}

			var deferredLogs []func()
			flushDeferredLogs := func() {
				for _, fn := range deferredLogs {
					fn()
				}
			}

			if in.fpCacheFile != "" && !o.NoStateOutput {
				if saveErr := fingerprint.SaveCache(in.fpCacheFile, fpChecker, in.sol.Metadata.Name); saveErr != nil {
					errMsg := saveErr.Error()
					path := in.fpCacheFile
					deferredLogs = append(deferredLogs, func() {
						lgr.V(1).Info("failed to save fingerprint cache", "path", path, "error", errMsg)
					})
				}
			}

			hardFail := execErr != nil && (result == nil || result.FinalStatus != action.ExecutionPartialSuccess)
			var stateSaveErr error
			var savedStateRes *state.SaveResult
			if !hardFail && in.stateMgr != nil && in.stateData != nil {
				var saveErr error
				savedStateRes, saveErr = in.stateMgr.Save(execResCtx, in.stateData, resolverCtx, in.resolvers, in.params, resolverData, buildStateSolutionMeta(in.sol), stateSkip)
				if saveErr != nil {
					stateSaveErr = o.redactDisplayError(execResCtx, fmt.Errorf("state save: %w", saveErr))
				}
			}

			sensOutputVals := collectSensitiveOutputValues(result)
			tracker := redact.FromContext(execResCtx)
			scrubCaptured := func(s string) string {
				s = o.redactDisplayString(execResCtx, s)
				if len(sensOutputVals) > 0 {
					if redacted, ok := redact.DisplayAny(s, sensOutputVals, tracker).(string); ok {
						s = redacted
					}
				}
				return s
			}

			var finalPayload any
			var filterErr error
			if result != nil {
				var finalView *graphview.View
				finalView, filterErr = adapter.FinalGraphView(result)
				if filterErr == nil {
					if finalView != nil {
						for i := range finalView.Nodes {
							if finalView.Nodes[i].Output != "" {
								finalView.Nodes[i].Output = scrubCaptured(finalView.Nodes[i].Output)
							}
							if finalView.Nodes[i].Error != "" {
								finalView.Nodes[i].Error = scrubCaptured(finalView.Nodes[i].Error)
							}
							for j := range finalView.Nodes[i].Resolvers {
								if finalView.Nodes[i].Resolvers[j].Error != "" {
									finalView.Nodes[i].Resolvers[j].Error = scrubCaptured(finalView.Nodes[i].Resolvers[j].Error)
								}
							}
						}
					}
					finalPayload, filterErr = applyFinalLiveExpression(execResCtx, finalView, o.Expression)
				}
			} else {
				errMsg := "action execution failed"
				if execErr != nil {
					errMsg = o.redactDisplayError(execActCtx, execErr).Error()
				}
				finalPayload = graphview.NewFailureGraphView(title, errMsg)
			}
			if filterErr != nil {
				filterErr = o.redactDisplayError(execResCtx, filterErr)
				finalPayload = graphview.NewFailureGraphView(title, filterErr.Error())
			}
			finishLive(finalPayload)

			emitPostTUIWarnings := func() {
				flushDeferredLogs()
				if o.validationWarn != nil {
					o.renderResolverDiagnostics(ctx, o.validationWarn)
				}
			}

			if hardFail {
				wrappedErr := o.redactDisplayError(execActCtx, fmt.Errorf("action execution failed: %w", execErr))
				redactStr := func(s string) string {
					return o.redactDisplayString(execActCtx, s)
				}
				return func() {
					emitPostTUIWarnings()
					writeSanitizedActionError(writer.FromContext(ctx), wrappedErr, in.ciDialect, redactStr)
				}, exitcode.WithCode(wrappedErr, exitcode.ActionFailed)
			}
			if stateSaveErr != nil {
				return func() {
					emitPostTUIWarnings()
					reportStateSaved(ctx, savedStateRes)
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(stateSaveErr)
					}
				}, exitcode.WithCode(stateSaveErr, exitcode.GeneralError)
			}
			if filterErr != nil {
				return func() {
					emitPostTUIWarnings()
					reportStateSaved(ctx, savedStateRes)
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(filterErr)
					}
				}, exitcode.WithCode(filterErr, exitcode.GeneralError)
			}
			if result != nil && result.FinalStatus == action.ExecutionPartialSuccess && o.DetailedExitCode {
				partialErr := fmt.Errorf("run completed with partial success: %d action(s) failed with continueOnError", len(result.FailedActions))
				return func() {
					emitPostTUIWarnings()
					reportStateSaved(ctx, savedStateRes)
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(partialErr)
					}
				}, exitcode.WithCode(partialErr, exitcode.PartialSuccess)
			}
			if savedStateRes != nil || o.validationWarn != nil || len(deferredLogs) > 0 {
				return func() {
					emitPostTUIWarnings()
					reportStateSaved(ctx, savedStateRes)
				}, nil
			}
			return nil, nil
		},
	})
}

type resolverLiveExecInput struct {
	sol             *solution.Solution
	reg             providerLookup
	resolvers       []*resolver.Resolver
	params          map[string]any
	lookup          resolver.DescriptorLookup
	stateMgr        *state.Manager
	stateData       *state.Data
	stateSeed       map[string]*resolver.ExecutionResult
	positionalNames []string
	policy          settings.ValidationErrorPolicy
	appName         string
}

func (o *ResolverOptions) executeResolversLiveInteractive(
	ctx context.Context,
	in resolverLiveExecInput,
) error {
	lgr := logger.FromContext(ctx)
	if redact.FromContext(ctx) == nil {
		ctx = redact.WithTracker(ctx, redact.NewTracker())
	}

	resGraph, graphErr := resolver.BuildGraph(in.resolvers, in.lookup)
	if graphErr != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to build dependency graph: %w", graphErr), exitcode.GeneralError)
	}

	title := in.sol.Metadata.Name
	if strings.TrimSpace(title) == "" {
		title = "Resolver Execution"
	}

	adapter := graphview.NewLiveResolverAdapter(resGraph, graphview.LiveOptions{
		Title: title,
		Where: o.Where,
		RedactString: func(s string) string {
			redacted, _ := execute.RedactDisplayValue(s, o.humanDisplaySensitiveValues(), redact.FromContext(ctx)).(string)
			return redacted
		},
	})

	if o.Where != "" {
		if initView, ok := adapter.InitialSnapshot().(*graphview.View); ok {
			if _, err := graphview.FilterWhere(initView, o.Where); err != nil {
				return o.exitWithCode(ctx, err, exitcode.InvalidInput)
			}
		}
	}

	noColor := o.CliParams != nil && o.CliParams.NoColor
	appName := in.appName
	if strings.TrimSpace(appName) == "" {
		appName = o.resolveBinaryName(ctx, o.BinaryName) + " run resolver"
	}
	flagsCopy := o.KvxOutputFlags
	flagsCopy.Expression = ""
	flagsCopy.Where = ""

	kvxOpts := cmdflags.ToKvxOutputOptions(&flagsCopy,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputFormat(kvx.OutputFormatGraph),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputAutoDecode(kvx.AutoDecodeLazy),
		kvx.WithOutputUpdates(adapter.Updates()),
		kvx.WithOutputDisplaySchemaJSON(graphview.SchemaJSON()),
		kvx.WithOutputSummaryFooter(graphview.LiveNavigationHint),
		kvx.WithOutputHelp(appName, []string{
			"Resolver Results Viewer",
			"",
			graphview.LiveNavigationHint,
			"Navigate: ↑↓ arrows | Back: ← | Enter: →",
			"Search: / or F3 | Expression: F6",
			"Copy path: F5 | Quit: q or F10",
		}),
	)

	initialSnapshot := adapter.InitialSnapshot()

	return runLiveInteractiveSession(ctx, liveSessionConfig{
		initialSnapshot: initialSnapshot,
		kvxOpts:         kvxOpts,
		tuiRunner:       o.liveTUIRunner,
		execute: func(execCtx context.Context, markCompleted func()) (func(), error) {
			defer adapter.Close()
			adapter.Start()
			finishLive := func(payload any) {
				markCompleted()
				adapter.Finish(payload)
			}

			execResCtx := quietExecutionContext(execCtx, o.CliParams)
			resolverData, resolverCtx, execErr := o.executeResolvers(
				execResCtx,
				in.sol,
				in.resolvers,
				in.params,
				in.reg,
				withSeededResults(in.stateSeed),
				withResolverProgressCallback(adapter),
				withSuppressResolverStreams(true),
			)
			if execCtx.Err() != nil {
				return nil, execCtx.Err()
			}
			if execErr != nil && resolverCtx == nil {
				redactedErr := redact.DisplayError(execErr, o.humanDisplaySensitiveValues(), redact.FromContext(execResCtx))
				finishLive(graphview.NewFailureGraphView(title, redactedErr.Error()))
				return func() {
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(redactedErr)
					}
				}, exitcode.WithCode(redactedErr, exitcode.GeneralError)
			}

			var savedStateRes *state.SaveResult
			if in.stateMgr != nil && in.stateData != nil && execErr == nil {
				if immErr := o.verifyImmutables(execResCtx, in.stateMgr, in.stateData, resolverCtx, in.resolvers); immErr != nil {
					redactedImm := redact.DisplayError(immErr, o.humanDisplaySensitiveValues(), redact.FromContext(execResCtx))
					finishLive(graphview.NewFailureGraphView(title, redactedImm.Error()))
					return func() {
						if origW := writer.FromContext(ctx); origW != nil {
							origW.WriteError(redactedImm)
						}
					}, redactedImm
				}
				solMeta := buildStateSolutionMeta(in.sol)
				var saveErr error
				savedStateRes, saveErr = in.stateMgr.Save(execResCtx, in.stateData, resolverCtx, in.resolvers, in.params, resolverData, solMeta, nil)
				if saveErr != nil {
					wrapped := redact.DisplayError(fmt.Errorf("state save: %w", saveErr), o.humanDisplaySensitiveValues(), redact.FromContext(execResCtx))
					finishLive(graphview.NewFailureGraphView(title, wrapped.Error()))
					return func() {
						reportStateSaved(ctx, savedStateRes)
						if origW := writer.FromContext(ctx); origW != nil {
							origW.WriteError(wrapped)
						}
					}, exitcode.WithCode(wrapped, exitcode.GeneralError)
				}
			}

			var deferredLogs []func()
			flushDeferredLogs := func() {
				for _, fn := range deferredLogs {
					fn()
				}
			}

			results := o.buildScopedResolverOutputMap(execResCtx, resolverCtx, resolverData, in.sol, in.positionalNames)
			quietLgr := logger.FromContext(execResCtx)
			if sizeErr := o.checkValueSizes(results, *quietLgr); sizeErr != nil {
				finishLive(graphview.NewFailureGraphView(title, sizeErr.Error()))
				return func() {
					flushDeferredLogs()
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(sizeErr)
					}
				}, exitcode.WithCode(sizeErr, exitcode.ValidationFailed)
			}
			if o.WarnValueSize > 0 {
				warnResults := make(map[string]any, len(results))
				for k, v := range results {
					warnResults[k] = v
				}
				deferredLogs = append(deferredLogs, func() {
					_ = o.checkValueSizes(warnResults, *lgr)
				})
			}

			sensitiveVals := o.humanDisplaySensitiveValues()
			tracker := redact.FromContext(execResCtx)
			execOpts := graphview.ExecutionOptions{
				SensitiveNames: execute.SensitiveResolverNames(in.sol, resolverCtx),
				ShowSensitive:  o.ShowSensitive,
				RedactString: func(s string) string {
					redacted, _ := redact.DisplayAny(s, sensitiveVals, tracker).(string)
					return redacted
				},
			}
			var finalPayload any
			finalView, filterErr := adapter.FinalGraphView(resolverCtx, results, execOpts)
			if filterErr == nil {
				if execErr != nil && (finalView == nil || finalView.Summary["status"] != "failed") {
					redactedExecErr := redact.DisplayError(execErr, sensitiveVals, tracker)
					finalPayload = graphview.NewFailureGraphView(title, redactedExecErr.Error())
				} else {
					finalPayload, filterErr = applyFinalLiveExpression(execResCtx, finalView, o.Expression)
				}
			}
			if filterErr != nil {
				filterErr = redact.DisplayError(filterErr, sensitiveVals, tracker)
				finalPayload = graphview.NewFailureGraphView(title, filterErr.Error())
			}
			finishLive(finalPayload)

			if filterErr != nil {
				return func() {
					flushDeferredLogs()
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(filterErr)
					}
				}, exitcode.WithCode(filterErr, exitcode.GeneralError)
			}
			if execErr != nil {
				postDiag := func() {
					flushDeferredLogs()
					o.renderResolverDiagnostics(ctx, execErr)
				}
				if !execute.IsValidationOnlyFailure(execErr) {
					return postDiag, exitcode.WithCode(execErr, exitcode.GeneralError)
				}
				if in.policy == settings.ValidationError {
					return postDiag, exitcode.WithCode(execErr, exitcode.ValidationFailed)
				}
				return postDiag, nil
			}
			if savedStateRes != nil || len(deferredLogs) > 0 {
				return func() {
					flushDeferredLogs()
					reportStateSaved(ctx, savedStateRes)
				}, nil
			}
			return nil, nil
		},
	})
}
