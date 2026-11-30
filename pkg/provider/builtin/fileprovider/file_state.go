// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fileprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// executeStateLoad loads state from a JSON file at the given absolute path.
func (p *FileProvider) executeStateLoad(absPath string) (*provider.Output, error) {
	if _, err := os.Stat(absPath); os.IsNotExist(err) {
		// First run -- report absence so the loader starts from fresh state.
		return &provider.Output{
			Data: map[string]any{
				"success":            true,
				state.OutputKeyFound: false,
				state.OutputKeyData:  state.NewData(),
			},
		}, nil
	}

	data, err := os.ReadFile(absPath) //nolint:gosec // path is validated by caller
	if err != nil {
		return nil, fmt.Errorf("state load: %w", err)
	}

	stateData, err := state.DecodeData(data)
	if err != nil {
		return nil, fmt.Errorf("state load: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"data":    stateData,
		},
	}, nil
}

// executeStateSave persists state as a JSON file, using atomic write (temp + rename).
func (p *FileProvider) executeStateSave(absPath string, inputs map[string]any) (*provider.Output, error) {
	rawData, ok := inputs["data"]
	if !ok {
		return nil, fmt.Errorf("state save: data is required")
	}

	jsonBytes, err := json.MarshalIndent(rawData, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("state save: marshal: %w", err)
	}

	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("state save: create directory: %w", err)
	}

	// Atomic write: temp file + rename
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("state save: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(jsonBytes); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("state save: write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("state save: close temp file: %w", err)
	}
	renameErr := os.Rename(tmpName, absPath) //nolint:gosec // absPath validated by resolveStatePath
	if renameErr != nil {
		// Windows does not reliably support renaming over an existing file.
		// Retry after removing the destination when it already exists.
		if _, statErr := os.Stat(absPath); statErr == nil {
			if removeErr := os.Remove(absPath); removeErr == nil {
				renameErr = os.Rename(tmpName, absPath) //nolint:gosec // same rationale as above
			}
		}
		if renameErr != nil {
			return nil, fmt.Errorf("state save: rename: %w", renameErr)
		}
	}

	return &provider.Output{
		Data: map[string]any{"success": true},
	}, nil
}

// executeStateDelete removes a state file.
func (p *FileProvider) executeStateDelete(absPath string) (*provider.Output, error) {
	if _, err := os.Stat(absPath); os.IsNotExist(err) {
		return &provider.Output{
			Data: map[string]any{"success": true},
		}, nil
	}

	if err := os.Remove(absPath); err != nil {
		return nil, fmt.Errorf("state delete: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{"success": true},
	}, nil
}

// executeStateDryRun handles dry-run mode for state operations.
func (p *FileProvider) executeStateDryRun(operation string) (*provider.Output, error) {
	switch operation {
	case "state_load":
		return &provider.Output{
			Data: map[string]any{
				"success": true,
				"data":    state.NewData(),
			},
		}, nil
	case "state_save", "state_delete":
		return &provider.Output{
			Data: map[string]any{"success": true},
		}, nil
	default:
		return nil, fmt.Errorf("unknown state operation: %s", operation)
	}
}

// dispatchStateOperation handles the state capability branch in Execute.
func (p *FileProvider) dispatchStateOperation(ctx context.Context, operation string, inputs map[string]any) (*provider.Output, error) {
	statePath, _ := inputs["path"].(string)
	if statePath == "" {
		return nil, fmt.Errorf("%s: path is required for state operations", ProviderName)
	}

	if provider.DryRunFromContext(ctx) {
		if isAPIMode(ctx) {
			if _, err := resolveAPISandboxPath(ctx, statePath, "", operation); err != nil {
				return nil, fmt.Errorf("%s: %w", ProviderName, err)
			}
		}
		return p.executeStateDryRun(operation)
	}

	var absPath string
	if isAPIMode(ctx) {
		var err error
		absPath, err = resolveAPISandboxPath(ctx, statePath, "", operation)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ProviderName, err)
		}
	} else {
		// Resolve relative state paths against the effective working directory
		// (context working directory if set, else the process CWD) -- the same
		// base every `scafctl state` CLI subcommand already uses (state show,
		// state get, state delete, state clear, state fingerprints). Previously
		// this resolved against the solution's directory instead, which put a
		// relative state path in a different location than those subcommands
		// would look for it -- for a catalog solution (extracted to a temp
		// directory), the solution directory isn't even a location the user has
		// access to.
		baseDir, err := provider.GetWorkingDirectory(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: resolve working directory: %w", ProviderName, err)
		}

		absPath, err = state.ResolveStatePath(statePath, baseDir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ProviderName, err)
		}
	}

	if isAPIMode(ctx) {
		switch operation {
		case "state_load":
			return p.executeStateLoadInSandbox(ctx, absPath)
		case "state_save":
			return p.executeStateSaveInSandbox(ctx, absPath, inputs)
		case "state_delete":
			return p.executeStateDeleteInSandbox(ctx, absPath)
		default:
			return nil, fmt.Errorf("%s: unsupported state operation: %s", ProviderName, operation)
		}
	}

	switch operation {
	case "state_load":
		return p.executeStateLoad(absPath)
	case "state_save":
		return p.executeStateSave(absPath, inputs)
	case "state_delete":
		return p.executeStateDelete(absPath)
	default:
		return nil, fmt.Errorf("%s: unsupported state operation: %s", ProviderName, operation)
	}
}
