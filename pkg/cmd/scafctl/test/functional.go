// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package test

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// FunctionalOptions holds configuration for the test functional command.
type FunctionalOptions struct {
	IOStreams         *terminal.IOStreams
	CliParams         *settings.Run
	File              string
	TestsPath         string
	ReportFile        string
	UpdateSnapshots   bool
	Sequential        bool
	Concurrency       int
	SkipBuiltins      bool
	TestTimeout       time.Duration
	Timeout           time.Duration
	Filter            []string
	Tag               []string
	Solution          []string
	DryRun            bool
	FailFast          bool
	Verbose           bool
	KeepSandbox       bool
	NoProgress        bool
	Watch             bool
	positionalPathErr error
	positionalRef     string

	// selector overrides the solution source router; tests inject a fake.
	selector load.Selector

	// kvx output integration
	flags.KvxOutputFlags
}

// CommandFunctional creates the 'test functional' subcommand.
func CommandFunctional(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &FunctionalOptions{}

	cCmd := &cobra.Command{
		Use:     "functional [reference]",
		Aliases: []string{"func", "fn"},
		Short:   "Run functional tests against solutions",
		Long: fmt.Sprintf(`Run functional tests defined in solution YAML files.

Tests execute %[1]s commands in isolated sandboxes and validate output
using CEL expressions, regex matching, substring checks, and golden-file
snapshots.

Examples:
  # Auto-discover solution in current directory
  %[1]s test functional

  # Run all tests in a solution
  %[1]s test functional -f ./solution.yaml

  # Run tests from a catalog or remote registry reference
  %[1]s test functional my-solution@1.0.0
  %[1]s test functional ghcr.io/myorg/solutions/my-solution@1.0.0

  # Run tests from a directory
  %[1]s test functional --tests-path ./solutions/

  # Run with filters
  %[1]s test functional -f ./solution.yaml --filter "render-*" --tag smoke

  # Update snapshots
  %[1]s test functional -f ./solution.yaml --update-snapshots

  # Run sequentially with verbose output
  %[1]s test functional -f ./solution.yaml --sequential -v

  # Generate JUnit report
  %[1]s test functional -f ./solution.yaml --report-file results.xml

  # Dry run (validate only)
  %[1]s test functional -f ./solution.yaml --dry-run

  # Watch mode - re-run on file changes
  %[1]s test functional -f ./solution.yaml --watch
  %[1]s test functional -f ./solution.yaml --watch --tag smoke`, cliParams.BinaryName),
		SilenceUsage: true,
		Args:         cobra.MaximumNArgs(1),
		PreRun: func(_ *cobra.Command, args []string) {
			opts.positionalPathErr = nil
			opts.positionalRef = ""
			bin := settings.CliBinaryName
			if cliParams != nil && cliParams.BinaryName != "" {
				bin = cliParams.BinaryName
			}
			cmdUsage := bin + " test functional"
			if _, err := source.ValidateFileFlagPositional(opts.File, cmdUsage); err != nil {
				opts.positionalPathErr = err
				return
			}
			if len(args) > 0 {
				if _, err := source.ValidatePositionalRef(args[0], opts.File, cmdUsage); err != nil {
					opts.positionalPathErr = err
				} else {
					opts.positionalRef = args[0]
				}
			}
		},
		RunE: func(cCmd *cobra.Command, _ []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			runOpts := *opts
			if runOpts.File == "" && runOpts.positionalRef != "" {
				runOpts.File = runOpts.positionalRef
			}
			runOpts.IOStreams = ioStreams
			runOpts.CliParams = cliParams
			runOpts.AppName = resolveTestAppName(cliParams, "test")
			runOpts.Verbose = cliParams != nil && cliParams.Verbose

			return runFunctional(ctx, &runOpts)
		},
	}

	registerFunctionalFlags(cCmd, opts)

	return cCmd
}

// registerFunctionalFlags wires all FunctionalOptions flags onto cCmd so root
// 'test' and 'test functional' expose identical flag sets.
func registerFunctionalFlags(cCmd *cobra.Command, opts *FunctionalOptions) {
	cCmd.Flags().StringVarP(&opts.File, "file", "f", "", "Solution file path (auto-discovered if not provided)")
	cCmd.Flags().StringVar(&opts.TestsPath, "tests-path", "", "Path to directory containing solution files with tests")
	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)
	cCmd.Flags().StringVar(&opts.ReportFile, "report-file", "", "Path to write JUnit XML report")
	cCmd.Flags().BoolVar(&opts.UpdateSnapshots, "update-snapshots", false, "Update golden files instead of comparing")
	cCmd.Flags().BoolVar(&opts.Sequential, "sequential", false, "Run tests sequentially (no concurrency)")
	cCmd.Flags().IntVarP(&opts.Concurrency, "concurrency", "j", 1, "Maximum number of tests to run in parallel")
	cCmd.Flags().BoolVar(&opts.SkipBuiltins, "skip-builtins", false, "Skip builtin tests (parse, lint, resolve-defaults)")
	cCmd.Flags().DurationVar(&opts.TestTimeout, "test-timeout", 0, "Default timeout per test (e.g., 30s, 5m)")
	cCmd.Flags().DurationVar(&opts.Timeout, "timeout", 0, "Global timeout for all tests (e.g., 10m)")
	cCmd.Flags().StringArrayVar(&opts.Filter, "filter", nil, "Filter tests by name glob pattern (can be repeated)")
	cCmd.Flags().StringArrayVar(&opts.Tag, "tag", nil, "Filter tests by tag (can be repeated)")
	cCmd.Flags().StringArrayVar(&opts.Solution, "solution", nil, "Filter by solution name glob pattern (can be repeated)")
	cCmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Validate tests without executing commands")
	cCmd.Flags().BoolVar(&opts.FailFast, "fail-fast", false, "Stop remaining tests on first failure")
	cCmd.Flags().BoolVar(&opts.KeepSandbox, "keep-sandbox", false, "Keep sandbox directories after test execution")
	cCmd.Flags().BoolVar(&opts.NoProgress, "no-progress", false, "Disable live progress output during test execution")
	cCmd.Flags().BoolVar(&opts.Watch, "watch", false, "Watch solution files for changes and re-run affected tests")
}

// runFunctional implements the test functional command logic.
func runFunctional(ctx context.Context, opts *FunctionalOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		// Fallback: create writer if not in context (e.g., direct invocation)
		w = writer.New(opts.IOStreams, opts.CliParams)
	}

	if opts.positionalPathErr != nil {
		w.Errorf("%s", opts.positionalPathErr)
		return exitcode.WithCode(opts.positionalPathErr, exitcode.InvalidInput)
	}

	if flags.ShouldUseKvx(&opts.KvxOutputFlags) {
		preflightOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags, kvx.WithIOStreams(opts.IOStreams))
		if err := flags.ValidateMutatingOutputOptions(preflightOpts); err != nil {
			if w != nil {
				w.Errorf("%s", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	// Priority: --tests-path > -f/positional arg > auto-discover. A URL,
	// registry, or catalog reference is fetched to a temp directory.
	emitNotice := !kvx.IsQuietFormat(kvx.OutputFormat(opts.Output))
	local, err := localSolutionWithNotice(ctx, w, opts.selector, opts.TestsPath, opts.File, testsPathHint, emitNotice)
	if err != nil {
		return err
	}
	defer func() { _ = local.Close() }()
	testsPath := local.Path

	// Snapshot updates and watching act on the solution's directory, which
	// for a fetched solution is a temporary copy removed on exit.
	if local.Fetched() && (opts.UpdateSnapshots || opts.Watch) {
		err := fmt.Errorf("--update-snapshots and --watch require a local solution; %q was fetched", opts.File)
		w.Errorf("%s", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Watch mode — delegate to the watcher loop.
	if opts.Watch {
		return runWatchMode(ctx, opts, w, testsPath)
	}

	solutions, err := soltesting.DiscoverSolutions(testsPath)
	if err != nil {
		if w != nil {
			w.Errorf("discovery failed: %s", err)
		}
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	if len(solutions) == 0 {
		if flags.ShouldUseKvx(&opts.KvxOutputFlags) {
			noColor := opts.CliParams != nil && opts.CliParams.NoColor
			outputOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
				kvx.WithIOStreams(opts.IOStreams),
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(noColor),
			)
			if err := soltesting.ReportResults([]soltesting.TestResult{}, outputOpts, opts.Verbose, 0, nil); err != nil {
				if w != nil {
					w.Errorf("reporting failed: %s", err)
				}
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
			return nil
		}
		if w != nil {
			w.Info("No solutions with tests found.")
		}
		return nil
	}

	// Build runner
	concurrency := opts.Concurrency
	if opts.Sequential {
		concurrency = 1
	}

	skipBuiltins := soltesting.SkipBuiltinsValue{}
	if opts.SkipBuiltins {
		skipBuiltins.All = true
	}

	// Apply skip builtins to each solution's test config
	if opts.SkipBuiltins {
		for i := range solutions {
			if solutions[i].Config == nil {
				solutions[i].Config = &soltesting.TestConfig{}
			}
			solutions[i].Config.SkipBuiltins = skipBuiltins
		}
	}

	// Resolve the binary path for subprocess execution.
	// Each test runs as a child process for true parallelism and env isolation.
	binaryPath, err := os.Executable()
	if err != nil {
		if w != nil {
			w.Errorf("failed to resolve executable path: %s", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	runner := &soltesting.Runner{
		BinaryPath:      binaryPath,
		BinaryName:      settings.BinaryNameFromContext(ctx),
		CommandPrefix:   settings.CommandPrefixFromContext(ctx),
		Concurrency:     concurrency,
		FailFast:        opts.FailFast,
		UpdateSnapshots: opts.UpdateSnapshots,
		Verbose:         opts.Verbose,
		KeepSandbox:     opts.KeepSandbox,
		TestTimeout:     opts.TestTimeout,
		GlobalTimeout:   opts.Timeout,
		DryRun:          opts.DryRun,
		IOStreams:       opts.IOStreams,
		Filter: soltesting.FilterOptions{
			NamePatterns:     opts.Filter,
			Tags:             opts.Tag,
			SolutionPatterns: opts.Solution,
		},
	}

	// Set up progress reporting unless explicitly disabled, output format is
	// non-visual (json/yaml/quiet), or post-run CEL filtering (-w / -e) is
	// active (per-test progress would emit unfiltered results before filtering).
	if shouldShowTestProgress(opts) {
		if kvx.IsTerminal(opts.IOStreams.ErrOut) {
			runner.Progress = NewLiveTestProgress(opts.IOStreams.ErrOut, opts.CliParams != nil && opts.CliParams.NoColor)
		} else {
			runner.Progress = NewLineTestProgress(w)
		}
	}

	// Execute tests
	start := time.Now()
	results, err := runner.Run(ctx, solutions)
	elapsed := time.Since(start)

	// Wait for progress output to flush before writing the report
	if runner.Progress != nil {
		runner.Progress.Wait()
	}

	if err != nil {
		if w != nil {
			w.Errorf("test execution failed: %s", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	// Report results
	outputOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
		kvx.WithIOStreams(opts.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(opts.CliParams.NoColor),
	)

	// When stdout is not a terminal (e.g. redirected to a file), include
	// per-test rows in the report even if progress was shown on stderr.
	reportProgress := runner.Progress
	if !kvx.IsTerminal(opts.IOStreams.Out) {
		reportProgress = nil
	}

	if err := soltesting.ReportResults(results, outputOpts, opts.Verbose, elapsed, reportProgress); err != nil {
		if w != nil {
			w.Errorf("reporting failed: %s", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	// Write JUnit report if requested
	if opts.ReportFile != "" {
		if err := soltesting.WriteJUnitReport(results, opts.ReportFile); err != nil {
			if w != nil {
				w.Errorf("JUnit report failed: %s", err)
			}
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
	}

	// Determine exit code from results
	summary := soltesting.Summarize(results)
	if summary.Failed > 0 || summary.Errors > 0 {
		return exitcode.WithCode(
			fmt.Errorf("%d failed, %d errors", summary.Failed, summary.Errors),
			exitcode.TestFailed,
		)
	}

	return nil
}

// runWatchMode starts the file watcher and re-runs tests on changes.
// It blocks until Ctrl-C (SIGINT/SIGTERM) is received.
func runWatchMode(ctx context.Context, opts *FunctionalOptions, w *writer.Writer, testsPath string) error {
	// Set up signal handling for clean shutdown (also covers direct callers
	// that do not invoke scafctl.Execute), unregistering on the first signal.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			signal.Stop(sigCh)
			cancel()
		case <-ctx.Done():
			signal.Stop(sigCh)
		}
	}()

	concurrency := opts.Concurrency
	if opts.Sequential {
		concurrency = 1
	}

	skipBuiltins := soltesting.SkipBuiltinsValue{}
	if opts.SkipBuiltins {
		skipBuiltins.All = true
	}

	binaryPath, err := os.Executable()
	if err != nil {
		if w != nil {
			w.Errorf("failed to resolve executable path: %s", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	runner := &soltesting.Runner{
		BinaryPath:      binaryPath,
		BinaryName:      settings.BinaryNameFromContext(ctx),
		CommandPrefix:   settings.CommandPrefixFromContext(ctx),
		Concurrency:     concurrency,
		FailFast:        opts.FailFast,
		UpdateSnapshots: opts.UpdateSnapshots,
		Verbose:         opts.Verbose,
		KeepSandbox:     opts.KeepSandbox,
		TestTimeout:     opts.TestTimeout,
		GlobalTimeout:   opts.Timeout,
		DryRun:          opts.DryRun,
		IOStreams:       opts.IOStreams,
		Filter: soltesting.FilterOptions{
			NamePatterns:     opts.Filter,
			Tags:             opts.Tag,
			SolutionPatterns: opts.Solution,
		},
	}

	// Unused in watch mode — skip builtins are applied per-run via
	// the solution's Config, which DiscoverSolutions populates.
	_ = skipBuiltins

	isTTY := kvx.IsTerminal(opts.IOStreams.ErrOut)

	watcher := &soltesting.Watcher{
		Runner:    runner,
		TestsPath: testsPath,
		Options: soltesting.WatchOptions{
			OnRunStart: func(triggerFile string) {
				// Set up a fresh progress renderer for each watch run.
				if runner.Progress != nil {
					runner.Progress.Wait()
				}
				runner.Progress = nil
				if shouldShowTestProgress(opts) {
					if isTTY {
						runner.Progress = NewLiveTestProgress(opts.IOStreams.ErrOut, opts.CliParams != nil && opts.CliParams.NoColor)
					} else {
						runner.Progress = NewLineTestProgress(w)
					}
				}

				if w != nil {
					if isTTY {
						// ANSI clear screen + cursor home for clean re-display.
						w.Plain("\033[2J\033[H")
					}
					w.Infof("[watch] %s — running tests...", triggerFile)
				}
			},
			OnRunComplete: func(results []soltesting.TestResult, elapsed time.Duration, runErr error) {
				if runErr != nil {
					if w != nil {
						w.Errorf("[watch] run error: %s", runErr)
					}
					return
				}

				if len(results) == 0 {
					if w != nil {
						w.Info("[watch] no tests found")
					}
					return
				}

				// Report results.
				outputOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
					kvx.WithIOStreams(opts.IOStreams),
					kvx.WithOutputContext(ctx),
					kvx.WithOutputNoColor(opts.CliParams.NoColor),
				)

				// When stdout is not a terminal, include per-test rows
				// in the report even if progress was shown on stderr.
				watchReportProgress := runner.Progress
				if !kvx.IsTerminal(opts.IOStreams.Out) {
					watchReportProgress = nil
				}

				if reportErr := soltesting.ReportResults(results, outputOpts, opts.Verbose, elapsed, watchReportProgress); reportErr != nil {
					if w != nil {
						w.Errorf("[watch] reporting failed: %s", reportErr)
					}
				}

				summary := soltesting.Summarize(results)
				if w != nil {
					w.Infof("[watch] waiting for file changes... (Ctrl-C to exit)")
					_ = summary // summary already printed by ReportResults
				}
			},
		},
	}

	if w != nil {
		w.Infof("[watch] watching %s for changes...", testsPath)
	}

	err = watcher.Watch(ctx)
	if err != nil && ctx.Err() != nil {
		// Context cancelled via signal — this is a clean exit.
		if w != nil {
			w.Plainln("")
			w.Info("[watch] stopped")
		}
		return nil
	}
	return err
}

// shouldShowTestProgress reports whether live per-test progress output should
// be enabled for opts. Progress is suppressed when disabled, during dry-run,
// for structured/quiet formats, and whenever post-run CEL filtering (-w or -e)
// is active so unfiltered test lines never leak to stdout or stderr.
func shouldShowTestProgress(opts *FunctionalOptions) bool {
	if opts == nil || opts.NoProgress || opts.DryRun || opts.Interactive || opts.Where != "" || opts.Expression != "" {
		return false
	}
	format, _ := kvx.ParseOutputFormat(opts.Output)
	return format == kvx.OutputFormatAuto || format == kvx.OutputFormatTable || format == kvx.OutputFormatList || format == ""
}
