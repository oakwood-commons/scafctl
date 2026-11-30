// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmpl

import (
	"context"
	"os"
	"testing"
	"text/template"

	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestService_APIModeHardBlocksEnvFunctions(t *testing.T) {
	// Not parallel: mutates package-level allowEnvFunctionsFlag.
	const envKey = "GOTMPL_API_SANDBOX_SECRET"
	t.Setenv(envKey, "top-secret-host-env")

	allowEnvFunctionsMu.RLock()
	prevAllow := allowEnvFunctionsFlag
	allowEnvFunctionsMu.RUnlock()
	SetAllowEnvFunctions(true)
	t.Cleanup(func() { SetAllowEnvFunctions(prevAllow) })

	cache := NewTemplateCache(32)
	svc := NewServiceWithCache(template.FuncMap{
		"env":       os.Getenv,
		"expandenv": os.ExpandEnv,
	}, cache)

	// 1. Warm the template cache in CLI mode first so we also verify API mode
	// never reuses a cached template compiled with env/expandenv enabled.
	cliCtx := runmode.WithMode(context.Background(), runmode.CLI)
	cliRes, err := svc.Execute(cliCtx, TemplateOptions{
		Name:    "env-check",
		Content: `{{ env "` + envKey + `" }}`,
	})
	require.NoError(t, err)
	assert.Equal(t, "top-secret-host-env", cliRes.Output)

	// 2. In API server mode, both env and expandenv are hard-blocked even when
	// SetAllowEnvFunctions(true), defaultFuncs, and opts.Funcs provide them.
	apiCtx := runmode.WithMode(context.Background(), runmode.API)
	for _, expr := range []string{
		`{{ env "` + envKey + `" }}`,
		`{{ expandenv "$` + envKey + `" }}`,
	} {
		_, apiErr := svc.Execute(apiCtx, TemplateOptions{
			Name:    "env-check",
			Content: expr,
			Funcs: template.FuncMap{
				"env":       os.Getenv,
				"expandenv": os.ExpandEnv,
			},
		})
		require.Error(t, apiErr, "API mode must reject %s", expr)
		assert.Contains(t, apiErr.Error(), "not defined")
	}

	// Non-env functions continue working in API mode.
	safeRes, err := svc.Execute(apiCtx, TemplateOptions{
		Name:    "safe",
		Content: `{{ .greeting }}`,
		Data:    map[string]any{"greeting": "hello"},
	})
	require.NoError(t, err)
	assert.Equal(t, "hello", safeRes.Output)
}
