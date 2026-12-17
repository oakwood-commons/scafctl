// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package version //nolint:revive // intentional name matching the command

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/styles"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

const (
	unableToDetermineVersion = "<unable to determine>"
	skippedLatestVersion     = "skipped"
)

// ValidOutputTypes lists the supported output formats for the version command.
var ValidOutputTypes = kvx.BaseOutputFormats()

var versionColumnOrder = []string{"version", "latestVersion", "updateRequired", "commit", "buildTime"}

var versionColumnHints = map[string]tui.ColumnHint{
	"version":        {MaxWidth: 20, Priority: 10},
	"latestVersion":  {MaxWidth: 22, Priority: 9},
	"updateRequired": {MaxWidth: 14, Priority: 8},
	"commit":         {MaxWidth: 16, Priority: 7},
	"buildTime":      {MaxWidth: 28, Priority: 6},
	"buildVersion":   {Hidden: true},
}

type GetLatestVersionFunc func(ctx context.Context) (string, error)

// Option configures CommandVersion.
type Option func(*CmdOptionsVersion)

// WithLatestVersionFunc overrides the latest-version lookup function wired into
// the version command (for example using pkg/update's configured Backend).
func WithLatestVersionFunc(fn GetLatestVersionFunc) Option {
	return func(o *CmdOptionsVersion) {
		o.GetLatestVersion = fn
	}
}

// WithDefaultOffline sets the default for --offline / --client (for example
// when remote version checks are disabled for an embedded CLI).
func WithDefaultOffline(offline bool) Option {
	return func(o *CmdOptionsVersion) {
		o.Offline = offline
	}
}

// WithComparedVersion overrides the installed version string compared against
// LatestVersion when computing updateRequired (for example an embedder's own
// VersionExtra.BuildVersion).
func WithComparedVersion(ver string) Option {
	return func(o *CmdOptionsVersion) {
		o.ComparedVersion = ver
	}
}

type CmdOptionsVersion struct {
	IOStreams        *terminal.IOStreams
	CliParams        *settings.Run
	Offline          bool
	ComparedVersion  string
	GetLatestVersion GetLatestVersionFunc
	BinaryName       string
	VersionExtra     *settings.VersionInfo
	flags.KvxOutputFlags
}

func CommandVersion(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string, versionExtra *settings.VersionInfo, opts ...Option) *cobra.Command {
	options := &CmdOptionsVersion{}
	for _, opt := range opts {
		if opt != nil {
			opt(options)
		}
	}

	cCmd := &cobra.Command{
		Use:     "version",
		Aliases: []string{"v"},
		Short:   fmt.Sprintf("Prints the %s version", path),
		Args:    cobra.NoArgs,
		RunE: func(cCmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			lgr := logger.FromContext(ctx)
			lgr.V(3).Info("Version command invoked")

			binName := settings.CliBinaryName
			if cliParams != nil && cliParams.BinaryName != "" {
				binName = cliParams.BinaryName
			}

			options.IOStreams = ioStreams
			options.CliParams = cliParams
			options.BinaryName = binName
			options.VersionExtra = versionExtra
			options.FormatExplicit = cCmd.Flags().Changed("output")
			options.AppName = binName + " version"

			// Get writer from parent context or create new one
			w := writer.FromContext(cCmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx = writer.WithWriter(ctx, w)

			err := output.ValidateCommands(args)
			if err != nil {
				w.WriteError(err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			return options.PrintVersion(ctx)
		},
		SilenceUsage: true,
	}
	flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)
	cCmd.Flags().BoolVar(&options.Offline, "offline", options.Offline, "Skip remote latest-version check")
	cCmd.Flags().BoolVar(&options.Offline, "client", options.Offline, "Skip remote latest-version check (alias for --offline)")
	return cCmd
}

func (options *CmdOptionsVersion) PrintVersion(ctx context.Context) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	if err := flags.ValidateKvxOutputFormat(options.Output); err != nil {
		if w != nil {
			w.WriteError(err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	binName := options.BinaryName
	if binName == "" {
		if options.CliParams != nil && options.CliParams.BinaryName != "" {
			binName = options.CliParams.BinaryName
		} else {
			binName = settings.CliBinaryName
		}
	}
	appName := options.AppName
	if appName == "" {
		appName = binName + " version"
	}
	noColor := options.CliParams != nil && options.CliParams.NoColor
	kvxOpts := flags.ToKvxOutputOptions(&options.KvxOutputFlags,
		kvx.WithIOStreams(options.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputColumnOrder(versionColumnOrder),
		kvx.WithOutputColumnHints(versionColumnHints),
	)

	engineVer := settings.EngineVersion()
	comparedVersion := options.ComparedVersion
	if comparedVersion == "" {
		comparedVersion = engineVer
	}

	var latestVersion string
	if options.Offline {
		latestVersion = skippedLatestVersion
	} else {
		if options.GetLatestVersion == nil {
			options.GetLatestVersion = GetLatestVersion
		}
		var err error
		latestVersion, err = options.GetLatestVersion(ctx)
		if err != nil {
			if w != nil && !kvx.IsQuietFormat(kvxOpts.Format) {
				w.WarnStderr(err.Error())
			}
			latestVersion = unableToDetermineVersion
		}
	}

	lgr = logger.WithValues(lgr, "latest_version", latestVersion, "current_version", comparedVersion)
	outOfDate := computeUpdateRequired(comparedVersion, latestVersion, lgr)
	if outOfDate {
		lgr.V(0).Info("a newer version is available, consider updating", "binary", binName)
	}
	verDetails := newVersionDetailsWithCompared(latestVersion, comparedVersion, binName, options.VersionExtra, outOfDate)

	if cmdutil.ShouldUseKvx(kvxOpts) {
		if err := cmdutil.WriteKvxResult(kvxOpts, verDetails); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		return nil
	}

	// Default -o auto: compact borderless 4-line output (plus optional embedder block).
	if w != nil {
		if options.VersionExtra != nil {
			w.Plainf("\n%s %s version %s\n", styles.SuccessStyle.Render("Embedder:"), binName, options.VersionExtra.BuildVersion)
			w.Plainf("%s  %s\n", styles.SuccessStyle.Render("  Commit:"), options.VersionExtra.Commit)
			w.Plainf("%s  %s\n\n", styles.SuccessStyle.Render("  Built:"), options.VersionExtra.BuildTime)
		}
		w.Plainf("%s        %s\n", styles.SuccessStyle.Render("Version:"), engineVer)
		w.Plainf("%s %s\n", styles.SuccessStyle.Render("Latest Version:"), verDetails["latestVersion"])
		w.Plainf("%s         %s\n", styles.SuccessStyle.Render("Commit:"), settings.VersionInformation.Commit)
		w.Plainf("%s     %s\n\n", styles.SuccessStyle.Render("Build Time:"), settings.VersionInformation.BuildTime)
	}

	return nil
}

func computeUpdateRequired(currentVersion, latestVersion string, lgr *logr.Logger) bool {
	if latestVersion == "" || latestVersion == unableToDetermineVersion || latestVersion == skippedLatestVersion {
		return false
	}
	if currentVersion == "" {
		return false
	}
	l, lErr := semver.NewVersion(strings.TrimPrefix(latestVersion, "v"))
	if lErr != nil {
		lgr.V(1).Info(fmt.Sprintf("unable to parse latest version: %v", lErr))
		return currentVersion != latestVersion
	}
	c, cErr := semver.NewVersion(strings.TrimPrefix(currentVersion, "v"))
	if cErr != nil {
		lgr.V(1).Info(fmt.Sprintf("unable to parse current version: %v", cErr))
		return currentVersion != latestVersion
	}
	return l.GreaterThan(c)
}

const latestReleaseURL = "https://api.github.com/repos/oakwood-commons/scafctl/releases/latest"

func GetLatestVersion(ctx context.Context) (string, error) {
	return getLatestVersionFromURL(ctx, latestReleaseURL)
}

func getLatestVersionFromURL(ctx context.Context, releaseURL string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	client := httpc.NewClient(&httpc.ClientConfig{
		Timeout:           5 * time.Second,
		RetryMax:          1,
		RetryWaitMin:      500 * time.Millisecond,
		RetryWaitMax:      2 * time.Second,
		EnableCache:       false,
		EnableCompression: true,
		IPPolicy:          httpc.PolicyFromContext(ctx),
		Transport:         httpc.ProxyAwareTransport(httpc.TrustedProxyFromContext(ctx)),
	})
	defer func() { _ = client.Close() }()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseURL, nil)
	if err != nil {
		return "", fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := client.Do(req) //nolint:gosec // releaseURL is latestReleaseURL or an in-package test server URL
	if err != nil {
		return "", fmt.Errorf("fetching latest release: %w", httpc.ExplainRequestError(ctx, req, err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return "", fmt.Errorf("decoding response: %w", err)
	}

	return strings.TrimPrefix(release.TagName, "v"), nil
}

func newVersionDetails(latestVersion, binaryName string, versionExtra *settings.VersionInfo) map[string]any {
	engineVer := settings.EngineVersion()
	updateReq := latestVersion != "" &&
		latestVersion != unableToDetermineVersion &&
		latestVersion != skippedLatestVersion &&
		engineVer != latestVersion
	return newVersionDetailsWithCompared(latestVersion, engineVer, binaryName, versionExtra, updateReq)
}

func newVersionDetailsWithCompared(latestVersion, _, binaryName string, versionExtra *settings.VersionInfo, updateRequired bool) map[string]any {
	engineVer := settings.EngineVersion()
	details := map[string]any{
		"version":        engineVer,
		"buildVersion":   engineVer,
		"commit":         settings.VersionInformation.Commit,
		"buildTime":      settings.VersionInformation.BuildTime,
		"latestVersion":  latestVersion,
		"updateRequired": updateRequired,
	}
	if versionExtra != nil {
		details["embedder"] = map[string]any{
			"name":         binaryName,
			"version":      versionExtra.BuildVersion,
			"buildVersion": versionExtra.BuildVersion,
			"commit":       versionExtra.Commit,
			"buildTime":    versionExtra.BuildTime,
		}
	}
	return details
}
