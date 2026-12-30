// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package formschema

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
)

const (
	// KvxFormExtensionKey is the JSON Schema vendor extension key consumed by kvx's x-kvx-form TUI.
	KvxFormExtensionKey = "x-kvx-form"

	// KvxArgStylePositionalKV formats submitted form values as positional key=value arguments.
	KvxArgStylePositionalKV = "positional-kv"

	// KvxArgStyleFlags formats submitted form values as --flag value arguments.
	KvxArgStyleFlags = "flags"

	// KvxDefaultActionLabel is the default action button label for solution forms.
	KvxDefaultActionLabel = "run"
)

// KvxFormConfig customizes the x-kvx-form metadata attached by BuildKvxFormSchema.
type KvxFormConfig struct {
	// Target overrides x-kvx-form.target (defaults to scoped action name or usage.Name).
	Target string
	// CommandPrefix overrides x-kvx-form.commandPrefix (defaults to usage.Run).
	CommandPrefix string
	// ArgStyle overrides x-kvx-form.argStyle (defaults to "positional-kv").
	ArgStyle string
	// ActionLabel overrides x-kvx-form.actionLabel (defaults to "run").
	ActionLabel string
	// FieldOrder overrides x-kvx-form.fieldOrder (defaults to required fields first, then alphabetical).
	FieldOrder []string
	// OmitDefaults overrides x-kvx-form.omitDefaults when non-nil.
	OmitDefaults *bool
}

// BuildKvxFormSchema builds a Draft 2020-12 JSON Schema from usage via FromUsage
// and attaches an x-kvx-form extension configured for interactive solution execution.
func BuildKvxFormSchema(usage *inspect.UsageInfo, kvxCfg KvxFormConfig, opts ...Option) (map[string]any, error) {
	if usage == nil {
		return nil, errors.New("usage info cannot be nil")
	}

	doc, err := FromUsage(usage, opts...)
	if err != nil {
		return nil, err
	}
	normalizeStructuredFormProperties(doc)

	title, _ := doc["title"].(string)
	if title == "" {
		title = usage.Name
	}
	description, _ := doc["description"].(string)

	target := strings.TrimSpace(kvxCfg.Target)
	if target == "" {
		if len(usage.Actions) == 1 && usage.Actions[0].Name != "" {
			target = usage.Actions[0].Name
		} else {
			target = usage.Name
		}
	}

	cmdPrefix := strings.TrimSpace(kvxCfg.CommandPrefix)
	if cmdPrefix == "" {
		cmdPrefix = strings.TrimSpace(usage.Run)
	}
	cmdPrefix = provdetail.SanitizeCommandText(cmdPrefix)

	argStyle := strings.TrimSpace(kvxCfg.ArgStyle)
	if argStyle == "" {
		argStyle = KvxArgStylePositionalKV
	}

	actionLabel := strings.TrimSpace(kvxCfg.ActionLabel)
	if actionLabel == "" {
		actionLabel = KvxDefaultActionLabel
	}

	fieldOrder := kvxCfg.FieldOrder
	if len(fieldOrder) == 0 {
		fieldOrder = deriveOrderedFields(doc)
	}

	formExt := map[string]any{
		"title":       provdetail.SanitizeInlineText(title),
		"argStyle":    argStyle,
		"actionLabel": actionLabel,
	}
	if description != "" {
		formExt["description"] = provdetail.SanitizeInlineText(description)
	}
	if target != "" {
		formExt["target"] = provdetail.SanitizeInlineText(target)
	}
	if cmdPrefix != "" {
		formExt["commandPrefix"] = cmdPrefix
	}
	if len(fieldOrder) > 0 {
		orderAny := make([]any, len(fieldOrder))
		for i, f := range fieldOrder {
			orderAny[i] = f
		}
		formExt["fieldOrder"] = orderAny
	}
	if kvxCfg.OmitDefaults != nil {
		formExt["omitDefaults"] = *kvxCfg.OmitDefaults
	}

	doc[KvxFormExtensionKey] = formExt
	return doc, nil
}

// BuildKvxFormSchemaJSON builds and marshals an x-kvx-form JSON Schema document
// from usage for direct consumption by kvx.RunForm / kvx.FormSnapshot.
func BuildKvxFormSchemaJSON(usage *inspect.UsageInfo, kvxCfg KvxFormConfig, opts ...Option) ([]byte, error) {
	doc, err := BuildKvxFormSchema(usage, kvxCfg, opts...)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshaling kvx form schema: %w", err)
	}
	return raw, nil
}

// deriveOrderedFields returns property names with required fields sorted first,
// followed by remaining optional fields in alphabetical order.
func deriveOrderedFields(doc map[string]any) []string {
	props, ok := doc["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}

	requiredSet := make(map[string]bool)
	if reqRaw, ok := doc["required"].([]any); ok {
		for _, item := range reqRaw {
			if name, ok := item.(string); ok {
				requiredSet[name] = true
			}
		}
	}

	var required, optional []string
	for name := range props {
		if requiredSet[name] {
			required = append(required, name)
		} else {
			optional = append(optional, name)
		}
	}
	sort.Strings(required)
	sort.Strings(optional)
	return append(required, optional...)
}
