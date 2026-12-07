// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"io"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalogSearchAndList_SparseRowTablesAndSplitPreview(t *testing.T) {
	t.Run("catalog search renders multi-column table with sparse optional fields", func(t *testing.T) {
		items := []SearchItem{
			{Name: "alpha", Kind: "solution", Version: "1.0.0", Catalog: "local", Description: "", Origin: ""},
			{Name: "beta", Kind: "solution", Version: "2.1.0", Catalog: "official", Description: "Deploys service", Origin: "remote"},
		}
		_, ds, err := tui.ParseSchemaWithDisplay(catalogSearchSchemaJSON)
		require.NoError(t, err)
		require.NotNil(t, ds.List)
		assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)

		tbl, err := kvx.RenderTable(items, tui.TableOptions{
			Width:       110,
			NoColor:     true,
			Bordered:    true,
			ColumnOrder: searchColumnOrder,
			ColumnHints: searchColumnHints,
			Schema:      ds,
		})
		require.NoError(t, err)
		assert.Contains(t, tbl, "alpha")
		assert.Contains(t, tbl, "beta")
		assert.Contains(t, tbl, "solution")
		assert.NotContains(t, tbl, "KEY")
		assert.NotContains(t, tbl, "VALUE")

		wideSnap, err := kvx.Snapshot(items,
			kvx.WithAppName("scafctl catalog search"),
			kvx.WithDimensions(130, 28),
			kvx.WithNoColor(true),
			kvx.WithDisplaySchemaJSON(catalogSearchSchemaJSON),
		)
		require.NoError(t, err)
		assert.Contains(t, wideSnap, "alpha")
		assert.Contains(t, wideSnap, "beta")

		narrowSnap, err := kvx.Snapshot(items,
			kvx.WithAppName("scafctl catalog search"),
			kvx.WithDimensions(70, 24),
			kvx.WithNoColor(true),
			kvx.WithDisplaySchemaJSON(catalogSearchSchemaJSON),
		)
		require.NoError(t, err)
		assert.Contains(t, narrowSnap, "alpha")

		var sawResize atomic.Bool
		pr, pw := io.Pipe()
		defer pr.Close()
		defer pw.Close()
		err = kvx.View(items,
			kvx.WithInteractive(true),
			kvx.WithNoColor(true),
			kvx.WithDimensions(130, 28),
			kvx.WithDisplaySchemaJSON(catalogSearchSchemaJSON),
			kvx.WithProgramOptions(
				tea.WithoutRenderer(),
				tea.WithInput(pr),
				tea.WithWindowSize(130, 28),
				tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
					if _, ok := msg.(tea.WindowSizeMsg); ok && sawResize.CompareAndSwap(false, true) {
						go func() {
							_, _ = pw.Write([]byte("q"))
							_ = pw.Close()
						}()
					}
					return msg
				}),
			),
		)
		require.NoError(t, err)
		assert.True(t, sawResize.Load(), "expected WindowSizeMsg on catalog search split preview")
	})

	t.Run("catalog list renders multi-column table with sparse displayName and category", func(t *testing.T) {
		items := []ArtifactListItem{
			{Name: "sol-minimal", Version: "1.0.0", Tag: "1.0.0", Kind: "solution", DisplayName: "", Category: "", Catalog: "local"},
			{Name: "sol-rich", Version: "2.0.0", Tag: "2.0.0", Kind: "solution", DisplayName: "Rich App", Category: "deploy", Catalog: "official", Origin: "remote"},
		}
		_, ds, err := tui.ParseSchemaWithDisplay(listSchemaJSON)
		require.NoError(t, err)
		require.NotNil(t, ds.List)
		assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)

		tbl, err := kvx.RenderTable(items, tui.TableOptions{
			Width:       110,
			NoColor:     true,
			Bordered:    true,
			ColumnOrder: []string{"name", "tag", "kind", "displayName", "category", "catalog"},
			ColumnHints: listColumnHints,
			Schema:      ds,
		})
		require.NoError(t, err)
		assert.Contains(t, tbl, "sol-minimal")
		assert.Contains(t, tbl, "sol-rich")
		assert.NotContains(t, tbl, "KEY")
		assert.NotContains(t, tbl, "VALUE")
	})
}
