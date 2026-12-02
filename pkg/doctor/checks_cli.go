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

	"github.com/oakwood-commons/scafctl/pkg/gitcredential"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/update"
)

func runCLIChecks(_ context.Context, r *runner) []CheckResult {
	results := make([]CheckResult, 0, 3)

	versionStr := settings.VersionInformation.BuildVersion
	if r.opts.EmbedderVersion != "" {
		versionStr = fmt.Sprintf("%s (engine %s)", r.opts.EmbedderVersion, settings.VersionInformation.BuildVersion)
	}

	exeInfo, exeErr := r.inspectExecutable(r.binName)
	var resolvedCurrentExe string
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
