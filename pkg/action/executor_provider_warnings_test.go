// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

func TestExecutor_ReportsProviderWarnings(t *testing.T) {
	t.Parallel()

	registry := newMockRegistry()
	registry.register(&mockProvider{
		name: "warner",
		execute: func(context.Context, any) (*provider.Output, error) {
			return &provider.Output{
				Data:     map[string]any{"success": true},
				Warnings: []string{"child has no lock entry"},
			}, nil
		},
	})

	ioStreams, _, errOut := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, &settings.Run{NoColor: true}))

	executor := action.NewExecutor(
		action.WithRegistry(registry),
		action.WithDefaultTimeout(5*time.Second),
	)
	result, err := executor.Execute(ctx, &action.Workflow{
		Actions: map[string]*action.Action{
			"step": {Provider: "warner", Inputs: map[string]*spec.ValueRef{"name": makeLiteral("step")}},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Contains(t, errOut.String(), "warner: child has no lock entry")
}
