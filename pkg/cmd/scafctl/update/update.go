// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package update provides the thin CLI wiring for the top-level 'update'
// (alias 'upgrade') self-update command.
package update

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/spf13/cobra"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	pkgupdate "github.com/oakwood-commons/scafctl/pkg/update"
)

//go:embed update_list_schema.json
var updateListSchemaJSON []byte

var updateListColumnOrder = []string{
	"version",
	"installed",
	"prerelease",
	"publishedAt",
	"url",
}

var updateListColumnHints = map[string]tui.ColumnHint{
	"version":     {DisplayName: "Version", MaxWidth: 24, Priority: 20, Required: true},
	"installed":   {DisplayName: "Installed", MaxWidth: 10, Priority: 18, Required: true},
	"prerelease":  {DisplayName: "Pre-Release", MaxWidth: 12, Priority: 12},
	"publishedAt": {DisplayName: "Published", MaxWidth: 14, Priority: 14},
	"url":         {DisplayName: "URL", MaxWidth: 24, Priority: 8, Flex: true},
	"tag":         {Hidden: true},
	"notes":       {Hidden: true},
}

// Options holds CLI flag state and dependencies for CommandUpdate.
type Options struct {
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run
	BinaryName string
	Config     *pkgupdate.Config

	Check      bool
	List       bool
	Version    string
	PreRelease bool
	Rollback   bool
	DryRun     bool
	Yes        bool
	Force      bool

	flags.KvxOutputFlags

	updaterOpts []pkgupdate.UpdaterOption
}

// CommandUpdate builds the top-level 'update' (alias 'upgrade') cobra.Command.
func CommandUpdate(cliParams *settings.Run, ioStreams *terminal.IOStreams, binaryName string, cfg *pkgupdate.Config) *cobra.Command {
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}
	opts := &Options{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		BinaryName: binaryName,
		Config:     cfg,
	}

	cCmd := &cobra.Command{
		Use:     "update",
		Aliases: []string{"upgrade"},
		Short:   fmt.Sprintf("Check for updates or upgrade %s in place", binaryName),
		Long: heredoc.Docf(`
			Check for newer releases, list available versions, roll back a prior upgrade,
			or atomically upgrade %s in place with cryptographic checksum and Sigstore verification.

			By default, automatic updates stay within the currently installed major version
			to avoid unexpected breaking changes; when a newer major version exists, it is
			reported without installing automatically. Pass --version <ver> to explicitly
			target any release, including older versions, pre-releases, or newer major
			versions, without needing --force.

			Installations managed by Homebrew, Winget, Nix, or Snap are detected automatically
			before downloading and display the appropriate package-manager upgrade command
			unless --force is specified.
		`, binaryName),
		Example: heredoc.Docf(`
			# Check whether a newer version is available
			%[1]s update --check

			# List available releases interactively
			%[1]s update --list -i

			# Upgrade to the latest release without confirmation prompt
			%[1]s update --yes

			# Preview upgrading to a specific version without modifying disk
			%[1]s update --version 1.2.0 --dry-run

			# Restore the previous binary backed up during the last update
			%[1]s update --rollback --yes
		`, binaryName),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.AppName = binaryName
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			ctx = settings.IntoContext(ctx, cliParams)

			w := writer.FromContext(ctx)
			if w == nil {
				w = writer.New(ioStreams, cliParams)
				ctx = writer.WithWriter(ctx, w)
			}
			if input.FromContext(ctx) == nil {
				ctx = input.WithInput(ctx, input.New(ioStreams, cliParams).WithContext(ctx))
			}

			return opts.Run(ctx)
		},
	}

	cCmd.Flags().BoolVar(&opts.Check, "check", false, "Check whether a newer version is available and exit without modifying disk")
	cCmd.Flags().BoolVar(&opts.List, "list", false, "List available versions matching any configured constraint")
	cCmd.Flags().StringVar(&opts.Version, "version", "", "Install or check a specific release version (supports older, pre-release, or next-major releases)")
	cCmd.Flags().BoolVar(&opts.PreRelease, "pre-release", false, "Include pre-release versions (alpha, beta, rc)")
	cCmd.Flags().BoolVar(&opts.Rollback, "rollback", false, "Restore the previous binary backed up during the last update")
	cCmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Resolve target version, verify ownership and write permissions, and report planned actions")
	cCmd.Flags().BoolVarP(&opts.Yes, "yes", "y", false, "Skip interactive confirmation prompt")
	cCmd.Flags().BoolVar(&opts.Force, "force", false, "Reinstall current version, overwrite external package-manager installs, or override implicit downgrade protection")
	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)

	return cCmd
}

// Run validates flag combinations, executes the requested update operation via
// pkg/update, and renders structured or human output while keeping all prompts
// and progress strictly on stderr.
func (o *Options) Run(ctx context.Context) error {
	w := writer.FromContext(ctx)
	if w == nil {
		w = writer.New(o.IOStreams, o.CliParams)
	}
	stderrW := w.Clone(writer.WithHumanToStderr())

	if err := o.validateFlags(); err != nil {
		stderrW.WriteError(err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if o.Config == nil || o.Config.Disabled {
		err := fmt.Errorf("self-update is disabled for %s", o.BinaryName)
		stderrW.WriteError(err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	updater, err := o.buildUpdater(ctx, stderrW)
	if err != nil {
		stderrW.WriteError(err)
		return exitcode.WithCode(err, exitcode.ConfigError)
	}

	switch {
	case o.List:
		return o.runList(ctx, stderrW, updater)
	case o.Check:
		return o.runCheck(ctx, w, stderrW, updater)
	case o.Rollback:
		return o.runRollback(ctx, w, stderrW, updater)
	default:
		return o.runUpdate(ctx, w, stderrW, updater)
	}
}

func (o *Options) validateFlags() error {
	if o.Rollback {
		if o.Check || o.List {
			return fmt.Errorf("--rollback cannot be combined with --check or --list")
		}
		if o.Version != "" {
			return fmt.Errorf("--rollback cannot be combined with --version")
		}
		if o.PreRelease {
			return fmt.Errorf("--rollback cannot be combined with --pre-release")
		}
	}
	if o.Check && o.List {
		return fmt.Errorf("--check and --list cannot be used together")
	}
	if o.Check && o.DryRun {
		return fmt.Errorf("--check and --dry-run cannot be used together (--check never modifies disk)")
	}
	if o.List && (o.Version != "" || o.DryRun) {
		return fmt.Errorf("--list cannot be combined with --version or --dry-run")
	}
	return nil
}

func (o *Options) buildUpdater(ctx context.Context, stderrW *writer.Writer) (*pkgupdate.Updater, error) {
	cfg := o.Config.Clone()
	if cfg.Backend == nil && cfg.GitHub != nil {
		cfg.Backend = pkgupdate.NewGitHubBackend(
			*cfg.GitHub,
			o.BinaryName,
			pkgupdate.WithGitHubIOStreams(o.IOStreams, o.CliParams),
		)
	}

	in := input.FromContext(ctx)
	if in == nil {
		in = input.New(o.IOStreams, o.CliParams).WithContext(ctx)
	}

	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags)
	isQuietFormat := kvx.IsQuietFormat(kvxOpts.Format)
	suppressProgress := o.isStructuredOrQuietOutput()

	uOpts := slices.Concat([]pkgupdate.UpdaterOption{
		pkgupdate.WithProgressFunc(func(msg string) {
			if !suppressProgress {
				stderrW.Step(msg)
			} else if !isQuietFormat && stderrW.VerboseEnabled() {
				stderrW.Verbose(msg)
			}
		}),
		pkgupdate.WithVerboseFunc(func(msg string) {
			if !isQuietFormat {
				stderrW.Verbose(msg)
			}
		}),
		pkgupdate.WithStatusFunc(func(msg string) func() {
			if !suppressProgress {
				return stderrW.TransientStep(msg)
			}
			if !isQuietFormat && stderrW.VerboseEnabled() {
				stderrW.Verbose(msg)
			}
			return func() {}
		}),
		pkgupdate.WithConfirmFunc(func(confirmCtx context.Context, prompt string) (bool, error) {
			return in.WithContext(confirmCtx).Confirm(
				input.NewConfirmOptions().
					WithPrompt(prompt).
					WithDefault(false).
					WithSkipCondition(o.Yes),
			)
		}),
	}, o.updaterOpts)
	return pkgupdate.NewUpdater(cfg, uOpts...)
}

func (o *Options) runList(ctx context.Context, stderrW *writer.Writer, updater *pkgupdate.Updater) error {
	entries, err := updater.ListVersions(ctx, pkgupdate.ListVersionsOptions{
		IncludePreReleases: o.PreRelease,
	})
	if err != nil {
		return reportUpdateError(stderrW, err)
	}

	kvxOpts := flags.ToKvxOutputOptions(
		&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputDisplaySchemaJSON(updateListSchemaJSON),
		kvx.WithOutputColumnOrder(updateListColumnOrder),
		kvx.WithOutputColumnHints(updateListColumnHints),
	)

	if len(entries) == 0 && !kvx.IsStructuredFormat(kvxOpts.Format) && !kvx.IsQuietFormat(kvxOpts.Format) && !kvxOpts.Interactive {
		stderrW.Info("No matching releases found.")
		return nil
	}

	if err := kvxOpts.Write(entries); err != nil {
		stderrW.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.RenderFailed)
	}
	return nil
}

func (o *Options) runCheck(ctx context.Context, w, stderrW *writer.Writer, updater *pkgupdate.Updater) error {
	res, err := updater.Check(ctx, pkgupdate.CheckOptions{
		TargetVersion:      o.Version,
		IncludePreReleases: o.PreRelease,
	})
	if err != nil {
		return reportUpdateError(stderrW, err)
	}

	if o.wantsKvxRender() {
		kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags, kvx.WithIOStreams(o.IOStreams))
		if err := kvxOpts.Write(res); err != nil {
			stderrW.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.RenderFailed)
		}
		return nil
	}

	invPrefix := o.invocationPrefix(ctx, res.BinaryName)
	if res.UpdateAvailable {
		w.Infof("A newer version of %s is available: %s -> %s", res.BinaryName, res.CurrentVersion, res.LatestVersion)
		switch {
		case res.Remediation != "":
			w.Subline(res.Remediation)
		case o.Version != "":
			w.Sublinef("Run '%s update --version %s' to upgrade.", invPrefix, res.LatestVersion)
		default:
			w.Sublinef("Run '%s update' to upgrade.", invPrefix)
		}
		writeNewerMajorNotice(w, invPrefix, res.BinaryName, res.NewerMajorVersion, res.PackageManager)
		return nil
	}

	w.Successf("%s %s is up to date (latest: %s).", res.BinaryName, res.CurrentVersion, res.LatestVersion)
	writeNewerMajorNotice(w, invPrefix, res.BinaryName, res.NewerMajorVersion, res.PackageManager)
	return nil
}

func (o *Options) runUpdate(ctx context.Context, w, stderrW *writer.Writer, updater *pkgupdate.Updater) error {
	res, err := updater.Update(ctx, pkgupdate.RunOptions{
		TargetVersion:      o.Version,
		IncludePreReleases: o.PreRelease,
		DryRun:             o.DryRun,
		SkipConfirm:        o.Yes,
		Force:              o.Force,
	})
	if err != nil {
		return reportUpdateError(stderrW, err)
	}

	return o.renderUpdateResult(ctx, w, stderrW, res)
}

func (o *Options) runRollback(ctx context.Context, w, stderrW *writer.Writer, updater *pkgupdate.Updater) error {
	res, err := updater.Rollback(ctx, pkgupdate.RollbackOptions{
		DryRun:      o.DryRun,
		SkipConfirm: o.Yes,
		Force:       o.Force,
	})
	if err != nil {
		return reportUpdateError(stderrW, err)
	}

	return o.renderUpdateResult(ctx, w, stderrW, res)
}

func (o *Options) renderUpdateResult(ctx context.Context, w, stderrW *writer.Writer, res *pkgupdate.Result) error {
	if o.wantsKvxRender() {
		kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags, kvx.WithIOStreams(o.IOStreams))
		if err := kvxOpts.Write(res); err != nil {
			stderrW.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.RenderFailed)
		}
		return nil
	}

	switch res.Status {
	case pkgupdate.StatusUpdated, pkgupdate.StatusRolledBack, pkgupdate.StatusUpToDate:
		w.Success(res.Message)
	case pkgupdate.StatusDryRun, pkgupdate.StatusCancelled:
		w.Info(res.Message)
	}
	writeNewerMajorNotice(w, o.invocationPrefix(ctx, res.BinaryName), res.BinaryName, res.NewerMajorVersion, res.PackageManager)
	return nil
}

func (o *Options) invocationPrefix(ctx context.Context, binaryName string) string {
	bin := binaryName
	if bin == "" {
		bin = o.BinaryName
	}
	cmdPrefix := settings.CommandPrefixFromContext(ctx)
	if len(cmdPrefix) == 0 && o.CliParams != nil {
		cmdPrefix = o.CliParams.CommandPrefix
	}
	return settings.InvocationPrefix(bin, cmdPrefix)
}

func writeNewerMajorNotice(w *writer.Writer, invPrefix, binaryName, newerMajor string, pkgMgr pkgupdate.PackageManager) {
	if newerMajor == "" {
		return
	}
	if pkgMgr != pkgupdate.PackageManagerNone {
		if upgradeCmd := pkgupdate.UpgradeCommand(pkgMgr, binaryName); upgradeCmd != "" {
			w.Sublinef("Note: v%s is available -- upgrade via your package manager (%s).", newerMajor, upgradeCmd)
			return
		}
		w.Sublinef("Note: v%s is available.", newerMajor)
		return
	}
	w.Sublinef("Note: v%s is available -- run '%s update --version %s' to upgrade across major versions.", newerMajor, invPrefix, newerMajor)
}

func (o *Options) wantsKvxRender() bool {
	return o.FormatExplicit || o.Interactive || o.Expression != "" || o.Where != ""
}

func (o *Options) isStructuredOrQuietOutput() bool {
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags)
	return kvx.IsStructuredFormat(kvxOpts.Format) || kvx.IsQuietFormat(kvxOpts.Format)
}

func reportUpdateError(stderrW *writer.Writer, err error) error {
	stderrW.WriteError(err)

	var extErr *pkgupdate.ExternalManagerError
	var dgErr *pkgupdate.DowngradeError
	switch {
	case errors.Is(err, fs.ErrPermission):
		return exitcode.WithCode(err, exitcode.PermissionDenied)
	case errors.Is(err, context.DeadlineExceeded):
		return exitcode.WithCode(err, exitcode.TimeoutError)
	case errors.As(err, &extErr), errors.As(err, &dgErr):
		return exitcode.WithCode(err, exitcode.ValidationFailed)
	case errors.Is(err, pkgupdate.ErrNoBackupAvailable):
		return exitcode.WithCode(err, exitcode.FileNotFound)
	case errors.Is(err, pkgupdate.ErrAuthRequired):
		return exitcode.WithCode(err, exitcode.ConfigError)
	default:
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
}
