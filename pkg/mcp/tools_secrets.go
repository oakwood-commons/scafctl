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
					"type": { "type": "string", "description": "Secret classification (user or internal)" }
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
			"List stored secret names and types in the %s secret store. "+
				"Metadata-only: never decrypts or returns secret values. "+
				"Use to discover valid secret names for {scrt: <name>} ValueRefs before authoring solutions.",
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
	)
	s.addTool(listTool, s.handleSecretsList)
}

func (s *Server) listSecretNames(ctx context.Context, binName string) ([]string, bool, error) {
	if store := secrets.UsableContextStore(ctx, binName); store != nil {
		names, err := store.List(ctx)
		return names, true, err
	}
	if s != nil && s.ctx != nil {
		if store := secrets.UsableContextStore(s.ctx, binName); store != nil {
			names, err := store.List(ctx)
			return names, true, err
		}
	}

	names, err := secrets.ListNamesReadOnly(ctx, secrets.WithBinaryName(binName))
	return names, false, err
}

// handleSecretsList returns stored secret names and types without creating
// directories, initializing a master key, or decrypting secret values.
func (s *Server) handleSecretsList(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	binName := s.serverBinaryName()
	names, fromInjectedStore, err := s.listSecretNames(ctx, binName)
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
	items := secrets.ListSecretItems(names, includeInternal, binName)

	return mcp.NewToolResultJSON(secretsListOutput{
		Secrets: items,
		Count:   len(items),
	})
}
