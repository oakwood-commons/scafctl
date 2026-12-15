// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmpl

import (
	"encoding/json"
	"testing"
)

func BenchmarkDepScanContextFromValue(b *testing.B) {
	scan := DepScanContext{
		HasDataInput:     true,
		DataKeys:         map[string]bool{"appName": true, "env": true, "region": true},
		DataKeysComplete: true,
		Aliases:          map[string]bool{"item": true, "index": true},
	}

	raw, err := json.Marshal(scan)
	if err != nil {
		b.Fatal(err)
	}
	var wire any
	if err := json.Unmarshal(raw, &wire); err != nil {
		b.Fatal(err)
	}

	b.Run("in-process struct", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, ok := DepScanContextFromValue(scan); !ok {
				b.Fatal("not recognized")
			}
		}
	})

	b.Run("JSON object from a plugin", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, ok := DepScanContextFromValue(wire); !ok {
				b.Fatal("not recognized")
			}
		}
	})
}
