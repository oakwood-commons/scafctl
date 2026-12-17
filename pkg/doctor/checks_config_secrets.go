// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

const masterKeyFileName = "master.key"

func runConfigChecks(ctx context.Context, r *runner) []CheckResult {
	results := make([]CheckResult, 0, 8)

	cfgCheck, cfg := checkConfigurationFile(ctx, r)
	results = append(results, cfgCheck)
	if polCheck, ok := checkProviderPolicy(ctx, cfg); ok {
		results = append(results, polCheck)
	}
	results = append(results, checkProxyAndCAEnv(ctx, r, cfg)...)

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

func checkConfigurationFile(ctx context.Context, r *runner) (CheckResult, *config.Config) {
	remediation := fmt.Sprintf("%s config validate", r.binName)

	if loadErr := config.LoadErrorFromContext(ctx); loadErr != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("configuration failed to load: %v", loadErr),
			Remediation: remediation,
		}, nil
	}

	cfgPath, cfgExists := locateConfigFile(r.opts.ConfigPath, r.binName)
	if r.opts.ConfigPath != "" && !cfgExists {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("explicit config file not found: %s", r.opts.ConfigPath),
			Remediation: fmt.Sprintf("verify --config path or run '%s config init'", r.binName),
		}, nil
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
			}, nil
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
		}, cfg
	}
	for i, oc := range cfg.Auth.CustomOAuth2 {
		if err := customoauth2.ValidateConfigFor(oc, r.binName); err != nil {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryConfig,
				Check:       "config file",
				Message:     fmt.Sprintf("auth.customOAuth2[%d] validation failed: %v", i, err),
				Remediation: remediation,
			}, cfg
		}
	}
	if err := auth.ValidateAuthProfiles(cfg); err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("auth profile configuration invalid: %v", err),
			Remediation: remediation,
		}, cfg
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
			}, cfg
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
			}, cfg
		}
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       "config file",
			Message:     fmt.Sprintf("effective configuration (config.d or base defaults) contains unrecognized keys: %s", strings.Join(unknown, ", ")),
			Remediation: fmt.Sprintf("inspect %s or run '%s config view'", filepath.Join(filepath.Dir(cfgPath), "config.d"), r.binName),
		}, cfg
	}

	if cfgExists {
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryConfig,
			Check:    "config file",
			Message:  fmt.Sprintf("valid configuration loaded from %s", cfgPath),
		}, cfg
	}
	return CheckResult{
		Status:   StatusPass,
		Category: CategoryConfig,
		Check:    "config file",
		Message:  fmt.Sprintf("no config file found (using built-in defaults; optional: '%s config init')", r.binName),
	}, cfg
}

func checkProviderPolicy(ctx context.Context, cfg *config.Config) (CheckResult, bool) {
	if config.LoadErrorFromContext(ctx) != nil || cfg == nil {
		return CheckResult{}, false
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

func checkProxyAndCAEnv(ctx context.Context, r *runner, cfg *config.Config) []CheckResult {
	var results []CheckResult

	proxyURLPairs := [][2]string{
		{"HTTP_PROXY", "http_proxy"},
		{"HTTPS_PROXY", "https_proxy"},
	}
	noProxyPairs := [][2]string{
		{"NO_PROXY", "no_proxy"},
	}

	lookupEnvPair := func(upper, lower string) []struct {
		name string
		val  string
	} {
		var found []struct {
			name string
			val  string
		}
		upperRaw, upperOK := r.lookupEnv(upper)
		upperTrim := strings.TrimSpace(upperRaw)
		if upperOK && upperTrim != "" {
			found = append(found, struct {
				name string
				val  string
			}{name: upper, val: upperRaw})
		}
		lowerRaw, lowerOK := r.lookupEnv(lower)
		lowerTrim := strings.TrimSpace(lowerRaw)
		if lowerOK && lowerTrim != "" {
			// On Windows, environment variables are case-insensitive; skip the
			// lowercase lookup when it resolves to the same value as uppercase.
			if r.goos == "windows" && upperOK && upperTrim != "" && lowerRaw == upperRaw {
				return found
			}
			found = append(found, struct {
				name string
				val  string
			}{name: lower, val: lowerRaw})
		}
		return found
	}

	var malformedVars []string
	var validProxies []string
	for _, pair := range proxyURLPairs {
		for _, entry := range lookupEnvPair(pair[0], pair[1]) {
			redacted, valid := parseAndRedactProxyURL(entry.val)
			if !valid {
				malformedVars = append(malformedVars, entry.name)
				continue
			}
			validProxies = append(validProxies, fmt.Sprintf("%s=%s", entry.name, redacted))
		}
	}

	var noProxyList []string
	for _, pair := range noProxyPairs {
		for _, entry := range lookupEnvPair(pair[0], pair[1]) {
			// Report only the variable name so a misconfigured NO_PROXY value
			// carrying credentials cannot leak into diagnostic output.
			noProxyList = append(noProxyList, entry.name)
		}
	}

	if len(malformedVars) > 0 || len(validProxies) > 0 || len(noProxyList) > 0 {
		evalCtx := ctx
		if cfg != nil {
			evalCtx = config.WithConfig(ctx, cfg)
		}
		effectiveCfg := config.FromContext(evalCtx)
		var cfgTrustedPtr, cfgTrustResPtr *bool
		if effectiveCfg != nil {
			cfgTrustedPtr = effectiveCfg.HTTPClient.TrustedProxy
			cfgTrustResPtr = effectiveCfg.HTTPClient.TrustProxyResolution
		}
		cliDefaults := httpc.CLIProxyDefaultsFromContext(evalCtx)
		trusted := httpc.TrustedProxyFromContext(evalCtx)
		trustRes := httpc.TrustProxyResolutionFromContext(evalCtx)
		trustedDesc := describeProxySetting(cfgTrustedPtr, trusted, cliDefaults)
		trustResDesc := describeProxySetting(cfgTrustResPtr, trustRes, cliDefaults)
		bothRemediation := fmt.Sprintf("%s config set %s true; %s config set %s true",
			r.binName, httpc.TrustedProxyKey, r.binName, httpc.TrustProxyResolutionKey)

		switch {
		case len(malformedVars) > 0:
			msg := fmt.Sprintf("malformed proxy URL in %s", strings.Join(malformedVars, ", "))
			if len(validProxies) > 0 {
				msg = fmt.Sprintf("%s (valid: %s)", msg, strings.Join(validProxies, ", "))
			}
			results = append(results, CheckResult{
				Status:      StatusWarn,
				Category:    CategoryConfig,
				Check:       "proxy environment",
				Message:     msg,
				Remediation: fmt.Sprintf("fix or unset %s", strings.Join(malformedVars, ", ")),
			})
		case len(validProxies) > 0 && !trusted:
			desc := strings.Join(validProxies, ", ")
			if len(noProxyList) > 0 {
				desc = fmt.Sprintf("%s (%s set)", desc, strings.Join(noProxyList, ", "))
			}
			results = append(results, CheckResult{
				Status:   StatusInfo,
				Category: CategoryConfig,
				Check:    "proxy environment",
				Message: fmt.Sprintf(
					"%s set, but %s=%s (%s=%s; HTTP provider, update, and version checks bypass the proxy)",
					desc, httpc.TrustedProxyKey, trustedDesc, httpc.TrustProxyResolutionKey, trustResDesc,
				),
				Remediation: bothRemediation,
			})
		case len(validProxies) > 0 && !trustRes:
			desc := strings.Join(validProxies, ", ")
			if len(noProxyList) > 0 {
				desc = fmt.Sprintf("%s (%s set)", desc, strings.Join(noProxyList, ", "))
			}
			results = append(results, CheckResult{
				Status:   StatusInfo,
				Category: CategoryConfig,
				Check:    "proxy environment",
				Message: fmt.Sprintf(
					"%s set, with %s=%s but %s=%s (proxied hosts that cannot resolve via local DNS will fail)",
					desc, httpc.TrustedProxyKey, trustedDesc, httpc.TrustProxyResolutionKey, trustResDesc,
				),
				Remediation: bothRemediation,
			})
		case len(validProxies) > 0:
			desc := strings.Join(validProxies, ", ")
			if len(noProxyList) > 0 {
				desc = fmt.Sprintf("%s (%s set)", desc, strings.Join(noProxyList, ", "))
			}
			results = append(results, CheckResult{
				Status:   StatusPass,
				Category: CategoryConfig,
				Check:    "proxy environment",
				Message: fmt.Sprintf(
					"%s (%s=%s, %s=%s)",
					desc, httpc.TrustedProxyKey, trustedDesc, httpc.TrustProxyResolutionKey, trustResDesc,
				),
			})
		default:
			results = append(results, CheckResult{
				Status:   StatusPass,
				Category: CategoryConfig,
				Check:    "proxy environment",
				Message:  fmt.Sprintf("%s set (no HTTP_PROXY/HTTPS_PROXY active)", strings.Join(noProxyList, ", ")),
			})
		}
	}

	if rawCertFile, ok := r.lookupEnv("SSL_CERT_FILE"); ok && strings.TrimSpace(rawCertFile) != "" {
		results = append(results, validateCABundleFile(
			"SSL_CERT_FILE",
			strings.TrimSpace(rawCertFile),
			r.homeDir,
			false,
			MaxSystemCAFileBytes,
			"verify SSL_CERT_FILE points to a readable PEM CA bundle or unset it",
		))
	}

	if cfg != nil && strings.TrimSpace(cfg.Telemetry.CAFile) != "" {
		results = append(results, validateCABundleFile(
			"telemetry.caFile",
			strings.TrimSpace(cfg.Telemetry.CAFile),
			r.homeDir,
			true,
			MaxCAFileBytes,
			fmt.Sprintf("verify telemetry.caFile points to a readable PEM CA bundle or run '%s config validate'", r.binName),
		))
	}

	if rawCertDir, ok := r.lookupEnv("SSL_CERT_DIR"); ok && strings.TrimSpace(rawCertDir) != "" {
		results = append(results, validateCACertDirs(rawCertDir, r.goos))
	}

	return results
}

func describeProxySetting(cfgPtr *bool, effective, cliDefaults bool) string {
	if cfgPtr != nil {
		if *cfgPtr {
			return "true (explicit)"
		}
		return "false (explicit)"
	}
	if effective && cliDefaults {
		return "true (CLI default)"
	}
	return "false (default)"
}

func parseAndRedactProxyURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
		return "", false
	}
	candidate := trimmed
	if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", false
	}
	if u.Opaque != "" || (u.Path != "" && u.Path != "/") || strings.Contains(u.Path, "@") ||
		strings.Contains(u.RawQuery, "@") || strings.Contains(u.Fragment, "@") {
		return "", false
	}
	if u.Hostname() == "" {
		return "", false
	}
	clean := &url.URL{
		Scheme: scheme,
		Host:   u.Host,
	}
	return clean.String(), true
}

func validateCABundleFile(checkName, rawPath, homeDir string, expandHome bool, maxBytes int64, remediation string) CheckResult {
	if strings.ContainsRune(rawPath, 0) {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     "CA file path contains a NUL byte",
			Remediation: remediation,
		}
	}

	expanded := rawPath
	if expandHome && (expanded == "~" || strings.HasPrefix(expanded, "~/") || strings.HasPrefix(expanded, `~\`)) {
		if homeDir != "" {
			if expanded == "~" {
				expanded = homeDir
			} else {
				expanded = filepath.Join(homeDir, expanded[2:])
			}
		}
	}

	absPath, err := filepath.Abs(filepath.Clean(expanded))
	if err != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("cannot resolve %s: %v", rawPath, err),
			Remediation: remediation,
		}
	}

	resolvedPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("cannot access %s: %v", rawPath, err),
			Remediation: remediation,
		}
	}

	root, err := os.OpenRoot(filepath.Dir(resolvedPath))
	if err != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("cannot open parent directory for %s: %v", rawPath, err),
			Remediation: remediation,
		}
	}
	defer func() { _ = root.Close() }()

	baseName := filepath.Base(resolvedPath)
	info, err := root.Lstat(baseName)
	if err != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("cannot stat %s: %v", rawPath, err),
			Remediation: remediation,
		}
	}
	if !info.Mode().IsRegular() {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("%s is not a regular file", rawPath),
			Remediation: remediation,
		}
	}

	f, err := root.Open(baseName)
	if err != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("cannot read %s: %v", rawPath, err),
			Remediation: remediation,
		}
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	_ = f.Close()
	if readErr != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("failed to read %s: %v", rawPath, readErr),
			Remediation: remediation,
		}
	}
	if int64(len(data)) > maxBytes {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("%s exceeds maximum supported CA bundle size (%d bytes)", rawPath, maxBytes),
			Remediation: remediation,
		}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("%s is empty", rawPath),
			Remediation: remediation,
		}
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       checkName,
			Message:     fmt.Sprintf("%s contains no valid PEM certificates", rawPath),
			Remediation: remediation,
		}
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryConfig,
		Check:    checkName,
		Message:  fmt.Sprintf("%s (valid PEM CA bundle)", rawPath),
	}
}

func validateCACertDirs(rawDirs, goos string) CheckResult {
	remediation := "verify SSL_CERT_DIR contains readable certificate directories or unset it"
	dirs := splitEnvPathList(rawDirs, goos)
	if len(dirs) == 0 {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       "SSL_CERT_DIR",
			Message:     "SSL_CERT_DIR contains no valid directory entries",
			Remediation: remediation,
		}
	}

	var bad []string
	for _, dir := range dirs {
		cleanDir := filepath.Clean(dir)
		info, err := os.Stat(cleanDir)
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s (%v)", dir, err))
			continue
		}
		if !info.IsDir() {
			bad = append(bad, fmt.Sprintf("%s (not a directory)", dir))
			continue
		}
		root, err := os.OpenRoot(cleanDir)
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s (%v)", dir, err))
			continue
		}
		f, err := root.Open(".")
		if err != nil {
			_ = root.Close()
			bad = append(bad, fmt.Sprintf("%s (%v)", dir, err))
			continue
		}
		_, readErr := f.Readdirnames(1)
		_ = f.Close()
		_ = root.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			bad = append(bad, fmt.Sprintf("%s (%v)", dir, readErr))
		}
	}

	if len(bad) > 0 {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryConfig,
			Check:       "SSL_CERT_DIR",
			Message:     fmt.Sprintf("unreadable or invalid CA directory entries: %s", strings.Join(bad, "; ")),
			Remediation: remediation,
		}
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryConfig,
		Check:    "SSL_CERT_DIR",
		Message:  fmt.Sprintf("%d readable CA directory(ies) (%s)", len(dirs), strings.Join(dirs, ", ")),
	}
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
