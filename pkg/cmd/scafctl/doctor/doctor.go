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

	"charm.land/lipgloss/v2"
	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/doctor"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/styles"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/oakwood-commons/scafctl/pkg/update"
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

// Option configures CommandDoctor.
type Option func(*Options)

// WithCustomChecks appends embedder-registered diagnostic checks to CommandDoctor.
func WithCustomChecks(checks ...doctor.Check) Option {
	return func(o *Options) {
		o.CustomChecks = append(o.CustomChecks, checks...)
	}
}

// WithUpdateConfig configures online CLI version freshness checks for CommandDoctor.
func WithUpdateConfig(cfg *update.Config) Option {
	return func(o *Options) {
		o.UpdateConfig = cfg
	}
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
	Problems     bool
	CustomChecks []doctor.Check
	UpdateConfig *update.Config

	// DomainRunner overrides doctor.Run in unit tests when non-nil.
	DomainRunner func(ctx context.Context, opts doctor.Options) ([]doctor.CheckResult, error)

	flags.KvxOutputFlags
}

// CommandDoctor creates the top-level 'doctor' command (aliased as 'diagnose').
func CommandDoctor(cliParams *settings.Run, ioStreams *terminal.IOStreams, binaryName string, cmdOpts ...Option) *cobra.Command {
	opts := &Options{
		IOStreams: ioStreams,
		CliParams: cliParams,
	}
	for _, opt := range cmdOpts {
		if opt != nil {
			opt(opts)
		}
	}
	opts.CustomChecks = slices.Clone(opts.CustomChecks)

	binName := binaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}
	if binName == "" {
		binName = settings.CliBinaryName
	}
	validCats := strings.Join(doctor.ValidCategories(opts.CustomChecks), ", ")

	cCmd := &cobra.Command{
		Use:     "doctor",
		Aliases: []string{"diagnose"},
		Short:   "Run end-to-end environment and setup diagnostics",
		Long: strings.ReplaceAll(heredoc.Docf(`
			Run categorized read-only health checks across your local scafctl setup
			and print full details plus copy-pasteable remediation commands for any
			warnings or failures. Also available via the 'scafctl diagnose' alias.

			Categories (--category, comma-separated or repeated): %s
			  - cli      Binary version, PATH shadowing, release freshness, and credential-helper shims
			  - config   config.yaml validity, proxy/CA environment, and XDG directory permissions
			  - secrets  Master-key accessibility, keyring backend, and master.key 0600 permissions
			  - auth     Registered auth handlers, cached token validity, env vars, and clock skew
			  - catalog  Configured catalog syntax, signature policy, effective OCI credentials, and registry reachability
			  - plugins  Cached plugin OS/arch match, cache hygiene, available updates, and solution.lock
			  - mcp      Workspace and user MCP harness config entries for 'scafctl mcp serve'

			Exit codes:
			  0  All checks passed (or only info/warnings when --strict is not set)
			  2  One or more checks failed (or warned when --strict is set)
			  3  Invalid CLI arguments or unknown --category
		`, validCats), settings.CliBinaryName, binName),
		Example: strings.ReplaceAll(heredoc.Doc(`
			  # Run full environment diagnostics (or 'scafctl diagnose')
			  scafctl doctor

			  # Show only warnings and failures
			  scafctl doctor --problems

			  # Skip network checks (CLI version freshness, clock skew, catalogs, plugin updates)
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
			if cfgFlag := cCmd.Flag("config"); cfgFlag != nil && cfgFlag.Value.String() != "" {
				opts.ConfigPath = cfgFlag.Value.String()
			} else if cfgFlag := cCmd.Root().Flag("config"); cfgFlag != nil && cfgFlag.Value.String() != "" {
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
	cCmd.Flags().BoolVar(&opts.Offline, "offline", false, "Skip network-dependent checks (CLI version freshness, clock skew, remote catalogs, plugin updates)")
	cCmd.Flags().StringSliceVar(&opts.Categories, "category", nil, fmt.Sprintf("Scope checks to one or more categories, comma-separated or repeated (%s)", validCats))
	cCmd.Flags().BoolVar(&opts.Strict, "strict", false, "Treat warnings as failures (exit non-zero on warn)")
	cCmd.Flags().BoolVar(&opts.Problems, "problems", false, "Show only warnings and failures")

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
		UpdateConfig:    o.UpdateConfig,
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
	if o.Problems {
		problemRows := make([]doctor.CheckResult, 0)
		for _, r := range displayResults {
			if r.Status == doctor.StatusWarn || r.Status == doctor.StatusFail {
				problemRows = append(problemRows, r)
			}
		}
		displayResults = problemRows
	}
	hadWhere := kvxOpts.Where != ""
	if hadWhere {
		filtered, filterErr := kvx.FilterSliceWhere(kvxOpts.Where, displayResults, func(r doctor.CheckResult) any {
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
	isDefaultChecklist := kvx.IsAutoFormat(kvxOpts.Format) && !kvxOpts.Interactive && kvxOpts.Expression == ""
	isHumanTable := !isDefaultChecklist && !kvxOpts.Interactive && kvxOpts.Format != kvx.OutputFormatTree && kvxOpts.Format != kvx.OutputFormatTest && !kvx.IsDiagramFormat(kvxOpts.Format) && !kvx.IsStructuredFormat(kvxOpts.Format) && !kvx.IsQuietFormat(kvxOpts.Format) && kvxOpts.Expression == ""
	if !isQuiet || kvx.IsStructuredFormat(kvxOpts.Format) || kvxOpts.Expression != "" {
		if isDefaultChecklist {
			if o.Problems && !hadWhere && len(displayResults) == 0 {
				if w != nil {
					infoSuffix := ""
					if summary.Info > 0 {
						infoSuffix = fmt.Sprintf(", %d info", summary.Info)
					}
					w.Successf("No problems found (%d passed%s).", summary.Passed, infoSuffix)
				}
			} else {
				checklistNoColor := noColor || settings.IsNoColorEnv() || (w != nil && w.NoColor()) || !ioStreams.ColorEnabled || !kvx.IsTerminal(ioStreams.Out)
				renderDoctorChecklist(w, displayResults, displaySummary, o.Strict, checklistNoColor)
			}
		} else {
			if writeErr := kvxOpts.Write(displayResults); writeErr != nil {
				return writeErr
			}

			// Preserve untruncated details and copy-pasteable -> Remediation hints below explicit human tables.
			if w != nil && isHumanTable {
				renderDoctorRemediationHints(w, displayResults)
			}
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

const maxChecklistCheckWidth = 32

func doctorStatusGlyph(status doctor.Status, noColor bool) string {
	switch status {
	case doctor.StatusPass:
		if noColor {
			return "✓"
		}
		return styles.SuccessStyle.Padding(0).Render("✓")
	case doctor.StatusInfo:
		if noColor {
			return "·"
		}
		return styles.InfoStyle.Padding(0).Render("·")
	case doctor.StatusWarn:
		if noColor {
			return "!"
		}
		return styles.WarningStyle.Padding(0).Bold(true).Render("!")
	case doctor.StatusFail:
		if noColor {
			return "✗"
		}
		return styles.ErrorStyle.Padding(0).Render("✗")
	default:
		if noColor {
			return "!"
		}
		return styles.WarningStyle.Padding(0).Bold(true).Render("!")
	}
}

func renderDoctorChecklist(w *writer.Writer, results []doctor.CheckResult, summary doctor.Summary, strict, noColor bool) {
	if w == nil {
		return
	}

	var categories []string
	grouped := make(map[string][]doctor.CheckResult)
	maxCheckWidth := 0
	for _, r := range results {
		cat := r.Category
		if cat == "" {
			cat = doctor.CategoryCustom
		}
		if _, exists := grouped[cat]; !exists {
			categories = append(categories, cat)
		}
		grouped[cat] = append(grouped[cat], r)
		if cw := lipgloss.Width(r.Check); cw > maxCheckWidth {
			maxCheckWidth = cw
		}
	}
	if maxCheckWidth > maxChecklistCheckWidth {
		maxCheckWidth = maxChecklistCheckWidth
	}

	for i, cat := range categories {
		if i > 0 {
			w.Dataln("")
		}
		catHeader := cat
		if !noColor {
			catHeader = styles.SectionHeaderStyle.Padding(0).Render(cat)
		}
		w.Dataln(catHeader)

		for _, r := range grouped[cat] {
			glyph := doctorStatusGlyph(r.Status, noColor)
			checkWidth := lipgloss.Width(r.Check)
			pad := maxCheckWidth - checkWidth
			if pad < 0 {
				pad = 0
			}
			// Column alignment: "  " (2) + glyph (1) + " " (1) + check + pad + "  " (2).
			msgCol := max(maxCheckWidth, checkWidth) + 6
			indent := strings.Repeat(" ", msgCol)

			if r.Message == "" {
				w.Dataln(fmt.Sprintf("  %s %s", glyph, r.Check))
			} else {
				msgLines := strings.Split(strings.ReplaceAll(r.Message, "\r\n", "\n"), "\n")
				if msgLines[0] == "" {
					w.Dataln(fmt.Sprintf("  %s %s", glyph, r.Check))
				} else {
					w.Dataln(fmt.Sprintf("  %s %s%s  %s", glyph, r.Check, strings.Repeat(" ", pad), msgLines[0]))
				}
				for _, extra := range msgLines[1:] {
					if extra == "" {
						w.Dataln("")
						continue
					}
					w.Dataln(indent + extra)
				}
			}
			if r.Remediation != "" && (r.Status == doctor.StatusWarn || r.Status == doctor.StatusFail) {
				remLines := strings.Split(strings.ReplaceAll(r.Remediation, "\r\n", "\n"), "\n")
				arrow := "->"
				if !noColor {
					arrow = styles.VerboseStyle.Padding(0).Render("->")
				}
				w.Dataln(fmt.Sprintf("%s%s %s", indent, arrow, remLines[0]))
				remContIndent := indent + "   "
				for _, extra := range remLines[1:] {
					if extra == "" {
						w.Dataln("")
						continue
					}
					w.Dataln(remContIndent + extra)
				}
			}
		}
	}

	if len(categories) > 0 {
		w.Dataln("")
	}
	w.Dataln(formatDoctorSummary(summary, strict))
}

func renderDoctorRemediationHints(w *writer.Writer, results []doctor.CheckResult) {
	var hints []doctor.CheckResult
	for _, r := range results {
		if r.Status == doctor.StatusWarn || r.Status == doctor.StatusFail {
			hints = append(hints, r)
		}
	}
	if len(hints) == 0 {
		return
	}
	w.Plainln("")
	w.Plainln("Remediation:")
	for _, r := range hints {
		w.Plainlnf("  %s / %s (%s)", r.Category, r.Check, r.Status)
		if r.Message != "" {
			w.Plainlnf("     %s", r.Message)
		}
		if r.Remediation != "" {
			w.Plainlnf("     -> %s", r.Remediation)
		}
	}
}
