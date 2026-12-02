// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package settings

import (
	"context"
	"runtime/debug"
	"strings"
)

var readBuildInfo = debug.ReadBuildInfo

// EngineVersion returns the effective scafctl engine version.
//
// When scafctl is built directly with ldflags (setting VersionInformation.BuildVersion
// to a value other than DefaultBuildVersion), that build version takes precedence.
// When scafctl is imported as a Go library by an embedder (leaving
// VersionInformation.BuildVersion at DefaultBuildVersion), EngineVersion reads
// the dependency version for github.com/oakwood-commons/scafctl from Go module
// build metadata via runtime/debug.ReadBuildInfo(), falling back to
// VersionInformation.BuildVersion when module info is unavailable.
func EngineVersion() string {
	return engineVersionFrom(VersionInformation.BuildVersion, readBuildInfo)
}

func engineVersionFrom(buildVer string, buildInfoFn func() (*debug.BuildInfo, bool)) string {
	trimmed := strings.TrimSpace(buildVer)
	if trimmed != "" && trimmed != DefaultBuildVersion && trimmed != "dev" {
		return trimmed
	}
	if buildInfoFn != nil {
		if bi, ok := buildInfoFn(); ok && bi != nil {
			for _, dep := range bi.Deps {
				if dep == nil || dep.Path != ModulePath {
					continue
				}
				if dep.Replace != nil {
					if rv := strings.TrimSpace(dep.Replace.Version); rv != "" && rv != "(devel)" {
						return rv
					}
				}
				if dv := strings.TrimSpace(dep.Version); dv != "" && dv != "(devel)" {
					return dv
				}
			}
			if bi.Main.Path == ModulePath {
				if mv := strings.TrimSpace(bi.Main.Version); mv != "" && mv != "(devel)" {
					return mv
				}
			}
		}
	}
	if trimmed != "" {
		return trimmed
	}
	return DefaultBuildVersion
}

// EffectiveServiceVersion returns the version string to advertise for the
// running CLI or server: versionExtra.BuildVersion when supplied by an embedder,
// otherwise EngineVersion().
func EffectiveServiceVersion(versionExtra *VersionInfo) string {
	if versionExtra != nil {
		if v := strings.TrimSpace(versionExtra.BuildVersion); v != "" {
			return v
		}
	}
	return EngineVersion()
}

// EffectiveVersionFromContext returns the embedder version stored on ctx when
// non-empty, falling back to EngineVersion().
func EffectiveVersionFromContext(ctx context.Context) string {
	if ctx != nil {
		if s, ok := FromContext(ctx); ok && s != nil {
			if v := strings.TrimSpace(s.EmbedderVersion); v != "" {
				return v
			}
		}
	}
	return EngineVersion()
}

// RuntimeProvenance is the primitive, dependency-free description of who
// performed a run: the execution engine (the scafctl library) and the invoking
// CLI/frontend. It is the single source of truth for provenance fallback
// semantics -- the state and resolver-snapshot packages adapt it into their own
// struct families rather than reimplementing the "default CLI to engine" logic.
//
// When the CLI fields are empty they mirror the engine fields, which is the
// case for direct (non-embedded) scafctl use.
type RuntimeProvenance struct {
	// EngineName is the execution engine name (typically CliBinaryName).
	EngineName string
	// EngineVersion is the engine build version.
	EngineVersion string
	// CLIName is the invoking CLI/frontend binary name. Empty mirrors EngineName.
	CLIName string
	// CLIVersion is the invoking CLI/frontend version. Empty mirrors EngineVersion.
	CLIVersion string
}

// ResolvedCLIName returns the effective CLI name, falling back to the engine
// name when no distinct invoker is set.
func (p RuntimeProvenance) ResolvedCLIName() string {
	if p.CLIName != "" {
		return p.CLIName
	}
	return p.EngineName
}

// ResolvedCLIVersion returns the effective CLI version, falling back to the
// engine version when no distinct invoker version is set.
func (p RuntimeProvenance) ResolvedCLIVersion() string {
	if p.CLIVersion != "" {
		return p.CLIVersion
	}
	return p.EngineVersion
}

// RuntimeProvenanceFromContext builds provenance from the ambient CLI settings.
// The engine identity is always scafctl at its build version. The CLI identity
// is the configured binary name and (when embedded) the embedder version;
// otherwise it defaults to the engine via the Resolved* accessors.
//
// engineVersion is passed explicitly so callers that already hold a build
// version string (e.g. snapshot capture) stay authoritative; when empty it
// falls back to EngineVersion().
func RuntimeProvenanceFromContext(ctx context.Context, engineVersion string) RuntimeProvenance {
	if engineVersion == "" {
		engineVersion = EngineVersion()
	}
	p := RuntimeProvenance{
		EngineName:    CliBinaryName,
		EngineVersion: engineVersion,
	}
	if s, ok := FromContext(ctx); ok {
		if s.BinaryName != "" {
			p.CLIName = s.BinaryName
		}
		p.CLIVersion = s.EmbedderVersion
	}
	return p
}
