// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package soltesting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/shellexec"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting/mockexec"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting/mockserver"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

// CommandBuilder is a function that creates a cobra.Command for in-process execution.
// It receives IOStreams and an exit function and returns a configured root command.
// This indirection avoids an import cycle between soltesting and cmd/scafctl.
type CommandBuilder func(ioStreams *terminal.IOStreams, exitFunc func(code int)) *cobra.Command

// Runner is the main test execution engine for functional tests.
type Runner struct {
	// BinaryPath is the absolute path to the scafctl binary for subprocess
	// execution. Each test's CLI command runs as an isolated child process,
	// giving true parallelism and process-level env/state isolation.
	// When empty, falls back to NewCommand (in-process, for unit tests only).
	BinaryPath string
	// Concurrency is the number of tests to run in parallel. 0 or 1 = sequential.
	Concurrency int
	// FailFast stops remaining tests for a solution on first failure.
	FailFast bool
	// UpdateSnapshots writes actual output to golden files instead of comparing.
	UpdateSnapshots bool
	// Verbose enables extra output (assertion counts, etc.).
	Verbose bool
	// KeepSandbox prevents cleanup of sandbox directories after tests.
	KeepSandbox bool
	// TestTimeout is the default timeout per test.
	TestTimeout time.Duration
	// GlobalTimeout is the overall timeout for all tests.
	GlobalTimeout time.Duration
	// DryRun validates tests without executing commands.
	DryRun bool
	// IOStreams provides input/output streams.
	//
	// TODO: unused (pre-existing); Runner never reads it -- each test captures
	// its output in its own buffer. Remove it and its callers' assignments.
	IOStreams *terminal.IOStreams
	// Filter contains filter options to apply.
	Filter FilterOptions
	// NewCommand builds a root cobra.Command for in-process execution.
	// Used only as a fallback when BinaryPath is empty (unit tests).
	// Production code should always set BinaryPath instead.
	NewCommand CommandBuilder
	// BinaryName is the application name used for deriving env var prefixes
	// (e.g., mocked-resolver env var). When empty, falls back to paths.AppName().
	// Must match the name used by settings.BinaryNameFromContext inside the
	// target binary so writer and reader agree on env var names.
	BinaryName string
	// CommandPrefix holds optional subcommand mount segments (e.g. ["platform"]
	// for "acme platform") prepended to subprocess CLI invocations when embedded.
	CommandPrefix []string
	// Progress receives notifications as tests execute.
	// When nil, no progress output is emitted.
	Progress TestProgressCallback
}

// emitTestStart notifies the progress callback that a test is starting.
func (r *Runner) emitTestStart(solution, test string) {
	if r.Progress != nil {
		r.Progress.OnTestStart(solution, test)
	}
}

// appName returns the application name for env var derivation.
// Prefers BinaryName if set, otherwise falls back to paths.AppName().
func (r *Runner) appName() string {
	if r.BinaryName != "" {
		return r.BinaryName
	}
	return paths.AppName()
}

// withAppNameContext ensures ctx carries the runner's application name via
// paths.WithAppName when settings.Run is not already attached, so downstream
// helpers (such as shellexec) resolve embedder-prefixed environment variables.
func (r *Runner) withAppNameContext(ctx context.Context) context.Context {
	if _, ok := settings.FromContext(ctx); !ok {
		return paths.WithAppName(ctx, r.appName())
	}
	return ctx
}

// emitTestComplete notifies the progress callback that a test has finished.
func (r *Runner) emitTestComplete(result TestResult) {
	if r.Progress != nil {
		r.Progress.OnTestComplete(result)
	}
}

// preparedSolution holds a solution that has been pre-processed and is ready for execution.
type preparedSolution struct {
	st        *SolutionTests
	testNames []string
}

// Run orchestrates functional test execution across all solutions.
// It returns the results and a non-nil error only for infrastructure failures
// (not test failures — those are reflected in the results).
func (r *Runner) Run(ctx context.Context, solutions []SolutionTests) ([]TestResult, error) {
	ctx = r.withAppNameContext(ctx)
	if r.GlobalTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.GlobalTimeout)
		defer cancel()
	}

	var allResults []TestResult
	var prepared []preparedSolution

	// Phase 1: Pre-process all solutions (fast, sequential).
	// Generates builtins, resolves extends, validates, and filters.
	for i := range solutions {
		st := &solutions[i]

		// Generate builtins
		builtins := BuiltinTests(st.Config)
		for _, b := range builtins {
			// Auto-populate builtin test files from detected dependencies
			// so directory provider paths are available in the sandbox.
			if len(b.Files) == 0 && len(st.DetectedFiles) > 0 {
				b.Files = append(b.Files, st.DetectedFiles...)
			}
			st.Cases[b.Name] = b
		}

		// Resolve extends
		if err := ResolveExtends(st.Cases); err != nil {
			// All tests in this solution get error status
			for name := range st.Cases {
				result := TestResult{
					Solution: st.SolutionName,
					Test:     name,
					Status:   StatusError,
					Message:  fmt.Sprintf("extends resolution failed: %s", err),
				}
				r.emitTestComplete(result)
				allResults = append(allResults, result)
			}
			continue
		}

		// Validate all tests (skip builtins — they are generated internally)
		for name, tc := range st.Cases {
			if IsBuiltin(name) {
				continue
			}
			if err := tc.Validate(); err != nil {
				result := TestResult{
					Solution: st.SolutionName,
					Test:     name,
					Status:   StatusError,
					Message:  fmt.Sprintf("validation failed: %s", err),
				}
				r.emitTestComplete(result)
				allResults = append(allResults, result)
				delete(st.Cases, name)
			}
		}

		// Filter tests
		filtered := FilterTests([]SolutionTests{*st}, r.Filter)
		if len(filtered) == 0 {
			continue
		}
		*st = filtered[0]

		// Sort tests: builtins first, then alphabetical
		testNames := SortedTestNames(*st)

		if r.DryRun {
			for _, name := range testNames {
				tc := st.Cases[name]
				if tc.IsTemplate() {
					continue
				}
				result := TestResult{
					Solution: st.SolutionName,
					Test:     name,
					Status:   StatusSkip,
					Message:  "dry run",
				}
				r.emitTestComplete(result)
				allResults = append(allResults, result)
			}
			continue
		}

		prepared = append(prepared, preparedSolution{st: st, testNames: testNames})
	}

	if len(prepared) == 0 {
		return allResults, nil
	}

	// Phase 2: Execute all solutions concurrently.
	// Solutions run in parallel; individual test execution is bounded by
	// a shared semaphore so the total subprocess count never exceeds Concurrency.
	concurrency := r.Concurrency
	if concurrency <= 1 {
		// Sequential: run solutions one at a time (no cross-solution parallelism).
		for _, ps := range prepared {
			results, err := r.runSolution(ctx, ps.st, ps.testNames, nil)
			if err != nil {
				return allResults, fmt.Errorf("running solution %q: %w", ps.st.SolutionName, err)
			}
			allResults = append(allResults, results...)
		}
		return allResults, nil
	}

	// Create a shared semaphore for cross-solution test parallelism.
	sem := make(chan struct{}, concurrency)

	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error

	for _, ps := range prepared {
		wg.Add(1)
		go func(ps preparedSolution) {
			defer wg.Done()

			results, err := r.runSolution(ctx, ps.st, ps.testNames, sem)

			mu.Lock()
			allResults = append(allResults, results...)
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("running solution %q: %w", ps.st.SolutionName, err)
			}
			mu.Unlock()
		}(ps)
	}

	wg.Wait()

	return allResults, firstErr
}

// runSolution executes all tests for a single solution.
// When sem is non-nil, it is used as a shared semaphore for cross-solution
// test parallelism. When nil, a local semaphore is created from r.Concurrency.
func (r *Runner) runSolution(ctx context.Context, st *SolutionTests, testNames []string, sem chan struct{}) ([]TestResult, error) {
	solutionDir := filepath.Dir(st.FilePath)

	failAll := func(prefix string, err error) []TestResult {
		results := make([]TestResult, 0, len(testNames))
		for _, name := range testNames {
			result := TestResult{
				Solution: st.SolutionName,
				Test:     name,
				Status:   StatusError,
				Message:  fmt.Sprintf("%s: %s", prefix, err),
			}
			r.emitTestComplete(result)
			results = append(results, result)
		}
		return results
	}

	if err := config.CheckProviderConfigLoad(ctx, config.FromContext(ctx)); err != nil {
		return failAll("provider blocked by policy", err), nil
	}
	if st.Config != nil && len(st.Config.Cleanup) > 0 {
		if _, err := r.validateShellHooksPolicy(ctx); err != nil {
			return failAll("suite cleanup failed", err), nil
		}
	}

	// Run suite-level setup if configured
	if st.Config != nil && len(st.Config.Setup) > 0 {
		if err := r.runInitSteps(ctx, st.Config.Setup, solutionDir, nil); err != nil {
			return failAll("suite setup failed", err), nil
		}
	}

	// Ensure suite-level cleanup runs after all tests
	defer func() {
		if st.Config != nil && len(st.Config.Cleanup) > 0 {
			_ = r.runInitSteps(context.WithoutCancel(ctx), st.Config.Cleanup, solutionDir, nil)
		}
	}()

	// Start background services (e.g., mock HTTP servers, exec mocks)
	var serviceEnv map[string]string
	var execMocks []*mockexec.MockExec
	if st.Config != nil && len(st.Config.Services) > 0 {
		var servers []*mockserver.Server
		serviceEnv = make(map[string]string)

		// Ensure servers are stopped after all tests
		defer func() {
			for _, srv := range servers {
				_ = srv.Stop()
			}
		}()

		for _, svc := range st.Config.Services {
			switch svc.Type {
			case "http":
				srv := mockserver.New(svc.Routes)
				if err := srv.Start(); err != nil {
					results := make([]TestResult, 0, len(testNames))
					for _, name := range testNames {
						result := TestResult{
							Solution: st.SolutionName,
							Test:     name,
							Status:   StatusError,
							Message:  fmt.Sprintf("service %q start failed: %s", svc.Name, err),
						}
						r.emitTestComplete(result)
						results = append(results, result)
					}
					return results, nil
				}
				servers = append(servers, srv)

				if svc.PortEnv != "" {
					serviceEnv[svc.PortEnv] = fmt.Sprintf("%d", srv.Port())
				}
				if svc.BaseURLEnv != "" {
					serviceEnv[svc.BaseURLEnv] = srv.BaseURL()
				}

			case "exec":
				me, err := mockexec.New(svc.ExecRules, mockexec.WithPassthrough(svc.Passthrough))
				if err != nil {
					results := make([]TestResult, 0, len(testNames))
					for _, name := range testNames {
						result := TestResult{
							Solution: st.SolutionName,
							Test:     name,
							Status:   StatusError,
							Message:  fmt.Sprintf("exec service %q init failed: %s", svc.Name, err),
						}
						r.emitTestComplete(result)
						results = append(results, result)
					}
					return results, nil
				}
				execMocks = append(execMocks, me)

			default:
				results := make([]TestResult, 0, len(testNames))
				for _, name := range testNames {
					result := TestResult{
						Solution: st.SolutionName,
						Test:     name,
						Status:   StatusError,
						Message:  fmt.Sprintf("unsupported service type: %s", svc.Type),
					}
					r.emitTestComplete(result)
					results = append(results, result)
				}
				return results, nil
			}
		}

		// Inject service env vars into testConfig.Env so buildEnvMap picks them up automatically.
		if st.Config.Env == nil {
			st.Config.Env = make(map[string]string)
		}
		for k, v := range serviceEnv {
			st.Config.Env[k] = v
		}

		// Inject exec mock into context so the exec provider uses mock responses.
		// This works for in-process test execution. For subprocess execution, exec
		// mocks are not yet supported — unmatched commands run normally.
		if len(execMocks) > 0 {
			// Compose all exec mocks into a single RunFunc: try each in order.
			composed := composeExecMocks(execMocks)
			ctx = shellexec.WithRunFunc(ctx, composed)
		}
	}

	concurrency := r.Concurrency
	if concurrency <= 1 {
		concurrency = 1
	}

	// Use shared semaphore if provided (cross-solution parallelism),
	// otherwise create a local one for intra-solution parallelism only.
	if sem == nil && concurrency > 1 {
		sem = make(chan struct{}, concurrency)
	}

	results := make([]TestResult, 0, len(testNames))
	var mu sync.Mutex
	var failFastTriggered bool

	if concurrency == 1 {
		// Sequential execution
		for _, name := range testNames {
			if err := ctx.Err(); err != nil {
				result := TestResult{
					Solution: st.SolutionName,
					Test:     name,
					Status:   StatusError,
					Message:  "context cancelled",
				}
				r.emitTestComplete(result)
				results = append(results, result)
				continue
			}

			if failFastTriggered {
				result := TestResult{
					Solution: st.SolutionName,
					Test:     name,
					Status:   StatusSkip,
					Message:  "skipped due to --fail-fast",
				}
				r.emitTestComplete(result)
				results = append(results, result)
				continue
			}

			r.emitTestStart(st.SolutionName, name)
			result := r.runTestWithRetries(ctx, st, name, solutionDir)
			r.emitTestComplete(result)
			results = append(results, result)

			if r.FailFast && (result.Status == StatusFail || result.Status == StatusError) {
				failFastTriggered = true
			}
		}
	} else {
		// Concurrent execution with semaphore
		var wg sync.WaitGroup

		for _, name := range testNames {
			if err := ctx.Err(); err != nil {
				result := TestResult{
					Solution: st.SolutionName,
					Test:     name,
					Status:   StatusError,
					Message:  "context cancelled",
				}
				r.emitTestComplete(result)
				mu.Lock()
				results = append(results, result)
				mu.Unlock()
				continue
			}

			mu.Lock()
			skip := failFastTriggered
			mu.Unlock()
			if skip {
				result := TestResult{
					Solution: st.SolutionName,
					Test:     name,
					Status:   StatusSkip,
					Message:  "skipped due to --fail-fast",
				}
				r.emitTestComplete(result)
				mu.Lock()
				results = append(results, result)
				mu.Unlock()
				continue
			}

			wg.Add(1)
			sem <- struct{}{}
			go func(testName string) {
				defer wg.Done()
				defer func() { <-sem }()

				r.emitTestStart(st.SolutionName, testName)
				result := r.runTestWithRetries(ctx, st, testName, solutionDir)
				r.emitTestComplete(result)

				mu.Lock()
				results = append(results, result)
				if r.FailFast && (result.Status == StatusFail || result.Status == StatusError) {
					failFastTriggered = true
				}
				mu.Unlock()
			}(name)
		}

		wg.Wait()
	}

	return results, nil
}

// runTestWithRetries runs a test, retrying on failure up to tc.Retries times.
func (r *Runner) runTestWithRetries(ctx context.Context, st *SolutionTests, name, solutionDir string) TestResult {
	tc := st.Cases[name]
	if tc == nil {
		return TestResult{
			Solution: st.SolutionName,
			Test:     name,
			Status:   StatusError,
			Message:  "test case not found",
		}
	}

	maxAttempts := 1
	if tc.Retries > 0 {
		maxAttempts = tc.Retries + 1
	}

	var lastResult TestResult
	for attempt := range maxAttempts {
		result := r.executeTest(ctx, tc, st, solutionDir)
		result.RetryAttempt = attempt

		if result.Status == StatusPass || result.Status == StatusSkip {
			return result
		}

		lastResult = result
	}

	return lastResult
}

// executeTest runs a single test case in an isolated sandbox.
func (r *Runner) executeTest(ctx context.Context, tc *TestCase, st *SolutionTests, solutionDir string) TestResult {
	start := time.Now()

	result := TestResult{
		Solution: st.SolutionName,
		Test:     tc.Name,
	}

	// Check skip conditions
	if tc.Skip.ShouldSkip() {
		result.Status = StatusSkip
		result.Message = tc.SkipReason
		if result.Message == "" {
			result.Message = "test is skipped"
		}
		result.Duration = time.Since(start)
		return result
	}

	if tc.Skip.HasExpression() {
		skipped, err := r.evaluateSkipExpression(ctx, string(tc.Skip.Expression))
		if err != nil {
			result.Status = StatusError
			result.Message = fmt.Sprintf("skip expression error: %s", err)
			result.Duration = time.Since(start)
			return result
		}
		if skipped {
			result.Status = StatusSkip
			result.Message = tc.SkipReason
			if result.Message == "" {
				result.Message = fmt.Sprintf("skip expression: %s", tc.Skip.Expression)
			}
			result.Duration = time.Since(start)
			return result
		}
	}

	// Handle builtin:parse specially — no command execution needed
	if tc.Name == BuiltinName(BuiltinParse) {
		result.Status = StatusPass
		result.Duration = time.Since(start)
		return result
	}

	// Need at least a command to execute
	if len(tc.Command) == 0 {
		result.Status = StatusError
		result.Message = "no command specified"
		result.Duration = time.Since(start)
		return result
	}

	// Create sandbox
	// Merge config-level files with per-test files (per-test entries appended last).
	sandboxFiles := mergeFileEntries(st.Config, tc.Files)

	// Resolve bundle include patterns to actual file paths.
	var bundleFiles []string
	if len(st.BundleIncludes) > 0 {
		resolved, resolveErr := resolveFileEntries(solutionDir, st.BundleIncludes)
		if resolveErr != nil {
			result.Status = StatusError
			result.Message = fmt.Sprintf("resolving bundle files: %s", resolveErr)
			result.Duration = time.Since(start)
			return result
		}
		bundleFiles = resolved
	}

	sandbox, err := r.createSandbox(st, tc, bundleFiles, sandboxFiles)
	if err != nil {
		result.Status = StatusError
		result.Message = fmt.Sprintf("sandbox creation failed: %s", err)
		result.Duration = time.Since(start)
		return result
	}
	if !r.KeepSandbox {
		defer sandbox.Cleanup()
	} else {
		result.SandboxPath = sandbox.Path()
	}

	// Start per-test services (stopped after the test completes).
	var extraEnv map[string]string
	if len(tc.Services) > 0 {
		svcEnv, stopFn, svcErr := r.startPerTestServices(tc.Services)
		if svcErr != nil {
			result.Status = StatusError
			result.Message = svcErr.Error()
			result.Duration = time.Since(start)
			return result
		}
		defer stopFn()

		// Inject service env vars into extraEnv so buildEnvMap picks them up
		// without mutating the shared TestCase (safe for retries and concurrency).
		extraEnv = svcEnv
	}

	if len(tc.Cleanup) > 0 {
		if _, err := r.validateShellHooksPolicy(ctx); err != nil {
			result.Status = StatusError
			result.Message = fmt.Sprintf("cleanup step failed: %s", err)
			result.Duration = time.Since(start)
			return result
		}
	}

	// Run test init steps
	if len(tc.Init) > 0 {
		envMap := r.buildEnvMap(tc, st.Config, sandbox.Path(), extraEnv)
		if err := r.runInitSteps(ctx, tc.Init, sandbox.Path(), envMap); err != nil {
			result.Status = StatusError
			result.Message = fmt.Sprintf("init step failed: %s", err)
			result.Duration = time.Since(start)
			return result
		}
	}

	// Take pre-snapshot for file diff tracking
	if err := sandbox.PreSnapshot(); err != nil {
		result.Status = StatusError
		result.Message = fmt.Sprintf("pre-snapshot failed: %s", err)
		result.Duration = time.Since(start)
		return result
	}

	// Build and execute the scafctl command in-process
	cmdOutput, err := r.executeCommand(ctx, tc, st, sandbox, extraEnv)
	if err != nil {
		result.Status = StatusError
		result.Message = fmt.Sprintf("command execution failed: %s", err)
		result.Duration = time.Since(start)
		return result
	}

	// Collect file diffs
	fileDiffs, err := sandbox.PostSnapshot()
	if err != nil {
		result.Status = StatusError
		result.Message = fmt.Sprintf("post-snapshot failed: %s", err)
		result.Duration = time.Since(start)
		return result
	}
	cmdOutput.Files = fileDiffs

	// Check exit code
	if !r.checkExitCode(tc, cmdOutput) {
		result.Status = StatusFail
		switch {
		case tc.ExpectFailure:
			result.Message = fmt.Sprintf("expected non-zero exit code, got %d", cmdOutput.ExitCode)
		case tc.ExitCode != nil:
			result.Message = fmt.Sprintf("expected exit code %d, got %d", *tc.ExitCode, cmdOutput.ExitCode)
		default:
			result.Message = fmt.Sprintf("command failed with exit code %d", cmdOutput.ExitCode)
		}
		attachCommandOutput(&result, cmdOutput)
		result.Duration = time.Since(start)
		return result
	}

	// Snapshot comparison
	if tc.Snapshot != "" {
		snapshotPath := filepath.Join(solutionDir, tc.Snapshot)
		useFiles := tc.SnapshotSource == SnapshotSourceFiles
		declared := len(tc.Masks) > 0
		if r.UpdateSnapshots {
			var (
				counts map[string]int
				uErr   error
			)
			if useFiles {
				counts, uErr = UpdateFileSnapshot(cmdOutput.Files, snapshotPath, sandbox.Path(), tc.Masks)
			} else {
				counts, uErr = UpdateSnapshot(cmdOutput.Stdout, snapshotPath, sandbox.Path(), tc.Masks)
			}
			if uErr != nil {
				result.Status = StatusError
				result.Message = fmt.Sprintf("snapshot update failed: %s", uErr)
				result.Duration = time.Since(start)
				return result
			}
			applyMaskReport(&result, counts, declared)
		} else {
			var (
				match  bool
				diff   string
				counts map[string]int
				cErr   error
			)
			if useFiles {
				match, diff, counts, cErr = CompareFileSnapshot(cmdOutput.Files, snapshotPath, sandbox.Path(), tc.Masks)
			} else {
				match, diff, counts, cErr = CompareSnapshot(cmdOutput.Stdout, snapshotPath, sandbox.Path(), tc.Masks)
			}
			if cErr != nil {
				result.Status = StatusError
				result.Message = fmt.Sprintf("snapshot comparison failed: %s", cErr)
				result.Duration = time.Since(start)
				return result
			}
			if !match {
				result.Status = StatusFail
				result.Message = fmt.Sprintf("snapshot mismatch:\n%s", diff)
				attachCommandOutput(&result, cmdOutput)
				result.Duration = time.Since(start)
				return result
			}
			applyMaskReport(&result, counts, declared)
		}
	}

	// Evaluate assertions
	if len(tc.Assertions) > 0 {
		assertResults := EvaluateAssertions(ctx, tc.Assertions, cmdOutput)
		result.Assertions = assertResults

		for _, ar := range assertResults {
			if !ar.Passed {
				result.Status = StatusFail
				result.Message = "one or more assertions failed"
				attachCommandOutput(&result, cmdOutput)
				result.Duration = time.Since(start)
				return result
			}
		}
	}

	// Run test cleanup steps
	if len(tc.Cleanup) > 0 {
		envMap := r.buildEnvMap(tc, st.Config, sandbox.Path(), extraEnv)
		if cleanupErr := r.runInitSteps(ctx, tc.Cleanup, sandbox.Path(), envMap); cleanupErr != nil && errors.Is(cleanupErr, config.ErrBuiltinProviderBlocked) {
			result.Status = StatusError
			result.Message = fmt.Sprintf("cleanup step failed: %s", cleanupErr)
			result.Duration = time.Since(start)
			return result
		}
	}

	result.Status = StatusPass
	result.Duration = time.Since(start)
	return result
}

// createSandbox creates a test sandbox, choosing between flat and nested layout.
// When tc.BaseDir is set, files are nested under that subdirectory so that
// repo-root-relative paths in resolvers resolve correctly.
func (r *Runner) createSandbox(st *SolutionTests, tc *TestCase, bundleFiles, sandboxFiles []string) (*Sandbox, error) {
	if tc.BaseDir != "" {
		return NewSandboxWithBaseDir(st.FilePath, tc.BaseDir, bundleFiles, sandboxFiles)
	}
	return NewSandbox(st.FilePath, bundleFiles, sandboxFiles)
}

// executeCommand builds and runs a scafctl CLI command in-process.
func (r *Runner) executeCommand(ctx context.Context, tc *TestCase, st *SolutionTests, sandbox *Sandbox, extraEnv map[string]string) (*CommandOutput, error) {
	if r.BinaryPath != "" {
		return r.executeCommandSubprocess(ctx, tc, st, sandbox, extraEnv)
	}
	return r.executeCommandInProcess(ctx, tc, st, sandbox, extraEnv)
}

// executeCommandSubprocess runs a scafctl CLI command as an isolated child process.
// Each invocation gets its own process environment, so concurrent tests cannot
// interfere with each other's env vars or global state.
func (r *Runner) executeCommandSubprocess(ctx context.Context, tc *TestCase, st *SolutionTests, sandbox *Sandbox, extraEnv map[string]string) (*CommandOutput, error) {
	timeout := r.TestTimeout
	if tc.Timeout != nil {
		timeout = tc.Timeout.Duration
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	// Build command args (prepending any subcommand mount prefix for subprocess runs)
	var args []string
	args = append(args, r.CommandPrefix...)
	args = append(args, tc.Command...)
	args = append(args, tc.Args...)
	args = append(args, inputsToArgs(tc.Inputs)...)

	// Auto-inject -f <sandbox-solution-path> unless injectFile is false
	if tc.GetInjectFile() {
		args = append(args, "-f", sandbox.SolutionPath())
	}

	// Disable color in subprocess output
	args = append(args, "--no-color")

	// Build the subprocess
	cmd := exec.CommandContext(ctx, r.BinaryPath, args...) //nolint:gosec // binary path is set by the test runner
	cmd.Dir = sandbox.Path()

	// Capture stdout/stderr
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := config.CheckProviderConfigLoad(ctx, config.FromContext(ctx)); err != nil {
		return nil, fmt.Errorf("provider blocked by policy: %w", err)
	}

	// Build isolated environment: inherit parent env + overlay test env vars.
	// Each subprocess gets its own copy, so no races.
	envMap := r.buildEnvMap(tc, st.Config, sandbox.Path(), extraEnv)
	envPrefix := settings.SafeEnvPrefix(r.appName())
	ctx = r.withAppNameContext(ctx)
	lockedPolicyEnvKey, lockedProviderEnv, lockErr := r.buildLockedProviderEnv(ctx)
	if lockErr != nil {
		return nil, lockErr
	}
	deleteFoldEnvKey(envMap, lockedPolicyEnvKey)
	if lockedProviderEnv != nil {
		if flagErr := rejectRestrictedPolicyFlags(args); flagErr != nil {
			return nil, flagErr
		}
		// Prevent untrusted solution test cases from clearing or overriding active
		// host provider restrictions via spec.testing.cases.<name>.env.
		for k := range envMap {
			if strings.HasPrefix(strings.ToUpper(k), envPrefix+"_PROVIDERS_") {
				delete(envMap, k)
			}
		}
	}
	baseEnv := os.Environ()
	cmd.Env = make([]string, 0, len(baseEnv))
	for _, entry := range baseEnv {
		key, _, _ := strings.Cut(entry, "=")
		upperKey := strings.ToUpper(key)
		if strings.EqualFold(key, lockedPolicyEnvKey) {
			continue
		}
		if lockedProviderEnv != nil && strings.HasPrefix(upperKey, envPrefix+"_PROVIDERS_") {
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	for k, v := range envMap {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%v", k, v))
	}
	for k, v := range lockedProviderEnv {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}

	// Mark subprocess execution as functional test replay so structured action
	// output applies the same sensitivity masking as test generation.
	replayEnvVar := envPrefix + settings.FunctionalTestEnvSuffix
	cmd.Env = append(cmd.Env, fmt.Sprintf("%s=1", replayEnvVar))

	// Write mocked resolvers to a temp JSON file and set the env var so the
	// child process picks them up via loadMockedResolvers().
	if len(tc.Mocks) > 0 {
		mocksFile, mocksErr := writeMocksFile(tc.Mocks)
		if mocksErr != nil {
			return nil, fmt.Errorf("writing mocks file: %w", mocksErr)
		}
		defer os.Remove(mocksFile)
		envVar := settings.SafeEnvPrefix(r.appName()) + "_MOCKED_RESOLVERS_FILE"
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", envVar, mocksFile))
	}

	// Execute
	cmdErr := cmd.Run()

	// Determine exit code
	exitCode := 0
	if cmdErr != nil {
		var exitErr *exec.ExitError
		if ok := errors.As(cmdErr, &exitErr); ok {
			exitCode = exitErr.ExitCode()
		} else {
			// Non-exit error (e.g., binary not found, signal)
			return nil, fmt.Errorf("subprocess execution failed: %w", cmdErr)
		}
	}

	cmdOutput := &CommandOutput{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: exitCode,
	}

	// Try to parse JSON from stdout
	var parsed map[string]any
	if err := json.Unmarshal([]byte(cmdOutput.Stdout), &parsed); err == nil {
		cmdOutput.Output = parsed
	}

	return cmdOutput, nil
}

// executeCommandInProcess runs a scafctl CLI command in the current process.
// This path is used only when BinaryPath is empty (unit tests with mock commands).
// It is NOT safe for concurrent execution because os.Setenv is process-global.
func (r *Runner) executeCommandInProcess(ctx context.Context, tc *TestCase, st *SolutionTests, sandbox *Sandbox, extraEnv map[string]string) (*CommandOutput, error) {
	timeout := r.TestTimeout
	if tc.Timeout != nil {
		timeout = tc.Timeout.Duration
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	if err := config.CheckProviderConfigLoad(ctx, config.FromContext(ctx)); err != nil {
		return nil, fmt.Errorf("provider blocked by policy: %w", err)
	}

	// Build command args (prepending any subcommand mount prefix for subprocess runs)
	var args []string
	args = append(args, r.CommandPrefix...)
	args = append(args, tc.Command...)
	args = append(args, tc.Args...)
	args = append(args, inputsToArgs(tc.Inputs)...)

	// Auto-inject -f <sandbox-solution-path> unless injectFile is false
	if tc.GetInjectFile() {
		args = append(args, "-f", sandbox.SolutionPath())
	}

	// Apply env vars (tc.Env, testConfig.Env, extraEnv) via os.Setenv.
	// This is process-global, so the in-process path is NOT safe for
	// concurrent execution. Subprocess execution should be used for that.
	envMap := r.buildEnvMap(tc, st.Config, sandbox.Path(), extraEnv)
	envPrefix := settings.SafeEnvPrefix(r.appName())
	ctx = r.withAppNameContext(ctx)
	lockedPolicyEnvKey := envPrefix + config.LockedProvidersPolicyEnvSuffix
	deleteFoldEnvKey(envMap, lockedPolicyEnvKey)
	if hostCfg := config.FromContext(ctx); hostCfg != nil && hostCfg.Providers.HasRestrictions() {
		if flagErr := rejectRestrictedPolicyFlags(args); flagErr != nil {
			return nil, flagErr
		}
		lockedJSON, encErr := config.EncodeLockedProvidersPolicy(hostCfg.Providers)
		if encErr != nil {
			return nil, fmt.Errorf("provider blocked by policy: %w", encErr)
		}
		for k := range envMap {
			if strings.HasPrefix(strings.ToUpper(k), envPrefix+"_PROVIDERS_") {
				delete(envMap, k)
			}
		}
		if envMap == nil {
			envMap = make(map[string]any, 1)
		}
		envMap[lockedPolicyEnvKey] = lockedJSON
	}
	restore := setEnvVars(envMap)
	defer restore()

	// Capture stdout/stderr
	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{
		In:           os.Stdin,
		Out:          &stdout,
		ErrOut:       &stderr,
		ColorEnabled: false,
	}

	// Capture exit code via ExitFunc
	var capturedExitCode int
	exitFunc := func(code int) {
		capturedExitCode = code
	}

	// Create root command with isolated IOStreams
	rootCmd := r.NewCommand(ioStreams, exitFunc)
	rootCmd.SetArgs(args)
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)

	// Write mocked resolvers to a temp JSON file and inject via context so the
	// in-process command picks them up via loadMockedResolvers(). Using context
	// instead of os.Setenv avoids process-global state and potential races.
	if len(tc.Mocks) > 0 {
		mocksFile, mocksErr := writeMocksFile(tc.Mocks)
		if mocksErr != nil {
			return nil, fmt.Errorf("writing mocks file: %w", mocksErr)
		}
		defer os.Remove(mocksFile)
		ctx = settings.WithMockedResolversFile(ctx, mocksFile)
	}

	// Suppress ::add-mask:: workflow command emission into in-memory test capture buffers
	// and mark in-process execution as functional test replay.
	ctx = redact.WithSuppressGitHubActionsMasks(ctx)
	ctx = settings.WithFunctionalTestReplay(ctx)

	// Execute command
	cmdErr := rootCmd.ExecuteContext(ctx)

	// Determine exit code
	exitCode := capturedExitCode
	if cmdErr != nil && exitCode == 0 {
		exitCode = 1
	}

	cmdOutput := &CommandOutput{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: exitCode,
	}

	// Try to parse JSON from stdout
	var parsed map[string]any
	if err := json.Unmarshal([]byte(cmdOutput.Stdout), &parsed); err == nil {
		cmdOutput.Output = parsed
	}

	return cmdOutput, nil
}

func deleteFoldEnvKey(envMap map[string]any, target string) {
	for k := range envMap {
		if strings.EqualFold(k, target) {
			delete(envMap, k)
		}
	}
}

func rejectRestrictedPolicyFlags(args []string) error {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		switch {
		case arg == "--allow-providers" || strings.HasPrefix(arg, "--allow-providers="):
			return fmt.Errorf("provider blocked by policy: test case cannot set --allow-providers when host provider policy restrictions are active")
		case arg == "--deny-providers" || strings.HasPrefix(arg, "--deny-providers="):
			return fmt.Errorf("provider blocked by policy: test case cannot set --deny-providers when host provider policy restrictions are active")
		}
	}
	return nil
}

// checkExitCode validates the exit code against expectations.
func (r *Runner) checkExitCode(tc *TestCase, output *CommandOutput) bool {
	switch {
	case tc.ExpectFailure:
		return output.ExitCode != 0
	case tc.ExitCode != nil:
		return output.ExitCode == *tc.ExitCode
	default:
		// Default: expect success unless assertions explicitly check exit code
		if len(tc.Assertions) > 0 {
			return true // let assertions handle it
		}
		return output.ExitCode == 0
	}
}

// evaluateSkipExpression evaluates a CEL skip expression.
func (r *Runner) evaluateSkipExpression(ctx context.Context, expr string) (bool, error) {
	// Use GOOS/GOARCH env vars if set (e.g., cross-compilation), otherwise
	// fall back to runtime values so skip expressions work without env setup.
	goOS := os.Getenv("GOOS")
	if goOS == "" {
		goOS = runtime.GOOS
	}
	goArch := os.Getenv("GOARCH")
	if goArch == "" {
		goArch = runtime.GOARCH
	}
	envVars := map[string]any{
		"os":         goOS,
		"arch":       goArch,
		"subprocess": r.BinaryPath != "",
	}

	result, err := celexp.EvaluateExpression(ctx, expr, nil, envVars)
	if err != nil {
		return false, err
	}

	boolResult, ok := result.(bool)
	if !ok {
		return false, fmt.Errorf("skip expression must return bool, got %T", result)
	}

	return boolResult, nil
}

func (r *Runner) buildLockedProviderEnv(ctx context.Context) (string, map[string]string, error) {
	envPrefix := settings.SafeEnvPrefix(r.appName())
	ctx = r.withAppNameContext(ctx)
	lockedPolicyEnvKey := envPrefix + config.LockedProvidersPolicyEnvSuffix
	hostCfg := config.FromContext(ctx)
	if hostCfg == nil || !hostCfg.Providers.HasRestrictions() {
		return lockedPolicyEnvKey, nil, nil
	}
	lockedJSON, encErr := config.EncodeLockedProvidersPolicy(hostCfg.Providers)
	if encErr != nil {
		return lockedPolicyEnvKey, nil, fmt.Errorf("%w: %w", config.ErrBuiltinProviderBlocked, encErr)
	}
	lockedProviderEnv := make(map[string]string, 5)
	lockedProviderEnv[lockedPolicyEnvKey] = lockedJSON
	if len(hostCfg.Providers.Allowed) > 0 {
		lockedProviderEnv[envPrefix+"_PROVIDERS_ALLOWED"] = strings.Join(hostCfg.Providers.Allowed, ",")
	}
	if len(hostCfg.Providers.Denied) > 0 {
		lockedProviderEnv[envPrefix+"_PROVIDERS_DENIED"] = strings.Join(hostCfg.Providers.Denied, ",")
	}
	if len(hostCfg.Providers.AllowedCatalogs) > 0 {
		lockedProviderEnv[envPrefix+"_PROVIDERS_ALLOWED_CATALOGS"] = strings.Join(hostCfg.Providers.AllowedCatalogs, ",")
	}
	if !hostCfg.Providers.IsAllowExternal() {
		lockedProviderEnv[envPrefix+"_PROVIDERS_ALLOW_EXTERNAL"] = "false"
	}
	return lockedPolicyEnvKey, lockedProviderEnv, nil
}

func (r *Runner) validateShellHooksPolicy(ctx context.Context) (map[string]string, error) {
	hostCfg := config.FromContext(ctx)
	if err := config.CheckProviderConfigLoad(ctx, hostCfg); err != nil {
		return nil, fmt.Errorf("%w: %w", config.ErrBuiltinProviderBlocked, err)
	}
	if hostCfg == nil || !hostCfg.Providers.HasRestrictions() {
		return nil, nil
	}
	if execErr := hostCfg.Providers.CheckExecProvider(hostCfg.Settings.DisableOfficialProviders); execErr != nil {
		return nil, fmt.Errorf("test shell hook blocked: %w", execErr)
	}
	_, lockedEnv, lockErr := r.buildLockedProviderEnv(ctx)
	if lockErr != nil {
		return nil, lockErr
	}
	return lockedEnv, nil
}

// runInitSteps executes init or cleanup steps using shellexec.
func (r *Runner) runInitSteps(ctx context.Context, steps []InitStep, workDir string, envMap map[string]any) error {
	if len(steps) == 0 {
		return nil
	}
	lockedProviderEnv, polErr := r.validateShellHooksPolicy(ctx)
	if polErr != nil {
		return polErr
	}
	envPrefix := settings.SafeEnvPrefix(r.appName())
	ctx = r.withAppNameContext(ctx)

	for i, step := range steps {
		timeout := time.Duration(step.Timeout) * time.Second
		if timeout == 0 {
			timeout = 30 * time.Second // default init step timeout
		}

		stepCtx, cancel := context.WithTimeout(ctx, timeout)

		shell := shellexec.ShellType(step.Shell)
		if shell == "" {
			shell = shellexec.ShellAuto
		}

		dir := workDir
		if step.WorkingDir != "" {
			if filepath.IsAbs(step.WorkingDir) {
				dir = step.WorkingDir
			} else {
				dir = filepath.Join(workDir, step.WorkingDir)
			}
		}

		// Merge environment
		mergedEnv := mergeEnvForStepWithPolicy(envMap, step.Env, envPrefix, lockedProviderEnv)

		opts := &shellexec.RunOptions{
			Command: step.Command,
			Args:    step.Args,
			Shell:   shell,
			Dir:     dir,
			Env:     mergedEnv,
		}

		if step.Stdin != "" {
			opts.Stdin = strings.NewReader(step.Stdin)
		}

		// Capture output for diagnostics
		var stepStdout, stepStderr bytes.Buffer
		opts.Stdout = &stepStdout
		opts.Stderr = &stepStderr

		result, err := shellexec.Run(stepCtx, opts)
		cancel()

		if err != nil {
			return fmt.Errorf("init step %d (%q) failed: %w (stderr: %s)", i, step.Command, err, stepStderr.String())
		}
		if result.ExitCode != 0 {
			return fmt.Errorf("init step %d (%q) exited with code %d (stderr: %s)", i, step.Command, result.ExitCode, stepStderr.String())
		}
	}

	return nil
}

// mergeFileEntries merges config-level files with per-test files.
// Config files come first; per-test files are appended.
func mergeFileEntries(config *TestConfig, testFiles []string) []string {
	var configFiles []string
	if config != nil {
		configFiles = config.Files
	}
	if len(configFiles) == 0 {
		return testFiles
	}
	if len(testFiles) == 0 {
		return configFiles
	}
	merged := make([]string, 0, len(configFiles)+len(testFiles))
	merged = append(merged, configFiles...)
	merged = append(merged, testFiles...)
	return merged
}

// attachCommandOutput copies stdout/stderr from the command output to the test
// result so failed tests include the inner command's diagnostic output.
func attachCommandOutput(result *TestResult, cmdOutput *CommandOutput) {
	if cmdOutput == nil {
		return
	}
	result.Stdout = cmdOutput.Stdout
	result.Stderr = cmdOutput.Stderr
}

// applyMaskReport records snapshot mask outcomes on the result. When the test
// declared masks, the result is marked relaxed (snapshot fidelity was
// intentionally loosened) and the per-mask replacement counts are attached.
func applyMaskReport(result *TestResult, counts map[string]int, declared bool) {
	if !declared {
		return
	}
	result.Relaxed = true
	if len(counts) > 0 {
		result.MaskMatches = counts
	}
}

// buildEnvMap builds the environment variable map for a test.
// Precedence: process env → testConfig.env → testCase.env → <BINARY>_SANDBOX_DIR.
//
// After all values are set, any occurrence of ${<BINARY>_SANDBOX_DIR} in env
// values is expanded to the actual sandbox path. This allows test YAMLs to
// derive paths (e.g., XDG_STATE_HOME) from the sandbox directory, which is
// guaranteed to be an OS-native absolute path on every platform.
func (r *Runner) buildEnvMap(tc *TestCase, testConfig *TestConfig, sandboxPath string, extraEnv map[string]string) map[string]any {
	env := make(map[string]any)

	// testConfig.env
	if testConfig != nil {
		for k, v := range testConfig.Env {
			env[k] = v
		}
	}

	// testCase.env overrides
	for k, v := range tc.Env {
		env[k] = v
	}

	// extraEnv overrides (e.g., per-test service env vars)
	for k, v := range extraEnv {
		env[k] = v
	}

	// Always set sandbox dir
	sandboxEnvKey := settings.SafeEnvPrefix(r.appName()) + "_SANDBOX_DIR"
	env[sandboxEnvKey] = sandboxPath

	// Expand ${<BINARY>_SANDBOX_DIR} references in env values so test YAMLs
	// can build cross-platform absolute paths from the sandbox root.
	placeholder := "${" + sandboxEnvKey + "}"
	for k, v := range env {
		if s, ok := v.(string); ok && strings.Contains(s, placeholder) {
			env[k] = strings.ReplaceAll(s, placeholder, sandboxPath)
		}
	}

	return env
}

// setEnvVars applies the given env map via os.Setenv and returns a restore
// function that reverts each variable to its original value (or unsets it).
// This is only used by the in-process execution path.
func setEnvVars(envMap map[string]any) func() {
	originals := make(map[string]*string, len(envMap))
	for k, v := range envMap {
		if prev, ok := os.LookupEnv(k); ok {
			originals[k] = &prev
		} else {
			originals[k] = nil
		}
		os.Setenv(k, fmt.Sprintf("%v", v))
	}
	return func() {
		for k, prev := range originals {
			if prev != nil {
				os.Setenv(k, *prev)
			} else {
				os.Unsetenv(k)
			}
		}
	}
}

func mergeEnvForStepWithPolicy(envMap map[string]any, stepEnv map[string]string, envPrefix string, lockedProviderEnv map[string]string) []string {
	if lockedProviderEnv == nil {
		return mergeEnvForStep(envMap, stepEnv)
	}
	lockedPolicyEnvKey := envPrefix + config.LockedProvidersPolicyEnvSuffix
	combined := make(map[string]any, len(envMap))
	for k, v := range envMap {
		combined[k] = v
	}
	for k, v := range stepEnv {
		combined[k] = v
	}
	deleteFoldEnvKey(combined, lockedPolicyEnvKey)
	for k := range combined {
		if strings.HasPrefix(strings.ToUpper(k), envPrefix+"_PROVIDERS_") {
			delete(combined, k)
		}
	}
	baseEnv := os.Environ()
	out := make([]string, 0, len(baseEnv))
	for _, entry := range baseEnv {
		key, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, lockedPolicyEnvKey) || strings.HasPrefix(strings.ToUpper(key), envPrefix+"_PROVIDERS_") {
			continue
		}
		out = append(out, entry)
	}
	for k, v := range combined {
		out = append(out, fmt.Sprintf("%s=%v", k, v))
	}
	for k, v := range lockedProviderEnv {
		out = append(out, fmt.Sprintf("%s=%s", k, v))
	}
	return out
}

// mergeEnvForStep creates an env slice for shellexec combining the env map with step-level env.
func mergeEnvForStep(envMap map[string]any, stepEnv map[string]string) []string {
	combined := make(map[string]any, len(envMap)+len(stepEnv))
	for k, v := range envMap {
		combined[k] = v
	}
	for k, v := range stepEnv {
		combined[k] = v
	}

	if len(combined) == 0 {
		return nil
	}

	return shellexec.MergeEnv(combined)
}

// composeExecMocks creates a single RunFunc that tries each MockExec in order.
// The first mock that has a matching rule handles the command. If no mock matches
// and a mock allows passthrough, the real shellexec.Run is called.
// writeMocksFile writes a map of resolver mocks to a temp JSON file and returns its path.
func writeMocksFile(mocks map[string]any) (string, error) {
	data, err := json.Marshal(mocks)
	if err != nil {
		return "", fmt.Errorf("marshalling mocks: %w", err)
	}

	f, err := os.CreateTemp("", "scafctl-mocks-*.json")
	if err != nil {
		return "", fmt.Errorf("creating temp mocks file: %w", err)
	}
	defer f.Close()

	if _, err := f.Write(data); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("writing mocks data: %w", err)
	}

	return f.Name(), nil
}

// inputsToArgs converts a map of parameter name→value pairs into a sorted
// slice of -r key=value CLI arguments. Returns nil when inputs is empty.
func inputsToArgs(inputs map[string]string) []string {
	if len(inputs) == 0 {
		return nil
	}

	keys := make([]string, 0, len(inputs))
	for k := range inputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	args := make([]string, 0, len(inputs)*2)
	for _, k := range keys {
		args = append(args, "-r", fmt.Sprintf("%s=%s", k, inputs[k]))
	}
	return args
}

func composeExecMocks(mocks []*mockexec.MockExec) shellexec.RunFunc {
	fns := make([]shellexec.RunFunc, len(mocks))
	for i, m := range mocks {
		fns[i] = m.RunFunc()
	}

	return func(ctx context.Context, opts *shellexec.RunOptions) (*shellexec.RunResult, error) {
		fullCmd := shellexec.BuildFullCommand(opts.Command, opts.Args)
		var lastErr error

		for i, m := range mocks {
			// Check if any rule matches in this mock
			for _, rule := range m.Rules() {
				if rule.Matches(fullCmd) {
					return fns[i](ctx, opts)
				}
			}
		}

		// No match found — try each mock's RunFunc (which will either passthrough or error)
		for _, fn := range fns {
			result, err := fn(ctx, opts)
			if err == nil {
				return result, nil
			}
			lastErr = err
		}

		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("mockexec: no matching rule for command %q", fullCmd)
	}
}

// startPerTestServices starts background services defined on a single test case.
// It returns the service env vars, a stop function, and any startup error.
func (r *Runner) startPerTestServices(services []ServiceConfig) (map[string]string, func(), error) {
	var servers []*mockserver.Server
	env := make(map[string]string)

	stopFn := func() {
		for _, srv := range servers {
			_ = srv.Stop()
		}
	}

	for _, svc := range services {
		switch svc.Type {
		case "http":
			srv := mockserver.New(svc.Routes)
			if err := srv.Start(); err != nil {
				stopFn() // clean up any already-started servers
				return nil, nil, fmt.Errorf("per-test service %q start failed: %w", svc.Name, err)
			}
			servers = append(servers, srv)

			if svc.PortEnv != "" {
				env[svc.PortEnv] = fmt.Sprintf("%d", srv.Port())
			}
			if svc.BaseURLEnv != "" {
				env[svc.BaseURLEnv] = srv.BaseURL()
			}
		default:
			stopFn()
			return nil, nil, fmt.Errorf("per-test service %q: unsupported type %q (only http is supported)", svc.Name, svc.Type)
		}
	}

	return env, stopFn, nil
}
