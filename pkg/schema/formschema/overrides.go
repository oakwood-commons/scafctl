// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package formschema

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"sigs.k8s.io/yaml"
)

const (
	// MaxOverrideFileSize is the maximum permitted size in bytes (1 MiB) for a
	// JSON or YAML schema override file loaded by LoadOverrideFile or ParseOverrides.
	MaxOverrideFileSize = 1 << 20

	// MaxOverrideDepth bounds recursion depth when validating and deep-merging
	// override maps.
	MaxOverrideDepth = 32

	// Orchestrator / RJSF UI extension keys supported in inline JSON Schema overrides.
	UIWidget      = "ui:widget"
	UIOrder       = "ui:order"
	UIHidden      = "ui:hidden"
	UIDescription = "ui:description"
	UIProps       = "ui:props"
	UIOptions     = "ui:options"
)

// ApplyOverrides validates overrideData and deep-merges it into schemaMap in
// place. Nested objects (such as "properties", individual property schemas, and
// "ui:props") are merged recursively, slices (such as "ui:order", "enum", and
// "required") replace existing slices, and explicit nil values remove the
// corresponding key from the target map.
//
// Validation runs across the entire override tree before any mutation occurs,
// so an invalid override leaves schemaMap unchanged.
func ApplyOverrides(schemaMap, overrideData map[string]any) error {
	if schemaMap == nil {
		return errors.New("target schema map cannot be nil")
	}
	if len(overrideData) == 0 {
		return nil
	}
	if err := validateSchemaNodeOverride(overrideData, "", 0); err != nil {
		return err
	}
	deepMergeInto(schemaMap, overrideData, 0)
	return nil
}

// ParseOverrides parses raw JSON or YAML bytes into an override map, enforcing
// MaxOverrideFileSize and validating override field types.
func ParseOverrides(data []byte) (map[string]any, error) {
	if len(data) > MaxOverrideFileSize {
		return nil, exitcode.WithCode(
			fmt.Errorf("override content exceeds maximum size of %d bytes", MaxOverrideFileSize),
			exitcode.InvalidInput,
		)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}

	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, exitcode.WithCode(
			fmt.Errorf("parsing override document as JSON/YAML: %w", err),
			exitcode.InvalidInput,
		)
	}
	if raw == nil {
		return map[string]any{}, nil
	}

	m, ok := raw.(map[string]any)
	if !ok {
		return nil, exitcode.WithCode(
			fmt.Errorf("override document must be a JSON/YAML object, got %T", raw),
			exitcode.InvalidInput,
		)
	}
	if err := validateSchemaNodeOverride(m, "", 0); err != nil {
		return nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}
	return m, nil
}

// LoadOverrideFile reads and parses a JSON or YAML override file from path
// with strict path, directory-confinement, regular-file, and size validation.
func LoadOverrideFile(ctx context.Context, path string) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, exitcode.WithCode(errors.New("override file path cannot be empty"), exitcode.InvalidInput)
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return nil, exitcode.WithCode(errors.New("override file path contains invalid NUL byte"), exitcode.InvalidInput)
	}

	resolved := path
	if abs, err := provider.AbsFromContext(ctx, path); err == nil {
		resolved = abs
	}
	clean := filepath.Clean(resolved)
	dir, base := filepath.Dir(clean), filepath.Base(clean)
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return nil, exitcode.WithCode(
			fmt.Errorf("invalid override file path %q", path),
			exitcode.InvalidInput,
		)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, exitcode.WithCode(
				fmt.Errorf("reading override file %q: %w", path, err),
				exitcode.FileNotFound,
			)
		}
		return nil, exitcode.WithCode(
			fmt.Errorf("opening override directory for %q: %w", path, err),
			exitcode.InvalidInput,
		)
	}
	defer func() { _ = root.Close() }()

	preInfo, err := root.Stat(base)
	if err != nil {
		code := exitcode.InvalidInput
		if errors.Is(err, os.ErrNotExist) {
			code = exitcode.FileNotFound
		} else if errors.Is(err, os.ErrPermission) {
			code = exitcode.PermissionDenied
		}
		return nil, exitcode.WithCode(
			fmt.Errorf("reading override file %q: %w", path, err),
			code,
		)
	}
	if preInfo.IsDir() {
		return nil, exitcode.WithCode(
			fmt.Errorf("override path %q is a directory, expected a JSON or YAML file", path),
			exitcode.InvalidInput,
		)
	}
	if !preInfo.Mode().IsRegular() {
		return nil, exitcode.WithCode(
			fmt.Errorf("override path %q must be a regular file", path),
			exitcode.InvalidInput,
		)
	}
	if preInfo.Size() > MaxOverrideFileSize {
		return nil, exitcode.WithCode(
			fmt.Errorf("override file %q (%d bytes) exceeds maximum size of %d bytes", path, preInfo.Size(), MaxOverrideFileSize),
			exitcode.InvalidInput,
		)
	}

	f, err := openOverrideInRoot(root, base)
	if err != nil {
		code := exitcode.InvalidInput
		if errors.Is(err, os.ErrNotExist) {
			code = exitcode.FileNotFound
		} else if errors.Is(err, os.ErrPermission) {
			code = exitcode.PermissionDenied
		}
		return nil, exitcode.WithCode(
			fmt.Errorf("reading override file %q: %w", path, err),
			code,
		)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, exitcode.WithCode(
			fmt.Errorf("stat override file %q: %w", path, err),
			exitcode.InvalidInput,
		)
	}
	if info.IsDir() {
		return nil, exitcode.WithCode(
			fmt.Errorf("override path %q is a directory, expected a JSON or YAML file", path),
			exitcode.InvalidInput,
		)
	}
	if !info.Mode().IsRegular() || !os.SameFile(preInfo, info) {
		return nil, exitcode.WithCode(
			fmt.Errorf("override path %q must be a regular file", path),
			exitcode.InvalidInput,
		)
	}
	if info.Size() > MaxOverrideFileSize {
		return nil, exitcode.WithCode(
			fmt.Errorf("override file %q (%d bytes) exceeds maximum size of %d bytes", path, info.Size(), MaxOverrideFileSize),
			exitcode.InvalidInput,
		)
	}

	limited := io.LimitReader(f, MaxOverrideFileSize+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, exitcode.WithCode(
			fmt.Errorf("reading override file %q: %w", path, err),
			exitcode.GeneralError,
		)
	}
	if len(data) > MaxOverrideFileSize {
		return nil, exitcode.WithCode(
			fmt.Errorf("override file %q exceeds maximum size of %d bytes", path, MaxOverrideFileSize),
			exitcode.InvalidInput,
		)
	}

	return ParseOverrides(data)
}

func validateSchemaNodeOverride(node map[string]any, pathPrefix string, depth int) error {
	if depth > MaxOverrideDepth {
		return fmt.Errorf("override nesting exceeds maximum depth of %d at %s", MaxOverrideDepth, formatOverridePath(pathPrefix))
	}

	for key, val := range node {
		if key == "" {
			return fmt.Errorf("override contains an empty key at %s", formatOverridePath(pathPrefix))
		}
		if val == nil {
			continue
		}

		fieldPath := joinOverridePath(pathPrefix, key)

		switch key {
		case UIOrder:
			if err := validateStringList(val, fieldPath); err != nil {
				return err
			}
		case UIWidget:
			s, ok := val.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return fmt.Errorf("override %q must be a non-empty string", fieldPath)
			}
		case UIHidden:
			if _, ok := val.(bool); !ok {
				return fmt.Errorf("override %q must be a boolean", fieldPath)
			}
		case UIDescription:
			if _, ok := val.(string); !ok {
				return fmt.Errorf("override %q must be a string", fieldPath)
			}
		case UIProps, UIOptions:
			subMap, ok := asStringMap(val)
			if !ok {
				return fmt.Errorf("override %q must be an object", fieldPath)
			}
			if err := validateArbitraryDepth(subMap, fieldPath, depth+1); err != nil {
				return err
			}
		case "required":
			if err := validateStringList(val, fieldPath); err != nil {
				return err
			}
		case "properties":
			propsMap, ok := asStringMap(val)
			if !ok {
				return fmt.Errorf("override %q must be an object mapping property names to schema objects", fieldPath)
			}
			if depth+1 > MaxOverrideDepth {
				return fmt.Errorf("override nesting exceeds maximum depth of %d at %s", MaxOverrideDepth, formatOverridePath(fieldPath))
			}
			for propName, propVal := range propsMap {
				if strings.TrimSpace(propName) == "" {
					return fmt.Errorf("override %q contains an empty property name", fieldPath)
				}
				if propVal == nil {
					continue
				}
				propSchema, ok := asStringMap(propVal)
				if !ok {
					return fmt.Errorf("override %q must be an object", joinOverridePath(fieldPath, propName))
				}
				// Count both the "properties" map level (depth+1) and the property
				// schema map level (depth+2) so validation matches deepMergeInto.
				if err := validateSchemaNodeOverride(propSchema, joinOverridePath(fieldPath, propName), depth+2); err != nil {
					return err
				}
			}
		default:
			if subMap, ok := asStringMap(val); ok {
				if err := validateArbitraryDepth(subMap, fieldPath, depth+1); err != nil {
					return err
				}
			} else if subSlice, ok := val.([]any); ok {
				if err := validateArbitrarySliceDepth(subSlice, fieldPath, depth+1); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

func validateArbitraryDepth(m map[string]any, pathPrefix string, depth int) error {
	if depth > MaxOverrideDepth {
		return fmt.Errorf("override nesting exceeds maximum depth of %d at %s", MaxOverrideDepth, formatOverridePath(pathPrefix))
	}
	for k, v := range m {
		if k == "" {
			return fmt.Errorf("override contains an empty key at %s", formatOverridePath(pathPrefix))
		}
		childPath := joinOverridePath(pathPrefix, k)
		if subMap, ok := asStringMap(v); ok {
			if err := validateArbitraryDepth(subMap, childPath, depth+1); err != nil {
				return err
			}
		} else if subSlice, ok := v.([]any); ok {
			if err := validateArbitrarySliceDepth(subSlice, childPath, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateArbitrarySliceDepth(items []any, pathPrefix string, depth int) error {
	if depth > MaxOverrideDepth {
		return fmt.Errorf("override nesting exceeds maximum depth of %d at %s", MaxOverrideDepth, formatOverridePath(pathPrefix))
	}
	for i, item := range items {
		elemPath := fmt.Sprintf("%s[%d]", pathPrefix, i)
		if subMap, ok := asStringMap(item); ok {
			if err := validateArbitraryDepth(subMap, elemPath, depth+1); err != nil {
				return err
			}
		} else if subSlice, ok := item.([]any); ok {
			if err := validateArbitrarySliceDepth(subSlice, elemPath, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateStringList(val any, fieldPath string) error {
	switch list := val.(type) {
	case []string:
		for i, s := range list {
			if strings.TrimSpace(s) == "" {
				return fmt.Errorf("override %q[%d] must be a non-empty string", fieldPath, i)
			}
		}
		return nil
	case []any:
		for i, elem := range list {
			s, ok := elem.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return fmt.Errorf("override %q[%d] must be a non-empty string", fieldPath, i)
			}
		}
		return nil
	default:
		return fmt.Errorf("override %q must be an array of strings", fieldPath)
	}
}

func asStringMap(val any) (map[string]any, bool) {
	m, ok := val.(map[string]any)
	return m, ok
}

func joinOverridePath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func formatOverridePath(path string) string {
	if path == "" {
		return "root"
	}
	return path
}

func deepMergeInto(dst, src map[string]any, depth int) {
	if depth > MaxOverrideDepth {
		return
	}
	for key, srcVal := range src {
		if srcVal == nil {
			delete(dst, key)
			continue
		}
		srcMap, srcIsMap := srcVal.(map[string]any)
		if srcIsMap {
			if dstMap, dstIsMap := dst[key].(map[string]any); dstIsMap {
				deepMergeInto(dstMap, srcMap, depth+1)
				continue
			}
			cloned := make(map[string]any, len(srcMap))
			deepMergeInto(cloned, srcMap, depth+1)
			dst[key] = cloned
			continue
		}
		dst[key] = cloneValue(srcVal)
	}
}
