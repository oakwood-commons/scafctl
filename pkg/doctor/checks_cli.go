// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/gitcredential"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/update"
)

func runCLIChecks(ctx context.Context, r *runner) []CheckResult {
	results := make([]CheckResult, 0, 5)

	engineVer := strings.TrimSpace(settings.EngineVersion())
	if engineVer == "" {
		engineVer = settings.DefaultBuildVersion
	}
	versionStr := engineVer
	if r.opts.EmbedderVersion != "" {
		versionStr = fmt.Sprintf("%s (engine %s)", r.opts.EmbedderVersion, engineVer)
	}

	exeInfo, exeErr := r.inspectExecutable(r.binName)
	var resolvedCurrentExe string
	hasExeInfo := exeErr == nil
	if exeErr != nil {
		results = append(results, CheckResult{
			Status:      StatusWarn,
			Category:    CategoryCLI,
			Check:       "cli binary",
			Message:     fmt.Sprintf("version %s; could not resolve executable path: %v", versionStr, exeErr),
			Remediation: fmt.Sprintf("ensure %s is installed in a directory on PATH", r.binName),
		})
	} else {
		if !isTestExecutable(exeInfo.ResolvedPath) && exeInfo.PackageManager != update.PackageManagerGoRun {
			resolvedCurrentExe = exeInfo.ResolvedPath
		}
		ownership := "standalone"
		if exeInfo.PackageManager != update.PackageManagerNone {
			ownership = fmt.Sprintf("managed by %s", exeInfo.PackageManager)
		}
		pathDesc := exeInfo.ResolvedPath
		if exeInfo.IsSymlink {
			pathDesc = fmt.Sprintf("%s (symlink from %s)", exeInfo.ResolvedPath, exeInfo.ExecPath)
		}
		results = append(results, CheckResult{
			Status:   StatusPass,
			Category: CategoryCLI,
			Check:    "cli binary",
			Message:  fmt.Sprintf("%s %s at %s (%s)", r.binName, versionStr, pathDesc, ownership),
		})
	}

	results = append(results, checkPathShadowing(r, resolvedCurrentExe))

	if verRes, ok := checkCLIVersionFreshness(ctx, r, exeInfo, hasExeInfo); ok {
		results = append(results, verRes)
	}
	if ctx.Err() != nil {
		return results
	}

	if r.homeDir == "" {
		return results
	}

	binDir := filepath.Join(r.homeDir, ".local", "bin")
	gitShimName := gitcredential.CredHelperFileName(r.binName, r.goos)
	dockerShimName := dockerCredHelperFileName(r.binName, r.goos)

	shims := []struct {
		checkName   string
		fileName    string
		remediation string
	}{
		{
			checkName:   "git credential shim",
			fileName:    gitShimName,
			remediation: fmt.Sprintf("%s git-credential install --shim --force", r.binName),
		},
		{
			checkName:   "container credential shim",
			fileName:    dockerShimName,
			remediation: fmt.Sprintf("%s credential-helper install", r.binName),
		},
	}

	foundAnyShim := false
	for _, s := range shims {
		shimPath := filepath.Join(binDir, s.fileName)
		info, err := os.Lstat(shimPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			foundAnyShim = true
			results = append(results, CheckResult{
				Status:      StatusWarn,
				Category:    CategoryCLI,
				Check:       s.checkName,
				Message:     fmt.Sprintf("cannot inspect %s: %v", shimPath, err),
				Remediation: s.remediation,
			})
			continue
		}

		foundAnyShim = true
		results = append(results, inspectCredentialShim(binDir, s.fileName, shimPath, info, r.binName, resolvedCurrentExe, r.goos, s.checkName, s.remediation))
	}

	if !foundAnyShim {
		results = append(results, CheckResult{
			Status:   StatusPass,
			Category: CategoryCLI,
			Check:    "credential helper shims",
			Message:  fmt.Sprintf("no managed shims installed in %s (optional)", binDir),
		})
	}

	return results
}

func splitEnvPathList(raw, goos string) []string {
	sep := ":"
	if goos == "windows" {
		sep = ";"
	}
	parts := strings.Split(raw, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if goos == "windows" {
			p = strings.Trim(p, `"`)
		}
		if strings.TrimSpace(p) == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

func pathCandidateNames(r *runner) []string {
	if r.goos != "windows" {
		return []string{r.binName}
	}
	if filepath.Ext(r.binName) != "" {
		return []string{r.binName}
	}
	pathExtRaw, _ := r.lookupEnv("PATHEXT")
	if strings.TrimSpace(pathExtRaw) == "" {
		pathExtRaw = ".COM;.EXE;.BAT;.CMD"
	}
	var names []string
	seen := make(map[string]bool)
	for _, rawExt := range strings.Split(pathExtRaw, ";") {
		ext := strings.TrimSpace(rawExt)
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		lower := strings.ToLower(ext)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		names = append(names, r.binName+lower)
	}
	if len(names) == 0 {
		return []string{r.binName + ".exe"}
	}
	return names
}

func isAbsPathForOS(p, goos string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	if goos == "windows" {
		if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) {
			return true
		}
		if len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
			return true
		}
	}
	return false
}

func splitPathEnv(raw, workDir, goos string) []string {
	if raw == "" {
		return nil
	}
	resolveDir := func(p string) string {
		if workDir != "" && !isAbsPathForOS(p, goos) {
			return filepath.Join(workDir, p)
		}
		return p
	}
	if goos == "windows" {
		parts := splitEnvPathList(raw, goos)
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			out = append(out, resolveDir(p))
		}
		return out
	}
	cwd := workDir
	if cwd == "" {
		cwd = "."
	}
	parts := strings.Split(raw, ":")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			out = append(out, cwd)
			continue
		}
		out = append(out, resolveDir(p))
	}
	return out
}

func checkPathShadowing(r *runner, resolvedCurrentExe string) CheckResult {
	pathVal, _ := r.lookupEnv("PATH")
	dirs := splitPathEnv(pathVal, r.workDir, r.goos)
	candNames := pathCandidateNames(r)

	var matches []string
	for _, dir := range dirs {
		cleanDir := filepath.Clean(dir)
		for _, name := range candNames {
			cand := filepath.Join(cleanDir, name)
			info, err := os.Stat(cand)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if checkExecutableAccess(cand, r.goos, info) != nil {
				continue
			}
			duplicate := false
			for _, existing := range matches {
				if sameExecutablePath(existing, cand, r.goos) {
					duplicate = true
					break
				}
			}
			if !duplicate {
				matches = append(matches, cand)
			}
		}
	}

	switch len(matches) {
	case 0:
		return CheckResult{
			Status:   StatusInfo,
			Category: CategoryCLI,
			Check:    "PATH",
			Message:  fmt.Sprintf("%s not found on PATH", r.binName),
		}
	case 1:
		if resolvedCurrentExe == "" || sameExecutablePath(matches[0], resolvedCurrentExe, r.goos) {
			return CheckResult{
				Status:   StatusPass,
				Category: CategoryCLI,
				Check:    "PATH",
				Message:  fmt.Sprintf("%s resolves to %s", r.binName, matches[0]),
			}
		}
		return CheckResult{
			Status:   StatusInfo,
			Category: CategoryCLI,
			Check:    "PATH",
			Message:  fmt.Sprintf("%s on PATH is %s (running %s)", r.binName, matches[0], resolvedCurrentExe),
		}
	default:
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryCLI,
			Check:       "PATH",
			Message:     fmt.Sprintf("multiple %s binaries found on PATH (%s); first entry takes precedence", r.binName, strings.Join(matches, ", ")),
			Remediation: fmt.Sprintf("remove duplicate %s binaries so only one remains on PATH", r.binName),
		}
	}
}

func checkCLIVersionFreshness(
	ctx context.Context,
	r *runner,
	exeInfo update.ExecutableInfo,
	hasExeInfo bool,
) (CheckResult, bool) {
	if r.opts.Offline || r.opts.UpdateConfig == nil || r.opts.UpdateConfig.Disabled {
		return CheckResult{}, false
	}

	curRaw := strings.TrimSpace(r.opts.UpdateConfig.CurrentVersion)
	if curRaw == "" {
		curRaw = strings.TrimSpace(r.opts.EmbedderVersion)
	}
	if curRaw == "" {
		curRaw = strings.TrimSpace(settings.EngineVersion())
	}
	curNorm := update.NormalizeVersion(curRaw)
	if curNorm == "" ||
		strings.EqualFold(curNorm, "dev") ||
		strings.EqualFold(curNorm, "unknown") ||
		strings.EqualFold(curNorm, "0.0.0-nightly") {
		return CheckResult{}, false
	}

	curSV, err := semver.NewVersion(curNorm)
	if err != nil {
		return CheckResult{}, false
	}

	effectiveCfg := r.opts.UpdateConfig.Clone()
	effectiveCfg.CurrentVersion = curRaw

	latestRaw, err := update.LatestVersionNonInteractive(ctx, effectiveCfg, update.WithReadOnlyAuth())
	if ctx.Err() != nil {
		return CheckResult{}, false
	}
	if err != nil {
		return CheckResult{
			Status:   StatusInfo,
			Category: CategoryCLI,
			Check:    "cli version",
			Message:  fmt.Sprintf("could not check latest release: %v", err),
		}, true
	}

	latestNorm := update.NormalizeVersion(latestRaw)
	latestSV, err := semver.NewVersion(latestNorm)
	if err != nil {
		return CheckResult{
			Status:   StatusInfo,
			Category: CategoryCLI,
			Check:    "cli version",
			Message:  fmt.Sprintf("could not parse latest release version %q", latestRaw),
		}, true
	}

	if latestSV.GreaterThan(curSV) {
		remediation := fmt.Sprintf("%s update", r.binName)
		if hasExeInfo && exeInfo.PackageManager != update.PackageManagerNone {
			remediation = update.UpgradeCommand(exeInfo.PackageManager, r.binName)
		}
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryCLI,
			Check:       "cli version",
			Message:     fmt.Sprintf("%s %s is outdated (%s available)", r.binName, curNorm, latestNorm),
			Remediation: remediation,
		}, true
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryCLI,
		Check:    "cli version",
		Message:  fmt.Sprintf("%s %s is up to date (latest: %s)", r.binName, curNorm, latestNorm),
	}, true
}

func dockerCredHelperFileName(binaryName, goos string) string {
	name := "docker-credential-" + binaryName
	if goos == "windows" {
		return name + ".cmd"
	}
	return name
}

func inspectCredentialShim(
	binDir, fileName, shimPath string,
	info fs.FileInfo,
	binName, resolvedCurrentExe, goos, checkName, remediation string,
) CheckResult {
	if info.Mode()&os.ModeSymlink != 0 {
		rawTarget, linkErr := os.Readlink(shimPath)
		if linkErr != nil {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCLI,
				Check:       checkName,
				Message:     fmt.Sprintf("cannot read symlink %s: %v", shimPath, linkErr),
				Remediation: remediation,
			}
		}
		targetPath := rawTarget
		if !filepath.IsAbs(targetPath) {
			targetPath = filepath.Join(binDir, targetPath)
		}
		targetInfo, statErr := os.Stat(shimPath)
		if statErr != nil || targetInfo.IsDir() {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCLI,
				Check:       checkName,
				Message:     fmt.Sprintf("symlink %s points to missing target %s", shimPath, targetPath),
				Remediation: remediation,
			}
		}
		resolvedTarget := targetPath
		targetStat := targetInfo
		if eval, evalErr := filepath.EvalSymlinks(shimPath); evalErr == nil {
			resolvedTarget = eval
			if rInfo, rErr := os.Stat(resolvedTarget); rErr == nil {
				targetStat = rInfo
			}
		}
		if execErr := checkExecutableAccess(resolvedTarget, goos, targetStat); execErr != nil {
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCLI,
				Check:       checkName,
				Message:     fmt.Sprintf("symlink %s target %s is not executable: %v", shimPath, resolvedTarget, execErr),
				Remediation: execPermissionRemediation(resolvedTarget, goos, remediation),
			}
		}
		if resolvedCurrentExe != "" && !sameExecutablePath(resolvedTarget, resolvedCurrentExe, goos) {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryCLI,
				Check:       checkName,
				Message:     fmt.Sprintf("symlink %s points to %s (current binary is %s)", shimPath, resolvedTarget, resolvedCurrentExe),
				Remediation: remediation,
			}
		}
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryCLI,
			Check:    checkName,
			Message:  fmt.Sprintf("symlink %s -> %s", shimPath, resolvedTarget),
		}
	}

	if !info.Mode().IsRegular() {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryCLI,
			Check:       checkName,
			Message:     fmt.Sprintf("%s is not a regular file or symlink", shimPath),
			Remediation: remediation,
		}
	}

	header, readErr := readBoundedFileInDir(binDir, fileName, MaxShimHeaderBytes)
	if readErr != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryCLI,
			Check:       checkName,
			Message:     fmt.Sprintf("cannot read %s: %v", shimPath, readErr),
			Remediation: remediation,
		}
	}

	managedSig := gitcredential.ShimSignatureFor(binName)
	defaultSig := gitcredential.ShimSignatureFor(settings.CliBinaryName)
	headerStr := string(header)
	if !strings.Contains(headerStr, managedSig) && !strings.Contains(headerStr, defaultSig) {
		if execErr := checkExecutableAccess(shimPath, goos, info); execErr != nil {
			customFix := remediation
			if goos != "windows" {
				customFix = fmt.Sprintf("chmod +x %s", shellSingleQuote(shimPath))
			}
			return CheckResult{
				Status:      StatusFail,
				Category:    CategoryCLI,
				Check:       checkName,
				Message:     fmt.Sprintf("custom credential helper %s is not executable: %v", shimPath, execErr),
				Remediation: customFix,
			}
		}
		return CheckResult{
			Status:   StatusPass,
			Category: CategoryCLI,
			Check:    checkName,
			Message:  fmt.Sprintf("custom credential helper present at %s", shimPath),
		}
	}

	target := extractShimTargetPath(headerStr)
	if target == "" {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryCLI,
			Check:       checkName,
			Message:     fmt.Sprintf("managed shim %s has no recognizable target binary path", shimPath),
			Remediation: remediation,
		}
	}

	tInfo, statErr := os.Stat(target)
	if statErr != nil || tInfo.IsDir() {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryCLI,
			Check:       checkName,
			Message:     fmt.Sprintf("managed shim %s points to missing target %s", shimPath, target),
			Remediation: remediation,
		}
	}

	if execErr := checkExecutableAccess(shimPath, goos, info); execErr != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryCLI,
			Check:       checkName,
			Message:     fmt.Sprintf("managed shim %s is not executable: %v", shimPath, execErr),
			Remediation: execPermissionRemediation(shimPath, goos, remediation),
		}
	}

	resolvedTarget := target
	targetStat := tInfo
	if eval, evalErr := filepath.EvalSymlinks(target); evalErr == nil {
		resolvedTarget = eval
		if rInfo, rErr := os.Stat(resolvedTarget); rErr == nil {
			targetStat = rInfo
		}
	}
	if execErr := checkExecutableAccess(resolvedTarget, goos, targetStat); execErr != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryCLI,
			Check:       checkName,
			Message:     fmt.Sprintf("managed shim %s target %s is not executable: %v", shimPath, resolvedTarget, execErr),
			Remediation: execPermissionRemediation(resolvedTarget, goos, remediation),
		}
	}
	if resolvedCurrentExe != "" && !sameExecutablePath(resolvedTarget, resolvedCurrentExe, goos) {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryCLI,
			Check:       checkName,
			Message:     fmt.Sprintf("managed shim %s points to %s (current binary is %s)", shimPath, resolvedTarget, resolvedCurrentExe),
			Remediation: remediation,
		}
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryCLI,
		Check:    checkName,
		Message:  fmt.Sprintf("managed shim %s -> %s", shimPath, resolvedTarget),
	}
}

func execPermissionRemediation(targetPath, goos, fallback string) string {
	if goos == "windows" {
		return fallback
	}
	return fmt.Sprintf("chmod +x %s # or: %s", shellSingleQuote(targetPath), fallback)
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func readBoundedFileInDir(dir, baseName string, maxBytes int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(baseName)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func extractShimTargetPath(header string) string {
	isWindowsCmd := false
	for _, rawLine := range strings.Split(header, "\n") {
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.EqualFold(line, "@echo off") || strings.HasPrefix(strings.ToUpper(line), "REM ") {
			isWindowsCmd = true
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "exec "))
		if line == "" {
			continue
		}
		if line[0] == '\'' {
			if parsed, ok := parseSingleQuotedShellToken(line); ok && parsed != "" {
				return parsed
			}
			continue
		}
		if line[0] == '"' {
			rest := line[1:]
			if secondQuote := strings.IndexByte(rest, '"'); secondQuote > 0 {
				target := rest[:secondQuote]
				if isWindowsCmd {
					target = strings.ReplaceAll(target, "%%", "%")
				}
				return target
			}
		}
	}
	return ""
}

func parseSingleQuotedShellToken(s string) (string, bool) {
	if len(s) < 2 || s[0] != '\'' {
		return "", false
	}
	var b strings.Builder
	i := 1
	for i < len(s) {
		if s[i] == '\'' {
			if strings.HasPrefix(s[i:], `'\''`) {
				b.WriteByte('\'')
				i += 4
				continue
			}
			return b.String(), true
		}
		b.WriteByte(s[i])
		i++
	}
	return "", false
}

func isTestExecutable(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe")
}

func sameExecutablePath(a, b, goos string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if ca == cb || (goos == "windows" && strings.EqualFold(ca, cb)) {
		return true
	}
	ia, errA := os.Stat(ca)
	ib, errB := os.Stat(cb)
	if errA == nil && errB == nil && os.SameFile(ia, ib) {
		return true
	}
	if ea, err := filepath.EvalSymlinks(ca); err == nil {
		ca = filepath.Clean(ea)
	}
	if eb, err := filepath.EvalSymlinks(cb); err == nil {
		cb = filepath.Clean(eb)
	}
	return ca == cb || (goos == "windows" && strings.EqualFold(ca, cb))
}
