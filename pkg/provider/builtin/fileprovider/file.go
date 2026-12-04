// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fileprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	yaml "gopkg.in/yaml.v3"

	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
)

// ProviderName is the name of this provider.
const ProviderName = "file"

// Parse modes for the read operation's optional parse input. These constants
// back both the input schema enum and the parseContent switch so the two
// cannot drift apart.
const (
	parseModeJSON = "json"
	parseModeYAML = "yaml"
	parseModeAuto = "auto"
)

// encodingBinary is the encoding value for which structured parsing is skipped.
const encodingBinary = "binary"

// FileProvider provides filesystem operations.
type FileProvider struct {
	descriptor *provider.Descriptor
	mergeMu    sync.Mutex
	mergeLocks map[string]*mergePathLock
}

// NewFileProvider creates a new file provider instance.
func NewFileProvider() *FileProvider {
	version := semver.MustParse("1.0.0")

	return &FileProvider{
		descriptor: &provider.Descriptor{
			Name:        "file",
			DisplayName: "File Provider",
			Description: "Provider for filesystem operations (read, write, merge, exists, delete)",
			APIVersion:  "v1",
			Version:     version,
			Category:    "filesystem",
			WhatIf: func(_ context.Context, input any) (string, error) {
				inputs, ok := input.(map[string]any)
				if !ok {
					return "", nil
				}
				operation, _ := inputs["operation"].(string)
				path, _ := inputs["path"].(string)
				switch operation {
				case "write":
					return fmt.Sprintf("Would write file %s", path), nil
				case "merge":
					format, _ := inputs["format"].(string)
					if format == "" {
						format = string(DefaultMergeFormat)
					}
					return fmt.Sprintf("Would merge file %s (format: %s)", path, format), nil
				case "delete":
					return fmt.Sprintf("Would delete file %s", path), nil
				case "read":
					return fmt.Sprintf("Would read file %s", path), nil
				case "exists":
					return fmt.Sprintf("Would check if file exists: %s", path), nil
				case "write-tree":
					basePath, _ := inputs["basePath"].(string)
					return fmt.Sprintf("Would write file tree to %s", basePath), nil
				case "state_load":
					return fmt.Sprintf("Would load state from %s", path), nil
				case "state_save":
					return fmt.Sprintf("Would save state to %s", path), nil
				case "state_delete":
					return fmt.Sprintf("Would delete state at %s", path), nil
				default:
					return fmt.Sprintf("Would perform file %s on %s", operation, path), nil
				}
			},
			Capabilities: []provider.Capability{
				provider.CapabilityFrom,      // read, exists operations
				provider.CapabilityAction,    // write, merge, delete operations
				provider.CapabilityTransform, // transform operations on file content
				provider.CapabilityState,     // state_load, state_save, state_delete operations
			},
			WriteOperations: []string{"write", "merge", "delete", "write-tree", "state_save", "state_delete"},
			Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
				"operation": schemahelper.StringProp("Operation to perform",
					schemahelper.WithExample("read"),
					schemahelper.WithEnum("read", "write", "merge", "exists", "delete", "write-tree", "state_load", "state_save", "state_delete")),
				"data": schemahelper.AnyProp("The full StateData object to persist (required for state_save operation)"),
				"path": schemahelper.StringProp("File path (absolute or relative). Required for read, write, merge, exists, delete operations.",
					schemahelper.WithExample("./config.yaml"),
					schemahelper.WithMaxLength(4096)),
				"content": func() *jsonschema.Schema {
					maxLen := MaxContentBytes
					return &jsonschema.Schema{
						Types:       []string{"string", "object"},
						Description: "Content to write or merge (required for write and merge operations). Accepts a string for write and all merge formats, or a structured object/map for json and yaml merge operations.",
						Examples:    []any{"data: value"},
						MaxLength:   &maxLen,
					}
				}(),
				"format": schemahelper.StringProp(
					"Format strategy for the merge operation. "+
						"auto (default): detect from file extension (.json -> json, .yaml/.yml -> yaml, otherwise lines). "+
						"json: parse JSON object, recursively deep-merge maps, and format with indentation. "+
						"yaml: parse YAML mapping via map[string]any, recursively deep-merge maps (comments are not preserved), and marshal YAML. "+
						"lines: preserve existing line order and append incoming lines not already present.",
					schemahelper.WithExample(string(DefaultMergeFormat)),
					schemahelper.WithDefault(string(DefaultMergeFormat)),
					schemahelper.WithEnum(
						string(MergeFormatAuto),
						string(MergeFormatJSON),
						string(MergeFormatYAML),
						string(MergeFormatLines),
					),
				),
				"createDirs": schemahelper.BoolProp("Create parent directories if they don't exist (for write and merge operations). Defaults to true.",
					schemahelper.WithExample(true),
					schemahelper.WithDefault(true)),
				"encoding": schemahelper.StringProp("File encoding for read/write operations",
					schemahelper.WithExample("utf-8"),
					schemahelper.WithDefault("utf-8"),
					schemahelper.WithEnum("utf-8", "binary")),
				"parse": schemahelper.StringProp("Parse the file content into a structured object (read operation). "+
					"When set, the parsed value is returned in the 'object' output field alongside the raw 'content'. "+
					"json: parse as JSON. yaml: parse as YAML. auto: pick the decoder from the file extension "+
					"(.json, .yaml, .yml), falling back to content sniffing (YAML then JSON) for other extensions. "+
					"Malformed content returns an error. When omitted, only the raw string 'content' is returned. "+
					"Ignored when encoding is binary.",
					schemahelper.WithExample(parseModeAuto),
					schemahelper.WithEnum(parseModeJSON, parseModeYAML, parseModeAuto)),
				"basePath": schemahelper.StringProp("Destination root directory (required for write-tree operation). Entries are written relative to this path.",
					schemahelper.WithExample("./output"),
					schemahelper.WithMaxLength(4096)),
				"entries": schemahelper.ArrayProp("Array of {path, content} objects to write (required for write-tree operation). "+
					"Entries without a content field (e.g. directory entries) are silently skipped. "+
					"Typically produced by the go-template provider's render-tree operation.",
					schemahelper.WithItems(schemahelper.ObjectProp(
						"A file entry with relative path and optional content to write",
						[]string{"path"},
						map[string]*jsonschema.Schema{
							"path":    schemahelper.StringProp("Relative file path within basePath"),
							"content": schemahelper.AnyProp("File content to write. Strings are written as-is; non-string values (maps, arrays, numbers, bools) are auto-serialized to JSON."),
							"onConflict": schemahelper.StringProp("Per-entry conflict resolution strategy override",
								schemahelper.WithEnum("error", "overwrite", "skip", "skip-unchanged", "append")),
							"dedupe": schemahelper.BoolProp("Per-entry deduplication override (only valid with append strategy)"),
							"backup": schemahelper.BoolProp("Per-entry backup override"),
						},
					))),
				"outputPath": schemahelper.StringProp("Go template for transforming each entry's output path before writing (write-tree only). "+
					"Available variables: __filePath (relative path), __fileName (base name), __fileStem (name without final extension), "+
					"__fileExtension (final extension with dot), __fileDir (parent directory). "+
					"Resolver values are also available (e.g. {{ .environment }}); the __file* variables take precedence on name collisions. "+
					"Sprig functions are available. If omitted, the original entry path is used unchanged.",
					schemahelper.WithExample("{{ .__fileDir }}/{{ .__fileStem }}"),
					schemahelper.WithMaxLength(4096)),
				"permissions": schemahelper.StringProp("Unix file permissions as an octal string (write, merge, and write-tree operations). Defaults to 0600 for newly created files; merge preserves existing file permissions when omitted.",
					schemahelper.WithExample("0600"),
					schemahelper.WithPattern(`^0[0-7]{3}$`),
					schemahelper.WithMaxLength(4)),
				"onConflict": schemahelper.StringProp(
					"Conflict resolution strategy when the target file already exists (write and write-tree operations). "+
						"Defaults to skip-unchanged when not overridden by the --on-conflict CLI flag.",
					schemahelper.WithExample("skip-unchanged"),
					schemahelper.WithEnum("error", "overwrite", "skip", "skip-unchanged", "append"),
				),
				"backup": schemahelper.BoolProp(
					"Create a .bak backup of existing files before mutating them. " +
						"Applies to overwrite, skip-unchanged (when content differs), append (when content is appended), and merge (when content is updated).",
				),
				"dedupe": schemahelper.BoolProp(
					"When onConflict is append, perform line-level deduplication. "+
						"Only lines not already present in the existing file are appended. "+
						"Useful for files like .gitignore. "+
						"Returns a validation error if set to true with any strategy other than append.",
					schemahelper.WithExample(true),
					schemahelper.WithDefault(false),
				),
				"failFast": schemahelper.BoolProp(
					"When onConflict is error and operation is write-tree, stop at the first "+
						"conflicting file instead of collecting all conflicts into a single error. "+
						"Has no effect on other strategies or the write operation.",
					schemahelper.WithExample(false),
					schemahelper.WithDefault(false),
				),
				"stripSuffix": schemahelper.StringProp(
					"Strip the given suffix from each entry path before writing (write-tree only). "+
						"For example, with stripSuffix '.tmpl', 'main.go.tmpl' becomes 'main.go'. "+
						"Applied before outputPath template if both are set.",
					schemahelper.WithExample(".tmpl"),
				),
				"relativeTo": schemahelper.StringProp(
					"Base directory anchor for relative path resolution. "+
						"solution: resolve relative to the solution file's directory, bypassing the "+
						"WorkingDirectory override set in action contexts -- useful for consistent reads and writes "+
						"near the solution file regardless of where the CLI is invoked from. "+
						"cwd: resolve relative to the process working directory. "+
						"auto (default): uses --output-dir as anchor in action mode when set (with containment "+
						"validation); otherwise WorkingDirectory takes precedence over SolutionDirectory. "+
						"Note: for mutating action operations (write, merge, write-tree, delete), solution and cwd anchors "+
						"enforce --output-dir containment when --output-dir is set; for read-only operations (read, exists), "+
						"solution and cwd anchors validate containment against the anchor directory itself.",
					schemahelper.WithEnum("auto", "solution", "cwd"),
					schemahelper.WithExample("solution"),
					schemahelper.WithDefault("auto"),
				),
			}),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
					"content": schemahelper.StringProp("File content (for read operation)"),
					"object":  schemahelper.AnyProp("Parsed content as a structured object (read operation, only present when the parse input is set)"),
					"exists":  schemahelper.BoolProp("Whether the file exists (for exists operation)"),
					"path":    schemahelper.StringProp("Absolute path to the file"),
					"size":    schemahelper.IntProp("File size in bytes (for read operation)"),
				}),
				provider.CapabilityTransform: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
					"content": schemahelper.StringProp("File content (for read operation)"),
					"object":  schemahelper.AnyProp("Parsed content as a structured object (read operation, only present when the parse input is set)"),
					"path":    schemahelper.StringProp("Absolute path to the file"),
					"size":    schemahelper.IntProp("File size in bytes"),
				}),
				provider.CapabilityState: schemahelper.ObjectSchema([]string{"success"}, map[string]*jsonschema.Schema{
					"success": schemahelper.BoolProp("Whether the state operation succeeded"),
					"data":    schemahelper.AnyProp("The loaded state data (for state_load operation)"),
					"found":   schemahelper.BoolProp("Whether a state object exists (state_load operation). False on a first run when no state file exists yet; the loader then starts from fresh empty state. Absent defaults to true."),
				}),
				provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
					"success":      schemahelper.BoolProp("Whether the operation succeeded (for write, merge, and delete operations)"),
					"path":         schemahelper.StringProp("Absolute path to the file (write, merge, and delete operations)"),
					"status":       schemahelper.StringProp("Outcome of the write or merge operation (created, updated, overwritten, skipped, unchanged, appended). The error strategy returns a Go error, not a status value."),
					"modified":     schemahelper.BoolProp("Whether the file on disk was modified (merge operation: true when created or updated, false when unchanged)"),
					"format":       schemahelper.StringProp("Effective merge format applied: json, yaml, or lines (merge operation)"),
					"backupPath":   schemahelper.StringProp("Path to the backup file, if one was created"),
					"operation":    schemahelper.StringProp("Operation performed (write-tree)"),
					"basePath":     schemahelper.StringProp("Absolute destination root directory (write-tree operation)"),
					"paths":        schemahelper.ArrayProp("Relative paths of files that were written (write-tree operation)", schemahelper.WithItems(schemahelper.StringProp("Relative file path"))),
					"filesWritten": schemahelper.IntProp("Total number of files written (created + overwritten + appended) for write-tree operation"),
					"filesStatus": schemahelper.ArrayProp("Per-file status details (for write-tree operation)",
						schemahelper.WithItems(schemahelper.ObjectProp(
							"Status of a single file write within a write-tree operation",
							nil,
							map[string]*jsonschema.Schema{
								"path":       schemahelper.StringProp("Relative path of the file"),
								"status":     schemahelper.StringProp("Outcome of the write (created, overwritten, skipped, unchanged, appended). The error strategy returns a Go error, not a status value."),
								"backupPath": schemahelper.StringProp("Path to the backup file, if one was created"),
							},
						))),
					"created":     schemahelper.IntProp("Number of newly created files (write-tree summary)"),
					"overwritten": schemahelper.IntProp("Number of overwritten files (write-tree summary)"),
					"skipped":     schemahelper.IntProp("Number of skipped files (write-tree summary)"),
					"unchanged":   schemahelper.IntProp("Number of unchanged files (write-tree summary)"),
					"appended":    schemahelper.IntProp("Number of files with appended content (write-tree summary)"),
				}),
			},
			Examples: []provider.Example{
				{
					Name:        "Read file contents",
					Description: "Read the contents of a file from the filesystem",
					YAML: `name: read-config
provider: file
inputs:
  operation: read
  path: ./config.yaml`,
				},
				{
					Name:        "Read and parse structured data",
					Description: "Read a file and parse its content into a structured object. The parsed value is available in the 'object' output field (e.g. _.read-config.object), removing the need for a separate CEL json.unmarshal/yaml.unmarshal resolver. Use parse: json, yaml, or auto.",
					YAML: `name: read-config
provider: file
inputs:
  operation: read
  path: ./config.yaml
  parse: yaml`,
				},
				{
					Name:        "Write file",
					Description: "Write content to a file. Parent directories are created automatically (set createDirs: false to disable).",
					YAML: `name: write-output
provider: file
inputs:
  operation: write
  path: ./output/data/result.txt
  content: "Generated content"`,
				},
				{
					Name:        "Check file existence",
					Description: "Check whether a file exists without reading its contents",
					YAML: `name: check-file
provider: file
inputs:
  operation: exists
  path: /etc/hosts`,
				},
				{
					Name:        "Delete file",
					Description: "Remove a file from the filesystem",
					YAML: `name: cleanup-temp
provider: file
inputs:
  operation: delete
  path: /tmp/temporary-file.txt`,
				},
				{
					Name:        "Write tree of rendered templates",
					Description: "Write an array of rendered file entries to a destination directory, preserving directory structure. Typically used with the go-template provider's render-tree output.",
					YAML: `name: write-rendered-templates
provider: file
inputs:
  operation: write-tree
  basePath: ./output
  entries:
    rslvr: rendered-templates`,
				},
				{
					Name:        "Write tree with path transformation",
					Description: "Write rendered templates while stripping the .tpl extension from output paths using outputPath Go template",
					YAML: `name: write-with-path-transform
provider: file
inputs:
  operation: write-tree
  basePath: ./output
  entries:
    rslvr: rendered-templates
  outputPath: "{{ .__fileDir }}/{{ .__fileStem }}"`,
				},
				{
					Name:        "Merge structured JSON config",
					Description: "Recursively deep-merge keys into an existing JSON file (or create it if missing) while preserving untouched keys",
					YAML: `name: mergeMcpConfig
provider: file
inputs:
  operation: merge
  path: .vscode/mcp.json
  format: json
  content:
    servers:
      app:
        type: stdio
        command: my-tool`,
				},
				{
					Name:        "Merge deduplicated lines into .gitignore",
					Description: "Append only lines not already present while preserving existing file order",
					YAML: `name: mergeGitignore
provider: file
inputs:
  operation: merge
  path: .gitignore
  format: lines
  content: |
    # build outputs
    dist/
    out/`,
				},
			},
		},
	}
}

// Descriptor returns the provider's descriptor.
func (p *FileProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

func isReadOnlyOperation(operation string) bool {
	return operation == "read" || operation == "exists"
}

// resolvePathRel resolves a file path according to the relativeTo input and
// enforces operation-appropriate containment:
//
//   - "solution": resolves relative to the solution file's directory
//     (SolutionDirectoryFromContext, falling back to os.Getwd() when unset).
//   - "cwd": resolves relative to the logical working directory
//     (WorkingDirectoryFromContext, falling back to os.Getwd() when unset).
//   - "auto" or "": delegates to provider.ResolvePath, which uses output-dir
//     as the anchor in action mode when set, otherwise WorkingDirectory takes
//     precedence over SolutionDirectory.
//
// Containment rules for explicit "solution" and "cwd" anchors:
//   - Read-only operations ("read", "exists"): always validate containment
//     within the anchor directory itself (preventing "../" traversal and
//     symlink escapes out of SolutionDirectory or WorkingDirectory), without
//     rejecting reads when the anchor directory lies outside --output-dir.
//   - Mutating operations ("write", "merge", "write-tree", "delete"): when running in
//     CapabilityAction mode with an output-dir set, validate containment within
//     that output-dir so writes, merges, and deletes never escape --output-dir.
func resolvePathRel(ctx context.Context, path, relativeTo, operation string) (string, error) {
	if isAPIMode(ctx) {
		return resolveAPISandboxPath(ctx, path, relativeTo, operation)
	}

	if filepath.IsAbs(path) || scafpath.HasWindowsDrivePrefix(path) ||
		strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") {
		return filepath.Clean(path), nil
	}

	var anchorDir string
	var anchorLabel string
	switch relativeTo {
	case "solution":
		anchorLabel = "solution"
		if solDir, ok := provider.SolutionDirectoryFromContext(ctx); ok && solDir != "" {
			anchorDir = solDir
		} else {
			cwd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			anchorDir = cwd
		}
	case "cwd":
		anchorLabel = "working"
		if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
			anchorDir = cwd
		} else {
			cwd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			anchorDir = cwd
		}
	default: // "auto" or ""
		return provider.ResolvePath(ctx, path)
	}

	if !filepath.IsAbs(anchorDir) && !scafpath.HasWindowsDrivePrefix(anchorDir) &&
		!strings.HasPrefix(anchorDir, "/") && !strings.HasPrefix(anchorDir, "\\") {
		absAnchor, err := filepath.Abs(anchorDir)
		if err != nil {
			return "", err
		}
		anchorDir = absAnchor
	}
	anchorDir = filepath.Clean(anchorDir)
	resolved := filepath.Clean(filepath.Join(anchorDir, path))

	if isReadOnlyOperation(operation) {
		if err := provider.ValidatePathContainment(anchorDir, resolved); err != nil {
			return "", fmt.Errorf("path %q resolves to %q which is outside %s directory %q: %w",
				path, resolved, anchorLabel, anchorDir, err)
		}
		return resolved, nil
	}

	// When output-dir is active in action mode, validate that mutating operations
	// on an explicitly anchored path do not escape output-dir.
	if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK && mode == provider.CapabilityAction {
		if outputDir, ok := provider.OutputDirectoryFromContext(ctx); ok && outputDir != "" {
			if err := provider.ValidatePathContainment(outputDir, resolved); err != nil {
				return "", fmt.Errorf("path %q resolves to %q which is outside output directory %q: %w",
					path, resolved, outputDir, err)
			}
		}
	}

	if err := provider.ValidatePathContainment(anchorDir, resolved); err != nil {
		return "", fmt.Errorf("path %q resolves to %q which is outside %s directory %q: %w",
			path, resolved, anchorLabel, anchorDir, err)
	}

	return resolved, nil
}

// Execute performs the filesystem operation.
func (p *FileProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	lgr := logger.FromContext(ctx)

	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
	}
	operation, ok := inputs["operation"].(string)
	if !ok {
		return nil, fmt.Errorf("%s: operation is required and must be a string", ProviderName)
	}

	lgr.V(1).Info("executing provider", "provider", ProviderName, "operation", operation)

	relativeTo, _ := inputs["relativeTo"].(string)

	// State operations use the solution directory for path resolution, not CWD-relative paths
	if strings.HasPrefix(operation, "state_") {
		return p.dispatchStateOperation(ctx, operation, inputs)
	}

	// write-tree uses basePath instead of path
	if operation == "write-tree" {
		return p.executeWriteTreeDispatch(ctx, inputs, relativeTo)
	}

	path, ok := inputs["path"].(string)
	if !ok {
		return nil, fmt.Errorf("%s: path is required and must be a string", ProviderName)
	}

	lgr.V(1).Info("executing file operation", "provider", ProviderName, "operation", operation, "path", path)

	// Resolve path honoring the relativeTo input and operation containment policy.
	absPath, err := resolvePathRel(ctx, path, relativeTo, operation)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid path: %w", ProviderName, err)
	}

	// Check for dry-run mode
	if dryRun := provider.DryRunFromContext(ctx); dryRun {
		result, err := p.executeDryRun(ctx, operation, absPath, inputs)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ProviderName, err)
		}
		lgr.V(1).Info("provider completed (dry-run)", "provider", ProviderName, "operation", operation)
		return result, nil
	}

	var result *provider.Output
	if isAPIMode(ctx) {
		switch operation {
		case "read":
			result, err = p.executeReadInSandbox(ctx, absPath, inputs)
		case "write":
			result, err = p.executeWriteInSandbox(ctx, absPath, inputs)
		case "merge":
			result, err = p.executeMerge(ctx, absPath, inputs)
		case "exists":
			result, err = p.executeExistsInSandbox(ctx, absPath)
		case "delete":
			var unlock func()
			unlock, err = p.lockMergeTarget(ctx, absPath)
			if err == nil {
				defer unlock()
				result, err = p.executeDeleteInSandbox(ctx, absPath)
			}
		default:
			return nil, fmt.Errorf("%s: unsupported operation: %s", ProviderName, operation)
		}
	} else {
		switch operation {
		case "read":
			result, err = p.executeRead(absPath, inputs)
		case "write":
			result, err = p.executeWrite(ctx, absPath, inputs)
		case "merge":
			result, err = p.executeMerge(ctx, absPath, inputs)
		case "exists":
			result, err = p.executeExists(absPath)
		case "delete":
			var unlock func()
			unlock, err = p.lockMergeTarget(ctx, absPath)
			if err == nil {
				defer unlock()
				result, err = p.executeDelete(absPath)
			}
		default:
			return nil, fmt.Errorf("%s: unsupported operation: %s", ProviderName, operation)
		}
	}

	if err != nil {
		return nil, fmt.Errorf("%s: %w", ProviderName, err)
	}

	lgr.V(1).Info("provider completed", "provider", ProviderName, "operation", operation)
	return result, nil
}

func (p *FileProvider) executeRead(absPath string, inputs map[string]any) (*provider.Output, error) {
	// Check if file exists
	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("file does not exist: %s", absPath)
		}
		return nil, fmt.Errorf("failed to stat file: %w", err)
	}

	if info.IsDir() {
		return nil, fmt.Errorf("path is a directory, not a file: %s", absPath)
	}

	// Read file content
	content, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	data := map[string]any{
		"content": string(content),
		"path":    absPath,
		"size":    info.Size(),
	}

	// Optionally parse the content into a structured object. Parsing is
	// opt-in via the parse input and fails loudly on malformed content.
	// It is skipped for binary encoding, where structured parsing is meaningless.
	parseMode, _ := inputs["parse"].(string)
	encoding, _ := inputs["encoding"].(string)
	if parseMode != "" && encoding != encodingBinary {
		ext := strings.ToLower(filepath.Ext(absPath))
		object, err := parseContent(content, parseMode, ext)
		if err != nil {
			return nil, fmt.Errorf("failed to parse file %s as %s: %w", absPath, parseMode, err)
		}
		data["object"] = object
	}

	return &provider.Output{Data: data}, nil
}

// parseContent decodes raw file content into a structured value according to
// the requested parse mode: "json", "yaml", or "auto". In auto mode the file
// extension selects the preferred decoder (.json -> JSON, .yaml/.yml -> YAML)
// and the other decoder is tried as a fallback, so mislabeled or extensionless
// files still parse when possible.
func parseContent(content []byte, mode, ext string) (any, error) {
	switch mode {
	case parseModeJSON:
		var object any
		if err := json.Unmarshal(content, &object); err != nil {
			return nil, err
		}
		return object, nil
	case parseModeYAML:
		var object any
		if err := yaml.Unmarshal(content, &object); err != nil {
			return nil, err
		}
		return object, nil
	case parseModeAuto:
		return parseAuto(content, ext)
	default:
		return nil, fmt.Errorf("unsupported parse mode: %q (expected json, yaml, or auto)", mode)
	}
}

// unmarshalFunc matches the signature of json.Unmarshal and yaml.Unmarshal.
type unmarshalFunc func([]byte, any) error

// parseAuto parses content with the decoder preferred by the file extension,
// falling back to the other decoder. Unknown or absent extensions try YAML
// first (a superset of JSON), matching the parameter-file loader convention.
func parseAuto(content []byte, ext string) (any, error) {
	decoders := []unmarshalFunc{yaml.Unmarshal, json.Unmarshal}
	if ext == ".json" {
		decoders = []unmarshalFunc{json.Unmarshal, yaml.Unmarshal}
	}
	var lastErr error
	for _, decode := range decoders {
		var object any
		err := decode(content, &object)
		if err == nil {
			return object, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("content is neither valid JSON nor YAML: %w", lastErr)
}

// extractWriteContent resolves and validates the content input for write operations.
// Because the shared content schema accepts both string and object, InputResolver
// passes string-keyed map values uncoerced; write formats non-nil string-keyed maps
// with fmt.Sprintf to match string-typed input coercion and rejects other non-string types.
func extractWriteContent(inputs map[string]any) (string, error) {
	contentRaw, hasContent := inputs["content"]
	if !hasContent || contentRaw == nil {
		return "", fmt.Errorf("content is required for write operation")
	}
	var content string
	switch v := contentRaw.(type) {
	case string:
		content = v
	case map[string]any:
		if v == nil {
			return "", fmt.Errorf("content is required for write operation")
		}
		content = fmt.Sprintf("%v", v)
	default:
		rv := reflect.ValueOf(contentRaw)
		if rv.Kind() == reflect.Map && rv.Type().Key().Kind() == reflect.String {
			if rv.IsNil() {
				return "", fmt.Errorf("content is required for write operation")
			}
			content = fmt.Sprintf("%v", contentRaw)
		} else {
			return "", fmt.Errorf("content must be a string for write operation, got %T", contentRaw)
		}
	}
	if len(content) > MaxContentBytes {
		return "", fmt.Errorf("content exceeds maximum size of %d bytes (got %d)", MaxContentBytes, len(content))
	}
	return content, nil
}

func (p *FileProvider) executeWrite(ctx context.Context, absPath string, inputs map[string]any) (*provider.Output, error) {
	lgr := logger.FromContext(ctx)

	content, err := extractWriteContent(inputs)
	if err != nil {
		return nil, err
	}

	// createDirs defaults to true when not explicitly set.
	createDirsPtr := boolPtrFromInputs(inputs, "createDirs")
	if v, exists := inputs["createDirs"]; exists && v != nil && createDirsPtr == nil {
		return nil, fmt.Errorf("createDirs must be a boolean, got %T", v)
	}
	createDirs := createDirsPtr == nil || *createDirsPtr

	// Parse permissions — default to 0600 (owner read/write only).
	fileMode := os.FileMode(0o600)
	if permStr, ok := inputs["permissions"].(string); ok && permStr != "" {
		parsed, err := strconv.ParseUint(permStr, 8, 32)
		if err != nil || parsed > 0o777 {
			return nil, fmt.Errorf("invalid permissions %q: must be an octal string like \"0600\"", permStr)
		}
		fileMode = os.FileMode(parsed)
	}

	// Resolve conflict strategy and flags.
	onConflictStr, _ := inputs["onConflict"].(string)
	strategy := resolveConflictStrategy(ctx, "", onConflictStr)
	backupFlag := resolveBackup(ctx, nil, boolPtrFromInputs(inputs, "backup"))
	dedupeFlag := resolveDedupe(nil, boolPtrFromInputs(inputs, "dedupe"))

	// Validate: dedupe only valid with append strategy.
	if dedupeFlag && strategy != ConflictAppend {
		return nil, fmt.Errorf("dedupe can only be used with append strategy, got %q", strategy)
	}

	lgr.V(1).Info("file write", "path", absPath, "strategy", string(strategy), "backup", backupFlag)

	unlock, lockErr := p.lockMergeTarget(ctx, absPath)
	if lockErr != nil {
		return nil, lockErr
	}
	defer unlock()

	// Create parent directories if requested.
	if createDirs {
		dir := filepath.Dir(absPath)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create directories: %w", err)
		}
	}

	contentBytes := []byte(content)
	outputData := map[string]any{
		"success": true,
		"path":    absPath,
	}

	// Check if target file exists.
	statInfo, statErr := os.Stat(absPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to stat file %s: %w", absPath, statErr)
	}
	fileExists := statErr == nil

	if fileExists && statInfo.IsDir() {
		return nil, fmt.Errorf("path is a directory, not a file: %s", absPath)
	}

	if !fileExists {
		// File does not exist — handle append empty content as no-op.
		if strategy == ConflictAppend && len(contentBytes) == 0 {
			outputData["status"] = string(StatusUnchanged)
			return &provider.Output{Data: outputData}, nil
		}
		if err := writeFileWithMode(absPath, contentBytes, fileMode); err != nil {
			return nil, err
		}
		outputData["status"] = string(StatusCreated)
		return &provider.Output{Data: outputData}, nil
	}

	// File exists — apply conflict strategy.
	switch strategy {
	case ConflictError:
		match, err := contentMatchesFile(absPath, contentBytes)
		if err != nil {
			return nil, fmt.Errorf("content comparison failed: %w", err)
		}
		if match {
			outputData["status"] = string(StatusUnchanged)
			return &provider.Output{Data: outputData}, nil
		}
		userPath, _ := inputs["path"].(string)
		if userPath == "" {
			userPath = absPath
		}
		return nil, &FileConflictError{Changed: []string{userPath}}

	case ConflictSkip:
		outputData["status"] = string(StatusSkipped)
		return &provider.Output{Data: outputData}, nil

	case ConflictSkipUnchanged:
		match, err := contentMatchesFile(absPath, contentBytes)
		if err != nil {
			return nil, fmt.Errorf("content comparison failed: %w", err)
		}
		if match {
			outputData["status"] = string(StatusUnchanged)
			return &provider.Output{Data: outputData}, nil
		}
		if backupFlag {
			bp, err := backupFile(absPath)
			if err != nil {
				return nil, fmt.Errorf("backup failed: %w", err)
			}
			outputData["backupPath"] = bp
		}
		if err := writeFileWithMode(absPath, contentBytes, fileMode); err != nil {
			return nil, err
		}
		outputData["status"] = string(StatusOverwritten)
		return &provider.Output{Data: outputData}, nil

	case ConflictOverwrite:
		if backupFlag {
			bp, err := backupFile(absPath)
			if err != nil {
				return nil, fmt.Errorf("backup failed: %w", err)
			}
			outputData["backupPath"] = bp
		}
		if err := writeFileWithMode(absPath, contentBytes, fileMode); err != nil {
			return nil, err
		}
		outputData["status"] = string(StatusOverwritten)
		return &provider.Output{Data: outputData}, nil

	case ConflictAppend:
		if len(contentBytes) == 0 {
			outputData["status"] = string(StatusUnchanged)
			return &provider.Output{Data: outputData}, nil
		}
		if backupFlag {
			bp, err := backupFile(absPath)
			if err != nil {
				return nil, fmt.Errorf("backup failed: %w", err)
			}
			outputData["backupPath"] = bp
		}
		status, err := appendToFile(absPath, contentBytes, fileMode, dedupeFlag)
		if err != nil {
			return nil, fmt.Errorf("append failed: %w", err)
		}
		outputData["status"] = string(status)
		return &provider.Output{Data: outputData}, nil

	default:
		return nil, fmt.Errorf("unsupported conflict strategy: %s", strategy)
	}
}

//nolint:unparam // Error return kept for consistent interface - may return errors in future
func (p *FileProvider) executeExists(absPath string) (*provider.Output, error) {
	_, err := os.Stat(absPath)
	exists := err == nil

	return &provider.Output{
		Data: map[string]any{
			"exists": exists,
			"path":   absPath,
		},
	}, nil
}

func (p *FileProvider) executeDelete(absPath string) (*provider.Output, error) {
	// Check if file exists
	if _, err := os.Stat(absPath); os.IsNotExist(err) {
		return nil, fmt.Errorf("file does not exist: %s", absPath)
	}

	// Delete file
	if err := os.Remove(absPath); err != nil {
		return nil, fmt.Errorf("failed to delete file: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"path":    absPath,
		},
	}, nil
}

// executeWriteTreeDispatch handles the write-tree operation routing (dry-run vs live).
func (p *FileProvider) executeWriteTreeDispatch(ctx context.Context, inputs map[string]any, relativeTo string) (*provider.Output, error) {
	lgr := logger.FromContext(ctx)

	basePath, ok := inputs["basePath"].(string)
	if !ok || basePath == "" {
		return nil, fmt.Errorf("%s: basePath is required for write-tree operation", ProviderName)
	}

	absBasePath, err := resolvePathRel(ctx, basePath, relativeTo, "write-tree")
	if err != nil {
		return nil, fmt.Errorf("%s: invalid basePath: %w", ProviderName, err)
	}

	if provider.DryRunFromContext(ctx) {
		return p.executeDryRunWriteTree(ctx, absBasePath, inputs)
	}

	result, err := p.executeWriteTree(ctx, absBasePath, inputs)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ProviderName, err)
	}

	lgr.V(1).Info("provider completed", "provider", ProviderName, "operation", "write-tree")
	return result, nil
}

// executeWriteTree writes an array of {path, content} entries to the filesystem under basePath.
func (p *FileProvider) executeWriteTree(ctx context.Context, absBasePath string, inputs map[string]any) (*provider.Output, error) {
	lgr := logger.FromContext(ctx)

	entries, err := p.parseWriteTreeEntries(inputs)
	if err != nil {
		return nil, err
	}

	outputPathTmpl, _ := inputs["outputPath"].(string)
	stripSuffix, _ := inputs["stripSuffix"].(string)

	// Parse permissions — default to 0600 (owner read/write only).
	fileMode := os.FileMode(0o600)
	if permStr, ok := inputs["permissions"].(string); ok && permStr != "" {
		parsed, err := strconv.ParseUint(permStr, 8, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid permissions %q: must be an octal string like \"0600\"", permStr)
		}
		fileMode = os.FileMode(parsed)
	}

	// Invocation-level conflict inputs.
	invOnConflict, _ := inputs["onConflict"].(string)
	invBackup := boolPtrFromInputs(inputs, "backup")
	invDedupe := boolPtrFromInputs(inputs, "dedupe")
	failFast, _ := inputs["failFast"].(bool)

	// Phase 1: Resolve output paths, strategies, and validate.
	type resolvedEntry struct {
		outputPath string
		absDest    string
		content    string
		strategy   ConflictStrategy
		backup     bool
		dedupe     bool
	}

	resolved := make([]resolvedEntry, 0, len(entries))
	for i, entry := range entries {
		outputPath := entry.path
		if stripSuffix != "" {
			outputPath = strings.TrimSuffix(outputPath, stripSuffix)
		}
		if outputPathTmpl != "" {
			transformed, tmplErr := p.renderOutputPath(ctx, outputPathTmpl, outputPath)
			if tmplErr != nil {
				return nil, fmt.Errorf("outputPath template failed for entries[%d] (%s): %w", i, entry.path, tmplErr)
			}
			outputPath = transformed
		}

		if outputPath == "" || outputPath == "." {
			if outputPathTmpl != "" {
				return nil, fmt.Errorf("entries[%d]: path %q resolves to empty after applying stripSuffix %q and outputPath template %q", i, entry.path, stripSuffix, outputPathTmpl)
			}
			return nil, fmt.Errorf("entries[%d]: path %q resolves to empty after applying stripSuffix %q", i, entry.path, stripSuffix)
		}

		absDest := filepath.Join(absBasePath, outputPath)
		if !isSubPath(absBasePath, absDest) {
			return nil, fmt.Errorf("path traversal detected: entries[%d] path %q resolves outside basePath %q", i, outputPath, absBasePath)
		}
		if err := validatePathContainmentStrict(absBasePath, absDest); err != nil {
			return nil, fmt.Errorf("path traversal detected: entries[%d] path %q resolves outside basePath %q: %w", i, outputPath, absBasePath, err)
		}

		strategy := resolveConflictStrategy(ctx, entry.onConflict, invOnConflict)
		backup := resolveBackup(ctx, entry.backup, invBackup)
		dedupe := resolveDedupe(entry.dedupe, invDedupe)

		if dedupe && strategy != ConflictAppend {
			return nil, fmt.Errorf("entries[%d] (%s): dedupe can only be used with append strategy, got %q", i, outputPath, strategy)
		}

		resolved = append(resolved, resolvedEntry{
			outputPath: outputPath,
			absDest:    absDest,
			content:    entry.content,
			strategy:   strategy,
			backup:     backup,
			dedupe:     dedupe,
		})
	}

	var treeRoot *os.Root
	if isAPIMode(ctx) {
		var rootErr error
		treeRoot, rootErr = openAPISandboxTreeRoot(ctx, absBasePath, true)
		if rootErr != nil {
			return nil, fmt.Errorf("failed to open basePath %s: %w", absBasePath, rootErr)
		}
		defer func() { _ = treeRoot.Close() }()
	}

	// Phase 2: Pre-scan for error strategy — runs unconditionally before any writes.
	// Checksum-aware: files with identical content are silently skipped (unchanged),
	// only files with actual content differences trigger the error.
	// In failFast mode: stop on the first changed conflict to prevent partial writes.
	{
		conflictErr := &FileConflictError{}
		for _, re := range resolved {
			if re.strategy != ConflictError {
				continue
			}
			var statErr error
			if treeRoot != nil {
				relOut := filepath.Clean(re.outputPath)
				_, statErr = treeRoot.Stat(relOut)
			} else {
				_, statErr = os.Stat(re.absDest)
			}
			if statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					continue
				}
				return nil, fmt.Errorf("failed to stat file %s: %w", re.absDest, statErr)
			}
			// File exists — check if content matches.
			var (
				match    bool
				matchErr error
			)
			if treeRoot != nil {
				match, matchErr = contentMatchesInRoot(treeRoot, filepath.Clean(re.outputPath), []byte(re.content))
			} else {
				match, matchErr = contentMatchesFile(re.absDest, []byte(re.content))
			}
			if matchErr != nil {
				return nil, fmt.Errorf("content comparison failed for %s: %w", re.absDest, matchErr)
			}
			if match {
				conflictErr.Unchanged = append(conflictErr.Unchanged, re.outputPath)
			} else {
				if failFast {
					return nil, &FileConflictError{Changed: []string{re.outputPath}}
				}
				conflictErr.Changed = append(conflictErr.Changed, re.outputPath)
			}
		}
		if len(conflictErr.Changed) > 0 {
			return nil, conflictErr
		}
	}

	// Phase 3: Write loop.
	results := make([]FileWriteResult, 0, len(resolved))
	var writtenPaths []string

	for i, re := range resolved {
		lgr.V(1).Info("file write", "path", re.absDest, "strategy", string(re.strategy), "backup", re.backup)

		result, wrote, entryErr := func() (FileWriteResult, bool, error) {
			unlock, lockErr := p.lockMergeTarget(ctx, re.absDest)
			if lockErr != nil {
				return FileWriteResult{}, false, lockErr
			}
			defer unlock()

			contentBytes := []byte(re.content)
			res := FileWriteResult{Path: re.outputPath}

			if treeRoot != nil {
				relOut := filepath.Clean(re.outputPath)
				if parentRel := filepath.Dir(relOut); parentRel != "." && parentRel != "" {
					if mkErr := treeRoot.MkdirAll(parentRel, 0o700); mkErr != nil {
						return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): failed to create parent directory: %w", i, re.outputPath, mkErr)
					}
				}
				status, bp, wErr := writeEntryInRoot(
					treeRoot, relOut, re.absDest, re.outputPath, contentBytes, fileMode, re.strategy, re.backup, re.dedupe,
				)
				if wErr != nil {
					if _, isConflict := errors.AsType[*FileConflictError](wErr); isConflict {
						return FileWriteResult{}, false, wErr
					}
					return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): %w", i, re.outputPath, wErr)
				}
				res.Status = status
				res.BackupPath = bp
				wroteFile := status == StatusCreated || status == StatusOverwritten || status == StatusAppended
				return res, wroteFile, nil
			}

			statInfo, statErr := os.Stat(re.absDest)
			if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): failed to stat file: %w", i, re.outputPath, statErr)
			}
			fileExists := statErr == nil

			if fileExists && statInfo.IsDir() {
				return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): path is a directory, not a file: %s", i, re.outputPath, re.absDest)
			}

			if !fileExists {
				if re.strategy == ConflictAppend && len(contentBytes) == 0 {
					res.Status = StatusUnchanged
					return res, false, nil
				}
				if err := ensureParentDir(re.absDest, re.outputPath); err != nil {
					return FileWriteResult{}, false, err
				}
				if err := writeFileWithMode(re.absDest, contentBytes, fileMode); err != nil {
					return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): %w", i, re.outputPath, err)
				}
				res.Status = StatusCreated
				return res, true, nil
			}

			switch re.strategy {
			case ConflictError:
				// Safety net: Phase 2 pre-scan should have already caught changed files.
				// If we reach here, the file has identical content (unchanged).
				res.Status = StatusUnchanged
				return res, false, nil

			case ConflictSkip:
				res.Status = StatusSkipped
				return res, false, nil

			case ConflictSkipUnchanged:
				match, err := contentMatchesFile(re.absDest, contentBytes)
				if err != nil {
					return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): content comparison failed: %w", i, re.outputPath, err)
				}
				if match {
					res.Status = StatusUnchanged
					return res, false, nil
				}
				if re.backup {
					bp, err := backupFile(re.absDest)
					if err != nil {
						return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): backup failed: %w", i, re.outputPath, err)
					}
					res.BackupPath = bp
				}
				if err := writeFileWithMode(re.absDest, contentBytes, fileMode); err != nil {
					return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): %w", i, re.outputPath, err)
				}
				res.Status = StatusOverwritten
				return res, true, nil

			case ConflictOverwrite:
				if re.backup {
					bp, err := backupFile(re.absDest)
					if err != nil {
						return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): backup failed: %w", i, re.outputPath, err)
					}
					res.BackupPath = bp
				}
				if err := writeFileWithMode(re.absDest, contentBytes, fileMode); err != nil {
					return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): %w", i, re.outputPath, err)
				}
				res.Status = StatusOverwritten
				return res, true, nil

			case ConflictAppend:
				if len(contentBytes) == 0 {
					res.Status = StatusUnchanged
					return res, false, nil
				}
				if re.backup {
					bp, err := backupFile(re.absDest)
					if err != nil {
						return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): backup failed: %w", i, re.outputPath, err)
					}
					res.BackupPath = bp
				}
				status, err := appendToFile(re.absDest, contentBytes, fileMode, re.dedupe)
				if err != nil {
					return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): append failed: %w", i, re.outputPath, err)
				}
				res.Status = status
				return res, status == StatusAppended || status == StatusCreated, nil

			default:
				return FileWriteResult{}, false, fmt.Errorf("entries[%d] (%s): unsupported conflict strategy: %s", i, re.outputPath, re.strategy)
			}
		}()
		if entryErr != nil {
			return nil, entryErr
		}
		if wrote {
			writtenPaths = append(writtenPaths, re.outputPath)
		}
		results = append(results, result)
	}

	// Phase 4: Build output with summary counts.
	counts := map[FileWriteStatus]int{}
	filesStatus := make([]map[string]any, 0, len(results))
	for _, r := range results {
		counts[r.Status]++
		entry := map[string]any{
			"path":   r.Path,
			"status": string(r.Status),
		}
		if r.BackupPath != "" {
			entry["backupPath"] = r.BackupPath
		}
		filesStatus = append(filesStatus, entry)
	}

	filesWritten := counts[StatusCreated] + counts[StatusOverwritten] + counts[StatusAppended]

	return &provider.Output{
		Data: map[string]any{
			"success":      true,
			"operation":    "write-tree",
			"basePath":     absBasePath,
			"filesWritten": filesWritten,
			"paths":        writtenPaths,
			"filesStatus":  filesStatus,
			"created":      counts[StatusCreated],
			"overwritten":  counts[StatusOverwritten],
			"skipped":      counts[StatusSkipped],
			"unchanged":    counts[StatusUnchanged],
			"appended":     counts[StatusAppended],
		},
	}, nil
}

// writeTreeEntry holds a parsed entry for write-tree.
type writeTreeEntry struct {
	path       string
	content    string
	onConflict string // optional per-entry override
	dedupe     *bool  // optional per-entry override (pointer to distinguish unset from false)
	backup     *bool  // optional per-entry override (pointer to distinguish unset from false)
}

// parseWriteTreeEntries parses and validates the entries input for write-tree.
func (p *FileProvider) parseWriteTreeEntries(inputs map[string]any) ([]writeTreeEntry, error) {
	entriesRaw, ok := inputs["entries"]
	if !ok || entriesRaw == nil {
		return nil, fmt.Errorf("entries is required for write-tree operation")
	}

	// Handle both []any and []map[string]any (the latter comes from JSON/resolver data)
	var entryMaps []map[string]any
	switch v := entriesRaw.(type) {
	case []any:
		entryMaps = make([]map[string]any, 0, len(v))
		for i, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("entries[%d] must be a map, got %T", i, item)
			}
			entryMaps = append(entryMaps, m)
		}
	case []map[string]any:
		entryMaps = v
	default:
		return nil, fmt.Errorf("entries must be an array, got %T", entriesRaw)
	}

	result := make([]writeTreeEntry, 0, len(entryMaps))
	for i, entry := range entryMaps {
		path, ok := entry["path"].(string)
		if !ok || path == "" {
			return nil, fmt.Errorf("entries[%d].path is required and must be a string", i)
		}

		contentRaw, hasContent := entry["content"]
		if !hasContent || contentRaw == nil {
			// Skip directory entries (no content key) silently.
			continue
		}
		var content string
		switch c := contentRaw.(type) {
		case string:
			content = c
		default:
			serialized, err := json.MarshalIndent(contentRaw, "", "  ")
			if err != nil {
				return nil, fmt.Errorf("entries[%d].content: failed to serialize %T to JSON: %w", i, contentRaw, err)
			}
			content = string(serialized)
		}

		entryOnConflict, _ := entry["onConflict"].(string)

		// Validate per-entry onConflict if provided.
		if entryOnConflict != "" && !ConflictStrategy(entryOnConflict).IsValid() {
			return nil, fmt.Errorf("entries[%d].onConflict: invalid strategy %q (valid: error, overwrite, skip, skip-unchanged, append)", i, entryOnConflict)
		}

		result = append(result, writeTreeEntry{
			path:       path,
			content:    content,
			onConflict: entryOnConflict,
			dedupe:     boolPtrFromInputs(entry, "dedupe"),
			backup:     boolPtrFromInputs(entry, "backup"),
		})
	}

	return result, nil
}

// renderOutputPath renders the outputPath Go template for a given file path,
// injecting __file* variables computed from the path. Resolver values from the
// context are also made available; the __file* variables take precedence in
// case of name collisions.
func (p *FileProvider) renderOutputPath(ctx context.Context, outputPathTmpl, filePath string) (string, error) {
	// Compute __file* variables
	fileName := filepath.Base(filePath)
	fileExt := filepath.Ext(fileName)
	fileStem := strings.TrimSuffix(fileName, fileExt)
	fileDir := filepath.ToSlash(filepath.Dir(filePath))
	if fileDir == "." {
		fileDir = ""
	}

	data := make(map[string]any)

	// Inject resolver context first so __file* variables take precedence.
	var resolverData map[string]any
	if rd, ok := provider.ResolverContextFromContext(ctx); ok && rd != nil {
		resolverData = rd
		maps.Copy(data, rd)
	}
	data[celexp.VarRequest] = provider.ResolveRequestMetadata(ctx, resolverData)

	data["__filePath"] = filepath.ToSlash(filePath)
	data["__fileName"] = fileName
	data["__fileStem"] = fileStem
	data["__fileExtension"] = fileExt
	data["__fileDir"] = fileDir

	svc := gotmpl.NewService(nil)
	result, err := svc.Execute(ctx, gotmpl.TemplateOptions{
		Content:    outputPathTmpl,
		Name:       "outputPath",
		Data:       data,
		MissingKey: gotmpl.MissingKeyDefault,
	})
	if err != nil {
		return "", err
	}

	// Clean up the result
	output := strings.TrimSpace(result.Output)
	// Normalize path separators
	output = filepath.ToSlash(output)
	// Remove leading slash if present (should be relative)
	output = strings.TrimPrefix(output, "/")

	return output, nil
}

// isSubPath checks that child is under parent (path traversal protection).
func isSubPath(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	// If the relative path starts with "..", it's outside the parent
	return !strings.HasPrefix(rel, "..") && rel != ".."
}

// executeDryRunWriteTree returns a dry-run preview for write-tree with planned
// conflict resolution statuses per entry.
func (p *FileProvider) executeDryRunWriteTree(ctx context.Context, absBasePath string, inputs map[string]any) (*provider.Output, error) {
	entries, err := p.parseWriteTreeEntries(inputs)
	if err != nil {
		// In dry-run, still validate entries
		return nil, fmt.Errorf("%s: %w", ProviderName, err)
	}

	outputPathTmpl, _ := inputs["outputPath"].(string)
	stripSuffix, _ := inputs["stripSuffix"].(string)

	// Invocation-level conflict inputs.
	invOnConflict, _ := inputs["onConflict"].(string)
	invBackup := boolPtrFromInputs(inputs, "backup")
	invDedupe := boolPtrFromInputs(inputs, "dedupe")

	var dryTreeRoot *os.Root
	if isAPIMode(ctx) {
		r, openErr := openAPISandboxTreeRoot(ctx, absBasePath, false)
		if openErr != nil {
			return nil, fmt.Errorf("%s: failed to open basePath %s: %w", ProviderName, absBasePath, openErr)
		}
		if r != nil {
			dryTreeRoot = r
			defer func() { _ = dryTreeRoot.Close() }()
		}
	}

	var outputPaths []string
	filesStatus := make([]map[string]any, 0, len(entries))
	counts := map[FileWriteStatus]int{}

	for i, entry := range entries {
		outputPath := entry.path
		if stripSuffix != "" {
			outputPath = strings.TrimSuffix(outputPath, stripSuffix)
		}
		if outputPathTmpl != "" {
			transformed, tmplErr := p.renderOutputPath(ctx, outputPathTmpl, outputPath)
			if tmplErr != nil {
				return nil, fmt.Errorf("%s: outputPath template failed for entries[%d] (%s): %w", ProviderName, i, entry.path, tmplErr)
			}
			outputPath = transformed
		}

		if outputPath == "" || outputPath == "." {
			if outputPathTmpl != "" {
				return nil, fmt.Errorf("%s: entries[%d]: path %q resolves to empty after applying stripSuffix %q and outputPath template %q", ProviderName, i, entry.path, stripSuffix, outputPathTmpl)
			}
			return nil, fmt.Errorf("%s: entries[%d]: path %q resolves to empty after applying stripSuffix %q", ProviderName, i, entry.path, stripSuffix)
		}

		absDest := filepath.Join(absBasePath, outputPath)
		if !isSubPath(absBasePath, absDest) {
			return nil, fmt.Errorf("%s: path traversal detected: entries[%d] path %q resolves outside basePath %q", ProviderName, i, outputPath, absBasePath)
		}
		if err := validatePathContainmentStrict(absBasePath, absDest); err != nil {
			return nil, fmt.Errorf("%s: path traversal detected: entries[%d] path %q resolves outside basePath %q: %w", ProviderName, i, outputPath, absBasePath, err)
		}
		strategy := resolveConflictStrategy(ctx, entry.onConflict, invOnConflict)
		backup := resolveBackup(ctx, entry.backup, invBackup)
		dedupe := resolveDedupe(entry.dedupe, invDedupe)

		if dedupe && strategy != ConflictAppend {
			return nil, fmt.Errorf("%s: entries[%d] (%s): dedupe can only be used with append strategy, got %q", ProviderName, i, outputPath, strategy)
		}

		var (
			planned FileWriteStatus
			planErr error
		)
		if isAPIMode(ctx) {
			planned, planErr = computePlannedStatusInRoot(dryTreeRoot, filepath.Clean(outputPath), absDest, []byte(entry.content), strategy, dedupe)
		} else {
			planned, planErr = computePlannedStatus(absDest, []byte(entry.content), strategy, dedupe)
		}
		if planErr != nil {
			return nil, fmt.Errorf("%s: entries[%d] (%s): %w", ProviderName, i, outputPath, planErr)
		}

		statusEntry := map[string]any{
			"path":           outputPath,
			"_plannedStatus": string(planned),
			"_strategy":      string(strategy),
		}
		if backup {
			statusEntry["_backup"] = true
		}
		counts[planned]++
		filesStatus = append(filesStatus, statusEntry)
		if planned == StatusCreated || planned == StatusOverwritten || planned == StatusAppended {
			outputPaths = append(outputPaths, outputPath)
		}
	}

	filesWritten := counts[StatusCreated] + counts[StatusOverwritten] + counts[StatusAppended]

	return &provider.Output{
		Data: map[string]any{
			"success":      true,
			"operation":    "write-tree",
			"basePath":     absBasePath,
			"filesWritten": filesWritten,
			"paths":        outputPaths,
			"filesStatus":  filesStatus,
			"created":      counts[StatusCreated],
			"overwritten":  counts[StatusOverwritten],
			"skipped":      counts[StatusSkipped],
			"unchanged":    counts[StatusUnchanged],
			"appended":     counts[StatusAppended],
			"errored":      counts[StatusError],
			"_dryRun":      true,
			"_message":     fmt.Sprintf("Would write %d files under %s", filesWritten, absBasePath),
		},
	}, nil
}

func (p *FileProvider) executeDryRun(ctx context.Context, operation, absPath string, inputs map[string]any) (*provider.Output, error) {
	switch operation {
	case "read":
		data := map[string]any{
			"content":  "[DRY RUN] Would read file content",
			"path":     absPath,
			"size":     0,
			"_dryRun":  true,
			"_message": fmt.Sprintf("Would read file: %s", absPath),
		}
		// Mirror executeRead: parsing (and thus the object field) is skipped for
		// binary encoding, so dry-run output stays consistent with real output.
		parseMode, _ := inputs["parse"].(string)
		encoding, _ := inputs["encoding"].(string)
		if parseMode != "" && encoding != encodingBinary {
			data["object"] = nil
		}
		return &provider.Output{Data: data}, nil

	case "write":
		content, err := extractWriteContent(inputs)
		if err != nil {
			return nil, err
		}

		// Resolve conflict strategy and flags.
		onConflictStr, _ := inputs["onConflict"].(string)
		strategy := resolveConflictStrategy(ctx, "", onConflictStr)
		backupFlag := resolveBackup(ctx, nil, boolPtrFromInputs(inputs, "backup"))
		dedupeFlag := resolveDedupe(nil, boolPtrFromInputs(inputs, "dedupe"))

		if dedupeFlag && strategy != ConflictAppend {
			return nil, fmt.Errorf("dedupe can only be used with append strategy, got %q", strategy)
		}

		var (
			planned FileWriteStatus
			planErr error
		)
		if isAPIMode(ctx) {
			root, relPath, rootErr := openAPISandboxTarget(ctx, absPath, "write", false)
			if rootErr != nil {
				return nil, rootErr
			}
			if root != nil {
				defer func() { _ = root.Close() }()
			}
			if relPath == "." {
				return nil, fmt.Errorf("path is a directory, not a file: %s", absPath)
			}
			planned, planErr = computePlannedStatusInRoot(root, relPath, absPath, []byte(content), strategy, dedupeFlag)
		} else {
			planned, planErr = computePlannedStatus(absPath, []byte(content), strategy, dedupeFlag)
		}
		if planErr != nil {
			return nil, planErr
		}

		data := map[string]any{
			"success":        true,
			"path":           absPath,
			"_dryRun":        true,
			"_plannedStatus": string(planned),
			"_strategy":      string(strategy),
			"_message":       dryRunWriteMessage(planned, len(content), absPath),
		}
		if backupFlag {
			data["_backup"] = true
		}
		return &provider.Output{Data: data}, nil

	case "merge":
		return p.executeDryRunMerge(ctx, absPath, inputs)

	case "exists":
		// Exists operation is read-only, so actually check
		if isAPIMode(ctx) {
			return p.executeExistsInSandbox(ctx, absPath)
		}
		_, err := os.Stat(absPath)
		exists := err == nil
		return &provider.Output{
			Data: map[string]any{
				"exists": exists,
				"path":   absPath,
			},
		}, nil

	case "delete":
		return &provider.Output{
			Data: map[string]any{
				"success":  true,
				"path":     absPath,
				"_dryRun":  true,
				"_message": fmt.Sprintf("Would delete file: %s", absPath),
			},
		}, nil

	default:
		return nil, fmt.Errorf("unsupported operation: %s", operation)
	}
}

// dryRunWriteMessage returns a human-readable dry-run message that accurately
// reflects what the write operation would do based on the planned status.
func dryRunWriteMessage(planned FileWriteStatus, contentLen int, absPath string) string {
	switch planned {
	case StatusCreated:
		return fmt.Sprintf("Would create %s (%d bytes)", absPath, contentLen)
	case StatusUpdated:
		return fmt.Sprintf("Would update %s (%d bytes)", absPath, contentLen)
	case StatusOverwritten:
		return fmt.Sprintf("Would overwrite %s (%d bytes)", absPath, contentLen)
	case StatusSkipped:
		return fmt.Sprintf("Would skip %s (file exists, strategy=skip)", absPath)
	case StatusUnchanged:
		return fmt.Sprintf("Would skip %s (content unchanged)", absPath)
	case StatusAppended:
		return fmt.Sprintf("Would append %d bytes to %s", contentLen, absPath)
	case StatusError:
		return fmt.Sprintf("Would error: file already exists: %s", absPath)
	default:
		return fmt.Sprintf("Would write %d bytes to: %s (planned: %s)", contentLen, absPath, planned)
	}
}

// computePlannedStatus determines what status a file write would produce without
// actually performing the write. Used by dry-run to preview conflict resolution.
// Returns an error if os.Stat fails for reasons other than the file not existing.
//
// Performance note: for skip-unchanged and append+dedupe strategies this reads
// the target file to compare content. When called in a write-tree loop the
// cost is O(entries × file_size) for those strategies.
func computePlannedStatus(absPath string, content []byte, strategy ConflictStrategy, dedupe bool) (FileWriteStatus, error) {
	statInfo, statErr := os.Stat(absPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("failed to stat file %s: %w", absPath, statErr)
	}
	fileExists := statErr == nil

	if fileExists && statInfo.IsDir() {
		return "", fmt.Errorf("path is a directory, not a file: %s", absPath)
	}

	if !fileExists {
		if strategy == ConflictAppend && len(content) == 0 {
			return StatusUnchanged, nil
		}
		return StatusCreated, nil
	}

	// File exists — compute planned status based on strategy.
	switch strategy {
	case ConflictError:
		// Would error at runtime, report accurately so dry-run output is not misleading.
		return StatusError, nil
	case ConflictSkip:
		return StatusSkipped, nil
	case ConflictSkipUnchanged:
		match, matchErr := contentMatchesFile(absPath, content)
		if matchErr != nil {
			return "", fmt.Errorf("content comparison failed for %s: %w", absPath, matchErr)
		}
		if match {
			return StatusUnchanged, nil
		}
		return StatusOverwritten, nil
	case ConflictOverwrite:
		return StatusOverwritten, nil
	case ConflictAppend:
		if len(content) == 0 {
			return StatusUnchanged, nil
		}
		if dedupe {
			// Check if all lines already exist.
			existing, readErr := os.ReadFile(absPath)
			if readErr != nil {
				return "", fmt.Errorf("read file for dedupe check %s: %w", absPath, readErr)
			}
			existingLines := strings.Split(string(existing), "\n")
			seen := make(map[string]bool, len(existingLines))
			for _, line := range existingLines {
				seen[strings.TrimRight(line, "\r")] = true
			}
			newLines := strings.Split(string(content), "\n")
			for _, line := range newLines {
				if !seen[strings.TrimRight(line, "\r")] {
					return StatusAppended, nil
				}
			}
			return StatusUnchanged, nil
		}
		return StatusAppended, nil
	default:
		return "", fmt.Errorf("unsupported conflict strategy: %q", strategy)
	}
}
