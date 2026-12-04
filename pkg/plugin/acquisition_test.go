// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
)

func TestAcquisition_Release(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		acq   func(calls *int) *Acquisition
		calls int
	}{
		{
			name:  "nil acquisition is a no-op",
			acq:   func(*int) *Acquisition { return nil },
			calls: 0,
		},
		{
			name:  "nil release func is a no-op",
			acq:   func(*int) *Acquisition { return NewAcquisition(nil, nil) },
			calls: 0,
		},
		{
			name: "release runs exactly once",
			acq: func(calls *int) *Acquisition {
				return NewAcquisition([]solution.PluginDependency{{Name: "a"}}, func() { *calls++ })
			},
			calls: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls int
			acq := tt.acq(&calls)
			assert.NotPanics(t, acq.Release)
			assert.NotPanics(t, acq.Release)
			assert.Equal(t, tt.calls, calls)
		})
	}
}

func TestCheckAcquisition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		acq     *Acquisition
		want    int
		wantErr bool
	}{
		{name: "nil acquisition", acq: nil, want: 1, wantErr: true},
		{name: "too few deps", acq: NewAcquisition(nil, nil), want: 1, wantErr: true},
		{name: "too many deps", acq: NewAcquisition([]solution.PluginDependency{{Name: "a"}, {Name: "b"}}, nil), want: 1, wantErr: true},
		{name: "aligned deps", acq: NewAcquisition([]solution.PluginDependency{{Name: "a"}}, nil), want: 1},
		{name: "empty request", acq: NewAcquisition(nil, nil), want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckAcquisition(tt.acq, tt.want)
			if tt.wantErr {
				assert.ErrorIs(t, err, ErrInvalidAcquisition)
				return
			}
			assert.NoError(t, err)
		})
	}
}
