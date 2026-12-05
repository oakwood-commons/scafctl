// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandSnapshot_ExpressionWhereQuietAndTreeRouteThroughKvx(t *testing.T) {
	t.Parallel()

	snapPath := filepath.Join(t.TempDir(), "snap.json")
	snap := &resolver.Snapshot{
		Metadata: resolver.SnapshotMetadata{
			Solution:  "snap-demo",
			Version:   "2.0.0",
			Timestamp: time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC),
			Status:    "success",
		},
		Resolvers: map[string]*resolver.SnapshotResolver{
			"env": {Status: "success", Phase: 1, Value: "prod"},
		},
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(snapPath, raw, 0o600))

	execSnap := func(t *testing.T, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		cmd := CommandSnapshot(cliParams, ioStreams, "mycli/get")
		cmd.SetContext(ctx)
		cmd.SetArgs(append([]string{snapPath}, args...))
		require.NoError(t, cmd.Execute())
		return stdout.String()
	}

	assert.Equal(t, "snap-demo\n", execSnap(t, "-e", "_.metadata.solution"))
	assert.Empty(t, execSnap(t, "-o", "quiet"))
	treeOut := execSnap(t, "-o", "tree")
	assert.Contains(t, treeOut, "snap-demo")
	assert.NotContains(t, treeOut, "Snapshot Summary", "tree format must not render human summary header")
}
