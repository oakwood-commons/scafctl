// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

const masterKeyFileName = "master.key"

func runConfigChecks(ctx context.Context, r *runner) []CheckResult {
	results := make([]CheckResult, 0, 5)

	results = append(results, checkConfigurationFile(ctx, r))
	if polCheck, ok := checkProviderPolicy(ctx, r); ok {
		results = append(results, polCheck)
	}

	xdgDirs := []struct {
		name string
		path string
	}{
		{name: "xdg config dir", path: filepath.Join(paths.ConfigHome(), r.binName)},
		{name: "xdg data dir", path: filepath.Join(paths.DataHome(), r.binName)},
		{name: "xdg cache dir", path: settings.CacheDirFor(r.binName)},
	}
	for _, d := range xdgDirs {
		results = append(results, checkXDGDirectory(d.name, d.path, r.goos))
	}

	return results
}

func checkConfigurationFile(ctx context.Context, r *runner) CheckResult {
	remediation := fmt.Sprintf("%s config validate", r.binName)

	if loadErr := config.LoadErrorFromContext(ctx); loadErr != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("configuration failed to load: %v", loadErr),
			Remediation: remediation,
		}
	}

	cfgPath, cfgExists := locateConfigFile(r.opts.ConfigPath, r.binName)
	if r.opts.ConfigPath != "" && !cfgExists {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("explicit config file not found: %s", r.opts.ConfigPath),
			Remediation: fmt.Sprintf("verify --config path or run '%s config init'", r.binName),
		}
	}

	mgrOpts := config.ManagerOptionsFromContext(ctx)
	if len(mgrOpts) == 0 && r.binName != settings.CliBinaryName {
		mgrOpts = []config.ManagerOption{config.WithEnvPrefix(r.binName)}
	}

	var mgr *config.Manager
	cfg := config.FromContext(ctx)
	if cfg == nil {
		mgr = config.NewManager(cfgPath, mgrOpts...)
		loaded, err := mgr.Load()
		if err != nil {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryConfig,
				Check:       "config file",
				Message:     fmt.Sprintf("configuration failed to load: %v", err),
				Remediation: remediation,
			}
		}
		cfg = loaded
	}

	if err := cfg.Validate(); err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("configuration validation failed: %v", err),
			Remediation: remediation,
		}
	}
	for i, oc := range cfg.Auth.CustomOAuth2 {
		if err := customoauth2.ValidateConfigFor(oc, r.binName); err != nil {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryConfig,
				Check:       "config file",
				Message:     fmt.Sprintf("auth.customOAuth2[%d] validation failed: %v", i, err),
				Remediation: remediation,
			}
		}
	}
	if err := auth.ValidateAuthProfiles(cfg); err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("auth profile configuration invalid: %v", err),
			Remediation: remediation,
		}
	}

	if mgr == nil {
		mgr = config.NewManager(cfgPath, mgrOpts...)
		if _, err := mgr.Load(); err != nil {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryConfig,
				Check:       "config file",
				Message:     fmt.Sprintf("configuration failed to load: %v", err),
				Remediation: remediation,
			}
		}
	}
	if unknown := mgr.GetUnknownKeys(); len(unknown) > 0 {
		sort.Strings(unknown)
		if cfgExists {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryConfig,
				Check:       "config file",
				Message:     fmt.Sprintf("configuration loaded from %s contains unrecognized keys: %s", cfgPath, strings.Join(unknown, ", ")),
				Remediation: fmt.Sprintf("remove unrecognized keys from %s or run '%s config view'", cfgPath, r.binName),
			}
		}
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("effective configuration (config.d or base defaults) contains unrecognized keys: %s", strings.Join(unknown, ", ")),
			Remediation: fmt.Sprintf("inspect %s or run '%s config view'", filepath.Join(filepath.Dir(cfgPath), "config.d"), r.binName),
		}
	}

	if cfgExists {
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryConfig,
			Check:    "config file",
			Message:  fmt.Sprintf("valid configuration loaded from %s", cfgPath),
		}
	}
	return CheckResult{
		Status:   StatusPass,
		Category: CategoryConfig,
		Check:    "config file",
		Message:  fmt.Sprintf("no config file found (using built-in defaults; optional: '%s config init')", r.binName),
	}
}

func checkProviderPolicy(ctx context.Context, r *runner) (CheckResult, bool) {
	if config.LoadErrorFromContext(ctx) != nil {
		return CheckResult{}, false
	}

	cfg := config.FromContext(ctx)
	if cfg == nil {
		cfgPath, cfgExists := locateConfigFile(r.opts.ConfigPath, r.binName)
		if r.opts.ConfigPath != "" && !cfgExists {
			return CheckResult{}, false
		}
		mgrOpts := config.ManagerOptionsFromContext(ctx)
		if len(mgrOpts) == 0 && r.binName != settings.CliBinaryName {
			mgrOpts = []config.ManagerOption{config.WithEnvPrefix(r.binName)}
		}
		loaded, err := config.NewManager(cfgPath, mgrOpts...).Load()
		if err != nil {
			return CheckResult{}, false
		}
		cfg = loaded
	}

	if !cfg.Providers.HasRestrictions() {
		return CheckResult{}, false
	}

	var parts []string
	if len(cfg.Providers.Denied) > 0 {
		parts = append(parts, fmt.Sprintf("denied=[%s] (%s)", strings.Join(cfg.Providers.Denied, ", "), cfg.Providers.EffectiveDeniedSource()))
	}
	if len(cfg.Providers.Allowed) > 0 {
		parts = append(parts, fmt.Sprintf("allowed=[%s] (%s)", strings.Join(cfg.Providers.Allowed, ", "), cfg.Providers.EffectiveAllowedSource()))
	}
	if len(cfg.Providers.AllowedCatalogs) > 0 {
		parts = append(parts, fmt.Sprintf("allowedCatalogs=[%s] (%s)", strings.Join(cfg.Providers.AllowedCatalogs, ", "), cfg.Providers.EffectiveAllowedCatalogsSource()))
	}
	if !cfg.Providers.IsAllowExternal() {
		parts = append(parts, fmt.Sprintf("allowExternal=false (%s)", cfg.Providers.EffectiveAllowExternalSource()))
	}

	return CheckResult{
		Status:   StatusInfo,
		Category: CategoryConfig,
		Check:    "provider policy",
		Message:  "active provider restrictions: " + strings.Join(parts, "; "),
	}, true
}

func locateConfigFile(explicitPath, binaryName string) (string, bool) {
	if explicitPath != "" {
		clean := filepath.Clean(explicitPath)
		if info, err := os.Stat(clean); err == nil && info.Mode().IsRegular() {
			return explicitPath, true
		}
		return explicitPath, false
	}

	defaultPath := filepath.Join(paths.ConfigHome(), binaryName, paths.ConfigFileName)
	if info, err := os.Stat(defaultPath); err == nil && info.Mode().IsRegular() {
		return defaultPath, true
	}
	return defaultPath, false
}

func checkXDGDirectory(checkName, dir, goos string) CheckResult {
	cleanDir := filepath.Clean(dir)
	existing, collisionPath, err := findExistingAncestorDir(cleanDir)
	if collisionPath != "" {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("%s exists as a non-directory file (blocks %s)", collisionPath, cleanDir),
			Remediation: fmt.Sprintf("remove or rename %s so %s can be created as a directory", collisionPath, cleanDir),
		}
	}
	if err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("cannot inspect %s: %v", cleanDir, err),
			Remediation: fmt.Sprintf("check directory permissions on %s", filepath.Dir(cleanDir)),
		}
	}

	if rwErr := checkDirReadWrite(existing); rwErr != nil {
		permRemediation := fmt.Sprintf("chmod u+rwx %s", shellSingleQuote(existing))
		if goos == "windows" {
			permRemediation = fmt.Sprintf("check NTFS permissions on %s", existing)
		}
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("%s is not accessible for read/write (checked %s): %v", cleanDir, existing, rwErr),
			Remediation: permRemediation,
		}
	}

	if existing == cleanDir {
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryConfig,
			Check:    checkName,
			Message:  fmt.Sprintf("%s (readable and writable)", cleanDir),
		}
	}
	return CheckResult{
		Status:   StatusPass,
		Category: CategoryConfig,
		Check:    checkName,
		Message:  fmt.Sprintf("%s (not created yet; parent %s is writable)", cleanDir, existing),
	}
}

func findExistingAncestorDir(dir string) (existingDir, fileCollision string, err error) {
	cur := filepath.Clean(dir)
	for {
		info, statErr := os.Stat(cur)
		if statErr == nil {
			if !info.IsDir() {
				return "", cur, nil
			}
			return cur, "", nil
		}
		if !errors.Is(statErr, fs.ErrNotExist) && !isNotDirError(statErr) {
			return "", "", statErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", statErr
		}
		cur = parent
	}
}

func runSecretsChecks(ctx context.Context, r *runner) []CheckResult {
	results := make([]CheckResult, 0, 2)

	cfg := config.FromContext(ctx)
	requireSecure := secrets.EffectiveRequireSecureKeyring(r.binName, cfg != nil && cfg.Settings.RequireSecureKeyring)

	sc := r.secretsStoreCheck(r.binName, requireSecure)
	if sc.Status != diagnose.StatusFail && strings.HasPrefix(sc.Message, "no master key stored yet") {
		if names, listErr := secrets.ListNamesReadOnly(ctx, secrets.WithBinaryName(r.binName)); listErr != nil {
			sc.Status = diagnose.StatusFail
			sc.Message = fmt.Sprintf("no master key found and failed to inspect encrypted secrets directory: %v", listErr)
		} else if len(names) > 0 {
			sc.Status = diagnose.StatusFail
			sc.Message = fmt.Sprintf(
				"%d encrypted secret(s) exist without a master key (%v) -- stored credentials cannot be decrypted",
				len(names),
				secrets.ErrOrphanedSecrets,
			)
		}
	}
	results = append(results, mapSecretsCheck(sc, r.binName, requireSecure))

	dataDir := filepath.Join(paths.DataHome(), r.binName)
	if mkCheck, ok := checkMasterKeyFile(dataDir, r.goos); ok {
		results = append(results, mkCheck)
	}

	return results
}

func mapSecretsCheck(c diagnose.Check, binName string, requireSecure bool) CheckResult {
	status := mapDiagnoseStatus(c.Status)
	remediation := ""
	switch status {
	case StatusFail:
		switch {
		case strings.Contains(c.Message, secrets.ErrOrphanedSecrets.Error()):
			remediation = fmt.Sprintf("restore the missing master key in the OS keychain or set %s (encrypted .enc files were preserved)", secrets.SecretKeyEnvVar(binName))
		case requireSecure:
			remediation = fmt.Sprintf("unlock the OS keychain or run '%s config set settings.requireSecureKeyring false'", binName)
		default:
			remediation = fmt.Sprintf("unlock the OS keychain or set %s", secrets.SecretKeyEnvVar(binName))
		}
	case StatusWarn:
		if strings.Contains(c.Message, "(backend: env)") {
			remediation = fmt.Sprintf("configure an OS keychain, re-save secrets, and unset %s", secrets.SecretKeyEnvVar(binName))
		} else {
			remediation = fmt.Sprintf("configure an OS keychain and run '%s secrets rotate' to migrate off the file backend", binName)
		}
	case StatusPass, StatusInfo:
	}
	return CheckResult{
		Status:      status,
		Category:    CategorySecrets,
		Check:       c.Name,
		Message:     c.Message,
		Remediation: remediation,
	}
}

func checkMasterKeyFile(dataDir, goos string) (CheckResult, bool) {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return CheckResult{}, false
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(masterKeyFileName)
	if err != nil {
		return CheckResult{}, false
	}

	fullPath := filepath.Join(dataDir, masterKeyFileName)
	if !info.Mode().IsRegular() {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategorySecrets,
			Check:       "master.key permissions",
			Message:     fmt.Sprintf("%s is not a regular file", fullPath),
			Remediation: fmt.Sprintf("inspect %s and ensure it is a regular 0600 key file", fullPath),
		}, true
	}

	return evaluateMasterKeyMode(info.Mode(), fullPath, goos), true
}

func evaluateMasterKeyMode(mode fs.FileMode, fullPath, goos string) CheckResult {
	if goos == "windows" {
		return CheckResult{
			Status:   StatusPass,
			Category: CategorySecrets,
			Check:    "master.key permissions",
			Message:  fmt.Sprintf("file-backend key present at %s", fullPath),
		}
	}

	perm := mode.Perm()
	if perm&0o400 == 0 {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategorySecrets,
			Check:       "master.key permissions",
			Message:     fmt.Sprintf("%s is not owner-readable (mode %04o)", fullPath, perm),
			Remediation: fmt.Sprintf("chmod 0600 %s", shellSingleQuote(fullPath)),
		}
	}
	if perm != 0o600 {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategorySecrets,
			Check:       "master.key permissions",
			Message:     fmt.Sprintf("%s has mode %04o, expected 0600", fullPath, perm),
			Remediation: fmt.Sprintf("chmod 0600 %s", shellSingleQuote(fullPath)),
		}
	}
	return CheckResult{
		Status:   StatusPass,
		Category: CategorySecrets,
		Check:    "master.key permissions",
		Message:  fmt.Sprintf("%s has mode 0600", fullPath),
	}
}

func mapDiagnoseStatus(s diagnose.CheckStatus) Status {
	switch s {
	case diagnose.StatusFail:
		return StatusFail
	case diagnose.StatusWarn:
		return StatusWarn
	case diagnose.StatusInfo:
		return StatusInfo
	case diagnose.StatusOK:
		return StatusPass
	default:
		return StatusPass
	}
}
