// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/mcp/initconfig"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/update"
)

func runPluginChecks(ctx context.Context, r *runner) []CheckResult {
	results := make([]CheckResult, 0, 6)
	results = append(results, checkPluginCache(ctx, r)...)
	if ctx.Err() != nil {
		return results
	}
	if lockRes, ok := checkLocalSolutionLock(ctx, r); ok {
		results = append(results, lockRes)
	}
	return results
}

func checkPluginCache(ctx context.Context, r *runner) []CheckResult {
	cacheDir := r.opts.PluginCacheDir
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(r.binName)
	}

	cache := plugin.NewReadOnlyCache(cacheDir)
	entries, err := cache.List()
	if err != nil {
		return []CheckResult{{
			Status:      StatusFail,
			Category:    CategoryPlugins,
			Check:       "plugin cache",
			Message:     fmt.Sprintf("failed to inspect plugin cache at %s: %v", cacheDir, err),
			Remediation: fmt.Sprintf("%s plugins prune", r.binName),
		}}
	}

	if len(entries) == 0 {
		return []CheckResult{{
			Status:   StatusPass,
			Category: CategoryPlugins,
			Check:    "plugin cache",
			Message:  fmt.Sprintf("no cached plugins installed (%s)", cacheDir),
		}}
	}

	currentPlatform := fmt.Sprintf("%s/%s", r.goos, r.goarch)
	platformsByName := make(map[string][]string)
	var currentEntries []plugin.CachedPlugin

	for _, e := range entries {
		if !slices.Contains(platformsByName[e.Name], e.Platform) {
			platformsByName[e.Name] = append(platformsByName[e.Name], e.Platform)
		}
		if e.Platform == currentPlatform {
			currentEntries = append(currentEntries, e)
		}
	}

	var results []CheckResult

	names := make([]string, 0, len(platformsByName))
	for name := range platformsByName {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, cacheName := range names {
		plats := platformsByName[cacheName]
		if !slices.Contains(plats, currentPlatform) {
			slices.Sort(plats)
			shortName, kind := plugin.PluginKindFromCacheKey(cacheName)
			results = append(results, CheckResult{
				Status:      StatusWarn,
				Category:    CategoryPlugins,
				Check:       shortName,
				Message:     fmt.Sprintf("cached only for %s; no binary for current platform %s", strings.Join(plats, ", "), currentPlatform),
				Remediation: fmt.Sprintf("%s plugins install %s --kind %s", r.binName, shortName, kind),
			})
		}
	}

	slices.SortFunc(currentEntries, func(a, b plugin.CachedPlugin) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		if c := strings.Compare(a.Version, b.Version); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})

	verifiedCount := 0
	for _, entry := range currentEntries {
		shortName, kind := plugin.PluginKindFromCacheKey(entry.Name)
		installRef := shortName
		if entry.Version != "" {
			installRef = fmt.Sprintf("%s@%s", shortName, entry.Version)
		}
		reinstallCmd := fmt.Sprintf("%s plugins install %s --kind %s --no-cache", r.binName, installRef, kind)

		issue, isFatal := verifyCachedPluginBinary(entry.Path, r.goos, r.goarch)
		if issue != "" {
			status := StatusWarn
			if isFatal {
				status = StatusFail
			}
			results = append(results, CheckResult{
				Status:      status,
				Category:    CategoryPlugins,
				Check:       fmt.Sprintf("%s@%s", shortName, entry.Version),
				Message:     fmt.Sprintf("%s (%s)", issue, entry.Path),
				Remediation: reinstallCmd,
			})
			continue
		}
		verifiedCount++
	}

	if verifiedCount > 0 || len(results) == 0 {
		results = append(results, CheckResult{
			Status:   StatusPass,
			Category: CategoryPlugins,
			Check:    "plugin cache",
			Message:  fmt.Sprintf("%d cached plugin(s) verified for %s", verifiedCount, currentPlatform),
		})
	}

	if pruneSummary, pruneErr := cache.Prune(plugin.PruneOptions{Keep: 1}, true); pruneErr == nil && pruneSummary != nil && len(pruneSummary.Removed) > 0 {
		type pluginKey struct {
			name string
			kind string
		}
		affected := make(map[pluginKey]bool, len(pruneSummary.Removed))
		for _, rem := range pruneSummary.Removed {
			affected[pluginKey{name: rem.Name, kind: rem.Kind}] = true
		}
		results = append(results, CheckResult{
			Status:      StatusInfo,
			Category:    CategoryPlugins,
			Check:       "plugin cache versions",
			Message:     fmt.Sprintf("%d older cached version(s) across %d plugin(s) (%s reclaimable)", len(pruneSummary.Removed), len(affected), formatHumanBytes(pruneSummary.TotalFreed)),
			Remediation: fmt.Sprintf("%s plugins prune", r.binName),
		})
	}

	legacySet := make(map[string]bool)
	for _, e := range entries {
		if e.RegistryHash == "" {
			shortName, kind := plugin.PluginKindFromCacheKey(e.Name)
			legacySet[fmt.Sprintf("%s (%s)", shortName, kind)] = true
		}
	}
	if len(legacySet) > 0 {
		legacyList := make([]string, 0, len(legacySet))
		for k := range legacySet {
			legacyList = append(legacyList, k)
		}
		slices.Sort(legacyList)
		results = append(results, CheckResult{
			Status:      StatusInfo,
			Category:    CategoryPlugins,
			Check:       "plugin cache layout",
			Message:     fmt.Sprintf("%d plugin(s) use legacy flat cache layout (%s)", len(legacyList), strings.Join(legacyList, ", ")),
			Remediation: fmt.Sprintf("%s plugins prune", r.binName),
		})
	}

	if !r.opts.Offline && len(currentEntries) > 0 && ctx.Err() == nil {
		results = append(results, checkOutdatedPlugins(ctx, r, cache, currentEntries, currentPlatform)...)
	}

	return results
}

func checkOutdatedPlugins(
	ctx context.Context,
	r *runner,
	cache *plugin.Cache,
	currentEntries []plugin.CachedPlugin,
	currentPlatform string,
) []CheckResult {
	if len(currentEntries) == 0 {
		return nil
	}

	fetcher := r.opts.PluginCatalogFetcher
	if fetcher == nil {
		cfg := config.FromContext(ctx)
		if cfg == nil {
			return nil
		}
		var chainLogger logr.Logger
		if lgr := logger.FromContext(ctx); lgr != nil {
			chainLogger = *lgr
		} else {
			chainLogger = logr.Discard()
		}
		policyFetchers := plugin.BuildRemotePolicyCatalogFetchers(
			ctx,
			cfg,
			auth.RegistryFromContext(ctx),
			chainLogger,
			catalog.WithReadOnlyChain(r.binName),
		)
		if policyFetchers.DefaultRemote == nil && policyFetchers.ProviderRemote == nil {
			return nil
		}
		fetcher = policyFetchers.CatalogFetcher
	}

	planCtx, cancel := context.WithTimeout(ctx, DefaultPluginUpdateTimeout)
	defer cancel()

	plan, err := plugin.PlanUpdates(planCtx, cache, fetcher, plugin.UpdateOptions{
		All:      true,
		Target:   plugin.UpdateTargetLatest,
		Platform: currentPlatform,
	})
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return []CheckResult{{
			Status:   StatusInfo,
			Category: CategoryPlugins,
			Check:    "plugin updates",
			Message:  fmt.Sprintf("could not check for plugin updates: %v", err),
		}}
	}

	var results []CheckResult
	for _, u := range plan.Updates {
		results = append(results, CheckResult{
			Status:      StatusWarn,
			Category:    CategoryPlugins,
			Check:       fmt.Sprintf("%s (%s)", u.Name, u.Kind),
			Message:     fmt.Sprintf("cached %s; %s available", u.OldVersion, u.NewVersion),
			Remediation: fmt.Sprintf("%s plugins update %s --kind %s", r.binName, u.Name, u.Kind),
		})
	}
	if len(plan.Failed) > 0 {
		first := plan.Failed[0]
		msg := fmt.Sprintf("could not check updates for %d plugin(s) (first: %s: %s)", len(plan.Failed), first.Name, first.Error)
		if len(plan.Failed) == 1 {
			msg = fmt.Sprintf("could not check updates for %s: %s", first.Name, first.Error)
		}
		results = append(results, CheckResult{
			Status:   StatusInfo,
			Category: CategoryPlugins,
			Check:    "plugin updates",
			Message:  msg,
		})
	}
	if len(plan.Updates) == 0 && len(plan.Failed) == 0 && len(plan.UpToDate) > 0 {
		results = append(results, CheckResult{
			Status:   StatusPass,
			Category: CategoryPlugins,
			Check:    "plugin updates",
			Message:  fmt.Sprintf("all %d cached plugin(s) are up to date", len(plan.UpToDate)),
		})
	}

	return results
}

func formatHumanBytes(b int64) string {
	const (
		kb = 1024
		mb = kb * 1024
		gb = mb * 1024
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func verifyCachedPluginBinary(fullPath, expectedOS, expectedArch string) (issue string, fatal bool) {
	cleanPath := filepath.Clean(fullPath)
	dir := filepath.Dir(cleanPath)
	base := filepath.Base(cleanPath)

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Sprintf("cannot open plugin directory: %v", err), true
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(base)
	if err != nil {
		return fmt.Sprintf("cannot stat cached binary: %v", err), true
	}
	if !info.Mode().IsRegular() {
		return "cached plugin entry is not a regular file", true
	}
	if info.Size() == 0 {
		return "cached plugin binary is empty (0 bytes)", true
	}
	if execErr := checkExecutableAccess(cleanPath, expectedOS, info); execErr != nil {
		return fmt.Sprintf("cached plugin binary lacks execute permission: %v", execErr), true
	}

	f, err := root.Open(base)
	if err != nil {
		return fmt.Sprintf("cannot read cached binary: %v", err), true
	}
	defer func() { _ = f.Close() }()

	return inspectBinaryHeader(f, expectedOS, expectedArch)
}

func inspectBinaryHeader(f *os.File, expectedOS, expectedArch string) (issue string, fatal bool) {
	var magic [4]byte
	n, err := io.ReadAtLeast(f, magic[:], 2)
	if err != nil {
		return fmt.Sprintf("truncated binary header (%d bytes)", n), true
	}

	// Allow shebang scripts (#!) used by local wrappers or test harnesses.
	if magic[0] == '#' && magic[1] == '!' {
		return "", false
	}

	// ELF magic: 0x7f 'E' 'L' 'F'
	if n == 4 && bytes.Equal(magic[:], []byte{0x7f, 'E', 'L', 'F'}) {
		ef, elfErr := elf.NewFile(f)
		if elfErr != nil {
			return fmt.Sprintf("corrupted ELF binary: %v", elfErr), true
		}
		defer func() { _ = ef.Close() }()

		gotArch := elfMachineToGOARCH(ef.Machine)
		if expectedOS != "linux" && expectedOS != "freebsd" {
			return fmt.Sprintf("ELF binary does not match host OS %s/%s", expectedOS, expectedArch), false
		}
		if gotArch != "" && gotArch != expectedArch {
			return fmt.Sprintf("ELF architecture %s does not match host %s/%s", gotArch, expectedOS, expectedArch), false
		}
		return "", false
	}

	// Mach-O magic (32/64-bit, little/big endian) & Fat/Universal Mach-O
	if n == 4 && isMachOMagic(magic) {
		if expectedOS != "darwin" {
			return fmt.Sprintf("Mach-O binary does not match host OS %s/%s", expectedOS, expectedArch), false
		}
		if isFatMachOMagic(magic) {
			ff, fatErr := macho.NewFatFile(f)
			if fatErr != nil {
				// Note: 0xcafebabe is shared with Java class files; surface clear message.
				return fmt.Sprintf("corrupted universal Mach-O binary: %v", fatErr), true
			}
			defer func() { _ = ff.Close() }()
			var arches []string
			matched := false
			for _, fatArch := range ff.Arches {
				a := machoCPUToGOARCH(fatArch.Cpu)
				if a != "" {
					arches = append(arches, a)
				}
				if a == expectedArch {
					matched = true
				}
			}
			if !matched && len(arches) > 0 {
				return fmt.Sprintf("universal Mach-O slices [%s] do not include host %s", strings.Join(arches, ", "), expectedArch), false
			}
			return "", false
		}

		mf, machoErr := macho.NewFile(f)
		if machoErr != nil {
			return fmt.Sprintf("corrupted Mach-O binary: %v", machoErr), true
		}
		defer func() { _ = mf.Close() }()
		gotArch := machoCPUToGOARCH(mf.Cpu)
		if gotArch != "" && gotArch != expectedArch {
			return fmt.Sprintf("Mach-O architecture %s does not match host %s/%s", gotArch, expectedOS, expectedArch), false
		}
		return "", false
	}

	// Windows PE magic: 'M' 'Z'
	if magic[0] == 'M' && magic[1] == 'Z' {
		if expectedOS != "windows" {
			return fmt.Sprintf("Windows PE binary does not match host OS %s/%s", expectedOS, expectedArch), false
		}
		pf, peErr := pe.NewFile(f)
		if peErr != nil {
			return fmt.Sprintf("corrupted Windows PE binary: %v", peErr), true
		}
		defer func() { _ = pf.Close() }()
		gotArch := peMachineToGOARCH(pf.Machine)
		if gotArch != "" && gotArch != expectedArch {
			return fmt.Sprintf("Windows PE architecture %s does not match host %s/%s", gotArch, expectedOS, expectedArch), false
		}
		return "", false
	}

	return "unrecognized or truncated executable format", true
}

func isMachOMagic(m [4]byte) bool {
	return bytes.Equal(m[:], []byte{0xcf, 0xfa, 0xed, 0xfe}) || // 64-bit LE
		bytes.Equal(m[:], []byte{0xfe, 0xed, 0xfa, 0xcf}) || // 64-bit BE
		bytes.Equal(m[:], []byte{0xce, 0xfa, 0xed, 0xfe}) || // 32-bit LE
		bytes.Equal(m[:], []byte{0xfe, 0xed, 0xfa, 0xce}) || // 32-bit BE
		isFatMachOMagic(m)
}

func isFatMachOMagic(m [4]byte) bool {
	return bytes.Equal(m[:], []byte{0xca, 0xfe, 0xba, 0xbe}) ||
		bytes.Equal(m[:], []byte{0xbe, 0xba, 0xfe, 0xca})
}

func elfMachineToGOARCH(m elf.Machine) string {
	switch m { //nolint:exhaustive // map supported Go plugin architectures
	case elf.EM_X86_64:
		return "amd64"
	case elf.EM_AARCH64:
		return "arm64"
	case elf.EM_386:
		return "386"
	case elf.EM_ARM:
		return "arm"
	default:
		return ""
	}
}

func machoCPUToGOARCH(c macho.Cpu) string {
	switch c { //nolint:exhaustive // map supported Go plugin architectures
	case macho.CpuAmd64:
		return "amd64"
	case macho.CpuArm64:
		return "arm64"
	case macho.Cpu386:
		return "386"
	default:
		return ""
	}
}

func peMachineToGOARCH(m uint16) string {
	switch m {
	case pe.IMAGE_FILE_MACHINE_AMD64:
		return "amd64"
	case pe.IMAGE_FILE_MACHINE_ARM64:
		return "arm64"
	case pe.IMAGE_FILE_MACHINE_I386:
		return "386"
	default:
		return ""
	}
}

func checkLocalSolutionLock(ctx context.Context, r *runner) (CheckResult, bool) {
	discCtx := ctx
	if r.workDir != "" {
		discCtx = provider.WithWorkingDirectory(ctx, r.workDir)
	}

	discOpts := append(
		[]load.DiscoverOption{load.WithDiscoveryMode(settings.DiscoveryModeResolver)},
		load.DiscoveryOptionsFromContext(discCtx)...,
	)
	loader := load.NewDiscoverLoader(
		load.NewFileLoader(load.WithParseOnly(), load.WithLenient()),
		r.binName,
		discOpts...,
	)
	found, err := loader.Discover(discCtx)
	if err != nil || len(found) == 0 {
		return CheckResult{}, false
	}

	solPath := found[0].Path
	bundleRoot := filepath.Dir(solPath)
	lockPath := filepath.Join(bundleRoot, bundler.DefaultLockFileName)
	remediation := fmt.Sprintf("%s lock update", r.binName)

	lf, err := bundler.LoadLockFile(lockPath)
	if err != nil {
		return CheckResult{
			Status:      StatusFail,
			Category:    CategoryPlugins,
			Check:       bundler.DefaultLockFileName,
			Message:     fmt.Sprintf("%s is invalid: %v", lockPath, err),
			Remediation: remediation,
		}, true
	}
	if lf == nil {
		return CheckResult{}, false
	}

	sol, _, solErr := bundler.LoadComposedSolution(solPath)
	if solErr != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryPlugins,
			Check:       bundler.DefaultLockFileName,
			Message:     fmt.Sprintf("cannot verify %s against %s: %v", bundler.DefaultLockFileName, filepath.Base(solPath), solErr),
			Remediation: fmt.Sprintf("%s validate -f %s", r.binName, solPath),
		}, true
	}

	driftReasons, fatal := evaluateSolutionLockConsistency(sol, bundleRoot, lf)
	if len(driftReasons) > 0 {
		status := StatusWarn
		if fatal {
			status = StatusFail
		}
		return CheckResult{
			Status:      status,
			Category:    CategoryPlugins,
			Check:       bundler.DefaultLockFileName,
			Message:     fmt.Sprintf("out of sync with %s: %s", filepath.Base(solPath), strings.Join(driftReasons, "; ")),
			Remediation: remediation,
		}, true
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryPlugins,
		Check:    bundler.DefaultLockFileName,
		Message:  fmt.Sprintf("consistent with %s (%d plugin(s), %d dependency(ies))", filepath.Base(solPath), len(lf.Plugins), len(lf.Dependencies)),
	}, true
}

func evaluateSolutionLockConsistency(sol *solution.Solution, bundleRoot string, lf *bundler.LockFile) (reasons []string, fatal bool) {
	matchedLockIdx := make(map[int]bool, len(lf.Plugins))

	for _, dep := range sol.Bundle.Plugins {
		lockedIdx := findUnclaimedLockPluginIndex(lf, dep, matchedLockIdx)
		if lockedIdx < 0 {
			reasons = append(reasons, fmt.Sprintf("declared plugin %s (%s) missing from lock", dep.DisplayName(), dep.Kind))
			continue
		}
		matchedLockIdx[lockedIdx] = true
		locked := &lf.Plugins[lockedIdx]

		if dep.Version != "" && !strings.EqualFold(dep.Version, "latest") {
			if locked.Constraint != "" && locked.Constraint != dep.Version {
				reasons = append(reasons, fmt.Sprintf("plugin %s constraint changed (%q -> %q)", dep.DisplayName(), locked.Constraint, dep.Version))
			} else if c, cErr := semver.NewConstraint(dep.Version); cErr == nil {
				if v, vErr := semver.NewVersion(locked.Version); vErr == nil && !c.Check(v) {
					reasons = append(reasons, fmt.Sprintf("plugin %s locked version %s does not satisfy %q", dep.DisplayName(), locked.Version, dep.Version))
				}
			}
		}
	}

	for idx, lp := range lf.Plugins {
		if !matchedLockIdx[idx] {
			reasons = append(reasons, fmt.Sprintf("stale plugin %s (%s) in lock not declared in bundle.plugins", lp.Name, lp.Kind))
		}
	}

	var discOpts []bundler.DiscoverOption
	if bundleRoot != "" {
		if ic, icErr := bundler.LoadScafctlIgnore(bundleRoot); icErr == nil {
			discOpts = append(discOpts, bundler.WithIgnoreChecker(ic))
		}
	}
	disc, discErr := bundler.DiscoverFiles(sol, bundleRoot, discOpts...)
	if discErr != nil {
		reasons = append(reasons, fmt.Sprintf("cannot discover solution dependencies: %v", discErr))
	}

	vendoredContentByIdx := make(map[int][]byte, len(lf.Dependencies))
	if len(lf.Dependencies) > 0 {
		root, err := os.OpenRoot(bundleRoot)
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("cannot open bundle root %s: %v", bundleRoot, err))
			return reasons, true
		}
		defer func() { _ = root.Close() }()

		for idx, dep := range lf.Dependencies {
			if strings.TrimSpace(dep.VendoredAt) == "" {
				continue
			}
			relPath := filepath.Clean(filepath.FromSlash(dep.VendoredAt))
			slashRel := filepath.ToSlash(relPath)
			if filepath.IsAbs(relPath) || relPath == "." || relPath == ".." || strings.HasPrefix(slashRel, "../") || !strings.HasPrefix(slashRel, bundler.VendorDirName+"/") {
				reasons = append(reasons, fmt.Sprintf("vendored dependency %s has invalid path %q (must be within %s)", dep.Ref, dep.VendoredAt, bundler.VendorDirName))
				fatal = true
				continue
			}
			if statErr := verifyRegularNoSymlinksInRoot(root, relPath); statErr != nil {
				if errors.Is(statErr, fs.ErrNotExist) {
					reasons = append(reasons, fmt.Sprintf("missing vendored file %s for %s", dep.VendoredAt, dep.Ref))
				} else {
					reasons = append(reasons, fmt.Sprintf("invalid vendored file %s: %v", dep.VendoredAt, statErr))
					fatal = true
				}
				continue
			}
			f, openErr := root.Open(relPath)
			if openErr != nil {
				reasons = append(reasons, fmt.Sprintf("cannot read vendored file %s: %v", dep.VendoredAt, openErr))
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(f, MaxVendoredFileBytes+1))
			_ = f.Close()
			if readErr != nil || int64(len(data)) > MaxVendoredFileBytes {
				reasons = append(reasons, fmt.Sprintf("cannot verify digest of %s", dep.VendoredAt))
				continue
			}
			if dep.Digest != "" {
				sum := sha256.Sum256(data)
				actual := fmt.Sprintf("sha256:%x", sum)
				if actual != dep.Digest {
					reasons = append(reasons, fmt.Sprintf("vendored file %s digest mismatch (expected %s, got %s)", dep.VendoredAt, dep.Digest, actual))
					fatal = true
					continue
				}
			}
			vendoredContentByIdx[idx] = data
		}
	}

	if disc != nil {
		reasons = append(reasons, reconcileLockDependencies(lf, disc.CatalogRefs, vendoredContentByIdx)...)
	}

	return reasons, fatal
}

func reconcileLockDependencies(
	lf *bundler.LockFile,
	directRefs []bundler.CatalogRefEntry,
	vendoredContentByIdx map[int][]byte,
) []string {
	var reasons []string
	matchedDepIdx := make(map[int]bool, len(lf.Dependencies))
	primaryRefMatched := make(map[int]bool, len(lf.Dependencies))
	failedDepIdx := make(map[int]bool, len(lf.Dependencies))
	seenRefsByDepIdx := make(map[int][]string, len(lf.Dependencies))
	visitedKeys := make(map[string]string)

	queue := slices.Clone(directRefs)
	queuedRefs := make(map[string]bool, len(queue))
	for _, r := range queue {
		queuedRefs[r.Ref] = true
	}

	for len(queue) > 0 {
		ref := queue[0]
		queue = queue[1:]

		depName := catalogRefArtifactName(ref.Ref)
		depIdx := findLockDependencyIndexByName(lf, depName)
		if depIdx < 0 {
			reasons = append(reasons, fmt.Sprintf("declared dependency %s missing from lock", ref.Ref))
			continue
		}
		matchedDepIdx[depIdx] = true
		lockedDep := &lf.Dependencies[depIdx]

		resolvedKey, expectedConstraint, matches := bundler.LockedDepMatchesRef(lockedDep, ref.Ref)
		if !matches {
			failedDepIdx[depIdx] = true
			reasons = append(reasons, fmt.Sprintf("dependency %s does not match locked entry %s (resolved %s)", ref.Ref, lockedDep.Ref, lockedDep.ResolvedVersion))
			continue
		}
		if prevRef, conflict := findConflictingDepKey(visitedKeys, depName, resolvedKey); conflict {
			failedDepIdx[depIdx] = true
			reasons = append(reasons, fmt.Sprintf("dependency %s conflicts with %s", ref.Ref, prevRef))
			continue
		}
		visitedKeys[resolvedKey] = ref.Ref
		seenRefsByDepIdx[depIdx] = append(seenRefsByDepIdx[depIdx], ref.Ref)
		if lockedDep.Ref == ref.Ref && lockedDep.Constraint == expectedConstraint {
			primaryRefMatched[depIdx] = true
		}

		if content, ok := vendoredContentByIdx[depIdx]; ok {
			var vendoredSol solution.Solution
			if vendoredSol.UnmarshalFromBytes(content) == nil {
				for _, subRef := range bundler.CatalogRefsFromSolution(&vendoredSol) {
					if !queuedRefs[subRef.Ref] {
						queuedRefs[subRef.Ref] = true
						queue = append(queue, subRef)
					}
				}
			}
		}
	}

	for idx, dep := range lf.Dependencies {
		if !matchedDepIdx[idx] {
			reasons = append(reasons, fmt.Sprintf("stale dependency %s in lock not referenced by solution", dep.Ref))
			continue
		}
		if !failedDepIdx[idx] && !primaryRefMatched[idx] && len(seenRefsByDepIdx[idx]) > 0 {
			depName := catalogRefArtifactName(dep.Ref)
			reasons = append(reasons, fmt.Sprintf("dependency %s constraint changed (%q -> %q)", depName, dep.Ref, seenRefsByDepIdx[idx][0]))
		}
	}

	return reasons
}

func catalogRefArtifactName(ref string) string {
	if idx := strings.LastIndex(ref, "@"); idx > 0 {
		return ref[:idx]
	}
	return ref
}

func findLockDependencyIndexByName(lf *bundler.LockFile, name string) int {
	for i := range lf.Dependencies {
		if catalogRefArtifactName(lf.Dependencies[i].Ref) == name {
			return i
		}
	}
	return -1
}

func findConflictingDepKey(visited map[string]string, name, resolvedKey string) (string, bool) {
	for prevKey, prevRef := range visited {
		if catalogRefArtifactName(prevKey) == name && prevKey != resolvedKey {
			return prevRef, true
		}
	}
	return "", false
}

func findUnclaimedLockPluginIndex(lf *bundler.LockFile, dep solution.PluginDependency, claimed map[int]bool) int {
	if byConstraint := lf.FindPluginByVersionConstraint(dep); byConstraint != nil {
		for idx := range lf.Plugins {
			if &lf.Plugins[idx] == byConstraint && !claimed[idx] {
				return idx
			}
		}
	}
	if byDep := lf.FindPluginByDep(dep); byDep != nil {
		for idx := range lf.Plugins {
			if &lf.Plugins[idx] == byDep && !claimed[idx] {
				return idx
			}
		}
	}
	wantKind := string(dep.PluginKind())
	wantName := dep.ArtifactName()
	for idx := range lf.Plugins {
		if claimed[idx] {
			continue
		}
		lp := &lf.Plugins[idx]
		if lp.Kind == wantKind && lp.Name == wantName && matchesLockPluginSource(lp, dep) {
			return idx
		}
	}
	return -1
}

func matchesLockPluginSource(lp *bundler.LockPlugin, dep solution.PluginDependency) bool {
	if lp == nil {
		return false
	}
	switch {
	case dep.HasRegistry():
		return lp.Source != nil && lp.Source.Registry == dep.Registry()
	case dep.HasBuilt():
		return lp.Source != nil && lp.Source.Built
	default:
		return lp.Source == nil
	}
}

func verifyRegularNoSymlinksInRoot(root *os.Root, relPath string) error {
	parts := strings.Split(filepath.ToSlash(relPath), "/")
	cur := ""
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if cur == "" {
			cur = part
		} else {
			cur = cur + "/" + part
		}
		fi, err := root.Lstat(filepath.FromSlash(cur))
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return errors.New("path traverses a symbolic link")
		}
		if i == len(parts)-1 && !fi.Mode().IsRegular() {
			return errors.New("path is not a regular file")
		}
	}
	return nil
}

func runMCPChecks(ctx context.Context, r *runner) []CheckResult {
	env := initconfig.Env{
		WorkDir: r.workDir,
		HomeDir: r.opts.HomeDir,
		GOOS:    r.goos,
	}
	inspected := initconfig.InspectConfigs(ctx, env, r.binName)
	if len(inspected) == 0 {
		return []CheckResult{{
			Status:   StatusPass,
			Category: CategoryMCP,
			Check:    "mcp integration",
			Message:  fmt.Sprintf("no MCP harness config files found (optional: '%s mcp init')", r.binName),
		}}
	}

	var resolvedCurrentExe string
	if exeInfo, err := r.inspectExecutable(r.binName); err == nil && !isTestExecutable(exeInfo.ResolvedPath) && exeInfo.PackageManager != update.PackageManagerGoRun {
		resolvedCurrentExe = exeInfo.ResolvedPath
	}

	var results []CheckResult
	matchedAny := false

	for _, item := range inspected {
		checkName := fmt.Sprintf("%s (%s)", item.Target, item.Scope)
		reinitCmd := fmt.Sprintf("%s mcp init --target %s --scope %s", r.binName, item.Target, item.Scope)

		if item.ParseErr != nil {
			matchedAny = true
			results = append(results, CheckResult{
				Status:      StatusWarn,
				Category:    CategoryMCP,
				Check:       checkName,
				Message:     fmt.Sprintf("invalid MCP config %s: %v", item.Path, item.ParseErr),
				Remediation: fmt.Sprintf("fix JSON syntax in %s (or remove the file) and run '%s'", item.Path, reinitCmd),
			})
			continue
		}

		if !item.Found {
			continue
		}
		matchedAny = true

		results = append(results, evaluateMCPEntry(item, checkName, reinitCmd, resolvedCurrentExe, r))
	}

	if !matchedAny {
		return []CheckResult{{
			Status:   StatusPass,
			Category: CategoryMCP,
			Check:    "mcp integration",
			Message:  fmt.Sprintf("inspected %d MCP config file(s); %s not registered (optional: '%s mcp init')", len(inspected), r.binName, r.binName),
		}}
	}

	return results
}

func evaluateMCPEntry(
	item initconfig.ConfigInspection,
	checkName, reinitCmd, resolvedCurrentExe string,
	r *runner,
) CheckResult {
	rawCmd := strings.TrimSpace(item.Command)
	if rawCmd == "" {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryMCP,
			Check:       checkName,
			Message:     fmt.Sprintf("%s entry %q has an empty command", item.Path, item.ServerKey),
			Remediation: reinitCmd,
		}
	}

	cmdStr := expandMCPWorkspaceVars(rawCmd, r.workDir, item.Scope)
	expandedArgs := make([]string, len(item.Args))
	for i, a := range item.Args {
		expandedArgs[i] = expandMCPWorkspaceVars(a, r.workDir, item.Scope)
	}

	if shellScript, dialect, isShell := initconfig.ExtractShellInlineScript(cmdStr, expandedArgs); isShell {
		return evaluateShellWrappedMCPEntry(item, cmdStr, shellScript, dialect, checkName, reinitCmd, resolvedCurrentExe, r)
	}

	if badRes, failed := validateMCPBinaryTarget(item, cmdStr, checkName, reinitCmd, resolvedCurrentExe, r); failed {
		return badRes
	}

	if !containsMCPServe(expandedArgs) {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryMCP,
			Check:       checkName,
			Message:     fmt.Sprintf("%s entry %q arguments do not invoke 'mcp serve'", item.Path, item.ServerKey),
			Remediation: reinitCmd,
		}
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryMCP,
		Check:    checkName,
		Message:  fmt.Sprintf("%s (%s mcp serve)", item.Path, cmdStr),
	}
}

func expandMCPWorkspaceVars(val, workDir string, scope initconfig.Scope) string {
	if scope != initconfig.ScopeProject || workDir == "" {
		return val
	}
	cleanWork := strings.TrimRight(workDir, `/\`)
	if cleanWork == "" {
		cleanWork = workDir
	}
	val = strings.ReplaceAll(val, "${workspaceFolder}", cleanWork)
	val = strings.ReplaceAll(val, "${workspaceRoot}", cleanWork)
	return val
}

func evaluateShellWrappedMCPEntry(
	item initconfig.ConfigInspection,
	shellCmd, inlineScript string,
	dialect initconfig.ShellDialect,
	checkName, reinitCmd, resolvedCurrentExe string,
	r *runner,
) CheckResult {
	// 1. Verify the shell executable itself exists and is executable (without comparing it against resolvedCurrentExe).
	isExplicitShell := filepath.IsAbs(shellCmd) || strings.ContainsAny(shellCmd, `/\`)
	if isExplicitShell {
		statTarget := shellCmd
		if !filepath.IsAbs(statTarget) && item.Scope == initconfig.ScopeProject && r.workDir != "" {
			statTarget = filepath.Join(r.workDir, statTarget)
		}
		info, err := os.Stat(statTarget)
		if (err != nil || info.IsDir()) && r.goos == "windows" && filepath.Ext(statTarget) == "" {
			if exeInfo, exeErr := os.Stat(statTarget + ".exe"); exeErr == nil && !exeInfo.IsDir() {
				statTarget += ".exe"
				info = exeInfo
				err = nil
			}
		}
		if err != nil || info.IsDir() {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryMCP,
				Check:       checkName,
				Message:     fmt.Sprintf("%s entry %q points to missing shell %s", item.Path, item.ServerKey, shellCmd),
				Remediation: reinitCmd,
			}
		}
		if execErr := checkExecutableAccess(statTarget, r.goos, info); execErr != nil {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryMCP,
				Check:       checkName,
				Message:     fmt.Sprintf("%s entry %q shell %s is not executable: %v", item.Path, item.ServerKey, statTarget, execErr),
				Remediation: execPermissionRemediation(statTarget, r.goos, reinitCmd),
			}
		}
	} else if _, err := r.lookPath(shellCmd); err != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryMCP,
			Check:       checkName,
			Message:     fmt.Sprintf("%s entry %q uses shell %q, which was not found on PATH", item.Path, item.ServerKey, shellCmd),
			Remediation: reinitCmd,
		}
	}

	// 2. Classify the inline shell command: validate simple single-command invocations
	// directly and report custom multi-statement or variable-expanded scripts as StatusInfo.
	simpleTarget, complexScript, matched := initconfig.ParseShellMCPServe(inlineScript, dialect, r.binName)
	if !matched {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryMCP,
			Check:       checkName,
			Message:     fmt.Sprintf("%s entry %q shell command does not invoke '%s mcp serve'", item.Path, item.ServerKey, r.binName),
			Remediation: reinitCmd,
		}
	}
	if complexScript {
		return CheckResult{
			Status:   StatusInfo,
			Category: CategoryMCP,
			Check:    checkName,
			Message:  fmt.Sprintf("%s (%s custom shell wrapper invoking %s mcp serve)", item.Path, shellCmd, r.binName),
		}
	}

	if badRes, failed := validateMCPBinaryTarget(item, simpleTarget, checkName, reinitCmd, resolvedCurrentExe, r); failed {
		return badRes
	}

	return CheckResult{
		Status:   StatusPass,
		Category: CategoryMCP,
		Check:    checkName,
		Message:  fmt.Sprintf("%s (%s -> %s mcp serve)", item.Path, shellCmd, simpleTarget),
	}
}

func validateMCPBinaryTarget(
	item initconfig.ConfigInspection,
	cmdStr string,
	checkName, reinitCmd, resolvedCurrentExe string,
	r *runner,
) (CheckResult, bool) {
	isExplicitPath := filepath.IsAbs(cmdStr) || strings.ContainsAny(cmdStr, `/\`)
	if isExplicitPath {
		statTarget := cmdStr
		if !filepath.IsAbs(statTarget) && item.Scope == initconfig.ScopeProject && r.workDir != "" {
			statTarget = filepath.Join(r.workDir, statTarget)
		}
		info, err := os.Stat(statTarget)
		if (err != nil || info.IsDir()) && r.goos == "windows" && filepath.Ext(statTarget) == "" {
			if exeInfo, exeErr := os.Stat(statTarget + ".exe"); exeErr == nil && !exeInfo.IsDir() {
				statTarget += ".exe"
				info = exeInfo
				err = nil
			}
		}
		if err != nil || info.IsDir() {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryMCP,
				Check:       checkName,
				Message:     fmt.Sprintf("%s entry %q points to missing binary %s", item.Path, item.ServerKey, cmdStr),
				Remediation: reinitCmd,
			}, true
		}
		resolvedCmd := statTarget
		targetStat := info
		if eval, evalErr := filepath.EvalSymlinks(statTarget); evalErr == nil {
			resolvedCmd = eval
			if rInfo, rErr := os.Stat(resolvedCmd); rErr == nil {
				targetStat = rInfo
			}
		}
		if execErr := checkExecutableAccess(resolvedCmd, r.goos, targetStat); execErr != nil {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryMCP,
				Check:       checkName,
				Message:     fmt.Sprintf("%s entry %q command %s is not executable: %v", item.Path, item.ServerKey, resolvedCmd, execErr),
				Remediation: execPermissionRemediation(resolvedCmd, r.goos, reinitCmd),
			}, true
		}
		if resolvedCurrentExe != "" && !sameExecutablePath(resolvedCmd, resolvedCurrentExe, r.goos) {
			return CheckResult{
				Status:      StatusWarn,
				Category:    CategoryMCP,
				Check:       checkName,
				Message:     fmt.Sprintf("%s entry %q points to outdated binary %s (current is %s)", item.Path, item.ServerKey, resolvedCmd, resolvedCurrentExe),
				Remediation: reinitCmd,
			}, true
		}
		return CheckResult{}, false
	}

	foundPath, err := r.lookPath(cmdStr)
	if err != nil {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryMCP,
			Check:       checkName,
			Message:     fmt.Sprintf("%s entry %q uses command %q, which was not found on PATH", item.Path, item.ServerKey, cmdStr),
			Remediation: fmt.Sprintf("add %s to PATH or re-run '%s'", r.binName, reinitCmd),
		}, true
	}
	resolvedFound := foundPath
	if eval, evalErr := filepath.EvalSymlinks(foundPath); evalErr == nil {
		resolvedFound = eval
	}
	if resolvedCurrentExe != "" && !sameExecutablePath(resolvedFound, resolvedCurrentExe, r.goos) {
		return CheckResult{
			Status:      StatusWarn,
			Category:    CategoryMCP,
			Check:       checkName,
			Message:     fmt.Sprintf("%s entry %q resolves %q to %s (current binary is %s)", item.Path, item.ServerKey, cmdStr, resolvedFound, resolvedCurrentExe),
			Remediation: fmt.Sprintf("update PATH order so %s comes first, or re-run '%s'", filepath.Dir(resolvedCurrentExe), reinitCmd),
		}, true
	}
	return CheckResult{}, false
}

func containsMCPServe(args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "mcp" && args[i+1] == "serve" {
			return true
		}
	}
	return false
}
