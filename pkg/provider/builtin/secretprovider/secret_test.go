// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secretprovider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDescriptor(t *testing.T) {
	p := New()
	desc := p.Descriptor()
	require.NotNil(t, desc)
	require.NoError(t, provider.ValidateDescriptor(desc))
	assert.Equal(t, ProviderName, desc.Name)
	assert.Equal(t, "Secret", desc.DisplayName)
	assert.Equal(t, "v1", desc.APIVersion)
	assert.Equal(t, "security", desc.Category)
	assert.Contains(t, desc.Schema.Properties, FieldOperation)
	assert.Contains(t, desc.Schema.Properties, FieldName)
	assert.Contains(t, desc.Schema.Properties, FieldPattern)
	assert.Contains(t, desc.Schema.Properties, FieldRequired)
	assert.Contains(t, desc.Schema.Properties, FieldFallback)
	fromSchema := desc.OutputSchemas[provider.CapabilityFrom]
	require.NotNil(t, fromSchema)
	assert.Empty(t, fromSchema.Properties)
	require.Len(t, fromSchema.OneOf, 2)
	assert.Equal(t, "string", fromSchema.OneOf[0].Type)
	assert.Equal(t, "array", fromSchema.OneOf[1].Type)
	require.NotNil(t, fromSchema.OneOf[1].Items)
	assert.Equal(t, "string", fromSchema.OneOf[1].Items.Type)
	assert.True(t, p.UsesDynamicHostCredentials())
}

func TestExecute_Get_WithMockOps(t *testing.T) {
	ops := &MockSecretOps{
		Secrets: map[string]string{
			"api-token": "my-secret-value-1234",
		},
	}
	p := New(WithOps(ops))
	tr := redact.NewTracker()
	ctx := redact.WithTracker(context.Background(), tr)

	out, err := p.Execute(ctx, map[string]any{
		FieldOperation: OpGet,
		FieldName:      "api-token",
		FieldRequired:  true,
	})
	require.NoError(t, err)
	assert.Equal(t, "my-secret-value-1234", out.Data)
	assert.Equal(t, "[REDACTED]", tr.RedactString("my-secret-value-1234"))
}

func TestExecute_Get_FallbackAndRequired(t *testing.T) {
	ops := &MockSecretOps{Secrets: map[string]string{}}
	p := New(WithOps(ops))
	tr := redact.NewTracker()
	ctx := redact.WithTracker(context.Background(), tr)

	_, err := p.Execute(ctx, map[string]any{
		FieldOperation: OpGet,
		FieldName:      "missing",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	out, err := p.Execute(ctx, map[string]any{
		FieldOperation: OpGet,
		FieldName:      "missing",
		FieldRequired:  false,
		FieldFallback:  "fallback-not-secret",
	})
	require.NoError(t, err)
	assert.Equal(t, "fallback-not-secret", out.Data)
	// Fallback values must not be tracked as secrets.
	assert.Equal(t, "fallback-not-secret", tr.RedactString("fallback-not-secret"))
}

func TestExecute_Get_Pattern(t *testing.T) {
	ops := &MockSecretOps{
		Secrets: map[string]string{
			"dev-token":  "dev-value",
			"prod-token": "prod-value",
		},
	}
	p := New(WithOps(ops))

	out, err := p.Execute(context.Background(), map[string]any{
		FieldOperation: OpGet,
		FieldPattern:   "^prod-.+$",
		FieldRequired:  true,
	})
	require.NoError(t, err)
	assert.Equal(t, "prod-value", out.Data)

	_, err = p.Execute(context.Background(), map[string]any{
		FieldOperation: OpGet,
		FieldPattern:   "^staging-.+$",
		FieldRequired:  true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no secret found matching pattern")

	out, err = p.Execute(context.Background(), map[string]any{
		FieldOperation: OpGet,
		FieldPattern:   "^staging-.+$",
		FieldRequired:  false,
		FieldFallback:  "fallback-val",
	})
	require.NoError(t, err)
	assert.Equal(t, "fallback-val", out.Data)

	_, err = p.Execute(context.Background(), map[string]any{
		FieldOperation: OpGet,
		FieldPattern:   "[invalid((",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid regex pattern")

	_, err = p.Execute(context.Background(), map[string]any{
		FieldOperation: OpGet,
		FieldPattern:   strings.Repeat("a", maxPatternLen+1),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pattern too long")
}

func TestExecute_WithRealStore_SecurityAndRedaction(t *testing.T) {
	store := secrets.NewMockStore()
	require.NoError(t, store.Set(context.Background(), "api-key", []byte("super-secret-value")))
	require.NoError(t, store.Set(context.Background(), "scafctl.internal.token", []byte("internal-only")))
	require.NoError(t, store.Set(context.Background(), "mycli.internal.key", []byte("embedder-internal")))

	p := New()
	tr := redact.NewTracker()
	ctx := redact.WithTracker(secrets.WithStore(context.Background(), store), tr)
	ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: "mycli"})

	// Regular secret works and gets tracked.
	out, err := p.Execute(ctx, map[string]any{
		FieldOperation: OpGet,
		FieldName:      "api-key",
	})
	require.NoError(t, err)
	assert.Equal(t, "super-secret-value", out.Data)
	assert.Equal(t, "[REDACTED]", tr.RedactString("super-secret-value"))

	// Reserved internal prefixes are denied on get and hidden on list.
	_, err = p.Execute(ctx, map[string]any{
		FieldOperation: OpGet,
		FieldName:      "scafctl.internal.token",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reserved internal namespace")

	_, err = p.Execute(ctx, map[string]any{
		FieldOperation: OpGet,
		FieldName:      "mycli.internal.key",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reserved internal namespace")

	listOut, err := p.Execute(ctx, map[string]any{FieldOperation: OpList})
	require.NoError(t, err)
	assert.Equal(t, []string{"api-key"}, listOut.Data)

	// Invalid secret name rejected before hitting store.
	_, err = p.Execute(ctx, map[string]any{
		FieldOperation: OpGet,
		FieldName:      "../bad",
	})
	require.Error(t, err)

	// Placeholder credential resolver returns symbolic placeholder without store access.
	phCtx := spec.WithCredentialResolver(context.Background(), spec.PlaceholderCredentialResolver())
	phOut, err := p.Execute(phCtx, map[string]any{
		FieldOperation: OpGet,
		FieldName:      "api-key",
	})
	require.NoError(t, err)
	assert.Equal(t, "<redacted:scrt:api-key>", phOut.Data)

	phList, err := p.Execute(phCtx, map[string]any{FieldOperation: OpList})
	require.NoError(t, err)
	assert.Equal(t, []string{}, phList.Data)

	// Missing store fails closed.
	_, err = p.Execute(context.Background(), map[string]any{
		FieldOperation: OpGet,
		FieldName:      "api-key",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "secret store not available")
}

func TestExecute_ErrorsAndDryRun(t *testing.T) {
	ops := &MockSecretOps{
		GetErr:  errors.New("get err"),
		ListErr: errors.New("list err"),
	}
	p := New(WithOps(ops))

	_, err := p.Execute(context.Background(), "bad")
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "operation field is required")

	_, err = p.Execute(context.Background(), map[string]any{FieldOperation: "delete"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported operation")

	_, err = p.Execute(context.Background(), map[string]any{FieldOperation: OpGet})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "either")

	_, err = p.Execute(context.Background(), map[string]any{FieldOperation: OpGet, FieldName: "k"})
	require.Error(t, err)

	_, err = p.Execute(context.Background(), map[string]any{FieldOperation: OpList})
	require.Error(t, err)

	dryCtx := provider.WithDryRun(context.Background(), true)
	dryOut, err := p.Execute(dryCtx, map[string]any{FieldOperation: OpGet, FieldName: "k"})
	require.NoError(t, err)
	assert.Equal(t, true, dryOut.Data.(map[string]any)["_dry_run"])
}

func TestWhatIf(t *testing.T) {
	whatIf := New().Descriptor().WhatIf
	require.NotNil(t, whatIf)

	msg, err := whatIf(context.Background(), map[string]any{FieldOperation: OpGet, FieldName: "api-key"})
	require.NoError(t, err)
	assert.Equal(t, `Would retrieve secret "api-key"`, msg)

	msg, err = whatIf(context.Background(), map[string]any{FieldOperation: OpGet, FieldPattern: "^prod-"})
	require.NoError(t, err)
	assert.Equal(t, `Would retrieve first secret matching pattern "^prod-"`, msg)

	msg, err = whatIf(context.Background(), map[string]any{FieldOperation: OpList})
	require.NoError(t, err)
	assert.Equal(t, "Would list available secrets", msg)
}

func TestExecute_PlaceholderCredentialResolverWithStoreOverride(t *testing.T) {
	store := secrets.NewMockStore()
	require.NoError(t, store.Set(context.Background(), "prod-token", []byte("real-secret")))

	p := New(WithStore(store))
	ctx := spec.WithCredentialResolver(context.Background(), spec.PlaceholderCredentialResolver())

	getOut, err := p.Execute(ctx, map[string]any{FieldOperation: OpGet, FieldName: "prod-token"})
	require.NoError(t, err)
	assert.Equal(t, "<redacted:scrt:prod-token>", getOut.Data)

	listOut, err := p.Execute(ctx, map[string]any{FieldOperation: OpList})
	require.NoError(t, err)
	assert.Empty(t, listOut.Data)
}

func TestExecute_ShortAndWhitespaceSecrets_PublicMaskingVsInMemory(t *testing.T) {
	store := secrets.NewMockStore()
	require.NoError(t, store.Set(context.Background(), "short-pin", []byte("123")))
	require.NoError(t, store.Set(context.Background(), "blank-secret", []byte("   ")))

	p := New(WithStore(store))

	for _, tc := range []struct {
		name      string
		secretKey string
		wantRaw   string
	}{
		{name: "short secret", secretKey: "short-pin", wantRaw: "123"},
		{name: "whitespace-only secret", secretKey: "blank-secret", wantRaw: "   "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := redact.NewTracker()
			ctx := redact.WithTracker(provider.WithExecutionMode(context.Background(), provider.CapabilityFrom), tr)

			// In-memory provider.Execute preserves raw value while marking sensitivity.
			execRes, err := provider.Execute(ctx, p, map[string]any{
				FieldOperation: OpGet,
				FieldName:      tc.secretKey,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.wantRaw, execRes.Output.Data)
			assert.True(t, execRes.Sensitive)
			assert.Equal(t, []any{tc.wantRaw}, execRes.SensitiveValues)
			assert.Equal(t, 0, tr.Count(), "global substring tracker threshold must stay untouched")

			// Public RunProvider output (CLI/MCP boundary) masks exact short/whitespace secret.
			runRes, err := provider.RunProvider(ctx, provider.RunOptions{
				Provider: p,
				Inputs: map[string]any{
					FieldOperation: OpGet,
					FieldName:      tc.secretKey,
				},
			})
			require.NoError(t, err)
			assert.Equal(t, redact.RedactedPlaceholder, runRes.Data)
		})
	}
}
