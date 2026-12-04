// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

func TestReportWarnings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		warnings   []string
		noWriter   bool
		dryRun     bool
		quiet      bool
		wantStderr []string
	}{
		{
			name:       "each warning is written with the provider name",
			warnings:   []string{"first", "second"},
			wantStderr: []string{"mock: first", "mock: second"},
		},
		{name: "no warnings is silent"},
		{name: "dry-run is silent", warnings: []string{"first"}, dryRun: true},
		{name: "quiet is silent", warnings: []string{"first"}, quiet: true},
		{name: "no writer is a no-op", warnings: []string{"first"}, noWriter: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ioStreams, out, errOut := terminal.NewTestIOStreams()
			ctx := WithDryRun(context.Background(), tt.dryRun)
			if !tt.noWriter {
				ctx = writer.WithWriter(ctx, writer.New(ioStreams, &settings.Run{IsQuiet: tt.quiet, NoColor: true}))
			}

			ReportWarnings(ctx, "mock", tt.warnings)

			assert.Empty(t, out.String(), "warnings must never reach stdout")
			if len(tt.wantStderr) == 0 {
				assert.Empty(t, errOut.String())
				return
			}
			for _, want := range tt.wantStderr {
				assert.Contains(t, errOut.String(), want)
			}
		})
	}
}
