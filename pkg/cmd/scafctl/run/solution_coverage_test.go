// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSolutionOptions_getActionIOStreams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		output  string
		wantNil bool
	}{
		{name: "json returns nil", output: "json", wantNil: true},
		{name: "yaml returns nil", output: "yaml", wantNil: true},
		{name: "quiet returns nil", output: "quiet", wantNil: true},
		{name: "test returns nil", output: "test", wantNil: true},
		{name: "table returns streams", output: "table", wantNil: false},
		{name: "auto returns streams", output: "auto", wantNil: false},
		{name: "empty returns streams", output: "", wantNil: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			opts := &SolutionOptions{}
			opts.Output = tc.output
			opts.IOStreams = &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}

			result := opts.getActionIOStreams()
			if tc.wantNil {
				assert.Nil(t, result)
			} else {
				require.NotNil(t, result)
				assert.NotNil(t, result.Out)
				assert.NotNil(t, result.ErrOut)
			}
		})
	}
}

func TestNewActionProgressCallback(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)

	cb := NewActionProgressCallback(w)
	require.NotNil(t, cb)
	assert.Equal(t, w, cb.w)
}

func TestActionProgressCallback_Methods(t *testing.T) {
	t.Parallel()

	newCB := func() (*bytes.Buffer, *ActionProgressCallback) {
		var buf bytes.Buffer
		streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
		cliParams := settings.NewCliParams()
		cliParams.Verbose = true // needed for OnForEachProgress which still uses Verbosef
		w := writer.New(streams, cliParams)
		return &buf, NewActionProgressCallback(w)
	}

	t.Run("OnActionStart_with_description", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionStart("deploy", "Deploy service")
		assert.Contains(t, buf.String(), "deploy")
		assert.Contains(t, buf.String(), "Deploy service")
	})

	t.Run("OnActionStart_no_description", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionStart("deploy", "")
		assert.Contains(t, buf.String(), "==> deploy")
	})

	t.Run("OnActionComplete", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionComplete("deploy", nil)
		out := buf.String()
		assert.Contains(t, out, "done")
		assert.Contains(t, out, "deploy")
	})

	t.Run("OnActionComplete_with_timing", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionStart("deploy", "")
		cb.OnActionComplete("deploy", nil)
		out := buf.String()
		assert.Contains(t, out, "==> deploy")
		assert.Contains(t, out, "done")
		assert.Contains(t, out, "deploy")
	})

	t.Run("OnActionFailed", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionFailed("deploy", assert.AnError)
		out := buf.String()
		assert.Contains(t, out, "✗")
		assert.Contains(t, out, "deploy")
		assert.Contains(t, out, assert.AnError.Error())
	})

	t.Run("OnActionFailed_with_timing", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionStart("deploy", "")
		cb.OnActionFailed("deploy", assert.AnError)
		out := buf.String()
		assert.Contains(t, out, "==> deploy")
		assert.Contains(t, out, "✗")
		assert.Contains(t, out, "deploy (")
	})

	t.Run("OnActionSkipped", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionSkipped("deploy", "not ready")
		assert.Contains(t, buf.String(), "deploy")
		assert.Contains(t, buf.String(), "not ready")
	})

	t.Run("OnActionTimeout", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionTimeout("deploy", 30*time.Second)
		assert.Contains(t, buf.String(), "deploy")
		assert.Contains(t, buf.String(), "timeout")
	})

	t.Run("OnActionCancelled", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnActionCancelled("deploy")
		assert.Contains(t, buf.String(), "deploy")
		assert.Contains(t, buf.String(), "cancelled")
	})

	t.Run("OnRetryAttempt", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnRetryAttempt("deploy", 1, 3, assert.AnError)
		assert.Contains(t, buf.String(), "retry")
		assert.Contains(t, buf.String(), "1/3")
	})

	t.Run("OnForEachProgress", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnForEachProgress("deploy", 5, 10)
		assert.Contains(t, buf.String(), "5/10")
	})

	t.Run("OnPhaseStart_noop", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnPhaseStart(1, []string{"deploy", "test"})
		assert.Empty(t, buf.String())
	})

	t.Run("OnPhaseComplete_noop", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnPhaseComplete(1)
		assert.Empty(t, buf.String())
	})

	t.Run("OnFinallyStart_noop", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnFinallyStart()
		assert.Empty(t, buf.String())
	})

	t.Run("OnFinallyComplete_noop", func(t *testing.T) {
		t.Parallel()
		buf, cb := newCB()
		cb.OnFinallyComplete()
		assert.Empty(t, buf.String())
	})
}

func TestNewActionProgressCallback_NilWriter(t *testing.T) {
	t.Parallel()
	// When writer.FromContext returns nil (direct Run calls without a writer in context),
	// the call site must not install the callback. This test verifies that
	// NewActionProgressCallback(nil) is not called by checking the guard in the call sites
	// is correct by constructing an analogous scenario: a context without a writer yields
	// a nil writer, and the nil check prevents a non-nil interface from being set.
	ctx := context.Background() // no writer in context
	w := writer.FromContext(ctx)
	assert.Nil(t, w, "FromContext should return nil when no writer is set")

	// The guard in Run: only construct callback when w != nil
	var cb action.ProgressCallback
	if w != nil {
		cb = NewActionProgressCallback(w)
	}
	assert.Nil(t, cb, "callback must remain nil when writer is nil to avoid panic")
}

func TestSolutionOptions_writeActionOutput_Quiet(t *testing.T) {
	t.Parallel()

	opts := &SolutionOptions{}
	opts.Output = "quiet"

	err := opts.writeActionOutput(context.Background(), &action.ExecutionResult{}, nil)
	assert.NoError(t, err)
}

func TestSolutionOptions_writeActionOutput_UnsupportedFormat(t *testing.T) {
	t.Parallel()

	opts := &SolutionOptions{}
	opts.Output = "invalid-format"

	err := opts.writeActionOutput(context.Background(), &action.ExecutionResult{}, nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported output format")
}

func TestSolutionOptions_writeActionOutputDefault_NilWriter(t *testing.T) {
	t.Parallel()

	opts := &SolutionOptions{}
	// No writer in context
	err := opts.writeActionOutputDefault(context.Background(), &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{},
	})
	assert.NoError(t, err)
}

func TestSolutionOptions_writeActionOutputDefault_StreamedSuccess(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	result := &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"deploy": {Streamed: true, Status: action.StatusSucceeded},
		},
	}

	err := opts.writeActionOutputDefault(ctx, result)
	assert.NoError(t, err)
	// Streamed success should produce no extra output
}

func TestSolutionOptions_writeActionOutputDefault_StreamedFailed(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	result := &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"deploy": {Streamed: true, Status: action.StatusFailed, Error: "timeout occurred"},
		},
	}

	err := opts.writeActionOutputDefault(ctx, result)
	assert.NoError(t, err)
	assert.Contains(t, buf.String(), "timeout occurred")
}

func TestSolutionOptions_writeActionOutputDefault_NonStreamedSuccess(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	result := &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"deploy": {
				Streamed: false,
				Status:   action.StatusSucceeded,
				Results:  map[string]any{"stdout": "hello world\n"},
			},
		},
	}

	err := opts.writeActionOutputDefault(ctx, result)
	assert.NoError(t, err)
	assert.Contains(t, buf.String(), "hello world")
}

func TestSolutionOptions_writeActionOutputDefault_NonStreamedFailed(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	result := &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"deploy": {
				Streamed: false,
				Status:   action.StatusFailed,
				Error:    "command failed",
				Results:  map[string]any{"stderr": "error output\n"},
			},
		},
	}

	err := opts.writeActionOutputDefault(ctx, result)
	assert.NoError(t, err)
	output := buf.String()
	assert.Contains(t, output, "command failed")
}

func TestSolutionOptions_writeActionOutputDefault_Skipped(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	result := &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"deploy": {
				Streamed:   false,
				Status:     action.StatusSkipped,
				SkipReason: "condition not met",
			},
		},
	}

	err := opts.writeActionOutputDefault(ctx, result)
	assert.NoError(t, err)
	assert.Contains(t, buf.String(), "condition not met")
}

func TestSolutionOptions_writeActionOutputStructured_JSON(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	result := &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"deploy": {Status: action.StatusSucceeded},
		},
	}

	err := opts.writeActionOutputStructured(ctx, result, nil, "json")
	assert.NoError(t, err)
	assert.True(t, strings.HasPrefix(strings.TrimSpace(buf.String()), "{"))
}

func TestSolutionOptions_writeActionOutputStructured_YAML(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	result := &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"deploy": {Status: action.StatusSucceeded},
		},
	}

	err := opts.writeActionOutputStructured(ctx, result, nil, "yaml")
	assert.NoError(t, err)
	assert.NotEmpty(t, buf.String())
}

func TestSolutionOptions_writeDryRunOutput_JSON(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	opts.Output = "json"

	report := &dryrun.Report{
		Solution: "test-solution",
		Version:  "1.0.0",
	}

	err := opts.writeDryRunOutput(ctx, report)
	assert.NoError(t, err)
	assert.Contains(t, buf.String(), "test-solution")
}

func TestSolutionOptions_writeDryRunOutput_YAML(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{}
	opts.Output = "yaml"

	report := &dryrun.Report{
		Solution: "test-solution",
	}

	err := opts.writeDryRunOutput(ctx, report)
	assert.NoError(t, err)
	assert.Contains(t, buf.String(), "test-solution")
}

func TestSolutionOptions_writeDryRunOutput_Quiet(t *testing.T) {
	t.Parallel()

	opts := &SolutionOptions{}
	opts.Output = "quiet"

	report := &dryrun.Report{Solution: "test"}
	err := opts.writeDryRunOutput(context.Background(), report)
	assert.NoError(t, err)
}

func TestSolutionOptions_writeDryRunOutput_GraphEmitsWarningsOnStderr(t *testing.T) {
	t.Parallel()

	t.Run("non-interactive empty plan surfaces planning warnings on stderr", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{
			IOStreams: streams,
			CliParams: cliParams,
		}
		opts.Output = "graph"

		report := &dryrun.Report{
			Solution:    "broken-plan",
			HasWorkflow: true,
			Warnings: []string{
				"failed to build action graph: cyclic dependency detected",
				"failed to materialize inputs for deploy: missing key",
			},
		}

		require.NoError(t, opts.writeDryRunOutput(ctx, report))
		assert.Contains(t, stderr.String(), "failed to build action graph: cyclic dependency detected")
		assert.Contains(t, stderr.String(), "failed to materialize inputs for deploy: missing key")
		assert.NotContains(t, stdout.String(), "cyclic dependency detected")
	})

	t.Run("quiet suppresses dry-run graph warnings", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.IsQuiet = true
		cliParams.NoColor = true
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{
			IOStreams: streams,
			CliParams: cliParams,
		}
		opts.Output = "graph"

		report := &dryrun.Report{
			Solution: "broken-plan",
			Warnings: []string{"failed to build action graph: cyclic dependency detected"},
		}

		require.NoError(t, opts.writeDryRunOutput(ctx, report))
		assert.Empty(t, stdout.String())
		assert.Empty(t, stderr.String())
	})

	t.Run("interactive graph emits planning warnings on stderr before TUI", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{In: io.NopCloser(strings.NewReader("q")), Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{
			IOStreams: streams,
			CliParams: cliParams,
		}
		opts.Output = "graph"
		opts.Interactive = true

		report := &dryrun.Report{
			Solution: "broken-plan",
			Warnings: []string{"failed to build action graph: cyclic dependency detected"},
		}

		err := opts.writeDryRunOutput(ctx, report)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
		assert.Contains(t, stderr.String(), "failed to build action graph: cyclic dependency detected")
		assert.NotContains(t, stdout.String(), "cyclic dependency detected")
	})
}

func TestSolutionOptions_writeDryRunTable(t *testing.T) {
	t.Parallel()

	t.Run("nil writer", func(t *testing.T) {
		t.Parallel()
		opts := &SolutionOptions{}
		err := opts.writeDryRunTable(context.Background(), &dryrun.Report{})
		assert.NoError(t, err)
	})

	t.Run("with action plan", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
		cliParams := settings.NewCliParams()
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{}
		report := &dryrun.Report{
			Solution:    "my-solution",
			Version:     "2.0.0",
			HasWorkflow: true,
			ActionPlan: []dryrun.WhatIfAction{
				{
					Name:         "deploy",
					Phase:        0,
					WhatIf:       "Would deploy the application",
					When:         "env == 'prod'",
					Dependencies: []string{"build"},
				},
			},
		}

		err := opts.writeDryRunTable(ctx, report)
		assert.NoError(t, err)
		output := buf.String()
		assert.Contains(t, output, "Dry run:")
		assert.Contains(t, output, "my-solution")
		assert.Contains(t, output, "deploy")
		assert.Contains(t, output, "Would deploy the application")
		assert.Contains(t, output, "env == 'prod'")
		assert.Contains(t, output, "build")
	})

	t.Run("no workflow", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
		cliParams := settings.NewCliParams()
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{}
		report := &dryrun.Report{
			Solution:    "no-workflow",
			HasWorkflow: false,
		}

		err := opts.writeDryRunTable(ctx, report)
		assert.NoError(t, err)
		assert.Contains(t, buf.String(), "No workflow defined")
	})

	t.Run("with warnings", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
		cliParams := settings.NewCliParams()
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{}
		report := &dryrun.Report{
			Solution:    "warn-sol",
			HasWorkflow: true,
			Warnings:    []string{"resolver 'db' has no inputs", "action 'cleanup' unreachable"},
		}

		err := opts.writeDryRunTable(ctx, report)
		assert.NoError(t, err)
		output := buf.String()
		assert.Contains(t, output, "Warnings")
		assert.Contains(t, output, "resolver 'db' has no inputs")
	})

	t.Run("with deferred inputs and cross section refs", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
		cliParams := settings.NewCliParams()
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{}
		report := &dryrun.Report{
			Solution:    "complex",
			HasWorkflow: true,
			ActionPlan: []dryrun.WhatIfAction{
				{
					Name:               "deploy",
					Phase:              0,
					WhatIf:             "Would deploy",
					CrossSectionRefs:   []string{"build.output"},
					DeferredInputs:     map[string]string{"image": "{{build.output.image}}"},
					MaterializedInputs: map[string]any{"env": "production"},
				},
			},
		}

		err := opts.writeDryRunTable(ctx, report)
		assert.NoError(t, err)
		output := buf.String()
		assert.Contains(t, output, "build.output")
		assert.Contains(t, output, "deferred")
	})

	t.Run("with fingerprint status", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
		cliParams := settings.NewCliParams()
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{}
		report := &dryrun.Report{
			Solution:    "fp-test",
			HasWorkflow: true,
			ActionPlan: []dryrun.WhatIfAction{
				{
					Name:              "build",
					Phase:             0,
					WhatIf:            "Would compile",
					FingerprintStatus: "up-to-date",
					FingerprintReason: "up-to-date",
				},
				{
					Name:              "deploy",
					Phase:             1,
					WhatIf:            "Would deploy",
					FingerprintStatus: "stale",
					FingerprintReason: "sources changed",
				},
				{
					Name:   "cleanup",
					Phase:  1,
					WhatIf: "Would cleanup",
				},
			},
		}

		err := opts.writeDryRunTable(ctx, report)
		assert.NoError(t, err)
		output := buf.String()
		assert.Contains(t, output, "fingerprint: up-to-date")
		assert.Contains(t, output, "fingerprint: stale")
		assert.Contains(t, output, "sources changed")
		// cleanup has no fingerprint status — should not show fingerprint line
		assert.NotContains(t, output, "fingerprint: )")
	})

	t.Run("with multi-level nested children", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
		cliParams := settings.NewCliParams()
		w := writer.New(streams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &SolutionOptions{}
		report := &dryrun.Report{
			Solution:    "nested-parent",
			HasWorkflow: true,
			ActionPlan: []dryrun.WhatIfAction{
				{
					Name:   "deployInfra",
					Phase:  1,
					WhatIf: `Would execute solution "./child.yaml"`,
					Children: []dryrun.WhatIfAction{
						{
							Name:   "renderManifest",
							Phase:  1,
							WhatIf: "Would write file manifest.yaml",
						},
						{
							Name:         "deploySubComponent",
							Phase:        2,
							WhatIf:       `Would execute solution "./grandchild.yaml"`,
							Dependencies: []string{"renderManifest"},
							Children: []dryrun.WhatIfAction{
								{
									Name:   "applyManifest",
									Phase:  1,
									WhatIf: "Would execute command kubectl apply -f manifest.yaml",
								},
							},
						},
					},
				},
			},
		}

		err := opts.writeDryRunTable(ctx, report)
		require.NoError(t, err)
		output := buf.String()
		assert.Contains(t, output, "  [run] deployInfra: Would execute solution \"./child.yaml\"")
		assert.Contains(t, output, "    [run] renderManifest: Would write file manifest.yaml")
		assert.Contains(t, output, "    [run] deploySubComponent: Would execute solution \"./grandchild.yaml\"")
		assert.Contains(t, output, "      dependsOn: renderManifest")
		assert.Contains(t, output, "      [run] applyManifest: Would execute command kubectl apply -f manifest.yaml")
	})
}

// Benchmarks

func BenchmarkActionProgressCallback(b *testing.B) {
	var buf bytes.Buffer
	streams := &terminal.IOStreams{Out: &buf, ErrOut: &buf}
	cliParams := settings.NewCliParams()
	w := writer.New(streams, cliParams)
	cb := NewActionProgressCallback(w)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cb.OnActionStart("deploy", "")
		cb.OnActionComplete("deploy", nil)
	}
}

func BenchmarkGetActionIOStreams(b *testing.B) {
	opts := &SolutionOptions{}
	opts.Output = "json"
	opts.IOStreams = &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		opts.getActionIOStreams()
	}
}

func TestActionProgressCallback_GitHubActionsSingleActiveGroup(t *testing.T) {
	t.Parallel()

	t.Run("sequential actions wrap in group and emit error annotation after endgroup", func(t *testing.T) {
		t.Parallel()
		var outBuf, errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		w := writer.New(&terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}, cliParams)
		cb := NewActionProgressCallbackWithDialect(w, output.GitHubActionsDialect())

		cb.OnActionStart("build", "Compile")
		cb.OnActionComplete("build", nil)

		cb.OnActionStart("test", "Unit tests")
		cb.OnActionFailed("test", assert.AnError)

		lines := strings.Split(strings.TrimSpace(errBuf.String()), "\n")
		require.Equal(t, "::group::build: Compile", lines[0])
		assert.Contains(t, lines[1], "[ok] build (")
		assert.Equal(t, "::endgroup::", lines[2])
		assert.Equal(t, "::group::test: Unit tests", lines[3])
		assert.Contains(t, lines[4], "[fail] test (")
		assert.Equal(t, "::endgroup::", lines[5])
		assert.Contains(t, lines[6], "::error title=test::")
		assert.True(t, cb.PrintedFailure())
	})

	t.Run("concurrent parallel actions never emit nested group markers", func(t *testing.T) {
		t.Parallel()
		var errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		w := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &errBuf}, cliParams)
		cb := NewActionProgressCallbackWithDialect(w, output.GitHubActionsDialect())

		cb.OnActionStart("lint", "Lint")
		cb.OnActionStart("test", "Test")
		cb.OnActionComplete("test", nil)
		cb.OnActionComplete("lint", nil)

		stderr := errBuf.String()
		assert.Equal(t, 1, strings.Count(stderr, "::group::"), "parallel actions must not nest ::group::")
		assert.Equal(t, 1, strings.Count(stderr, "::endgroup::"), "::endgroup:: must close once when activeGroup finishes")
		assert.Contains(t, stderr, "[ok] lint (")
		assert.Contains(t, stderr, "[ok] test (")
	})

	t.Run("timeout closes active group and emits error annotation", func(t *testing.T) {
		t.Parallel()
		var errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		w := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &errBuf}, cliParams)
		cb := NewActionProgressCallbackWithDialect(w, output.GitHubActionsDialect())

		cb.OnActionStart("slow", "")
		cb.OnActionTimeout("slow", 5*time.Second)

		stderr := errBuf.String()
		endIdx := strings.Index(stderr, "::endgroup::")
		errIdx := strings.Index(stderr, "::error title=slow::action timed out after 5s")
		require.NotEqual(t, -1, endIdx)
		require.NotEqual(t, -1, errIdx)
		assert.Less(t, endIdx, errIdx, "::error annotation must be emitted after ::endgroup::")
	})

	t.Run("parallel sibling failure force-closes active group before emitting error annotation", func(t *testing.T) {
		t.Parallel()
		var errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		w := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &errBuf}, cliParams)
		cb := NewActionProgressCallbackWithDialect(w, output.GitHubActionsDialect())

		cb.OnActionStart("lint", "Lint")
		cb.OnActionStart("test", "Test")
		cb.OnActionFailed("test", fmt.Errorf("unit test failed"))
		cb.OnActionComplete("lint", nil)

		stderr := errBuf.String()
		endIdx := strings.Index(stderr, "::endgroup::")
		errIdx := strings.Index(stderr, "::error title=test::unit test failed")
		require.NotEqual(t, -1, endIdx)
		require.NotEqual(t, -1, errIdx)
		assert.Less(t, endIdx, errIdx, "active group must close before sibling ::error annotation")
		assert.Equal(t, 1, strings.Count(stderr, "::endgroup::"))
	})

	t.Run("sanitizes workflow command injection in banners and error lines", func(t *testing.T) {
		t.Parallel()
		var errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		w := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &errBuf}, cliParams)
		cb := NewActionProgressCallbackWithDialect(w, output.GitHubActionsDialect())

		cb.OnActionStart("step", "Desc\r\n::stop-commands::tok")
		cb.OnActionFailed("step", fmt.Errorf("line1\r::add-matcher::evil.json\n  ::error file=a.go::spoof"))

		stderr := errBuf.String()
		for _, line := range strings.Split(stderr, "\n") {
			trimmed := strings.TrimLeft(line, " \t")
			if strings.HasPrefix(trimmed, "::") {
				assert.True(t,
					strings.HasPrefix(trimmed, "::group::") ||
						strings.HasPrefix(trimmed, "::endgroup::") ||
						strings.HasPrefix(trimmed, "::error title=step::"),
					"unexpected raw workflow command on stderr line: %q", line,
				)
			}
		}
	})
}

func TestSynchronizeActionStreams_PreservesCloneAndAlignsDirectives(t *testing.T) {
	t.Parallel()

	var combined bytes.Buffer
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	base := &terminal.IOStreams{Out: &combined, ErrOut: &combined}
	w := writer.New(base, cliParams, writer.WithHumanToStderr())

	cbWriter, synced := synchronizeActionStreams(w, &provider.IOStreams{Out: &combined, ErrOut: &combined})
	require.NotNil(t, cbWriter)
	require.NotNil(t, synced)
	assert.Same(t, synced.Out, synced.ErrOut, "identical Out and ErrOut must share one synchronized writer")

	// Ordinary provider writes split across chunks remain byte-preserving.
	_, err := synced.Out.Write([]byte("prefix"))
	require.NoError(t, err)
	_, err = synced.Out.Write([]byte("::error::literal\n"))
	require.NoError(t, err)
	assert.Equal(t, "prefix::error::literal\n", combined.String())

	// Write unterminated provider output followed by an explicit CI workflow directive.
	_, err = synced.ErrOut.Write([]byte("partial stderr without newline"))
	require.NoError(t, err)
	cbWriter.PlainStderrDirective("::endgroup::")
	assert.Equal(t, "prefix::error::literal\npartial stderr without newline\n::endgroup::\n", combined.String())

	// Also works when actionStreams is nil (structured output modes).
	cbWriterNil, syncedNil := synchronizeActionStreams(w, nil)
	assert.NotNil(t, cbWriterNil)
	assert.Nil(t, syncedNil)
}

func BenchmarkActionProgressCallback_GitHubActions(b *testing.B) {
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	w := writer.New(&terminal.IOStreams{Out: io.Discard, ErrOut: io.Discard}, cliParams)
	cb := NewActionProgressCallbackWithDialect(w, output.GitHubActionsDialect())

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		cb.OnActionStart("build", "Compile binary")
		cb.OnActionComplete("build", nil)
	}
}

func TestWriteActionOutputDefault_DeterministicOrderStdoutBeforeStderrAndNoColorVerbose(t *testing.T) {
	t.Parallel()

	var outBuf, errBuf bytes.Buffer
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	cliParams.Verbose = true
	w := writer.New(&terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &SolutionOptions{
		Verbose:                true,
		progressPrintedFailure: true,
	}
	result := &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"z-cancel": {Status: action.StatusCancelled},
			"a-ok":     {Status: action.StatusSucceeded, Streamed: true},
			"b-skip":   {Status: action.StatusSkipped, SkipReason: action.SkipReasonCondition},
			"c-fail": {
				Status: action.StatusFailed,
				Error:  "exit 1",
				Results: map[string]any{
					"stdout": "unstreamed failure stdout\n",
					"stderr": "unstreamed failure stderr\n",
				},
			},
			"d-timeout": {Status: action.StatusTimeout, Error: "action timed out"},
		},
	}

	require.NoError(t, opts.writeActionOutputDefault(ctx, result))
	assert.Equal(t, "unstreamed failure stdout\n", outBuf.String())

	stderr := errBuf.String()
	assert.NotContains(t, stderr, "✓")
	assert.NotContains(t, stderr, "✗")
	assert.NotContains(t, stderr, "○")
	assert.NotContains(t, stderr, "Error [c-fail]", "duplicate Error line must be suppressed when progress callback already printed failure")
	assert.NotContains(t, stderr, "[fail] c-fail", "verbose failure status must not repeat after progress callback printed failure")
	assert.NotContains(t, stderr, "[fail] d-timeout", "verbose timeout status must not repeat after progress callback printed failure")

	idxA := strings.Index(stderr, "  [ok] a-ok")
	idxB := strings.Index(stderr, "  [skip] b-skip")
	idxZ := strings.Index(stderr, "  [cancel] z-cancel")
	assert.True(t, idxA >= 0 && idxA < idxB && idxB < idxZ,
		"non-failed actions must be rendered in deterministic sorted order: %s", stderr)

	// When progress callback did not print failures, --verbose renders all statuses in sorted order.
	outBuf.Reset()
	errBuf.Reset()
	opts.progressPrintedFailure = false
	require.NoError(t, opts.writeActionOutputDefault(ctx, result))
	stderrAll := errBuf.String()
	idxA2 := strings.Index(stderrAll, "  [ok] a-ok")
	idxB2 := strings.Index(stderrAll, "  [skip] b-skip")
	idxC2 := strings.Index(stderrAll, "  [fail] c-fail")
	idxD2 := strings.Index(stderrAll, "  [fail] d-timeout")
	idxZ2 := strings.Index(stderrAll, "  [cancel] z-cancel")
	assert.True(t, idxA2 >= 0 && idxA2 < idxB2 && idxB2 < idxC2 && idxC2 < idxD2 && idxD2 < idxZ2,
		"all actions must be rendered in deterministic sorted order when progressPrintedFailure is false: %s", stderrAll)
}

func TestActionProgressCallback_OnActionFailed_ErrfmtRedactionAndHint(t *testing.T) {
	t.Parallel()

	var errBuf bytes.Buffer
	cliParams := settings.NewCliParams()
	w := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &errBuf}, cliParams)
	cb := NewActionProgressCallbackWithDialect(w, output.PlainCIDialect())
	tracker := redact.NewTracker()
	tracker.Track("top-secret-password")
	cb.tracker = tracker

	dirErr := fmt.Errorf("action failed after 1 attempt(s): %w",
		fmt.Errorf("provider execution failed: %w",
			fmt.Errorf("directory: token=top-secret-password: %w", &fs.PathError{
				Op:   "mkdir",
				Path: "/path/output/us-east-1",
				Err:  syscall.EEXIST,
			}),
		),
	)

	cb.OnActionFailed("createRegionDirs[0]", dirErr)

	got := errBuf.String()
	assert.Contains(t, got, "✗")
	assert.Contains(t, got, "createRegionDirs[0]")
	assert.NotContains(t, got, "action failed after")
	assert.NotContains(t, got, "provider execution failed:")
	assert.NotContains(t, got, "directory:")
	assert.NotContains(t, got, "top-secret-password")
	assert.Contains(t, got, "[REDACTED]")
	assert.Contains(t, got, "Hint: target directory already exists")
	assert.Contains(t, got, "choose a different path")
}

func TestActionErrorRedactionHintsAndCIDialect(t *testing.T) {
	t.Parallel()

	t.Run("OnActionFailed and writeSanitizedActionError redact secrets surfaced via RedactedError.As hints", func(t *testing.T) {
		t.Parallel()
		secretHost := "secret-internal-registry.example.invalid"
		redactStr := func(s string) string {
			return strings.ReplaceAll(s, secretHost, redact.RedactedPlaceholder)
		}
		degraded := &catalog.AuthDegradedError{Registry: secretHost}
		redactedErr := redact.WrapRedactedError("auth failed for [REDACTED]", degraded)

		// 1. OnActionFailed scrubs hints produced by errfmt via RedactedError.As.
		var cbErrBuf bytes.Buffer
		cbWriter := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &cbErrBuf}, settings.NewCliParams())
		cb := NewActionProgressCallbackWithDialect(cbWriter, output.GitHubActionsDialect())
		cb.redactStringFn = redactStr
		cb.OnActionFailed("push", redactedErr)
		assert.NotContains(t, cbErrBuf.String(), secretHost, "OnActionFailed must redact secrets in errfmt hints")
		assert.Contains(t, cbErrBuf.String(), "Hint:")
		assert.Contains(t, cbErrBuf.String(), "[REDACTED]")

		// 2. writeSanitizedActionError scrubs hints and sanitizes GitHub Actions workflow commands.
		var topErrBuf bytes.Buffer
		topWriter := writer.New(
			&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &topErrBuf},
			settings.NewCliParams(),
			writer.WithErrorFormatter(func(_ error, _ string, _ bool) writer.FormattedError {
				return writer.FormattedError{
					Message: "failed on " + secretHost + "\n::add-mask::spoof",
					Hints:   []string{"re-login to " + secretHost + "\n::error::injected\n##[error]spoof"},
				}
			}),
		)
		writeSanitizedActionError(topWriter, redactedErr, output.GitHubActionsDialect(), redactStr)
		got := topErrBuf.String()
		assert.NotContains(t, got, secretHost, "writeSanitizedActionError must redact secrets in message and hints")
		assert.Contains(t, got, "[REDACTED]")
		for _, line := range strings.Split(got, "\n") {
			trimmed := strings.TrimLeft(line, " \t")
			assert.False(t, strings.HasPrefix(trimmed, "::"), "unexpected raw workflow command line: %q", line)
			assert.False(t, strings.HasPrefix(trimmed, "##["), "unexpected raw ##[ command line: %q", line)
		}

		// 3. Explicit WithErrorFormatter(nil) disables formatting/hints.
		var optOutBuf bytes.Buffer
		optOutWriter := writer.New(
			&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &optOutBuf},
			settings.NewCliParams(),
			writer.WithErrorFormatter(nil),
		)
		rawDirErr := fmt.Errorf("action failed after 1 attempt(s): %w", os.ErrExist)
		writeSanitizedActionError(optOutWriter, rawDirErr, output.PlainCIDialect(), nil)
		assert.Contains(t, optOutBuf.String(), "action failed after 1 attempt(s):")
		assert.NotContains(t, optOutBuf.String(), "Hint:")
	})

	t.Run("redactDisplayString masks short (<4 byte) sensitive strings and numeric scalars in hints", func(t *testing.T) {
		t.Parallel()
		solOpts := &SolutionOptions{
			sharedResolverOptions: sharedResolverOptions{
				sensitiveValues: []any{"abc", 42},
			},
		}
		ctx := context.Background()
		redactFn := func(s string) string {
			return solOpts.redactDisplayString(ctx, s)
		}

		// Short string "abc" recovered via RedactedError.As in AuthDegradedError hint.
		shortDegraded := &catalog.AuthDegradedError{Registry: "abc"}
		shortRedacted := redact.WrapRedactedError("auth failed for [REDACTED]", shortDegraded)

		var cbBuf bytes.Buffer
		cbWriter := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &cbBuf}, settings.NewCliParams())
		cb := NewActionProgressCallbackWithDialect(cbWriter, output.PlainCIDialect())
		cb.redactStringFn = redactFn
		cb.OnActionFailed("push", shortRedacted)
		assert.NotContains(t, cbBuf.String(), "abc", "short sensitive string must be scrubbed from live failure hints")
		assert.Contains(t, cbBuf.String(), "catalog login [REDACTED]")

		// Numeric scalar 42 in formatted hint via writeSanitizedActionError.
		var topBuf bytes.Buffer
		topWriter := writer.New(
			&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &topBuf},
			settings.NewCliParams(),
			writer.WithErrorFormatter(func(_ error, _ string, _ bool) writer.FormattedError {
				return writer.FormattedError{
					Message: "pin=42 rejected for abc",
					Hints:   []string{"verify pin 42 against abc"},
				}
			}),
		)
		writeSanitizedActionError(topWriter, shortRedacted, output.PlainCIDialect(), redactFn)
		got := topBuf.String()
		assert.NotContains(t, got, "42", "numeric sensitive scalar must be scrubbed from formatted error and hints")
		assert.NotContains(t, got, "abc", "short sensitive string must be scrubbed from formatted error and hints")
		assert.Contains(t, got, "[REDACTED]")
	})
}

type failingActionTestProvider struct {
	name string
	err  error
}

func (p *failingActionTestProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         p.name,
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Description:  "Failing action provider for tests",
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema:       schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"success": schemahelper.BoolProp("Action succeeded"),
			}),
		},
	}
}

func (p *failingActionTestProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return nil, p.err
}

func TestVerboseActionFailurePrintsOnceEndToEnd(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: verbose-fail-once
  version: 1.0.0
spec:
  workflow:
    actions:
      boom:
        provider: failprov
        inputs: {}
`
	solPath := filepath.Join(tmpDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	failProv := &failingActionTestProvider{
		name: "failprov",
		err:  fmt.Errorf("boom-sentinel-failure"),
	}

	t.Run("run solution --verbose prints failing action once", func(t *testing.T) {
		t.Parallel()
		var outBuf, errBuf bytes.Buffer
		streams := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.Verbose = true

		opts := &SolutionOptions{
			Verbose:       true,
			ActionTimeout: 10 * time.Second,
			CIOutput:      "none",
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  cmdflags.KvxOutputFlags{Output: "auto"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        testRegistry(failProv),
			},
		}
		opts.flagsChanged = map[string]bool{"ci-output": true}

		ctx := settings.IntoContext(context.Background(), cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		require.Error(t, opts.Run(ctx))
		assert.Equal(t, 1, strings.Count(errBuf.String(), "boom-sentinel-failure"),
			"failing action error must appear once under --verbose:\n%s", errBuf.String())
	})

	t.Run("run action --verbose prints failing action once", func(t *testing.T) {
		t.Parallel()
		var outBuf, errBuf bytes.Buffer
		streams := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.Verbose = true

		opts := &ActionOptions{
			Names:         []string{"boom"},
			Verbose:       true,
			ActionTimeout: 10 * time.Second,
			CIOutput:      "none",
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       streams,
				CliParams:       cliParams,
				File:            solPath,
				KvxOutputFlags:  cmdflags.KvxOutputFlags{Output: "auto"},
				ResolverTimeout: 10 * time.Second,
				PhaseTimeout:    30 * time.Second,
				registry:        testRegistry(failProv),
			},
		}
		opts.flagsChanged = map[string]bool{"ci-output": true}

		ctx := settings.IntoContext(context.Background(), cliParams)
		ctx = logger.WithLogger(ctx, logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

		require.Error(t, opts.Run(ctx))
		assert.Equal(t, 1, strings.Count(errBuf.String(), "boom-sentinel-failure"),
			"failing action error must appear once under run action --verbose:\n%s", errBuf.String())
	})
}

func TestExecuteResolvers_ProgressNonTTYDegradesCleanly(t *testing.T) {
	t.Parallel()

	var outBuf, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
	cliParams := settings.NewCliParams()
	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	reg, err := builtin.DefaultRegistry(ctx)
	require.NoError(t, err)

	opts := &sharedResolverOptions{
		IOStreams:       ioStreams,
		CliParams:       cliParams,
		Progress:        "auto",
		ResolverTimeout: 10 * time.Second,
		PhaseTimeout:    30 * time.Second,
	}
	sol := &solution.Solution{}
	sol.Metadata.Name = "progress-non-tty"
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"greeting": {
			Name: "greeting",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "hello"},
						},
					},
				},
			},
		},
	}

	data, _, err := opts.executeResolvers(ctx, sol, sol.Spec.ResolversToSlice(), nil, reg)
	require.NoError(t, err)
	assert.Equal(t, "hello", data["greeting"])
	assert.NotContains(t, errBuf.String(), "\x1b[", "non-TTY ErrOut must not emit raw ANSI escape sequences")

	// Explicit --progress=plain on a non-TTY buffer with color enabled must still emit zero ANSI escapes.
	errBuf.Reset()
	opts.Progress = "plain"
	dataPlain, _, err := opts.executeResolvers(ctx, sol, sol.Spec.ResolversToSlice(), nil, reg)
	require.NoError(t, err)
	assert.Equal(t, "hello", dataPlain["greeting"])
	assert.Contains(t, errBuf.String(), "greeting")
	assert.NotContains(t, errBuf.String(), "\x1b[", "non-TTY plain progress must not emit ANSI color escapes")

	// Nil IOStreams with Progress=tty must not panic.
	optsNilStreams := &sharedResolverOptions{
		IOStreams:       nil,
		CliParams:       cliParams,
		Progress:        "tty",
		ResolverTimeout: 10 * time.Second,
		PhaseTimeout:    30 * time.Second,
	}
	dataNil, _, err := optsNilStreams.executeResolvers(ctx, sol, sol.Spec.ResolversToSlice(), nil, reg)
	require.NoError(t, err)
	assert.Equal(t, "hello", dataNil["greeting"])
}

func TestSolutionAndActionDynamicHelp(t *testing.T) {
	tmpDir := t.TempDir()
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: demo-help-solution
  version: 1.0.0
spec:
  resolvers:
    environment:
      type: string
      description: Target environment
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
          - provider: static
            inputs:
              value: dev
  workflow:
    actions:
      deploy:
        description: Deploy the service
        provider: message
        inputs:
          message: deploying
`
	actionsYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: demo-actions-file
  version: 1.0.0
spec:
  resolvers:
    target:
      type: string
      description: Build target
      resolve:
        with:
          - provider: parameter
            inputs:
              key: target
          - provider: static
            inputs:
              value: all
  workflow:
    actions:
      lint:
        description: Run project linters
        provider: message
        inputs:
          message: linting
`
	solPath := filepath.Join(tmpDir, "solution.yaml")
	actPath := filepath.Join(tmpDir, "actions.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
	require.NoError(t, os.WriteFile(actPath, []byte(actionsYAML), 0o600))

	t.Run("run solution --help auto-discovers solution.yaml and handles StringSlice -a", func(t *testing.T) {
		t.Chdir(tmpDir)
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(settings.NewCliParams(), ioStreams, "scafctl/run")
		var helpBuf bytes.Buffer
		cmd.SetOut(&helpBuf)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"-a", "deploy", "--help"})
		require.NoError(t, cmd.Execute())

		out := helpBuf.String()
		assert.Contains(t, out, "Solution Resolvers (demo-help-solution):")
		assert.Contains(t, out, "environment")
		assert.Contains(t, out, "Solution Actions (demo-help-solution):")
		assert.Contains(t, out, "deploy")
		assert.NotContains(t, out, "demo-actions-file", "run solution uses DiscoveryModeSolution and skips actions.yaml")
	})

	t.Run("run solution -f explicit file renders parameters and actions", func(t *testing.T) {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(settings.NewCliParams(), ioStreams, "scafctl/run")
		var helpBuf bytes.Buffer
		cmd.SetOut(&helpBuf)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"-f", solPath, "--help"})
		require.NoError(t, cmd.Execute())

		out := helpBuf.String()
		assert.Contains(t, out, "Solution Resolvers (demo-help-solution):")
		assert.Contains(t, out, "Solution Actions (demo-help-solution):")
	})

	t.Run("run action --help auto-discovers actions.yaml first and supports positional action name", func(t *testing.T) {
		t.Chdir(tmpDir)
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandAction(settings.NewCliParams(), ioStreams, "scafctl/run")
		var helpBuf bytes.Buffer
		cmd.SetOut(&helpBuf)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"lint", "--help"})
		require.NoError(t, cmd.Execute())

		out := helpBuf.String()
		assert.Contains(t, out, "Solution Resolvers (demo-actions-file):")
		assert.Contains(t, out, "target")
		assert.Contains(t, out, "Solution Actions (demo-actions-file):")
		assert.Contains(t, out, "lint")
	})

	t.Run("run action -f explicit solution renders its resolvers and actions", func(t *testing.T) {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandAction(settings.NewCliParams(), ioStreams, "scafctl/run")
		var helpBuf bytes.Buffer
		cmd.SetOut(&helpBuf)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"-f", solPath, "--help"})
		require.NoError(t, cmd.Execute())

		out := helpBuf.String()
		assert.Contains(t, out, "Solution Resolvers (demo-help-solution):")
		assert.Contains(t, out, "Solution Actions (demo-help-solution):")
	})

	t.Run("run solution rejects invalid positional refs and extra positional args silently on --help", func(t *testing.T) {
		t.Chdir(tmpDir)
		// Local path passed positionally (must use -f) produces standard help without crashing or leaking auto-discovered solution.
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmdLocal := CommandSolution(settings.NewCliParams(), ioStreams, "scafctl/run")
		var bufLocal bytes.Buffer
		cmdLocal.SetOut(&bufLocal)
		cmdLocal.SetErr(&bytes.Buffer{})
		cmdLocal.SetArgs([]string{"./solution.yaml", "--help"})
		require.NoError(t, cmdLocal.Execute())
		assert.NotContains(t, bufLocal.String(), "Solution Resolvers (demo-help-solution):")

		// Multiple positional names are rejected cleanly on --help.
		cmdMulti := CommandSolution(settings.NewCliParams(), ioStreams, "scafctl/run")
		var bufMulti bytes.Buffer
		cmdMulti.SetOut(&bufMulti)
		cmdMulti.SetErr(&bytes.Buffer{})
		cmdMulti.SetArgs([]string{"app-one", "app-two", "--help"})
		require.NoError(t, cmdMulti.Execute())
		assert.NotContains(t, bufMulti.String(), "Solution Resolvers (demo-help-solution):")
	})

	t.Run("hasActionFlag supports StringSlice --action flag on run solution", func(t *testing.T) {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(settings.NewCliParams(), ioStreams, "scafctl/run")
		require.NoError(t, cmd.Flags().Parse([]string{"-a", "deploy"}))
		assert.True(t, hasActionFlag(cmd, nil))
	})

	t.Run("loadHelpSolutionWithConfig returns nil on canceled context", func(t *testing.T) {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandSolution(settings.NewCliParams(), ioStreams, "scafctl/run")
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.Nil(t, loadHelpSolutionWithConfig(canceledCtx, cmd, ioStreams, []string{"-f", solPath}, solutionRunHelpConfig))
	})

	t.Run("loadHelpSolutionWithConfig bounds open stdin pipes without hanging", func(t *testing.T) {
		// 1. Open OS pipe (simulating `sleep 60 | scafctl run solution -f - --help`).
		rFile, wFile, err := os.Pipe()
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = wFile.Close()
			_ = rFile.Close()
		})

		ioStreams := &terminal.IOStreams{In: rFile, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}}
		cmd := CommandSolution(settings.NewCliParams(), ioStreams, "scafctl/run")
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()

		start := time.Now()
		got := loadHelpSolutionWithConfig(ctx, cmd, ioStreams, []string{"-f", "-"}, solutionRunHelpConfig)
		assert.Nil(t, got)
		assert.Less(t, time.Since(start), 2*time.Second, "open OS pipe must time out promptly during --help")

		// 2. Open io.PipeReader also unblocks cleanly on timeout.
		pr, pw := io.Pipe()
		t.Cleanup(func() {
			_ = pw.Close()
			_ = pr.Close()
		})
		ioStreamsPipe := &terminal.IOStreams{In: pr, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}}
		cmdPipe := CommandSolution(settings.NewCliParams(), ioStreamsPipe, "scafctl/run")
		ctxPipe, cancelPipe := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancelPipe()

		startPipe := time.Now()
		gotPipe := loadHelpSolutionWithConfig(ctxPipe, cmdPipe, ioStreamsPipe, []string{"-f", "-"}, solutionRunHelpConfig)
		assert.Nil(t, gotPipe)
		assert.Less(t, time.Since(startPipe), 2*time.Second, "open io.PipeReader must time out promptly during --help")

		// 3. Wrapped open pipe (io.NopCloser(bufio.NewReader(openPipe)) and io.NopCloser(openOSPipe))
		// implements io.WriterTo but must be skipped rather than blocking past the deadline.
		prBuf, pwBuf := io.Pipe()
		t.Cleanup(func() {
			_ = pwBuf.Close()
			_ = prBuf.Close()
		})
		ioStreamsWrapped := &terminal.IOStreams{
			In:     io.NopCloser(bufio.NewReader(prBuf)),
			Out:    &bytes.Buffer{},
			ErrOut: &bytes.Buffer{},
		}
		cmdWrapped := CommandSolution(settings.NewCliParams(), ioStreamsWrapped, "scafctl/run")
		ctxWrapped, cancelWrapped := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancelWrapped()

		startWrapped := time.Now()
		gotWrapped := loadHelpSolutionWithConfig(ctxWrapped, cmdWrapped, ioStreamsWrapped, []string{"-f", "-"}, solutionRunHelpConfig)
		assert.Nil(t, gotWrapped)
		assert.Less(t, time.Since(startWrapped), 2*time.Second, "wrapped open pipe must not hang during --help")

		ioStreamsWrappedOS := &terminal.IOStreams{
			In:     io.NopCloser(rFile),
			Out:    &bytes.Buffer{},
			ErrOut: &bytes.Buffer{},
		}
		cmdWrappedOS := CommandSolution(settings.NewCliParams(), ioStreamsWrappedOS, "scafctl/run")
		startWrappedOS := time.Now()
		gotWrappedOS := loadHelpSolutionWithConfig(ctxWrapped, cmdWrappedOS, ioStreamsWrappedOS, []string{"-f", "-"}, solutionRunHelpConfig)
		assert.Nil(t, gotWrappedOS)
		assert.Less(t, time.Since(startWrappedOS), 2*time.Second, "io.NopCloser(openOSPipe) must not hang during --help")

		// 4. Redirected regular file (`< solution.yaml`) and io.NopCloser(bytes.NewReader) load normally.
		regFile, err := os.Open(solPath)
		require.NoError(t, err)
		t.Cleanup(func() { _ = regFile.Close() })

		ioStreamsReg := &terminal.IOStreams{In: regFile, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}}
		cmdReg := CommandSolution(settings.NewCliParams(), ioStreamsReg, "scafctl/run")
		loaded := loadHelpSolutionWithConfig(context.Background(), cmdReg, ioStreamsReg, []string{"-f", "-"}, solutionRunHelpConfig)
		require.NotNil(t, loaded)
		assert.Equal(t, "demo-help-solution", loaded.Metadata.Name)

		ioStreamsMem := &terminal.IOStreams{
			In:     io.NopCloser(bytes.NewReader([]byte(solYAML))),
			Out:    &bytes.Buffer{},
			ErrOut: &bytes.Buffer{},
		}
		cmdMem := CommandSolution(settings.NewCliParams(), ioStreamsMem, "scafctl/run")
		loadedMem := loadHelpSolutionWithConfig(context.Background(), cmdMem, ioStreamsMem, []string{"-f", "-"}, solutionRunHelpConfig)
		require.NotNil(t, loadedMem)
		assert.Equal(t, "demo-help-solution", loadedMem.Metadata.Name)
	})
}
