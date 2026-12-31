// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package execprovider implements the built-in exec provider for cross-platform
// shell command execution via pkg/shellexec.
package execprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	scafconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/shellexec"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

const (
	// ProviderName is the unique identifier for this provider.
	ProviderName = "exec"

	// Version is the semantic version of this provider.
	Version = "3.0.0"

	// maxStderrInError limits stderr runes surfaced in failOnError error messages.
	maxStderrInError = 512
)

// safeAPIExecEnvKeys lists host environment variables preserved when exec runs
// in API server mode, matching the sanitized environment enforced for plugins.
var safeAPIExecEnvKeys = map[string]bool{
	"PATH":    true,
	"HOME":    true,
	"TMPDIR":  true,
	"LANG":    true,
	"TZ":      true,
	"USER":    true,
	"LOGNAME": true,
}

var safeAPIExecWindowsEnvKeys = map[string]bool{
	"SYSTEMROOT": true,
	"COMSPEC":    true,
	"PATHEXT":    true,
	"TEMP":       true,
	"TMP":        true,
}

// Option configures ExecProvider.
type Option func(*ExecProvider)

// WithOps sets custom shell execution operations (for unit testing).
func WithOps(ops Ops) Option {
	return func(p *ExecProvider) {
		p.execOps = ops
	}
}

// ExecProvider implements provider.Provider for cross-platform shell execution.
type ExecProvider struct {
	execOps    Ops
	descriptor *provider.Descriptor
}

// New creates a new built-in exec provider.
func New(opts ...Option) *ExecProvider {
	p := &ExecProvider{
		descriptor: &provider.Descriptor{
			Name:        ProviderName,
			DisplayName: "Exec Provider",
			Description: "Fallback provider that executes shell commands using an embedded cross-platform POSIX shell interpreter (disabled by default on the API server). " +
				"Commands work identically on Linux, macOS, and Windows without requiring external shell binaries. " +
				"Supports pipes, redirections, variable expansion, and common coreutils on all platforms. " +
				"Optionally use external shells (bash, pwsh, cmd) for platform-specific features.",
			APIVersion: "v1",
			Version:    semver.MustParse(Version),
			Category:   "Core",
			Tags:       []string{"exec", "shell", "command", "process"},
			Capabilities: []provider.Capability{
				provider.CapabilityAction,
				provider.CapabilityFrom,
				provider.CapabilityTransform,
			},
			Schema:        buildSchema(),
			OutputSchemas: buildOutputSchemas(),
			Examples:      buildExamples(),
			WhatIf: func(ctx context.Context, input any) (string, error) {
				inputs, ok := input.(map[string]any)
				if !ok {
					return "", nil
				}
				return describeWhatIf(ctx, inputs), nil
			},
		},
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

func (p *ExecProvider) ops() Ops {
	if p.execOps != nil {
		return p.execOps
	}
	return DefaultExecOps{}
}

// Descriptor returns the provider descriptor.
func (p *ExecProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

// Execute executes a shell command synchronously.
func (p *ExecProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	return p.executeWithStreams(ctx, input, nil, nil)
}

// ExecuteStream executes a shell command while streaming live stdout and stderr
// to the caller-supplied writers when live streaming is active.
func (p *ExecProvider) ExecuteStream(ctx context.Context, input any, stdout, stderr io.Writer) (*provider.Output, error) {
	return p.executeWithStreams(ctx, input, stdout, stderr)
}

func (p *ExecProvider) executeWithStreams(ctx context.Context, input any, streamOut, streamErr io.Writer) (*provider.Output, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
	}

	command, shell, err := validateAndParseInputs(ctx, inputs)
	if err != nil {
		return nil, err
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("executing provider", "provider", ProviderName, "shell", string(shell))

	if runmode.FromContext(ctx) == runmode.API {
		if _, dirErr := resolveExecWorkingDir(ctx, inputs); dirErr != nil {
			return nil, fmt.Errorf("%s: %w", ProviderName, dirErr)
		}
	}

	if provider.DryRunFromContext(ctx) {
		output := executeDryRun(ctx, command, inputs, shell)
		lgr.V(1).Info("provider completed (dry-run)", "provider", ProviderName)
		return output, nil
	}

	var wrappedOut, wrappedErr io.Writer
	var flushes []func()
	if (streamOut != nil || streamErr != nil) && shouldStream(ctx, inputs) {
		var flush func()
		wrappedOut, wrappedErr, flush = wrapRedactingWriters(ctx, streamOut, streamErr)
		flushes = append(flushes, flush)
	}
	defer func() {
		for _, flush := range flushes {
			flush()
		}
	}()

	output, err := p.executeCommand(ctx, command, inputs, shell, wrappedOut, wrappedErr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ProviderName, err)
	}

	if shouldFailOnError(inputs) {
		exitCode, stderrStr := extractExitInfo(output)
		if exitCode != 0 {
			redactedStderr := redactStringFromContext(ctx, stderrStr)
			return output, &commandExitError{
				err: exitcode.WithCode(
					fmt.Errorf("%s: command exited with code %d%s", ProviderName, exitCode, formatStderrSuffix(redactedStderr)),
					exitCode,
				),
				code: exitCode,
			}
		}
	}

	lgr.V(1).Info("provider completed", "provider", ProviderName)
	return output, nil
}

type commandExitError struct {
	err  error
	code int
}

func (e *commandExitError) Error() string        { return e.err.Error() }
func (e *commandExitError) Unwrap() error        { return e.err }
func (e *commandExitError) CommandExitCode() int { return e.code }

func describeWhatIf(ctx context.Context, inputs map[string]any) string {
	command, _ := inputs["command"].(string)
	shell, _ := inputs["shell"].(string)
	if shell == "" {
		shell = string(shellexec.ShellAuto)
	}
	args := parseArgsSlice(inputs["args"])
	fullCmd := buildDisplayCommand(ctx, command, args)
	msg := fmt.Sprintf("Would execute via %s shell: %s", shell, fullCmd)
	if workingDir, ok := inputs["workingDir"].(string); ok && workingDir != "" {
		msg += fmt.Sprintf(" in directory: %s", redactStringFromContext(ctx, workingDir))
	}
	if failOnError, ok := inputs["failOnError"].(bool); ok {
		if failOnError {
			msg += "; will fail on non-zero exit code"
		} else {
			msg += "; will NOT fail on non-zero exit code"
		}
	}
	return msg
}

// captureWriter buffers all written bytes for Output.Data while optionally
// forwarding each write to a live stream under the same mutex so concurrent
// subshell goroutines cannot race on capture buffers or interleave stream writes.
type captureWriter struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	forward   io.Writer
	forwardMu *sync.Mutex
	stopped   bool
}

func (w *captureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.stopped {
		return 0, io.ErrClosedPipe
	}

	_, _ = w.buf.Write(p)
	if w.forward != nil {
		if w.forwardMu != nil {
			w.forwardMu.Lock()
			defer w.forwardMu.Unlock()
		}
		n, err := w.forward.Write(p)
		if err != nil {
			return n, err
		}
		if n != len(p) {
			return n, io.ErrShortWrite
		}
	}
	return len(p), nil
}

// WriteForward writes s directly to dst under the capture and forward mutexes
// without recording s in the capture buffer.
func (w *captureWriter) WriteForward(dst io.Writer, s string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.forwardMu != nil {
		w.forwardMu.Lock()
		defer w.forwardMu.Unlock()
	}
	return io.WriteString(dst, s)
}

// StopForward closes capture and detaches any live forward writer once command
// execution finishes so delayed background writes cannot mutate captured output
// or caller-owned streams.
func (w *captureWriter) StopForward() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.stopped = true
	w.forward = nil
}

func (w *captureWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.buf.String()
}

func validateAndParseInputs(ctx context.Context, input map[string]any) (string, shellexec.ShellType, error) {
	command, ok := input["command"].(string)
	if !ok || command == "" {
		return "", "", fmt.Errorf("%s: command is required and must be a non-empty string", ProviderName)
	}

	shell := shellexec.ShellAuto
	if shellRaw, ok := input["shell"]; ok && shellRaw != nil {
		shellStr, ok := shellRaw.(string)
		if !ok {
			return "", "", fmt.Errorf("%s: shell must be a string (one of: %s)", ProviderName,
				strings.Join(shellexec.ValidShellTypes(), ", "))
		}
		shell = shellexec.ShellType(shellStr)
		if !shell.IsValid() {
			return "", "", fmt.Errorf("%s: unsupported shell type %q, valid values: %s", ProviderName,
				shellStr, strings.Join(shellexec.ValidShellTypes(), ", "))
		}
	}

	raw, _ := input["raw"].(bool)
	if failOnError, hasFailOnError := input["failOnError"].(bool); raw && hasFailOnError && !failOnError {
		if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK &&
			(mode == provider.CapabilityFrom || mode == provider.CapabilityTransform) {
			return "", "", fmt.Errorf(
				"%s: raw: true cannot be combined with failOnError: false in %s mode because raw output discards exitCode",
				ProviderName, mode,
			)
		}
	}

	return command, shell, nil
}

func wrapRedactingWriters(ctx context.Context, out, errOut io.Writer) (io.Writer, io.Writer, func()) {
	tracker := redact.FromContext(ctx)
	sensVals := provider.StreamSensitiveValuesFromContext(ctx)
	if tracker == nil && len(sensVals) == 0 {
		return out, errOut, func() {}
	}
	var flushes []func()
	wrappedOut, wrappedErr := out, errOut
	if out != nil {
		sw := redact.NewStreamWriterWithValues(out, tracker, sensVals)
		wrappedOut = sw
		flushes = append(flushes, func() { _ = sw.Flush() })
	}
	if errOut != nil {
		sw := redact.NewStreamWriterWithValues(errOut, tracker, sensVals)
		wrappedErr = sw
		flushes = append(flushes, func() { _ = sw.Flush() })
	}
	return wrappedOut, wrappedErr, func() {
		for _, flush := range flushes {
			flush()
		}
	}
}

func parseArgs(argsRaw any) ([]string, error) {
	if argsRaw == nil {
		return nil, nil
	}
	switch v := argsRaw.(type) {
	case []any:
		args := make([]string, 0, len(v))
		for _, arg := range v {
			args = append(args, fmt.Sprint(arg))
		}
		return args, nil
	case []string:
		return slices.Clone(v), nil
	default:
		return nil, fmt.Errorf("args must be an array")
	}
}

func parseArgsSlice(argsRaw any) []string {
	args, _ := parseArgs(argsRaw)
	return args
}

func parseTimeout(timeoutRaw any) (int, error) {
	if timeoutRaw == nil {
		return 0, nil
	}
	var timeoutSecs int
	switch v := timeoutRaw.(type) {
	case int:
		timeoutSecs = v
	case int64:
		if v > 3600 {
			return 0, fmt.Errorf("timeout must not exceed 3600 seconds")
		}
		if v < 0 {
			return 0, fmt.Errorf("timeout must be a non-negative integer")
		}
		timeoutSecs = int(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, fmt.Errorf("timeout must be an integer")
		}
		if v < 0 {
			return 0, fmt.Errorf("timeout must be a non-negative integer")
		}
		if v > 3600 {
			return 0, fmt.Errorf("timeout must not exceed 3600 seconds")
		}
		timeoutSecs = int(v)
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("timeout must be an integer")
		}
		return parseTimeout(i)
	default:
		return 0, fmt.Errorf("timeout must be an integer")
	}
	if timeoutSecs < 0 {
		return 0, fmt.Errorf("timeout must be a non-negative integer")
	}
	if timeoutSecs > 3600 {
		return 0, fmt.Errorf("timeout must not exceed 3600 seconds")
	}
	return timeoutSecs, nil
}

func buildExecEnv(ctx context.Context, baseEnv []string, envRaw any) ([]string, map[string]any, error) {
	var userEnv map[string]any
	effectiveMap := make(map[string]any)

	if envRaw != nil {
		envMap, ok := envRaw.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("env must be an object with string keys")
		}
		userEnv = make(map[string]any, len(envMap))
		for k, v := range envMap {
			userEnv[k] = v
			effectiveMap[k] = v
		}
	}

	// Inject NO_COLOR=1 and TERM=dumb unless explicitly set so child tools
	// do not emit ANSI escape sequences into captured structured outputs.
	if _, exists := effectiveMap["NO_COLOR"]; !exists {
		effectiveMap["NO_COLOR"] = "1"
	}
	if _, exists := effectiveMap["TERM"]; !exists {
		effectiveMap["TERM"] = "dumb"
	}

	var env []string
	isAPI := runmode.FromContext(ctx) == runmode.API
	var cfg *scafconfig.Config
	if isAPI {
		cfg = scafconfig.FromContext(ctx)
	}

	var upperEffective map[string]bool
	if runtime.GOOS == "windows" {
		upperEffective = make(map[string]bool, len(effectiveMap))
		for k := range effectiveMap {
			upperEffective[strings.ToUpper(k)] = true
		}
	}

	for _, kv := range baseEnv {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, overridden := effectiveMap[key]; overridden {
			continue
		}
		if runtime.GOOS == "windows" && upperEffective[strings.ToUpper(key)] {
			continue
		}
		if isAPI && !isAPIEnvKeyAllowed(cfg, key) {
			continue
		}
		env = append(env, kv)
	}

	keys := make([]string, 0, len(effectiveMap))
	for k := range effectiveMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, fmt.Sprintf("%s=%v", k, effectiveMap[k]))
	}
	return env, userEnv, nil
}

func isAPIEnvKeyAllowed(cfg *scafconfig.Config, key string) bool {
	if safeAPIExecEnvKeys[key] {
		return true
	}
	if runtime.GOOS == "windows" {
		upper := strings.ToUpper(key)
		if safeAPIExecEnvKeys[upper] || safeAPIExecWindowsEnvKeys[upper] {
			return true
		}
	}
	return cfg != nil && cfg.APIServer.Sandbox.IsEnvAllowed(key)
}

func resolveExecWorkingDir(ctx context.Context, inputs map[string]any) (string, error) {
	var dir string
	if rawDir, exists := inputs["workingDir"]; exists && rawDir != nil {
		var ok bool
		dir, ok = rawDir.(string)
		if !ok {
			return "", fmt.Errorf("workingDir must be a string")
		}
	}
	if runmode.FromContext(ctx) == runmode.API {
		rawDir := "."
		if dir != "" {
			rawDir = dir
		}
		resolved, err := provider.ResolveAPISandboxDirPath(ctx, rawDir, "", false, false)
		if err != nil {
			return "", fmt.Errorf("invalid workingDir: %w", err)
		}
		return resolved, nil
	}

	if dir != "" {
		resolved, err := provider.AbsFromContext(ctx, dir)
		if err != nil {
			return "", fmt.Errorf("invalid workingDir: %w", err)
		}
		return filepath.Clean(resolved), nil
	}

	if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK && mode == provider.CapabilityAction {
		if outputDir, dirOK := provider.OutputDirectoryFromContext(ctx); dirOK && outputDir != "" {
			return outputDir, nil
		}
	}

	resolved, err := provider.AbsFromContext(ctx, ".")
	if err != nil {
		return "", fmt.Errorf("invalid workingDir: %w", err)
	}
	return filepath.Clean(resolved), nil
}

func (p *ExecProvider) executeCommand(ctx context.Context, command string, inputs map[string]any, shell shellexec.ShellType, streamOut, streamErr io.Writer) (*provider.Output, error) {
	args, err := parseArgs(inputs["args"])
	if err != nil {
		return nil, err
	}

	timeoutSecs, err := parseTimeout(inputs["timeout"])
	if err != nil {
		return nil, err
	}
	cmdCtx := ctx
	var cancel context.CancelFunc
	if timeoutSecs > 0 {
		cmdCtx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSecs)*time.Second)
		defer cancel()
	}

	ops := p.ops()
	env, userEnv, err := buildExecEnv(ctx, ops.Environ(), inputs["env"])
	if err != nil {
		return nil, err
	}

	var stdin *strings.Reader
	if stdinStr, ok := inputs["stdin"].(string); ok && stdinStr != "" {
		stdin = strings.NewReader(stdinStr)
	}

	workingDir, err := resolveExecWorkingDir(ctx, inputs)
	if err != nil {
		return nil, err
	}

	isAPI := runmode.FromContext(ctx) == runmode.API
	ioStreams, hasIO := provider.IOStreamsFromContext(ctx)
	liveStreams := hasIO && ioStreams != nil && !isAPI && !provider.IsFallbackIOStreams(ctx) && !isQuietContext(ctx)

	var forwardOut, forwardErr io.Writer
	var forwardFlush func()
	streamed := false
	errWrapped := false
	if streamOut != nil || streamErr != nil {
		streamed = true
		forwardOut = streamOut
		forwardErr = streamErr
		errWrapped = streamErr != nil
	} else if shouldStream(ctx, inputs) && liveStreams {
		var rawOut, rawErr io.Writer
		if ioStreams.Out != nil {
			rawOut = ioStreams.Out
			streamed = true
		}
		if ioStreams.ErrOut != nil {
			rawErr = ioStreams.ErrOut
			streamed = true
		}
		if rawOut != nil || rawErr != nil {
			forwardOut, forwardErr, forwardFlush = wrapRedactingWriters(ctx, rawOut, rawErr)
			errWrapped = forwardErr != nil
		}
	}
	if forwardFlush != nil {
		defer forwardFlush()
	}

	var forwardMu sync.Mutex
	stdout := &captureWriter{forward: forwardOut, forwardMu: &forwardMu}
	stderr := &captureWriter{forward: forwardErr, forwardMu: &forwardMu}

	if echo, _ := inputs["echo"].(bool); echo {
		var echoOut io.Writer
		var echoFlush func()
		switch {
		case forwardErr != nil:
			echoOut = forwardErr
		case liveStreams && ioStreams.ErrOut != nil:
			_, echoOut, echoFlush = wrapRedactingWriters(ctx, nil, ioStreams.ErrOut)
		}
		if echoFlush != nil {
			defer echoFlush()
		}
		if echoOut != nil {
			var sb strings.Builder
			sb.WriteString("> ")
			if len(userEnv) > 0 {
				keys := make([]string, 0, len(userEnv))
				for k := range userEnv {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					v := redactStringFromContext(ctx, fmt.Sprint(userEnv[k]))
					if strings.ContainsAny(v, " \t\"'\\") {
						fmt.Fprintf(&sb, "%s=%q ", k, v)
					} else {
						fmt.Fprintf(&sb, "%s=%s ", k, v)
					}
				}
			}
			sb.WriteString(buildDisplayCommand(ctx, command, args))
			sb.WriteString("\n")
			_, _ = stderr.WriteForward(echoOut, sb.String())
			if !errWrapped && echoFlush != nil {
				echoFlush()
			}
		}
	}

	runOpts := &shellexec.RunOptions{
		Command: command,
		Args:    args,
		Shell:   shell,
		Dir:     workingDir,
		Env:     env,
		Stdout:  stdout,
		Stderr:  stderr,
	}
	if stdin != nil {
		runOpts.Stdin = stdin
	}

	result, runErr := ops.Run(cmdCtx, runOpts)
	stdout.StopForward()
	stderr.StopForward()
	if ctxErr := cmdCtx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) && timeoutSecs > 0 {
			return nil, fmt.Errorf("command timed out after %ds: %w", timeoutSecs, ctxErr)
		}
		return nil, fmt.Errorf("command canceled: %w", ctxErr)
	}
	if runErr != nil {
		return nil, fmt.Errorf("failed to execute command: %w", runErr)
	}

	fullCmd := buildDisplayCommand(ctx, command, args)
	stdoutStr := stdout.String()
	stderrStr := stderr.String()

	fullResult := map[string]any{
		"stdout":   stdoutStr,
		"stderr":   stderrStr,
		"exitCode": result.ExitCode,
		"success":  result.ExitCode == 0,
		"command":  fullCmd,
		"shell":    string(result.Shell),
	}

	if raw, _ := inputs["raw"].(bool); raw {
		if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK &&
			(mode == provider.CapabilityFrom || mode == provider.CapabilityTransform) {
			return &provider.Output{
				Data: strings.TrimSpace(stdoutStr),
				Metadata: map[string]any{
					"exitCode": result.ExitCode,
					"stderr":   stderrStr,
				},
				Streamed: streamed,
			}, nil
		}
	}

	return &provider.Output{
		Data:     fullResult,
		Streamed: streamed,
	}, nil
}

func executeDryRun(ctx context.Context, command string, inputs map[string]any, shell shellexec.ShellType) *provider.Output {
	args := parseArgsSlice(inputs["args"])
	fullCmd := buildDisplayCommand(ctx, command, args)

	message := fmt.Sprintf("Would execute via %s shell: %s", shell, fullCmd)
	if workingDir, ok := inputs["workingDir"].(string); ok && workingDir != "" {
		message += fmt.Sprintf(" in directory: %s", redactStringFromContext(ctx, workingDir))
	}

	if raw, _ := inputs["raw"].(bool); raw {
		if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK &&
			(mode == provider.CapabilityFrom || mode == provider.CapabilityTransform) {
			return &provider.Output{
				Data: "",
				Metadata: map[string]any{
					"_dryRun":  true,
					"_message": message,
				},
			}
		}
	}

	return &provider.Output{
		Data: map[string]any{
			"stdout":   "",
			"stderr":   "",
			"exitCode": 0,
			"success":  true,
			"command":  fullCmd,
			"shell":    string(shell),
			"_dryRun":  true,
			"_message": message,
		},
	}
}

func redactStringFromContext(ctx context.Context, s string) string {
	if s == "" {
		return ""
	}
	tracker := redact.FromContext(ctx)
	sensVals := slices.Concat(
		provider.ErrorSensitiveValuesFromContext(ctx),
		provider.StreamSensitiveValuesFromContext(ctx),
	)
	if redacted, ok := redact.DisplayAny(s, sensVals, tracker).(string); ok {
		return redacted
	}
	return s
}

func buildDisplayCommand(ctx context.Context, command string, args []string) string {
	displayCmd := redactStringFromContext(ctx, command)
	if len(args) == 0 {
		return displayCmd
	}
	displayArgs := make([]string, len(args))
	for i, arg := range args {
		displayArgs[i] = redactStringFromContext(ctx, arg)
	}
	return shellexec.BuildFullCommand(displayCmd, displayArgs)
}

func isQuietContext(ctx context.Context) bool {
	if runSettings, ok := settings.FromContext(ctx); ok && runSettings != nil && runSettings.IsQuiet {
		return true
	}
	if w := writer.FromContext(ctx); w != nil && w.IsQuiet() {
		return true
	}
	return false
}

func shouldStream(ctx context.Context, inputs map[string]any) bool {
	if explicit, ok := inputs["passthrough"].(bool); ok {
		return explicit
	}
	mode, ok := provider.ExecutionModeFromContext(ctx)
	return ok && mode == provider.CapabilityAction
}

func shouldFailOnError(inputs map[string]any) bool {
	if explicit, ok := inputs["failOnError"].(bool); ok {
		return explicit
	}
	return true
}

func extractExitInfo(output *provider.Output) (int, string) {
	if output == nil {
		return 0, ""
	}
	if data, ok := output.Data.(map[string]any); ok {
		exitCode, _ := data["exitCode"].(int)
		stderrStr, _ := data["stderr"].(string)
		return exitCode, stderrStr
	}
	if output.Metadata != nil {
		exitCode, _ := output.Metadata["exitCode"].(int)
		stderrStr, _ := output.Metadata["stderr"].(string)
		return exitCode, stderrStr
	}
	return 0, ""
}

func formatStderrSuffix(stderr string) string {
	stderr = strings.TrimSpace(stderr)
	if stderr == "" {
		return ""
	}
	if utf8.RuneCountInString(stderr) > maxStderrInError {
		var byteIdx int
		for range maxStderrInError {
			_, size := utf8.DecodeRuneInString(stderr[byteIdx:])
			byteIdx += size
		}
		stderr = stderr[:byteIdx] + "..."
	}
	return ": " + stderr
}

func buildSchema() *jsonschema.Schema {
	return schemahelper.ObjectSchema([]string{"command"}, map[string]*jsonschema.Schema{
		"command": schemahelper.StringProp("Command to execute. Supports POSIX shell syntax including pipes (|), redirections (>, >>), variable expansion ($VAR), command substitution ($(cmd)), and conditionals by default",
			schemahelper.WithExample("echo hello | tr a-z A-Z"),
			schemahelper.WithMaxLength(100000)),
		"args": schemahelper.ArrayProp("Additional arguments appended to the command. Arguments are automatically shell-quoted for safety",
			schemahelper.WithMaxItems(100)),
		"stdin": schemahelper.StringProp("Standard input to provide to the command",
			schemahelper.WithMaxLength(1000000)),
		"workingDir": schemahelper.StringProp("Working directory for command execution",
			schemahelper.WithExample("/tmp"),
			schemahelper.WithMaxLength(500)),
		"env": schemahelper.AnyProp("Environment variables to set (key-value pairs). Merged with the parent process environment. NO_COLOR=1 and TERM=dumb are injected automatically to prevent child processes from emitting ANSI escape codes in captured output (override by setting them explicitly)"),
		"timeout": schemahelper.IntProp("Timeout in seconds (0 or omit for no timeout)",
			schemahelper.WithExample("30"),
			schemahelper.WithMinimum(0.0),
			schemahelper.WithMaximum(3600.0)),
		"shell": schemahelper.StringProp(
			"Shell interpreter to use. "+
				"'auto' (default): embedded POSIX shell that works identically on all platforms (Linux, macOS, Windows). "+
				"'sh': alias for 'auto'. "+
				"'bash': external bash binary from PATH. "+
				"'pwsh': external PowerShell Core (pwsh) from PATH. "+
				"'cmd': external cmd.exe (Windows only)",
			schemahelper.WithEnum("auto", "sh", "bash", "pwsh", "cmd"),
			schemahelper.WithDefault("auto"),
			schemahelper.WithExample("auto"),
			schemahelper.WithMaxLength(10),
		),
		"raw": schemahelper.BoolProp(
			"Return trimmed stdout string instead of the full result map. " +
				"Only applies in from/transform mode; action mode always returns the full map. " +
				"Cannot be combined with failOnError: false because raw mode discards exitCode from Output.Data " +
				"(exitCode and stderr remain in Output.Metadata for failOnError diagnostics)",
		),
		"passthrough": schemahelper.BoolProp(
			"Stream stdout and stderr to the terminal in real-time while still capturing both in the provider output. " +
				"Defaults to true for action capability and false for from/transform capabilities " +
				"(set to false on an action to buffer output instead)",
		),
		"echo": schemahelper.BoolProp("Print the resolved command to stderr before executing. Useful for debugging dynamic commands built with expr:. Default: false"),
		"failOnError": schemahelper.BoolProp(
			"Return an error to the engine when the command exits with a non-zero exit code. "+
				"Set to false to inspect non-zero exit codes in the structured result map "+
				"(cannot be combined with raw: true in from/transform mode). Default: true",
			schemahelper.WithDefault(true),
		),
	})
}

func buildOutputSchemas() map[provider.Capability]*jsonschema.Schema {
	return map[provider.Capability]*jsonschema.Schema{
		provider.CapabilityFrom:      schemahelper.AnyProp("Full result map (stdout, stderr, exitCode, success, command, shell) by default; trimmed stdout string when raw: true"),
		provider.CapabilityTransform: schemahelper.AnyProp("Full result map (stdout, stderr, exitCode, success, command, shell) by default; trimmed stdout string when raw: true"),
		provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"success":  schemahelper.BoolProp("Whether the command succeeded (exit code 0)"),
			"stdout":   schemahelper.StringProp("Standard output from the command"),
			"stderr":   schemahelper.StringProp("Standard error output from the command"),
			"exitCode": schemahelper.IntProp("Command exit code"),
			"command":  schemahelper.StringProp("The full command that was executed"),
			"shell":    schemahelper.StringProp("The shell interpreter that was used"),
		}),
	}
}

func buildExamples() []provider.Example {
	return []provider.Example{
		{
			Name:        "Simple command execution",
			Description: "Execute a simple echo command -- pipes and shell features work by default",
			YAML:        "name: echo-hello\nprovider: exec\ninputs:\n  command: echo \"Hello, World!\"",
		},
		{
			Name:        "Raw string output",
			Description: "Capture trimmed stdout string in a resolver -- fails fast on non-zero exit by default",
			YAML:        "name: git-sha\nprovider: exec\ninputs:\n  command: git rev-parse --short HEAD\n  raw: true",
		},
		{
			Name:        "Inspect non-zero exit code",
			Description: "Opt into structured exit-code inspection with failOnError: false",
			YAML:        "name: check-tool\nprovider: exec\ninputs:\n  command: which jq\n  failOnError: false",
		},
		{
			Name:        "Command with arguments",
			Description: "Pass explicit arguments that are automatically shell-quoted",
			YAML:        "name: echo-args\nprovider: exec\ninputs:\n  command: echo\n  args:\n    - \"Hello\"\n    - \"World\"",
		},
		{
			Name:        "Pipeline command",
			Description: "Use pipes, redirections, and shell features -- works on all platforms",
			YAML:        "name: pipeline\nprovider: exec\ninputs:\n  command: \"echo 'hello world' | tr a-z A-Z\"",
		},
		{
			Name:        "Command with timeout",
			Description: "Run a command with a 30 second timeout",
			YAML:        "name: curl-with-timeout\nprovider: exec\ninputs:\n  command: curl -s https://api.example.com/data\n  timeout: 30",
		},
		{
			Name:        "Command with custom environment",
			Description: "Execute a script with custom environment variables and working directory",
			YAML:        "name: custom-env-script\nprovider: exec\ninputs:\n  command: ./build.sh\n  workingDir: /project/src\n  env:\n    BUILD_ENV: production\n    VERSION: \"1.0.0\"",
		},
		{
			Name:        "PowerShell command",
			Description: "Use PowerShell for Windows-specific operations",
			YAML:        "name: pwsh-example\nprovider: exec\ninputs:\n  command: \"Get-ChildItem | Select-Object Name\"\n  shell: pwsh",
		},
		{
			Name:        "External bash",
			Description: "Use an external bash shell for bash-specific features",
			YAML:        "name: bash-specific\nprovider: exec\ninputs:\n  command: 'shopt -s globstar; echo **/*.go'\n  shell: bash",
		},
		{
			Name:        "Echo resolved command",
			Description: "Print the resolved command to stderr before executing -- action output streams live by default",
			YAML:        "name: build\nprovider: exec\ninputs:\n  command: go build -trimpath -o dist/app .\n  echo: true",
		},
	}
}
