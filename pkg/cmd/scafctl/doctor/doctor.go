// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package doctor wires the top-level '<binary> doctor' CLI command.
package doctor

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/doctor"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

//go:embed doctor_schema.json
var doctorSchemaJSON []byte

// doctorColumnOrder omits "category" (auto-hidden by x-kvx-groupBy) and
// "remediation" (rendered untruncated as copy-pasteable -> hints below human tables).
var doctorColumnOrder = []string{"status", "check", "message"}

var doctorColumnHints = map[string]tui.ColumnHint{
	"status":      {DisplayName: "Status", MaxWidth: 6, Priority: 10, Format: "status"},
	"category":    {DisplayName: "Category", MaxWidth: 12, Priority: 9},
	"check":       {DisplayName: "Check", MaxWidth: 26, Priority: 8},
	"message":     {DisplayName: "Message", MaxWidth: 34, Priority: 7, Flex: true},
	"remediation": {DisplayName: "Remediation", MaxWidth: 24, Priority: 5, Hidden: true},
}

// Options configures the 'doctor' command execution.
type Options struct {
	BinaryName   string
	IOStreams    *terminal.IOStreams
	CliParams    *settings.Run
	ConfigPath   string
	Offline      bool
	Category     string
	Categories   []string
	Strict       bool
	CustomChecks []doctor.Check

	// DomainRunner overrides doctor.Run in unit tests when non-nil.
	DomainRunner func(ctx context.Context, opts doctor.Options) ([]doctor.CheckResult, error)

	flags.KvxOutputFlags
}

// CommandDoctor creates the top-level 'doctor' command (aliased as 'diagnose').
func CommandDoctor(cliParams *settings.Run, ioStreams *terminal.IOStreams, binaryName string, customChecks ...doctor.Check) *cobra.Command {
	opts := &Options{
		IOStreams:    ioStreams,
		CliParams:    cliParams,
		CustomChecks: slices.Clone(customChecks),
	}

	binName := binaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}
	if binName == "" {
		binName = settings.CliBinaryName
	}
	validCats := strings.Join(doctor.ValidCategories(customChecks), ", ")

	cCmd := &cobra.Command{
		Use:     "doctor",
		Aliases: []string{"diagnose"},
		Short:   "Run end-to-end environment and setup diagnostics",
		Long: strings.ReplaceAll(heredoc.Docf(`
			Run categorized read-only health checks across your local scafctl setup
			and print copy-pasteable remediation commands for any warnings or failures.
			Also available via the 'scafctl diagnose' alias.

			Categories (--category, comma-separated or repeated): %s
			  - cli      Binary version, executable path/ownership, and credential-helper shims
			  - config   config.yaml validity and XDG config/data/cache directory permissions
			  - secrets  Master-key accessibility, keyring backend, and master.key 0600 permissions
			  - auth     Registered auth handlers, cached token validity, env vars, and clock skew
			  - catalog  Configured catalog syntax, signature policy, and registry reachability
			  - plugins  Cached plugin OS/architecture match and local solution.lock consistency
			  - mcp      Workspace and user MCP harness config entries for 'scafctl mcp serve'

			Exit codes:
			  0  All checks passed (or only info/warnings when --strict is not set)
			  2  One or more checks failed (or warned when --strict is set)
			  3  Invalid CLI arguments or unknown --category
		`, validCats), settings.CliBinaryName, binName),
		Example: strings.ReplaceAll(heredoc.Doc(`
			  # Run full environment diagnostics (or 'scafctl diagnose')
			  scafctl doctor

			  # Skip network checks (clock skew and remote catalog reachability)
			  scafctl doctor --offline

			  # Scope checks to one or more categories
			  scafctl doctor --category mcp
			  scafctl doctor --category cli,mcp

			  # Fail in CI on warnings as well as errors
			  scafctl doctor --offline --strict

			  # Emit structured JSON or explore interactively
			  scafctl doctor -o json
			  scafctl doctor -i
		`), settings.CliBinaryName, binName),
		SilenceUsage: true,
		RunE: func(cCmd *cobra.Command, args []string) error {
			defer func() {
				opts.Categories = nil
				if catFlag := cCmd.Flags().Lookup("category"); catFlag != nil {
					if sv, ok := catFlag.Value.(pflag.SliceValue); ok {
						_ = sv.Replace(nil)
					}
					catFlag.Changed = false
				}
			}()

			baseCtx := cCmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			ctx, stopSignals := signal.NotifyContext(baseCtx, os.Interrupt, syscall.SIGTERM)
			defer stopSignals()

			if cliParams != nil {
				ctx = settings.IntoContext(ctx, cliParams)
			}

			opts.IOStreams = ioStreams
			opts.CliParams = cliParams
			opts.BinaryName = binName
			opts.ConfigPath = ""
			if cfgFlag := cCmd.Root().Flag("config"); cfgFlag != nil && cfgFlag.Value.String() != "" {
				opts.ConfigPath = cfgFlag.Value.String()
			}
			if cCmd.Flags().Changed("category") && len(opts.Categories) == 0 {
				opts.Categories = []string{""}
			}

			if len(args) > 0 {
				err := fmt.Errorf("unexpected argument %q; use '--category %s' to filter by category", args[0], args[0])
				if w := writer.FromContext(ctx); w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			return opts.Run(ctx)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)
	cCmd.Flags().BoolVar(&opts.Offline, "offline", false, "Skip network-dependent checks (clock skew, remote catalog reachability)")
	cCmd.Flags().StringSliceVar(&opts.Categories, "category", nil, fmt.Sprintf("Scope checks to one or more categories, comma-separated or repeated (%s)", validCats))
	cCmd.Flags().BoolVar(&opts.Strict, "strict", false, "Treat warnings as failures (exit non-zero on warn)")

	return cCmd
}

// Run executes the doctor command and renders human or kvx output.
func (o *Options) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	binName := o.BinaryName
	if binName == "" {
		if o.CliParams != nil && o.CliParams.BinaryName != "" {
			binName = o.CliParams.BinaryName
		} else {
			binName = settings.BinaryNameFromContext(ctx)
		}
	}
	if binName == "" {
		binName = settings.CliBinaryName
	}

	ioStreams := o.IOStreams
	if ioStreams == nil {
		ioStreams = &terminal.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	}

	w := writer.FromContext(ctx)
	if w == nil && o.IOStreams != nil {
		params := o.CliParams
		if params == nil {
			params = settings.NewCliParams()
			params.BinaryName = binName
		}
		w = writer.New(ioStreams, params)
		ctx = writer.WithWriter(ctx, w)
	}

	var embedderVer string
	if o.CliParams != nil {
		embedderVer = o.CliParams.EmbedderVersion
	}

	runFn := o.DomainRunner
	if runFn == nil {
		runFn = doctor.Run
	}

	results, err := runFn(ctx, doctor.Options{
		BinaryName:      binName,
		EmbedderVersion: embedderVer,
		ConfigPath:      o.ConfigPath,
		Offline:         o.Offline,
		Category:        o.Category,
		Categories:      o.Categories,
		CustomChecks:    o.CustomChecks,
	})
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		switch {
		case errors.Is(err, doctor.ErrUnknownCategory):
			return exitcode.WithCode(err, exitcode.InvalidInput)
		case errors.Is(err, context.DeadlineExceeded):
			return exitcode.WithCode(err, exitcode.TimeoutError)
		default:
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
	}
	if results == nil {
		results = make([]doctor.CheckResult, 0)
	}

	summary := doctor.Summarize(results)
	noColor := o.CliParams != nil && o.CliParams.NoColor
	kvxOptionList := []kvx.OutputOption{
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(binName + " doctor"),
		kvx.WithOutputArrayStyle(tui.ArrayStyleNone),
	}
	if o.Expression == "" {
		kvxOptionList = append(kvxOptionList,
			kvx.WithOutputDisplaySchemaJSON(doctorSchemaJSON),
			kvx.WithOutputSchemaJSON(doctorSchemaJSON),
			kvx.WithOutputColumnOrder(doctorColumnOrder),
			kvx.WithOutputColumnHints(doctorColumnHints),
		)
	}
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags, kvxOptionList...)

	displayResults := results
	displaySummary := summary
	if kvxOpts.Where != "" {
		filtered, filterErr := kvx.FilterSliceWhere(kvxOpts.Where, results, func(r doctor.CheckResult) any {
			return map[string]any{
				"status":      string(r.Status),
				"category":    r.Category,
				"check":       r.Check,
				"message":     r.Message,
				"remediation": r.Remediation,
			}
		})
		if filterErr != nil {
			return exitcode.WithCode(filterErr, exitcode.InvalidInput)
		}
		displayResults = filtered
		displaySummary = doctor.Summarize(filtered)
		kvxOpts.Where = ""
	}
	if o.Expression == "" {
		kvxOpts.SummaryFooter = formatDoctorSummary(displaySummary, o.Strict)
	}

	isQuiet := (o.CliParams != nil && o.CliParams.IsQuiet) || (w != nil && w.IsQuiet())
	if !isQuiet || kvx.IsStructuredFormat(kvxOpts.Format) || kvxOpts.Expression != "" {
		if writeErr := kvxOpts.Write(displayResults); writeErr != nil {
			return writeErr
		}

		// Preserve untruncated copy-pasteable -> Remediation hints below human tables.
		if w != nil && !kvxOpts.Interactive && kvxOpts.Format != kvx.OutputFormatTree && !kvx.IsStructuredFormat(kvxOpts.Format) && !kvx.IsQuietFormat(kvxOpts.Format) && kvxOpts.Expression == "" {
			renderDoctorRemediationHints(w, displayResults)
		}
	}

	if summary.Failed > 0 {
		err := fmt.Errorf("%d diagnostic check(s) failed", summary.Failed)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.ValidationFailed)
	}
	if o.Strict && summary.Warnings > 0 {
		err := fmt.Errorf("%d diagnostic check(s) reported warnings (--strict)", summary.Warnings)
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.ValidationFailed)
	}
	return nil
}

func formatDoctorSummary(summary doctor.Summary, strict bool) string {
	infoSuffix := ""
	if summary.Info > 0 {
		infoSuffix = fmt.Sprintf(", %d info", summary.Info)
	}
	switch {
	case summary.Failed > 0:
		return fmt.Sprintf("Doctor complete: %d failure(s), %d warning(s), %d passed%s.", summary.Failed, summary.Warnings, summary.Passed, infoSuffix)
	case summary.Warnings > 0 && strict:
		return fmt.Sprintf("Doctor complete (--strict): %d warning(s), %d passed%s.", summary.Warnings, summary.Passed, infoSuffix)
	case summary.Warnings > 0:
		return fmt.Sprintf("Doctor complete: %d warning(s), %d passed%s (0 failures).", summary.Warnings, summary.Passed, infoSuffix)
	case summary.Info > 0:
		return fmt.Sprintf("Doctor complete: %d passed, %d info (0 warnings, 0 failures).", summary.Passed, summary.Info)
	default:
		return fmt.Sprintf("Doctor complete: all %d check(s) passed.", summary.Passed)
	}
}

func renderDoctorRemediationHints(w *writer.Writer, results []doctor.CheckResult) {
	var hints []doctor.CheckResult
	for _, r := range results {
		if r.Remediation != "" && r.Status != doctor.StatusPass && r.Status != doctor.StatusInfo {
			hints = append(hints, r)
		}
	}
	if len(hints) == 0 {
		return
	}
	w.Plainln("")
	w.Plainln("Remediation:")
	for _, r := range hints {
		w.Plainlnf("  %s", r.Check)
		w.Plainlnf("     -> %s", r.Remediation)
	}
}
