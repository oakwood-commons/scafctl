// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package directoryprovider implements the built-in directory provider for
// listing, creating, removing, copying, and moving directories.
package directoryprovider

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
)

// ProviderName is the name of this provider.
const ProviderName = "directory"

// Version is the semantic version of this provider.
const Version = "1.0.0"

const (
	// DefaultMaxDepth is the default recursion depth for directory listing.
	DefaultMaxDepth = 10
	// MaxAllowedDepth is the absolute maximum recursion depth.
	MaxAllowedDepth = 50
	// DefaultMaxFileSize is the default max file size for content reading (1 MB).
	DefaultMaxFileSize = 1 << 20
	// binaryDetectSize is the number of bytes to sample for binary detection.
	binaryDetectSize = 8192
)

// DirectoryProvider implements provider.Provider for directory operations.
type DirectoryProvider struct {
	descriptor *provider.Descriptor
}

// New creates a new built-in directory provider instance.
func New() *DirectoryProvider {
	return &DirectoryProvider{
		descriptor: buildDescriptor(),
	}
}

func buildDescriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:            ProviderName,
		DisplayName:     "Directory Provider",
		Description:     "Provider for directory operations: listing contents with filtering, creating, removing, copying, and moving directories",
		APIVersion:      "v1",
		Version:         semver.MustParse(Version),
		Category:        "filesystem",
		Tags:            []string{"directory", "filesystem", "listing", "glob", "scan"},
		WriteOperations: []string{"mkdir", "rmdir", "copy", "move"},
		Capabilities: []provider.Capability{
			provider.CapabilityFrom,
			provider.CapabilityAction,
		},
		Schema: schemahelper.ObjectSchema([]string{"operation", "path"}, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Operation to perform",
				schemahelper.WithExample("list"),
				schemahelper.WithEnum("list", "mkdir", "rmdir", "copy", "move")),
			"path": schemahelper.StringProp("Target directory path (absolute or relative)",
				schemahelper.WithExample("./src"),
				schemahelper.WithMaxLength(4096)),
			"recursive": schemahelper.BoolProp("Enable recursive directory traversal",
				schemahelper.WithDefault(false)),
			"maxDepth": schemahelper.IntProp("Maximum recursion depth (1-50)",
				schemahelper.WithDefault(DefaultMaxDepth),
				schemahelper.WithMinimum(1),
				schemahelper.WithMaximum(MaxAllowedDepth)),
			"includeContent": schemahelper.BoolProp("Read and include file contents in output",
				schemahelper.WithDefault(false)),
			"maxFileSize": schemahelper.IntProp("Maximum file size in bytes for content reading; files exceeding this are skipped",
				schemahelper.WithDefault(DefaultMaxFileSize),
				schemahelper.WithMinimum(0)),
			"filterGlob": schemahelper.StringProp("Glob pattern to filter entries (e.g., '*.go', '**/*.yaml'). Mutually exclusive with filterRegex",
				schemahelper.WithExample("*.go"),
				schemahelper.WithMaxLength(500)),
			"filterRegex": schemahelper.StringProp("Regular expression to filter entry names. Mutually exclusive with filterGlob",
				schemahelper.WithExample("^test_.*\\.py$"),
				schemahelper.WithMaxLength(500)),
			"excludeHidden": schemahelper.BoolProp("Exclude hidden files and directories (names starting with '.')",
				schemahelper.WithDefault(false)),
			"checksum": schemahelper.StringProp("Compute checksum for files (requires includeContent). Supported: sha256, sha512",
				schemahelper.WithEnum("sha256", "sha512")),
			"createDirs": schemahelper.BoolProp("Create parent directories for mkdir (like mkdir -p)",
				schemahelper.WithDefault(false)),
			"destination": schemahelper.StringProp("Destination path for copy or move operation",
				schemahelper.WithMaxLength(4096)),
			"filesOnly": schemahelper.BoolProp("Exclude directory entries from list output; only file entries are returned",
				schemahelper.WithDefault(false)),
			"force": schemahelper.BoolProp("Force removal of non-empty directories for rmdir",
				schemahelper.WithDefault(false)),
			"relativeTo": schemahelper.StringProp(
				"Base directory anchor for resolving relative path and destination inputs. "+
					"solution: resolve relative to the solution file's directory (falling back to working directory). "+
					"cwd: resolve relative to the process working directory. "+
					"auto (default): uses the output directory as the anchor in action mode when set (with "+
					"containment validation); otherwise the working directory.",
				schemahelper.WithExample("solution"),
				schemahelper.WithDefault("auto"),
				schemahelper.WithEnum("auto", "solution", "cwd"),
			),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"entries": schemahelper.ArrayProp("List of directory entries",
					schemahelper.WithItems(schemahelper.ObjectProp("A directory entry",
						nil,
						map[string]*jsonschema.Schema{
							"path":              schemahelper.StringProp("Relative path from the listed directory"),
							"absolutePath":      schemahelper.StringProp("Absolute filesystem path"),
							"name":              schemahelper.StringProp("File or directory name"),
							"extension":         schemahelper.StringProp("File extension including dot (e.g., '.go')"),
							"size":              schemahelper.IntProp("Size in bytes"),
							"isDir":             schemahelper.BoolProp("Whether this entry is a directory"),
							"type":              schemahelper.StringProp("Entry type: file or dir"),
							"mode":              schemahelper.StringProp("File permission mode (e.g., '0644')"),
							"modTime":           schemahelper.StringProp("Last modification time in RFC3339 format"),
							"mimeType":          schemahelper.StringProp("MIME type based on file extension"),
							"content":           schemahelper.StringProp("File content (only when includeContent is true)"),
							"contentEncoding":   schemahelper.StringProp("Content encoding: text or base64"),
							"checksum":          schemahelper.StringProp("File checksum (only when checksum algorithm is specified)"),
							"checksumAlgorithm": schemahelper.StringProp("Checksum algorithm used"),
						},
					))),
				"totalCount": schemahelper.IntProp("Total number of entries"),
				"dirCount":   schemahelper.IntProp("Number of directories"),
				"fileCount":  schemahelper.IntProp("Number of files"),
				"totalSize":  schemahelper.IntProp("Total size of all files in bytes"),
				"basePath":   schemahelper.StringProp("Absolute path of the listed directory"),
			}),
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"success":     schemahelper.BoolProp("Whether the operation succeeded"),
				"operation":   schemahelper.StringProp("Operation that was performed"),
				"path":        schemahelper.StringProp("Absolute path of the target directory"),
				"destination": schemahelper.StringProp("Absolute destination path (for copy and move operations)"),
			}),
		},
		WhatIf: func(_ context.Context, input any) (string, error) {
			inputs, ok := input.(map[string]any)
			if !ok {
				return "", nil
			}
			return describeWhatIf(inputs), nil
		},
		Examples: []provider.Example{
			{
				Name:        "List directory contents",
				Description: "List files and directories in the current directory",
				YAML: `name: list-src
provider: directory
inputs:
  operation: list
  path: ./src`,
			},
			{
				Name:        "Recursive listing with glob filter",
				Description: "Recursively list all Go files in a directory",
				YAML: `name: find-go-files
provider: directory
inputs:
  operation: list
  path: ./pkg
  recursive: true
  filterGlob: "*.go"`,
			},
			{
				Name:        "List with file contents",
				Description: "List YAML files and include their contents",
				YAML: `name: read-configs
provider: directory
inputs:
  operation: list
  path: ./config
  recursive: true
  includeContent: true
  filterGlob: "*.yaml"
  maxFileSize: 524288`,
			},
			{
				Name:        "Create directory",
				Description: "Create a nested directory structure",
				YAML: `name: create-output-dir
provider: directory
inputs:
  operation: mkdir
  path: ./output/reports/2026
  createDirs: true`,
			},
			{
				Name:        "Remove directory",
				Description: "Force-remove a directory and all its contents",
				YAML: `name: cleanup-temp
provider: directory
inputs:
  operation: rmdir
  path: ./tmp/build-output
  force: true`,
			},
			{
				Name:        "Copy directory",
				Description: "Copy a directory tree to a new location",
				YAML: `name: backup-config
provider: directory
inputs:
  operation: copy
  path: ./config
  destination: ./config-backup`,
			},
			{
				Name:        "Move directory",
				Description: "Move (rename) a directory to a new path",
				YAML: `name: rename-output
provider: directory
inputs:
  operation: move
  path: ./output
  destination: ./dist`,
			},
		},
	}
}

func describeWhatIf(inputs map[string]any) string {
	operation, _ := inputs["operation"].(string)
	path, _ := inputs["path"].(string)

	switch operation {
	case "mkdir":
		return fmt.Sprintf("Would create directory %s", path)
	case "rmdir":
		return fmt.Sprintf("Would remove directory %s", path)
	case "copy":
		dest, _ := inputs["destination"].(string)
		return fmt.Sprintf("Would copy directory %s to %s", path, dest)
	case "move":
		dest, _ := inputs["destination"].(string)
		return fmt.Sprintf("Would move directory %s to %s", path, dest)
	case "list":
		return fmt.Sprintf("Would list directory %s", path)
	default:
		return fmt.Sprintf("Would perform directory %s on %s", operation, path)
	}
}

// Descriptor returns the provider descriptor.
func (p *DirectoryProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

// Execute performs the directory operation.
func (p *DirectoryProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
	}

	lgr := logger.FromContext(ctx)

	operation, ok := inputs["operation"].(string)
	if !ok {
		return nil, fmt.Errorf("%s: operation is required and must be a string", ProviderName)
	}

	path, ok := inputs["path"].(string)
	if !ok {
		return nil, fmt.Errorf("%s: path is required and must be a string", ProviderName)
	}

	relativeTo, _ := inputs["relativeTo"].(string)
	readOnly := operation == "list" || operation == "copy"
	srcPinRoot, absPath, err := resolvePathRelPinned(ctx, path, relativeTo, operation, readOnly)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid path: %w", ProviderName, err)
	}

	lgr.V(1).Info("executing provider", "provider", ProviderName, "operation", operation, "path", path)

	if provider.DryRunFromContext(ctx) {
		result, dryErr := p.executeDryRun(ctx, operation, srcPinRoot, absPath, inputs)
		if dryErr != nil {
			return nil, fmt.Errorf("%s: %w", ProviderName, dryErr)
		}
		lgr.V(1).Info("provider completed (dry-run)", "provider", ProviderName, "operation", operation)
		return result, nil
	}

	var result *provider.Output
	switch operation {
	case "list":
		result, err = p.executeList(ctx, srcPinRoot, absPath, inputs)
	case "mkdir":
		result, err = p.executeMkdir(ctx, srcPinRoot, absPath, inputs)
	case "rmdir":
		result, err = p.executeRmdir(ctx, srcPinRoot, absPath, inputs)
	case "copy":
		result, err = p.executeCopy(ctx, srcPinRoot, absPath, inputs)
	case "move":
		result, err = p.executeMove(ctx, srcPinRoot, absPath, inputs)
	default:
		return nil, fmt.Errorf("%s: unsupported operation: %s", ProviderName, operation)
	}

	if err != nil {
		return nil, fmt.Errorf("%s: %w", ProviderName, err)
	}

	lgr.V(1).Info("provider completed", "provider", ProviderName, "operation", operation)
	return result, nil
}

func validateRelativeTo(relativeTo string) error {
	switch relativeTo {
	case "solution", "cwd", "auto", "":
		return nil
	default:
		return fmt.Errorf("unsupported relativeTo value %q: must be one of \"auto\", \"solution\", or \"cwd\"", relativeTo)
	}
}

func isPathAbsolute(p string) bool {
	return filepath.IsAbs(p) || scafpath.HasWindowsDrivePrefix(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\")
}

func resolvePathRel(ctx context.Context, path, relativeTo, operation string, readOnly bool) (string, error) {
	_, resolved, err := resolvePathRelPinned(ctx, path, relativeTo, operation, readOnly)
	return resolved, err
}

func resolvePathRelPinned(ctx context.Context, path, relativeTo, operation string, readOnly bool) (string, string, error) {
	if err := validateRelativeTo(relativeTo); err != nil {
		return "", "", err
	}

	if runmode.FromContext(ctx) == runmode.API {
		return provider.ResolveAPISandboxDirTarget(ctx, path, relativeTo, readOnly, operation == "rmdir")
	}

	if isPathAbsolute(path) {
		return "", filepath.Clean(path), nil
	}

	var anchorDir string
	var anchorLabel string
	switch relativeTo {
	case "solution":
		anchorLabel = "solution"
		if solDir, ok := provider.SolutionDirectoryFromContext(ctx); ok && solDir != "" {
			anchorDir = solDir
		} else {
			cwd, err := provider.GetWorkingDirectory(ctx)
			if err != nil {
				return "", "", fmt.Errorf("getting working directory: %w", err)
			}
			anchorDir = cwd
		}

	case "cwd":
		anchorLabel = "working"
		cwd, err := provider.GetWorkingDirectory(ctx)
		if err != nil {
			return "", "", fmt.Errorf("getting working directory: %w", err)
		}
		anchorDir = cwd

	default: // "auto" or ""
		resolved, err := provider.ResolvePath(ctx, path)
		if err != nil {
			return "", "", err
		}
		var pinRoot string
		if !readOnly {
			if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK && mode == provider.CapabilityAction {
				if outputDir, dirOK := provider.OutputDirectoryFromContext(ctx); dirOK && outputDir != "" {
					pinRoot = filepath.Clean(outputDir)
				}
			}
		}
		return pinRoot, resolved, nil
	}

	if !isPathAbsolute(anchorDir) {
		absAnchor, err := filepath.Abs(anchorDir)
		if err != nil {
			return "", "", err
		}
		anchorDir = absAnchor
	}
	anchorDir = filepath.Clean(anchorDir)
	resolved := filepath.Clean(filepath.Join(anchorDir, path))

	var pinRoot string
	if !readOnly {
		if err := validateOutputDirContainmentIfAction(ctx, path, resolved); err != nil {
			return "", "", err
		}
		if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK && mode == provider.CapabilityAction {
			if outputDir, dirOK := provider.OutputDirectoryFromContext(ctx); dirOK && outputDir != "" {
				pinRoot = filepath.Clean(outputDir)
			}
		}
	}

	if err := provider.ValidatePathContainment(anchorDir, resolved); err != nil {
		return "", "", fmt.Errorf("path %q resolves to %q which is outside %s directory %q: %w",
			path, resolved, anchorLabel, anchorDir, err)
	}
	if pinRoot == "" {
		pinRoot = anchorDir
	}

	return pinRoot, resolved, nil
}

func validateOutputDirContainmentIfAction(ctx context.Context, rawPath, resolved string) error {
	if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK && mode == provider.CapabilityAction {
		if outputDir, dirOK := provider.OutputDirectoryFromContext(ctx); dirOK && outputDir != "" {
			if err := provider.ValidatePathContainment(outputDir, resolved); err != nil {
				return fmt.Errorf("path %q resolves outside output directory %q: %w", rawPath, outputDir, err)
			}
		}
	}
	return nil
}

type listOptions struct {
	recursive      bool
	maxDepth       int
	includeContent bool
	maxFileSize    int64
	filterGlob     string
	filterRegex    *regexp.Regexp
	excludeHidden  bool
	checksum       string
	filesOnly      bool
}

type entryInfo struct {
	Path              string `json:"path"`
	AbsolutePath      string `json:"absolutePath"`
	Name              string `json:"name"`
	Extension         string `json:"extension"`
	Size              int64  `json:"size"`
	IsDir             bool   `json:"isDir"`
	Type              string `json:"type"`
	Mode              string `json:"mode"`
	ModTime           string `json:"modTime"`
	MimeType          string `json:"mimeType,omitempty"`
	Content           string `json:"content,omitempty"`
	ContentEncoding   string `json:"contentEncoding,omitempty"`
	HasContent        bool   `json:"-"`
	Checksum          string `json:"checksum,omitempty"`
	ChecksumAlgorithm string `json:"checksumAlgorithm,omitempty"`
}

func parseListOptions(inputs map[string]any) (*listOptions, error) {
	opts := &listOptions{
		maxDepth:    DefaultMaxDepth,
		maxFileSize: DefaultMaxFileSize,
	}

	if v, ok := inputs["recursive"].(bool); ok {
		opts.recursive = v
	}

	if v, ok := inputs["maxDepth"]; ok {
		depth, err := toInt(v)
		if err != nil {
			return nil, fmt.Errorf("maxDepth must be an integer: %w", err)
		}
		if depth < 1 || depth > MaxAllowedDepth {
			return nil, fmt.Errorf("maxDepth must be between 1 and %d, got %d", MaxAllowedDepth, depth)
		}
		opts.maxDepth = depth
	}

	if v, ok := inputs["includeContent"].(bool); ok {
		opts.includeContent = v
	}

	if v, ok := inputs["maxFileSize"]; ok {
		size, err := toInt64(v)
		if err != nil {
			return nil, fmt.Errorf("maxFileSize must be an integer: %w", err)
		}
		if size < 0 {
			return nil, fmt.Errorf("maxFileSize must be non-negative, got %d", size)
		}
		opts.maxFileSize = size
	}

	if v, ok := inputs["filterGlob"].(string); ok && v != "" {
		opts.filterGlob = v
	}

	if v, ok := inputs["filterRegex"].(string); ok && v != "" {
		if opts.filterGlob != "" {
			return nil, fmt.Errorf("filterGlob and filterRegex are mutually exclusive")
		}
		re, err := regexp.Compile(v)
		if err != nil {
			return nil, fmt.Errorf("invalid filterRegex: %w", err)
		}
		opts.filterRegex = re
	}

	if v, ok := inputs["excludeHidden"].(bool); ok {
		opts.excludeHidden = v
	}

	if v, ok := inputs["filesOnly"].(bool); ok {
		opts.filesOnly = v
	}

	if v, ok := inputs["checksum"].(string); ok && v != "" {
		switch v {
		case "sha256", "sha512":
			opts.checksum = v
		default:
			return nil, fmt.Errorf("unsupported checksum algorithm: %s (supported: sha256, sha512)", v)
		}
	}

	return opts, nil
}

func (p *DirectoryProvider) executeList(ctx context.Context, pinRoot, absPath string, inputs map[string]any) (*provider.Output, error) {
	var dirRoot *os.Root
	var err error
	if pinRoot != "" {
		dirRoot, err = openExistingDirRootPinned(absPath, pinRoot, "target")
		if err != nil {
			return nil, err
		}
	} else {
		info, statErr := os.Stat(absPath)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				return nil, fmt.Errorf("directory does not exist: %s", absPath)
			}
			return nil, fmt.Errorf("failed to stat path: %w", statErr)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("path is not a directory: %s", absPath)
		}
		dirRoot, err = os.OpenRoot(absPath)
		if err != nil {
			return nil, err
		}
	}
	defer func() { _ = dirRoot.Close() }()

	opts, err := parseListOptions(inputs)
	if err != nil {
		return nil, err
	}

	var entries []map[string]any
	var warnings []string
	var dirCount, fileCount int
	var totalSize int64

	walkErr := p.walkDirectory(ctx, dirRoot, absPath, absPath, 0, opts, func(entry entryInfo) {
		entries = append(entries, entryToMap(entry))
		if entry.IsDir {
			dirCount++
		} else {
			fileCount++
			totalSize += entry.Size
		}
	}, &warnings)

	if walkErr != nil {
		return nil, walkErr
	}

	if entries == nil {
		entries = []map[string]any{}
	}

	output := &provider.Output{
		Data: map[string]any{
			"entries":    entries,
			"totalCount": dirCount + fileCount,
			"dirCount":   dirCount,
			"fileCount":  fileCount,
			"totalSize":  totalSize,
			"basePath":   absPath,
		},
	}

	if len(warnings) > 0 {
		output.Warnings = warnings
	}

	return output, nil
}

func (p *DirectoryProvider) walkDirectory(
	ctx context.Context,
	dirRoot *os.Root,
	basePath, currentPath string,
	depth int,
	opts *listOptions,
	emit func(entryInfo),
	warnings *[]string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	dirEntries, err := readRootDirEntries(dirRoot)
	if err != nil {
		return fmt.Errorf("failed to read directory %s: %w", currentPath, err)
	}

	for _, de := range dirEntries {
		if err := ctx.Err(); err != nil {
			return err
		}

		name := de.Name()

		if opts.excludeHidden && strings.HasPrefix(name, ".") {
			continue
		}

		if de.Type()&fs.ModeSymlink != 0 {
			continue
		}

		entryPath := filepath.Join(currentPath, name)
		relPath, _ := filepath.Rel(basePath, entryPath)

		fi, err := dirRoot.Lstat(name)
		if err != nil {
			*warnings = append(*warnings, fmt.Sprintf("failed to stat %s: %v", relPath, err))
			continue
		}

		if fi.Mode()&fs.ModeSymlink != 0 {
			continue
		}

		isDir := fi.IsDir()

		recurseSubdir := func() error {
			subRoot, openErr := dirRoot.OpenRoot(name)
			if openErr != nil {
				return openErr
			}
			defer func() { _ = subRoot.Close() }()
			return p.walkDirectory(ctx, subRoot, basePath, entryPath, depth+1, opts, emit, warnings)
		}

		if !matchesFilter(name, opts) {
			if isDir && opts.recursive && depth < opts.maxDepth {
				if walkErr := recurseSubdir(); walkErr != nil {
					if errors.Is(walkErr, context.Canceled) || errors.Is(walkErr, context.DeadlineExceeded) {
						return walkErr
					}
					*warnings = append(*warnings, fmt.Sprintf("error traversing %s: %v", relPath, walkErr))
				}
			}
			continue
		}

		entry := entryInfo{
			Path:         filepath.ToSlash(relPath),
			AbsolutePath: entryPath,
			Name:         name,
			Size:         fi.Size(),
			IsDir:        isDir,
			Mode:         fmt.Sprintf("%04o", fi.Mode().Perm()),
			ModTime:      fi.ModTime().UTC().Format(time.RFC3339),
		}

		if isDir {
			entry.Type = "dir"
		} else {
			entry.Extension = filepath.Ext(name)
			if entry.Extension != "" {
				entry.MimeType = mime.TypeByExtension(entry.Extension)
			}
			entry.Type = "file"

			if opts.includeContent && fi.Size() <= opts.maxFileSize {
				content, encoding, cs, readErr := readFileWithChecksumInRoot(ctx, dirRoot, name, entryPath, opts.checksum, opts.maxFileSize)
				if readErr != nil {
					if errors.Is(readErr, context.Canceled) || errors.Is(readErr, context.DeadlineExceeded) {
						return readErr
					}
					if errors.Is(readErr, errFileExceedsMaxSize) {
						*warnings = append(*warnings, fmt.Sprintf("skipped content for %s: size exceeds maxFileSize %d", relPath, opts.maxFileSize))
					} else {
						*warnings = append(*warnings, fmt.Sprintf("failed to read %s: %v", relPath, readErr))
					}
				} else {
					entry.Content = content
					entry.ContentEncoding = encoding
					entry.HasContent = true
					if opts.checksum != "" {
						entry.Checksum = cs
						entry.ChecksumAlgorithm = opts.checksum
					}
				}
			} else if opts.includeContent && fi.Size() > opts.maxFileSize {
				*warnings = append(*warnings, fmt.Sprintf("skipped content for %s: size %d exceeds maxFileSize %d", relPath, fi.Size(), opts.maxFileSize))
			}
		}

		if !isDir || !opts.filesOnly {
			emit(entry)
		}

		if isDir && opts.recursive && depth < opts.maxDepth {
			if walkErr := recurseSubdir(); walkErr != nil {
				if errors.Is(walkErr, context.Canceled) || errors.Is(walkErr, context.DeadlineExceeded) {
					return walkErr
				}
				*warnings = append(*warnings, fmt.Sprintf("error traversing %s: %v", relPath, walkErr))
			}
		}
	}

	return nil
}

func matchesFilter(name string, opts *listOptions) bool {
	if opts.filterGlob != "" {
		matched, err := filepath.Match(opts.filterGlob, name)
		if err != nil {
			return false
		}
		return matched
	}

	if opts.filterRegex != nil {
		return opts.filterRegex.MatchString(name)
	}

	return true
}

func entryToMap(e entryInfo) map[string]any {
	m := map[string]any{
		"path":         e.Path,
		"absolutePath": e.AbsolutePath,
		"name":         e.Name,
		"extension":    e.Extension,
		"size":         e.Size,
		"isDir":        e.IsDir,
		"type":         e.Type,
		"mode":         e.Mode,
		"modTime":      e.ModTime,
	}
	if e.MimeType != "" {
		m["mimeType"] = e.MimeType
	}
	if e.HasContent {
		m["content"] = e.Content
		m["contentEncoding"] = e.ContentEncoding
	}
	if e.Checksum != "" {
		m["checksum"] = e.Checksum
		m["checksumAlgorithm"] = e.ChecksumAlgorithm
	}

	return m
}

func openRegularFileInRoot(root *os.Root, name, displayPath string) (*os.File, fs.FileInfo, error) {
	lstatInfo, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !lstatInfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("source is not a regular file: %s", displayPath)
	}

	f, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}

	openedInfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !os.SameFile(lstatInfo, openedInfo) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("source file changed between check and open (possible symlink attack): %s", displayPath)
	}

	return f, lstatInfo, nil
}

var errFileExceedsMaxSize = errors.New("file content exceeds maxFileSize")

func readFileWithChecksumInRoot(ctx context.Context, root *os.Root, name, displayPath, algorithm string, maxFileSize int64) (content, encoding, checksum string, err error) {
	if err := ctx.Err(); err != nil {
		return "", "", "", err
	}

	f, _, err := openRegularFileInRoot(root, name, displayPath)
	if err != nil {
		return "", "", "", err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	var r io.Reader = f
	if maxFileSize >= 0 {
		limit := maxFileSize
		if maxFileSize < math.MaxInt64 {
			limit = maxFileSize + 1
		}
		r = io.LimitReader(f, limit)
	}

	data, err := io.ReadAll(r)
	if err != nil {
		return "", "", "", err
	}
	if maxFileSize >= 0 && int64(len(data)) > maxFileSize {
		return "", "", "", errFileExceedsMaxSize
	}

	if isBinary(data) {
		content = base64.StdEncoding.EncodeToString(data)
		encoding = "base64"
	} else {
		content = string(data)
		encoding = "text"
	}

	if algorithm != "" {
		checksum, err = computeBytesChecksum(data, algorithm)
		if err != nil {
			return "", "", "", err
		}
	}

	return content, encoding, checksum, nil
}

func isBinary(data []byte) bool {
	sample := data
	if len(sample) > binaryDetectSize {
		sample = sample[:binaryDetectSize]
	}

	for _, b := range sample {
		if b == 0 {
			return true
		}
	}

	return false
}

func computeBytesChecksum(data []byte, algorithm string) (string, error) {
	switch algorithm {
	case "sha256":
		sum := sha256.Sum256(data)
		return fmt.Sprintf("%x", sum), nil
	case "sha512":
		sum := sha512.Sum512(data)
		return fmt.Sprintf("%x", sum), nil
	default:
		return "", fmt.Errorf("unsupported algorithm: %s", algorithm)
	}
}

func (p *DirectoryProvider) executeMkdir(ctx context.Context, pinRoot, absPath string, inputs map[string]any) (*provider.Output, error) {
	createDirs, _ := inputs["createDirs"].(bool)

	switch {
	case pinRoot != "":
		createPin := createDirs && runmode.FromContext(ctx) != runmode.API
		pinHandle, rel, err := openPinnedParent(pinRoot, absPath, createPin)
		if err != nil {
			return nil, fmt.Errorf("failed to create directory: %w", err)
		}
		defer func() { _ = pinHandle.Close() }()

		switch {
		case rel == ".":
			if !createDirs {
				return nil, fmt.Errorf("failed to create directory: %w", os.ErrExist)
			}
		case createDirs:
			if err := pinHandle.MkdirAll(rel, 0o750); err != nil {
				return nil, fmt.Errorf("failed to create directories: %w", err)
			}
		default:
			if err := pinHandle.Mkdir(rel, 0o750); err != nil {
				return nil, fmt.Errorf("failed to create directory: %w", err)
			}
		}
	case createDirs:
		if err := os.MkdirAll(absPath, 0o750); err != nil {
			return nil, fmt.Errorf("failed to create directories: %w", err)
		}
	default:
		if err := os.Mkdir(absPath, 0o750); err != nil {
			return nil, fmt.Errorf("failed to create directory: %w", err)
		}
	}

	return &provider.Output{
		Data: map[string]any{
			"success":   true,
			"operation": "mkdir",
			"path":      absPath,
		},
	}, nil
}

func (p *DirectoryProvider) executeRmdir(ctx context.Context, pinRoot, absPath string, inputs map[string]any) (*provider.Output, error) {
	force, _ := inputs["force"].(bool)

	if pinRoot != "" {
		pinHandle, rel, err := openPinnedParent(pinRoot, absPath, false)
		if err != nil {
			return nil, err
		}
		if rel != "." {
			defer func() { _ = pinHandle.Close() }()
			info, statErr := pinHandle.Lstat(rel)
			if statErr != nil {
				if os.IsNotExist(statErr) {
					return nil, fmt.Errorf("directory does not exist: %s", absPath)
				}
				return nil, fmt.Errorf("failed to stat path: %w", statErr)
			}
			if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
				return nil, fmt.Errorf("path is not a directory: %s", absPath)
			}
			if force {
				if err := pinHandle.RemoveAll(rel); err != nil {
					return nil, fmt.Errorf("failed to remove directory: %w", err)
				}
			} else {
				if err := pinHandle.Remove(rel); err != nil {
					return nil, fmt.Errorf("failed to remove directory (is it empty?): %w", err)
				}
			}
			return &provider.Output{
				Data: map[string]any{
					"success":   true,
					"operation": "rmdir",
					"path":      absPath,
				},
			}, nil
		}
		_ = pinHandle.Close()
		if runmode.FromContext(ctx) == runmode.API {
			return nil, fmt.Errorf("cannot remove workspace root directory %q in API server mode", absPath)
		}
	}

	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("directory does not exist: %s", absPath)
		}
		return nil, fmt.Errorf("failed to stat path: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("path is not a directory: %s", absPath)
	}

	if force {
		if err := os.RemoveAll(absPath); err != nil {
			return nil, fmt.Errorf("failed to remove directory: %w", err)
		}
	} else {
		if err := os.Remove(absPath); err != nil {
			return nil, fmt.Errorf("failed to remove directory (is it empty?): %w", err)
		}
	}

	return &provider.Output{
		Data: map[string]any{
			"success":   true,
			"operation": "rmdir",
			"path":      absPath,
		},
	}, nil
}

func (p *DirectoryProvider) executeCopy(ctx context.Context, srcPinRoot, absPath string, inputs map[string]any) (*provider.Output, error) {
	destination, ok := inputs["destination"].(string)
	if !ok || destination == "" {
		return nil, fmt.Errorf("destination is required for copy operation")
	}

	relativeTo, _ := inputs["relativeTo"].(string)
	dstPinRoot, absDest, err := resolvePathRelPinned(ctx, destination, relativeTo, "copy", false)
	if err != nil {
		return nil, fmt.Errorf("invalid destination path: %w", err)
	}

	if err := validateDistinctDestination(absPath, absDest); err != nil {
		return nil, err
	}

	if err := copyDirPinned(ctx, absPath, srcPinRoot, absDest, dstPinRoot); err != nil {
		return nil, fmt.Errorf("failed to copy directory: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success":     true,
			"operation":   "copy",
			"path":        absPath,
			"destination": absDest,
		},
	}, nil
}

func (p *DirectoryProvider) executeMove(ctx context.Context, srcPinRoot, absPath string, inputs map[string]any) (*provider.Output, error) {
	destination, ok := inputs["destination"].(string)
	if !ok || destination == "" {
		return nil, fmt.Errorf("destination is required for move operation")
	}

	relativeTo, _ := inputs["relativeTo"].(string)
	dstPinRoot, absDest, err := resolvePathRelPinned(ctx, destination, relativeTo, "move", false)
	if err != nil {
		return nil, fmt.Errorf("invalid destination path: %w", err)
	}

	if err := validateDistinctDestination(absPath, absDest); err != nil {
		return nil, err
	}

	switch {
	case srcPinRoot != "" && filepath.Clean(srcPinRoot) == filepath.Clean(dstPinRoot):
		pinHandle, srcRel, err := openPinnedParent(srcPinRoot, absPath, false)
		if err != nil {
			return nil, err
		}
		dstRel, err := filepath.Rel(filepath.Clean(dstPinRoot), filepath.Clean(absDest))
		if err != nil || dstRel == ".." || strings.HasPrefix(dstRel, ".."+string(filepath.Separator)) {
			_ = pinHandle.Close()
			return nil, fmt.Errorf("destination %q escapes pinned root %q", absDest, dstPinRoot)
		}
		info, lerr := pinHandle.Lstat(srcRel)
		if lerr != nil {
			_ = pinHandle.Close()
			if os.IsNotExist(lerr) {
				return nil, fmt.Errorf("source directory does not exist: %s", absPath)
			}
			return nil, fmt.Errorf("failed to stat source: %w", lerr)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			_ = pinHandle.Close()
			return nil, fmt.Errorf("source directory cannot be a symlink: %s", absPath)
		}
		if !info.IsDir() {
			_ = pinHandle.Close()
			return nil, fmt.Errorf("source is not a directory: %s", absPath)
		}
		renameErr := pinHandle.Rename(srcRel, dstRel)
		_ = pinHandle.Close()
		if renameErr != nil {
			if !errors.Is(renameErr, syscall.EXDEV) {
				return nil, fmt.Errorf("failed to rename directory: %w", renameErr)
			}
			if err := moveDirCrossDevicePinned(ctx, absPath, srcPinRoot, absDest, dstPinRoot); err != nil {
				return nil, err
			}
		}

	case srcPinRoot != "" || dstPinRoot != "":
		if err := moveDirCrossDevicePinned(ctx, absPath, srcPinRoot, absDest, dstPinRoot); err != nil {
			return nil, err
		}

	default:
		info, err := os.Lstat(absPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("source directory does not exist: %s", absPath)
			}
			return nil, fmt.Errorf("failed to stat source: %w", err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("source directory cannot be a symlink: %s", absPath)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("source is not a directory: %s", absPath)
		}
		if renameErr := os.Rename(absPath, absDest); renameErr != nil {
			if !errors.Is(renameErr, syscall.EXDEV) {
				return nil, fmt.Errorf("failed to rename directory: %w", renameErr)
			}
			if err := moveDirCrossDevicePinned(ctx, absPath, "", absDest, ""); err != nil {
				return nil, err
			}
		}
	}

	return &provider.Output{
		Data: map[string]any{
			"success":     true,
			"operation":   "move",
			"path":        absPath,
			"destination": absDest,
		},
	}, nil
}

func moveDirCrossDevice(ctx context.Context, src, dst string) error {
	return moveDirCrossDevicePinned(ctx, src, "", dst, "")
}

func moveDirCrossDevicePinned(ctx context.Context, src, srcPinRoot, dst, dstPinRoot string) error {
	if err := rejectSymlinksInDirTreePinned(ctx, src, srcPinRoot); err != nil {
		return err
	}
	if err := copyDirPinned(ctx, src, srcPinRoot, dst, dstPinRoot); err != nil {
		return fmt.Errorf("failed to move directory (copy phase): %w", err)
	}
	if srcPinRoot != "" {
		pinHandle, rel, err := openPinnedParent(srcPinRoot, src, false)
		if err != nil {
			return fmt.Errorf("failed to move directory (remove source phase): %w", err)
		}
		if rel != "." {
			rmErr := pinHandle.RemoveAll(rel)
			_ = pinHandle.Close()
			if rmErr != nil {
				return fmt.Errorf("failed to move directory (remove source phase): %w", rmErr)
			}
			return nil
		}
		_ = pinHandle.Close()
	}
	if err := os.RemoveAll(src); err != nil {
		return fmt.Errorf("failed to move directory (remove source phase): %w", err)
	}
	return nil
}

func rejectSymlinksInDirTreePinned(ctx context.Context, src, srcPinRoot string) error {
	root, err := openExistingDirRootPinned(src, srcPinRoot, "source")
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	return rejectSymlinksInRoot(ctx, root, src)
}

func rejectSymlinksInRoot(ctx context.Context, root *os.Root, displayDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := readRootDirEntries(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		entryDisplay := filepath.Join(displayDir, name)
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("cannot move directory across filesystems: source contains symlink %q", entryDisplay)
		}
		if info.IsDir() {
			subRoot, err := root.OpenRoot(name)
			if err != nil {
				return err
			}
			err = rejectSymlinksInRoot(ctx, subRoot, entryDisplay)
			_ = subRoot.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func validateDistinctDestination(absSrc, absDest string) error {
	if provider.ValidatePathContainment(absSrc, absDest) == nil {
		return fmt.Errorf("destination %q cannot be the same as or inside source directory %q", absDest, absSrc)
	}
	return nil
}

func readRootDirEntries(root *os.Root) ([]fs.DirEntry, error) {
	dirFile, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dirFile.Close() }()
	return dirFile.ReadDir(-1)
}

func openOrCreateDirRootPinned(dst, pinRoot string, perm fs.FileMode) (*os.Root, error) {
	if pinRoot != "" {
		cleanPin := filepath.Clean(pinRoot)
		cleanDst := filepath.Clean(dst)
		rel, err := filepath.Rel(cleanPin, cleanDst)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("destination %q escapes pinned root %q", dst, pinRoot)
		}
		pinHandle, err := os.OpenRoot(cleanPin)
		if err != nil {
			return nil, err
		}
		if rel == "." {
			return pinHandle, nil
		}
		defer func() { _ = pinHandle.Close() }()
		if dstInfo, lerr := pinHandle.Lstat(rel); lerr == nil {
			if dstInfo.Mode()&fs.ModeSymlink != 0 {
				return nil, fmt.Errorf("destination is a symlink: %s", dst)
			}
			if !dstInfo.IsDir() {
				return nil, fmt.Errorf("destination is not a directory: %s", dst)
			}
			return pinHandle.OpenRoot(rel)
		} else if !os.IsNotExist(lerr) {
			return nil, lerr
		}
		if mkErr := pinHandle.MkdirAll(rel, perm); mkErr != nil {
			return nil, fmt.Errorf("creating destination directory: %w", mkErr)
		}
		return pinHandle.OpenRoot(rel)
	}
	return openOrCreateDirRoot(dst, perm)
}

func openOrCreateDirRoot(dst string, perm fs.FileMode) (*os.Root, error) {
	cleanDst := filepath.Clean(dst)
	if dstInfo, err := os.Lstat(cleanDst); err == nil {
		if dstInfo.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("destination is a symlink: %s", dst)
		}
		if !dstInfo.IsDir() {
			return nil, fmt.Errorf("destination is not a directory: %s", dst)
		}
		return os.OpenRoot(cleanDst)
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	cur := filepath.Dir(cleanDst)
	var missing []string
	missing = append(missing, filepath.Base(cleanDst))
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			if info.Mode()&fs.ModeSymlink != 0 {
				return nil, fmt.Errorf("destination parent is a symlink: %s", cur)
			}
			if !info.IsDir() {
				return nil, fmt.Errorf("destination parent is not a directory: %s", cur)
			}
			break
		}
		if !os.IsNotExist(err) {
			return nil, err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil, err
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}

	realAnc, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return nil, err
	}
	ancRoot, err := os.OpenRoot(realAnc)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ancRoot.Close() }()

	slices.Reverse(missing)
	rel := filepath.Join(missing...)
	if err := ancRoot.MkdirAll(rel, perm); err != nil {
		return nil, fmt.Errorf("creating destination directory: %w", err)
	}
	return ancRoot.OpenRoot(rel)
}

func openPinnedParent(pinRoot, absPath string, createPinRoot bool) (*os.Root, string, error) {
	cleanPin := filepath.Clean(pinRoot)
	cleanTarget := filepath.Clean(absPath)
	rel, err := filepath.Rel(cleanPin, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, "", fmt.Errorf("path %q escapes pinned root %q", absPath, pinRoot)
	}
	root, err := os.OpenRoot(cleanPin)
	if err != nil {
		if createPinRoot && errors.Is(err, os.ErrNotExist) {
			if mkErr := os.MkdirAll(cleanPin, 0o750); mkErr != nil {
				return nil, "", fmt.Errorf("failed to create pinned root: %w", mkErr)
			}
			root, err = os.OpenRoot(cleanPin)
		}
		if err != nil {
			return nil, "", err
		}
	}
	return root, rel, nil
}

func openExistingDirRootPinned(dir, pinRoot, label string) (*os.Root, error) {
	if pinRoot == "" {
		info, err := os.Lstat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("%s directory does not exist: %s", label, dir)
			}
			return nil, fmt.Errorf("failed to stat %s: %w", label, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s directory cannot be a symlink: %s", label, dir)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory: %s", label, dir)
		}
		return os.OpenRoot(dir)
	}
	pinHandle, rel, err := openPinnedParent(pinRoot, dir, false)
	if err != nil {
		return nil, err
	}
	if rel == "." {
		return pinHandle, nil
	}
	defer func() { _ = pinHandle.Close() }()
	info, err := pinHandle.Lstat(rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%s directory does not exist: %s", label, dir)
		}
		return nil, fmt.Errorf("failed to stat %s: %w", label, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s directory cannot be a symlink: %s", label, dir)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory: %s", label, dir)
	}
	return pinHandle.OpenRoot(rel)
}

func copyDirPinned(ctx context.Context, src, srcPinRoot, dst, dstPinRoot string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	srcRoot, err := openExistingDirRootPinned(src, srcPinRoot, "source")
	if err != nil {
		return err
	}
	defer func() { _ = srcRoot.Close() }()

	srcInfo, err := srcRoot.Stat(".")
	if err != nil {
		return err
	}

	origPerm := srcInfo.Mode().Perm()
	dstRoot, err := openOrCreateDirRootPinned(dst, dstPinRoot, origPerm|0o700)
	if err != nil {
		return err
	}
	defer func() { _ = dstRoot.Close() }()

	return copyDirInRoots(ctx, srcRoot, dstRoot, origPerm, src, dst)
}

func copyDirInRoots(ctx context.Context, srcRoot, dstRoot *os.Root, origPerm fs.FileMode, srcDisplay, dstDisplay string) error {
	entries, err := readRootDirEntries(srcRoot)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}

		if entry.Type()&fs.ModeSymlink != 0 {
			continue
		}

		name := entry.Name()
		srcPath := filepath.Join(srcDisplay, name)
		dstPath := filepath.Join(dstDisplay, name)

		srcInfo, err := srcRoot.Lstat(name)
		if err != nil {
			return err
		}
		if srcInfo.Mode()&fs.ModeSymlink != 0 {
			continue
		}

		if srcInfo.IsDir() {
			subSrcRoot, err := srcRoot.OpenRoot(name)
			if err != nil {
				return err
			}
			subDstRoot, err := openOrCreateSubdirRoot(dstRoot, name, dstPath, srcInfo.Mode().Perm()|0o700)
			if err != nil {
				_ = subSrcRoot.Close()
				return err
			}

			copyErr := copyDirInRoots(ctx, subSrcRoot, subDstRoot, srcInfo.Mode().Perm(), srcPath, dstPath)
			_ = subSrcRoot.Close()
			_ = subDstRoot.Close()
			if copyErr != nil {
				return copyErr
			}
		} else {
			if err := copyFileInRoots(ctx, srcRoot, name, srcPath, dstRoot, name, dstPath); err != nil {
				return err
			}
		}
	}

	if origPerm&0o700 != 0o700 {
		if err := dstRoot.Chmod(".", origPerm); err != nil {
			return fmt.Errorf("restoring destination directory permissions: %w", err)
		}
	}

	return nil
}

func openOrCreateSubdirRoot(parent *os.Root, name, displayPath string, perm fs.FileMode) (*os.Root, error) {
	existingInfo, err := parent.Lstat(name)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		if mkErr := parent.Mkdir(name, perm); mkErr != nil {
			return nil, fmt.Errorf("creating destination directory: %w", mkErr)
		}
		return parent.OpenRoot(name)
	}
	if existingInfo.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("destination subdirectory is a symlink: %s", displayPath)
	}
	if !existingInfo.IsDir() {
		return nil, fmt.Errorf("destination exists and is not a directory: %s", displayPath)
	}
	subRoot, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	openedInfo, err := subRoot.Stat(".")
	if err != nil {
		_ = subRoot.Close()
		return nil, err
	}
	if !os.SameFile(existingInfo, openedInfo) {
		_ = subRoot.Close()
		return nil, fmt.Errorf("destination subdirectory changed between check and open: %s", displayPath)
	}
	return subRoot, nil
}

// copyFile copies a single file from src to dst, preserving permissions and
// rejecting symlinks at both source and destination.
func copyFile(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	srcRoot, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		return err
	}
	defer func() { _ = srcRoot.Close() }()

	dstRoot, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer func() { _ = dstRoot.Close() }()

	return copyFileInRoots(ctx, srcRoot, filepath.Base(src), src, dstRoot, filepath.Base(dst), dst)
}

func copyFileInRoots(ctx context.Context, srcRoot *os.Root, srcName, srcDisplay string, dstRoot *os.Root, dstName, dstDisplay string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}

	srcFile, lstatInfo, err := openRegularFileInRoot(srcRoot, srcName, srcDisplay)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := srcFile.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	var existingDstInfo fs.FileInfo
	if dstInfo, dstErr := dstRoot.Lstat(dstName); dstErr == nil {
		if dstInfo.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("destination is a symlink: %s", dstDisplay)
		}
		if dstInfo.IsDir() {
			return fmt.Errorf("destination is a directory: %s", dstDisplay)
		}
		if !dstInfo.Mode().IsRegular() {
			return fmt.Errorf("destination is not a regular file: %s", dstDisplay)
		}
		existingDstInfo = dstInfo
	} else if !os.IsNotExist(dstErr) {
		return dstErr
	}

	dstPerm := lstatInfo.Mode().Perm()
	dstFile, err := dstRoot.OpenFile(dstName, os.O_CREATE|os.O_WRONLY, dstPerm)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := dstFile.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	openedDstInfo, err := dstFile.Stat()
	if err != nil {
		return err
	}
	if !openedDstInfo.Mode().IsRegular() {
		return fmt.Errorf("destination is not a regular file: %s", dstDisplay)
	}
	if os.SameFile(lstatInfo, openedDstInfo) {
		return fmt.Errorf("destination %q is the same file as source %q", dstDisplay, srcDisplay)
	}
	if existingDstInfo != nil && !os.SameFile(existingDstInfo, openedDstInfo) {
		return fmt.Errorf("destination file changed between check and open: %s", dstDisplay)
	}

	if err := dstFile.Truncate(0); err != nil {
		return err
	}

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}

	if err := dstFile.Chmod(dstPerm); err != nil {
		return err
	}

	return nil
}

func (p *DirectoryProvider) executeDryRun(ctx context.Context, operation, pinRoot, absPath string, inputs map[string]any) (*provider.Output, error) {
	switch operation {
	case "list":
		return p.executeList(ctx, pinRoot, absPath, inputs)

	case "mkdir":
		createDirs, _ := inputs["createDirs"].(bool)
		msg := fmt.Sprintf("Would create directory: %s", absPath)
		if createDirs {
			msg = fmt.Sprintf("Would create directory tree: %s", absPath)
		}
		return &provider.Output{
			Data: map[string]any{
				"success":   true,
				"operation": "mkdir",
				"path":      absPath,
				"_dryRun":   true,
				"_message":  msg,
			},
		}, nil

	case "rmdir":
		force, _ := inputs["force"].(bool)
		msg := fmt.Sprintf("Would remove directory: %s", absPath)
		if force {
			msg = fmt.Sprintf("Would force-remove directory and contents: %s", absPath)
		}
		return &provider.Output{
			Data: map[string]any{
				"success":   true,
				"operation": "rmdir",
				"path":      absPath,
				"_dryRun":   true,
				"_message":  msg,
			},
		}, nil

	case "copy":
		destination, ok := inputs["destination"].(string)
		if !ok || destination == "" {
			return nil, fmt.Errorf("destination is required for copy operation")
		}
		relativeTo, _ := inputs["relativeTo"].(string)
		absDest, err := resolvePathRel(ctx, destination, relativeTo, "copy", false)
		if err != nil {
			return nil, fmt.Errorf("resolving copy destination: %w", err)
		}
		return &provider.Output{
			Data: map[string]any{
				"success":     true,
				"operation":   "copy",
				"path":        absPath,
				"destination": absDest,
				"_dryRun":     true,
				"_message":    fmt.Sprintf("Would copy %s to %s", absPath, absDest),
			},
		}, nil

	case "move":
		destination, ok := inputs["destination"].(string)
		if !ok || destination == "" {
			return nil, fmt.Errorf("destination is required for move operation")
		}
		relativeTo, _ := inputs["relativeTo"].(string)
		absDest, err := resolvePathRel(ctx, destination, relativeTo, "move", false)
		if err != nil {
			return nil, fmt.Errorf("resolving move destination: %w", err)
		}
		return &provider.Output{
			Data: map[string]any{
				"success":     true,
				"operation":   "move",
				"path":        absPath,
				"destination": absDest,
				"_dryRun":     true,
				"_message":    fmt.Sprintf("Would move %s to %s", absPath, absDest),
			},
		}, nil

	default:
		return nil, fmt.Errorf("unsupported operation: %s", operation)
	}
}

func toInt(v any) (int, error) {
	switch val := v.(type) {
	case int:
		return val, nil
	case int64:
		return int(val), nil
	case float64:
		return int(val), nil
	case json.Number:
		n, err := val.Int64()
		if err != nil {
			return 0, err
		}
		return int(n), nil
	default:
		return 0, fmt.Errorf("cannot convert %T to int", v)
	}
}

func toInt64(v any) (int64, error) {
	switch val := v.(type) {
	case int:
		return int64(val), nil
	case int64:
		return val, nil
	case float64:
		return int64(val), nil
	case json.Number:
		return val.Int64()
	default:
		return 0, fmt.Errorf("cannot convert %T to int64", v)
	}
}
