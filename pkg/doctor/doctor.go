// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"runtime"
	"slices"

	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/update"
)

type runner struct {
	opts              Options
	binName           string
	workDir           string
	homeDir           string
	goos              string
	goarch            string
	inspectExecutable func(binaryName string) (update.ExecutableInfo, error)
	lookPath          func(file string) (string, error)
	lookupEnv         func(key string) (string, bool)
	secretsStoreCheck func(binaryName string, requireSecureKeyring bool) diagnose.Check
}

func newRunner(ctx context.Context, opts Options) *runner {
	binName := opts.BinaryName
	if binName == "" {
		binName = settings.BinaryNameFromContext(ctx)
	}
	binName = settings.SanitizeBinaryName(binName)

	workDir := opts.WorkDir
	if workDir == "" {
		if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
			workDir = cwd
		} else if wd, err := os.Getwd(); err == nil {
			workDir = wd
		}
	}

	homeDir := opts.HomeDir
	if homeDir == "" {
		if hd, err := paths.HomeDir(); err == nil {
			homeDir = hd
		}
	}

	inspectFn := opts.InspectExecutable
	if inspectFn == nil {
		inspectFn = update.InspectExecutable
	}

	lookPathFn := opts.LookPath
	if lookPathFn == nil {
		lookPathFn = exec.LookPath
	}

	lookupEnvFn := opts.LookupEnv
	if lookupEnvFn == nil {
		lookupEnvFn = os.LookupEnv
	}

	secretsFn := opts.SecretsStoreCheck
	if secretsFn == nil {
		secretsFn = diagnose.RunSecretsStoreCheckFor
	}

	return &runner{
		opts:              opts,
		binName:           binName,
		workDir:           workDir,
		homeDir:           homeDir,
		goos:              cmp.Or(opts.GOOS, runtime.GOOS),
		goarch:            cmp.Or(opts.GOARCH, runtime.GOARCH),
		inspectExecutable: inspectFn,
		lookPath:          lookPathFn,
		lookupEnv:         lookupEnvFn,
		secretsStoreCheck: secretsFn,
	}
}

func (r *runner) httpClient(ctx context.Context) diagnose.HTTPDoer {
	if r.opts.HTTPClient != nil {
		return r.opts.HTTPClient
	}
	return httpc.FetchClient(ctx)
}

// Run executes all configured diagnostic checks (or only the selected categories)
// and returns a non-nil slice of CheckResult rows in canonical order.
func Run(ctx context.Context, opts Options) ([]CheckResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	selectedCategories, err := NormalizeCategories(opts.Category, opts.Categories, opts.CustomChecks)
	if err != nil {
		return nil, err
	}

	r := newRunner(ctx, opts)
	results := make([]CheckResult, 0, 16)

	builtinGroups := []struct {
		category string
		fn       func(context.Context, *runner) []CheckResult
	}{
		{category: CategoryCLI, fn: runCLIChecks},
		{category: CategoryConfig, fn: runConfigChecks},
		{category: CategorySecrets, fn: runSecretsChecks},
		{category: CategoryAuth, fn: runAuthChecks},
		{category: CategoryCatalog, fn: runCatalogChecks},
		{category: CategoryPlugins, fn: runPluginChecks},
		{category: CategoryMCP, fn: runMCPChecks},
	}

	for _, g := range builtinGroups {
		if len(selectedCategories) > 0 && !slices.Contains(selectedCategories, g.category) {
			continue
		}
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		results = append(results, g.fn(ctx, r)...)
	}
	if ctx.Err() != nil {
		return results, ctx.Err()
	}

	runOpts := RunOptions{
		BinaryName: r.binName,
		Offline:    opts.Offline,
		WorkDir:    r.workDir,
		HomeDir:    r.homeDir,
	}

	for _, custom := range opts.CustomChecks {
		if custom.Run == nil {
			continue
		}
		cat := normalizeCategoryAlias(custom.Category)
		if cat == "" {
			cat = CategoryCustom
		}
		if len(selectedCategories) > 0 && !slices.Contains(selectedCategories, cat) {
			continue
		}
		if opts.Offline && custom.OnlineOnly {
			continue
		}
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		for _, item := range custom.Run(ctx, runOpts) {
			if item.Category == "" {
				item.Category = cat
			} else {
				item.Category = normalizeCategoryAlias(item.Category)
			}
			if item.Check == "" {
				item.Check = cmp.Or(custom.Name, "custom check")
			}
			switch item.Status {
			case StatusPass, StatusInfo, StatusWarn, StatusFail:
			case "":
				item.Status = StatusPass
			default:
				item.Status = StatusWarn
			}
			results = append(results, item)
		}
	}
	if ctx.Err() != nil {
		return results, ctx.Err()
	}

	if tracker := redact.FromContext(ctx); tracker != nil {
		for i := range results {
			results[i].Message = tracker.RedactString(results[i].Message)
			results[i].Remediation = tracker.RedactString(results[i].Remediation)
		}
	}

	return results, nil
}
