// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package paths

import (
	"fmt"
	"strings"
)

// SupportedPlatforms lists the platforms accepted by IllustrativePaths.
var SupportedPlatforms = []string{"linux", "darwin", "macos", "windows"}

// PathInfo represents information about a path used by scafctl.
type PathInfo struct {
	Name        string `json:"name" yaml:"name"`
	Path        string `json:"path" yaml:"path"`
	Description string `json:"description" yaml:"description"`
	XDGVariable string `json:"xdgVariable,omitempty" yaml:"xdgVariable,omitempty"`
}

// AllPaths returns the actual resolved paths for the current platform.
func AllPaths() []PathInfo {
	return AllPathsFor("")
}

// AllPathsFor returns the actual resolved paths for appName (or AppName() when empty).
func AllPathsFor(appName string) []PathInfo {
	configPath, err := ConfigFileFor(appName)
	if err != nil {
		configPath = fmt.Sprintf("(error: %v)", err)
	}

	secretsPath, err := SecretsDirFor(appName)
	if err != nil {
		secretsPath = fmt.Sprintf("(error: %v)", err)
	}

	return []PathInfo{
		{
			Name:        "Config",
			Path:        configPath,
			Description: "Configuration file",
			XDGVariable: "XDG_CONFIG_HOME",
		},
		{
			Name:        "Secrets",
			Path:        secretsPath,
			Description: "Encrypted secrets storage",
			XDGVariable: "XDG_DATA_HOME",
		},
		{
			Name:        "Data",
			Path:        DataDirFor(appName),
			Description: "User data directory",
			XDGVariable: "XDG_DATA_HOME",
		},
		{
			Name:        "Catalog",
			Path:        CatalogDirFor(appName),
			Description: "Default local catalog",
			XDGVariable: "XDG_DATA_HOME",
		},
		{
			Name:        "Cache",
			Path:        CacheDirFor(appName),
			Description: "Cache directory",
			XDGVariable: "XDG_CACHE_HOME",
		},
		{
			Name:        "HTTP Cache",
			Path:        HTTPCacheDirFor(appName),
			Description: "HTTP response cache",
			XDGVariable: "XDG_CACHE_HOME",
		},
	}
}

// IllustrativePaths returns illustrative default paths for a given platform.
// These are the XDG defaults when no environment variables are set.
func IllustrativePaths(platform string) []PathInfo {
	return IllustrativePathsFor(platform, "")
}

// IllustrativePathsFor returns illustrative default paths for platform and
// appName (or AppName() when appName is empty).
func IllustrativePathsFor(platform, appName string) []PathInfo {
	var configHome, dataHome, cacheHome string

	switch platform {
	case "linux":
		configHome = "~/.config"
		dataHome = "~/.local/share"
		cacheHome = "~/.cache"
	case "darwin":
		configHome = "~/.config"
		dataHome = "~/.local/share"
		cacheHome = "~/.cache"
	case "windows":
		configHome = "%LOCALAPPDATA%"
		dataHome = "%LOCALAPPDATA%"
		cacheHome = "%LOCALAPPDATA%\\cache"
	default:
		// Fallback to Linux-style paths
		configHome = "~/.config"
		dataHome = "~/.local/share"
		cacheHome = "~/.cache"
	}

	// Use appropriate path separator
	sep := "/"
	if platform == "windows" {
		sep = "\\"
	}

	join := func(parts ...string) string {
		return strings.Join(parts, sep)
	}

	name := resolveAppName(appName)

	return []PathInfo{
		{
			Name:        "Config",
			Path:        join(configHome, name, "config.yaml"),
			Description: "Configuration file",
			XDGVariable: "XDG_CONFIG_HOME",
		},
		{
			Name:        "Secrets",
			Path:        join(dataHome, name, "secrets"),
			Description: "Encrypted secrets storage",
			XDGVariable: "XDG_DATA_HOME",
		},
		{
			Name:        "Data",
			Path:        join(dataHome, name),
			Description: "User data directory",
			XDGVariable: "XDG_DATA_HOME",
		},
		{
			Name:        "Catalog",
			Path:        join(dataHome, name, "catalog"),
			Description: "Default local catalog",
			XDGVariable: "XDG_DATA_HOME",
		},
		{
			Name:        "Cache",
			Path:        join(cacheHome, name),
			Description: "Cache directory",
			XDGVariable: "XDG_CACHE_HOME",
		},
		{
			Name:        "HTTP Cache",
			Path:        join(cacheHome, name, "http-cache"),
			Description: "HTTP response cache",
			XDGVariable: "XDG_CACHE_HOME",
		},
	}
}
