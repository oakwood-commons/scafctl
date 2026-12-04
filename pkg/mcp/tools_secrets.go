// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// outputSchemaSecretsList declares the JSON object envelope returned by secrets_list.
var outputSchemaSecretsList = json.RawMessage(`{
	"type": "object",
	"required": ["secrets", "count"],
	"properties": {
		"secrets": {
			"type": "array",
			"description": "Stored secret metadata entries sorted by name",
			"items": {
				"type": "object",
				"required": ["name", "type"],
				"properties": {
					"name": { "type": "string", "description": "Secret name" },
					"type": { "type": "string", "description": "Secret classification (user or internal)" },
					"description": { "type": "string", "description": "Optional plaintext description of the secret" },
					"tags": {
						"type": "object",
						"description": "Optional plaintext key-value labels",
						"additionalProperties": { "type": "string" }
					},
					"createdAt": { "type": "string", "format": "date-time", "description": "Creation timestamp (RFC3339 UTC)" },
					"updatedAt": { "type": "string", "format": "date-time", "description": "Last update timestamp (RFC3339 UTC)" }
				}
			}
		},
		"count": { "type": "integer", "description": "Number of returned secret entries" }
	}
}`)

// secretsListOutput is the metadata-only response returned by secrets_list.
type secretsListOutput struct {
	Secrets []secrets.SecretListItem `json:"secrets"`
	Count   int                      `json:"count"`
}

func (s *Server) serverBinaryName() string {
	if s != nil && strings.TrimSpace(s.name) != "" {
		return secrets.KeyringServiceFor(s.name)
	}
	return settings.CliBinaryName
}

// registerSecretsTools registers metadata-only secret discovery MCP tools.
func (s *Server) registerSecretsTools() {
	binName := s.serverBinaryName()
	listTool := mcp.NewTool("secrets_list",
		mcp.WithDescription(fmt.Sprintf(
			"List stored secret names, types, and optional plaintext metadata (description, tags, createdAt, updatedAt) in the %s secret store. "+
				"Metadata-only: never decrypts secret values or accesses the OS keychain. "+
				"Use to discover valid secret names and purposes for {scrt: <name>} ValueRefs before authoring solutions.",
			binName,
		)),
		mcp.WithTitleAnnotation("List Secret Names"),
		mcp.WithToolIcons(toolIcons["secrets"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithRawOutputSchema(outputSchemaSecretsList),
		mcp.WithBoolean("include_internal",
			mcp.Description(fmt.Sprintf("Include internal %s.* secrets (e.g., cached auth tokens). Defaults to false.", binName)),
		),
		mcp.WithArray("tag",
			mcp.WithStringItems(),
			mcp.Description("Optional metadata tag filters in key=value format; all specified entries must match."),
		),
	)
	s.addTool(listTool, s.handleSecretsList)
}

func (s *Server) listSecretsAndMetadata(ctx context.Context, binName string) ([]string, map[string]secrets.SecretMetadata, bool, error) {
	resolveFromStore := func(store secrets.Store) ([]string, map[string]secrets.SecretMetadata, bool, error) {
		injected := !secrets.IsAutoScoped(store)
		names, err := store.List(ctx)
		if err != nil {
			return nil, nil, injected, err
		}
		var metaMap map[string]secrets.SecretMetadata
		if ms, ok := store.(secrets.MetadataStore); ok {
			metaMap, err = ms.ListMetadata(ctx)
			if err != nil {
				return nil, nil, injected, err
			}
		}
		return names, metaMap, injected, nil
	}

	if store := secrets.UsableContextStore(ctx, binName); store != nil {
		return resolveFromStore(store)
	}
	if s != nil && s.ctx != nil {
		if store := secrets.UsableContextStore(s.ctx, binName); store != nil {
			return resolveFromStore(store)
		}
	}

	names, err := secrets.ListNamesReadOnly(ctx, secrets.WithBinaryName(binName))
	if err != nil {
		return nil, nil, false, err
	}
	metaMap, err := secrets.ListMetadataReadOnly(ctx, secrets.WithBinaryName(binName))
	if err != nil {
		return nil, nil, false, err
	}
	return names, metaMap, false, nil
}

func parseSecretsListTagFilters(request mcp.CallToolRequest) (map[string]string, *mcp.CallToolResult) {
	raw, ok := request.GetArguments()["tag"]
	if !ok || raw == nil {
		return nil, nil
	}

	var rawSlice []string
	switch v := raw.(type) {
	case []string:
		rawSlice = v
	case []any:
		rawSlice = make([]string, 0, len(v))
		for i, item := range v {
			s, isStr := item.(string)
			if !isStr {
				return nil, newStructuredError(
					ErrCodeInvalidInput,
					fmt.Sprintf("'tag[%d]' must be a string", i),
					WithField("tag"),
					WithSuggestion("Pass tag filters as a JSON array of key=value strings (e.g. [\"env=prod\"])"),
				)
			}
			rawSlice = append(rawSlice, s)
		}
	default:
		return nil, newStructuredError(
			ErrCodeInvalidInput,
			"'tag' must be an array of key=value strings",
			WithField("tag"),
			WithSuggestion("Pass tag filters as a JSON array of key=value strings (e.g. [\"env=prod\"])"),
		)
	}

	parsed, err := secrets.ParseTagFilters(rawSlice)
	if err != nil {
		return nil, newStructuredError(
			ErrCodeInvalidInput,
			err.Error(),
			WithField("tag"),
			WithSuggestion("Pass tag filters in key=value format (e.g. [\"env=prod\"])"),
		)
	}
	return parsed, nil
}

// handleSecretsList returns stored secret names, types, and plaintext metadata
// without creating directories, initializing a master key, or decrypting secret values.
func (s *Server) handleSecretsList(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	parsedTags, errResult := parseSecretsListTagFilters(request)
	if errResult != nil {
		return errResult, nil
	}

	binName := s.serverBinaryName()
	names, metaMap, fromInjectedStore, err := s.listSecretsAndMetadata(ctx, binName)
	if err != nil {
		if fromInjectedStore {
			return newStructuredError(
				ErrCodeExecFailed,
				fmt.Sprintf("failed to list secrets: %v", err),
			), nil
		}
		return newStructuredError(
			ErrCodeConfigError,
			fmt.Sprintf("failed to inspect secrets directory: %v", err),
			WithSuggestion(fmt.Sprintf("Run '%s auth diagnose' or verify secret store configuration", binName)),
		), nil
	}

	includeInternal := request.GetBool("include_internal", false)
	items := secrets.ListSecretItemsWithMetadata(names, metaMap, includeInternal, binName)
	items = secrets.FilterSecretItemsByTags(items, parsedTags)

	return mcp.NewToolResultJSON(secretsListOutput{
		Secrets: items,
		Count:   len(items),
	})
}
