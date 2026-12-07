// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"encoding/json"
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

// shouldStreamLiveInteractive reports whether this invocation should launch the
// live-streaming interactive kvx TUI (-i or -o graph -i). Quiet, test, and text
// formats bypass interactive TUI rendering.
func (o *sharedResolverOptions) shouldStreamLiveInteractive() bool {
	if !o.Interactive {
		return false
	}
	if o.CliParams != nil && o.CliParams.IsQuiet {
		return false
	}
	trimmed := strings.ToLower(strings.TrimSpace(o.Output))
	if trimmed == "" {
		return true
	}
	format, ok := kvx.ParseOutputFormat(trimmed)
	if !ok {
		return false
	}
	return format != kvx.OutputFormatQuiet &&
		format != kvx.OutputFormatTest &&
		format != kvx.OutputFormatText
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

// applyFinalLiveFilters applies optional -w/--where (when applyWhere is true)
// and -e/--expression CEL filters to the completed payload before pushing it to
// the live kvx viewer, matching kvx.View's Where-then-Expression pipeline.
func applyFinalLiveFilters(ctx context.Context, data any, where, expr string, applyWhere bool) (any, error) {
	hasWhere := applyWhere && strings.TrimSpace(where) != ""
	hasExpr := strings.TrimSpace(expr) != ""
	if !hasWhere && !hasExpr {
		return data, nil
	}
	root, err := core.LoadObject(data)
	if err != nil {
		return nil, fmt.Errorf("failed to prepare final data for filter: %w", err)
	}
	if hasWhere {
		if arr, ok := root.([]any); ok {
			engine, engErr := core.New()
			if engErr != nil {
				return nil, fmt.Errorf("failed to create CEL engine for where filter: %w", engErr)
			}
			filtered, fErr := engine.FilterWhere(where, arr)
			if fErr != nil {
				return nil, fmt.Errorf("where filter failed: %w", fErr)
			}
			root = filtered
		}
	}
	if hasExpr {
		return kvx.EvaluateWithScafctlCEL(ctx, expr, root)
	}
	return root, nil
}

// resolveLiveKvxFormat preserves explicit non-structured visual formats
// (table, list, card, tree, graph) and defaults structured/empty formats to
// auto when launching interactive live mode.
func resolveLiveKvxFormat(raw string, isGraph bool) kvx.OutputFormat {
	if isGraph {
		return kvx.OutputFormatGraph
	}
	if f, ok := kvx.ParseOutputFormat(strings.ToLower(strings.TrimSpace(raw))); ok && kvx.IsKvxFormat(f) {
		return f
	}
	return kvx.OutputFormatAuto
}

// attachCapturedOutputsToActionData preserves per-action captured stdout/stderr
// previews on plain -i final action entries when the action's structured
// results do not already contain stdout/stderr. When scrub is non-nil, each
// captured string is scrubbed before attachment.
func attachCapturedOutputsToActionData(
	outData map[string]any,
	adapter *graphview.LiveActionAdapter,
	scrub func(string) string,
) {
	if outData == nil || adapter == nil {
		return
	}
	actionsMap, ok := outData["actions"].(map[string]any)
	if !ok {
		return
	}
	for name, entry := range actionsMap {
		actionMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if resMap, ok := actionMap["results"].(map[string]any); ok {
			stdout, _ := resMap["stdout"].(string)
			stderr, _ := resMap["stderr"].(string)
			if stdout != "" || stderr != "" {
				continue
			}
		}
		if captured := adapter.CapturedOutput(name); captured != "" {
			if scrub != nil {
				captured = scrub(captured)
			}
			actionMap["output"] = captured
		}
	}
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
	if redact.FromContext(ctx) == nil {
		runTracker := redact.NewTracker()
		ctx = redact.WithTracker(ctx, runTracker)
		actionCtx = redact.WithTracker(actionCtx, runTracker)
	}

	isGraph := strings.EqualFold(strings.TrimSpace(o.Output), string(kvx.OutputFormatGraph))
	liveMode := graphview.LiveModePlan
	if isGraph {
		liveMode = graphview.LiveModeGraph
	}

	title := in.sol.Metadata.Name
	if strings.TrimSpace(title) == "" {
		title = "Workflow"
	}

	var preBuiltActionGraph *action.Graph
	var resGraph *resolver.Graph
	var adapter *graphview.LiveActionAdapter

	liveOpts := graphview.LiveOptions{
		Title: title,
		Mode:  liveMode,
		Where: o.Where,
		RedactString: func(s string) string {
			return o.redactDisplayString(ctx, s)
		},
	}

	if len(in.resolvers) > 0 {
		resGraph, _ = resolver.BuildGraph(in.resolvers, in.lookup)
		adapter = graphview.NewLiveActionAdapter(nil, liveOpts)
		adapter.SetResolverGraph(resGraph)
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

	// Validate --where up front in graph mode so invalid expressions fail fast
	// before launching the interactive TUI.
	if isGraph && o.Where != "" {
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

	kvxFormat := resolveLiveKvxFormat(o.Output, isGraph)
	kvxExtraOpts := []kvx.OutputOption{
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputFormat(kvxFormat),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputUpdates(adapter.Updates()),
	}
	// Attach a display schema only in graph mode: plain -i transitions in place
	// from []LiveStep to an arbitrary final result map, whereas a list/detail
	// schema intercepts root objects or leaves PathInput on an array index.
	if isGraph {
		kvxExtraOpts = append(kvxExtraOpts,
			kvx.WithOutputDisplaySchemaJSON(graphview.SchemaJSON()),
		)
	}
	kvxOpts := cmdflags.ToKvxOutputOptions(&flagsCopy, kvxExtraOpts...)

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
					if isGraph && resGraph != nil && resolverCtx != nil {
						failPayload = graphview.FromResolverExecution(resGraph, resolverCtx, resolverOut, graphview.ExecutionOptions{
							SensitiveNames: execute.SensitiveResolverNames(in.sol, resolverCtx),
							ShowSensitive:  o.ShowSensitive,
							RedactString: func(s string) string {
								return o.redactDisplayString(execResCtx, s)
							},
						})
					} else {
						env := execute.BuildFailureEnvelope(resErr, resolverOut)
						if o.shouldRedactSensitive() {
							if redacted, ok := o.redactTreeDisplayData(execResCtx, env).(map[string]any); ok {
								env = redacted
							}
						} else {
							env = o.redactCredentialData(execResCtx, env)
						}
						failPayload = env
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

			var stateSkip map[string]bool
			if in.stateMgr != nil && in.stateData != nil {
				if immErr := o.verifyImmutables(execResCtx, in.stateMgr, in.stateData, resolverCtx, in.resolvers); immErr != nil {
					redactedImm := o.redactDisplayError(execResCtx, immErr)
					finishLive(map[string]any{"status": "failed", "error": redactedImm.Error()})
					return func() {
						if origW := writer.FromContext(ctx); origW != nil {
							origW.WriteError(redactedImm)
						}
					}, redactedImm
				}
				stateSkip = deferredValidationFailures(resolverCtx)
				if cpErr := in.stateMgr.Checkpoint(execResCtx, in.stateData, resolverCtx, in.resolvers, in.params, resolverData, buildStateSolutionMeta(in.sol), stateSkip); cpErr != nil {
					wrapped := o.redactDisplayError(execResCtx, fmt.Errorf("state checkpoint: %w", cpErr))
					finishLive(map[string]any{"status": "failed", "error": wrapped.Error()})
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
					finishLive(map[string]any{"status": "failed", "error": redactedErr.Error()})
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
			resolverExecutionData := execute.BuildExecutionData(resolverCtx, in.resolvers, resolverElapsed)

			funcBinder, funcBinderErr := in.sol.TemplateFuncBinder()
			if funcBinderErr != nil {
				wrapped := fmt.Errorf("compiling spec.functions: %w", funcBinderErr)
				finishLive(map[string]any{"status": "failed", "error": wrapped.Error()})
				return func() {
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(wrapped)
					}
				}, exitcode.WithCode(wrapped, exitcode.GeneralError)
			}

			fpChecker := fingerprint.NewChecker(in.stateData)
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

			var executionData map[string]any
			if o.ShowExecution {
				executionData = resolverExecutionData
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
			switch {
			case isGraph:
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
						}
						if finalView.Summary != nil {
							if rawOutputs, ok := finalView.Summary["outputs"].(map[string]any); ok {
								if o.shouldRedactSensitive() {
									if redacted, rOK := o.redactTreeDisplayData(execResCtx, rawOutputs).(map[string]any); rOK {
										rawOutputs = redacted
									}
								} else {
									rawOutputs = o.redactCredentialData(execResCtx, rawOutputs)
								}
								if len(sensOutputVals) > 0 {
									if redacted, rOK := execute.RedactDisplayValue(rawOutputs, sensOutputVals, tracker).(map[string]any); rOK {
										rawOutputs = redacted
									}
								}
								finalView.Summary["outputs"] = rawOutputs
							}
						}
					}
					finalPayload, filterErr = applyFinalLiveFilters(execResCtx, finalView, "", o.Expression, false)
				}
			case result != nil:
				outData := o.buildStructuredActionOutput(execResCtx, result, executionData)
				attachCapturedOutputsToActionData(outData, adapter, scrubCaptured)
				if o.shouldRedactSensitive() {
					if redacted, ok := o.redactTreeDisplayData(execResCtx, outData).(map[string]any); ok {
						outData = redacted
					}
				} else {
					outData = o.redactCredentialData(execResCtx, outData)
				}
				if len(sensOutputVals) > 0 {
					if redacted, ok := execute.RedactDisplayValue(outData, sensOutputVals, tracker).(map[string]any); ok {
						outData = redacted
					}
				}
				finalPayload, filterErr = applyFinalLiveFilters(execResCtx, outData, o.Where, o.Expression, true)
			default:
				finalPayload = map[string]any{"status": "failed"}
			}
			if filterErr != nil {
				filterErr = o.redactDisplayError(execResCtx, filterErr)
				finalPayload = map[string]any{"status": "failed", "error": filterErr.Error()}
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
	isGraph := strings.EqualFold(strings.TrimSpace(o.Output), string(kvx.OutputFormatGraph))
	liveMode := graphview.LiveModePlan
	if isGraph {
		liveMode = graphview.LiveModeGraph
	}

	resGraph, graphErr := resolver.BuildGraph(in.resolvers, in.lookup)
	if isGraph && graphErr != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to build dependency graph: %w", graphErr), exitcode.GeneralError)
	}

	title := in.sol.Metadata.Name
	if strings.TrimSpace(title) == "" {
		title = "Resolver Execution"
	}

	adapter := graphview.NewLiveResolverAdapter(resGraph, graphview.LiveOptions{
		Title: title,
		Mode:  liveMode,
		Where: o.Where,
		RedactString: func(s string) string {
			redacted, _ := execute.RedactDisplayValue(s, o.humanDisplaySensitiveValues(), redact.FromContext(ctx)).(string)
			return redacted
		},
	})

	if isGraph && o.Where != "" {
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

	kvxFormat := resolveLiveKvxFormat(o.Output, isGraph)
	kvxExtraOpts := []kvx.OutputOption{
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputFormat(kvxFormat),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputAutoDecode(kvx.AutoDecodeLazy),
		kvx.WithOutputUpdates(adapter.Updates()),
		kvx.WithOutputHelp(appName, []string{
			"Resolver Results Viewer",
			"",
			"Navigate: ↑↓ arrows | Back: ← | Enter: →",
			"Search: / or F3 | Expression: F6",
			"Copy path: F5 | Quit: q or F10",
		}),
	}
	// Attach a display schema only in graph mode so plain -i transitions cleanly
	// from []LiveStep to the final resolver map without schema interference.
	if isGraph {
		kvxExtraOpts = append(kvxExtraOpts,
			kvx.WithOutputDisplaySchemaJSON(graphview.SchemaJSON()),
		)
	}
	kvxOpts := cmdflags.ToKvxOutputOptions(&flagsCopy, kvxExtraOpts...)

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
			start := time.Now()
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
				env := execute.InjectResolverFailureEnvelope(nil, execErr)
				env[execute.DiagnosticsKey] = execute.RedactDisplayValue(env[execute.DiagnosticsKey], o.credentialValues, redact.FromContext(execResCtx))
				finishLive(env)
				return func() {
					if origW := writer.FromContext(ctx); origW != nil {
						origW.WriteError(redactedErr)
					}
				}, exitcode.WithCode(redactedErr, exitcode.GeneralError)
			}

			elapsed := time.Since(start)

			var savedStateRes *state.SaveResult
			if in.stateMgr != nil && in.stateData != nil && execErr == nil {
				if immErr := o.verifyImmutables(execResCtx, in.stateMgr, in.stateData, resolverCtx, in.resolvers); immErr != nil {
					redactedImm := redact.DisplayError(immErr, o.humanDisplaySensitiveValues(), redact.FromContext(execResCtx))
					finishLive(map[string]any{"status": "failed", "error": redactedImm.Error()})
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
					finishLive(map[string]any{"status": "failed", "error": wrapped.Error()})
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
				finishLive(results)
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

			if o.ShowExecution {
				executionData := execute.BuildExecutionData(resolverCtx, in.resolvers, elapsed)
				if resGraph != nil {
					if err := resGraph.RenderDiagrams(); err != nil {
						renderErr := err
						deferredLogs = append(deferredLogs, func() {
							lgr.V(1).Info("failed to render dependency graph diagrams", "error", renderErr)
						})
					}
					if graphJSON, err := json.Marshal(resGraph); err == nil {
						var graphMap map[string]any
						if err := json.Unmarshal(graphJSON, &graphMap); err == nil {
							executionData["dependencyGraph"] = graphMap
						}
					}
				}
				executionData["providerSummary"] = execute.BuildProviderSummary(resolverCtx, in.resolvers)
				results["__execution"] = executionData
			}

			var finalPayload any
			var filterErr error
			if isGraph {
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
				var finalView *graphview.View
				finalView, filterErr = adapter.FinalGraphView(resolverCtx, results, execOpts)
				if filterErr == nil {
					finalPayload, filterErr = applyFinalLiveFilters(execResCtx, finalView, "", o.Expression, false)
				}
			} else {
				finalPayload, filterErr = applyFinalLiveFilters(execResCtx, results, o.Where, o.Expression, true)
			}
			if filterErr != nil {
				filterErr = redact.DisplayError(filterErr, o.humanDisplaySensitiveValues(), redact.FromContext(execResCtx))
				finalPayload = map[string]any{"status": "failed", "error": filterErr.Error()}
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
