// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package resolver

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

func TestInvokeResolverProvider_ReportsWarnings(t *testing.T) {
	t.Parallel()

	ioStreams, out, errOut := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, &settings.Run{NoColor: true}))
	prov := &mockProvider{
		name: "warner",
		executeFunc: func(context.Context, map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: "ok", Warnings: []string{"child has no lock entry"}}, nil
		},
	}

	output, err := invokeResolverProvider(ctx, prov, map[string]any{})
	require.NoError(t, err)

	assert.Equal(t, []string{"child has no lock entry"}, output.Warnings)
	assert.Contains(t, errOut.String(), "warner: child has no lock entry")
	assert.Empty(t, out.String())
}
