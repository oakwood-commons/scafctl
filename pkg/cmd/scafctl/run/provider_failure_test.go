// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProviderFailureMessage(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		want string
	}{
		"an error without the prefix gets it": {
			err:  errors.New("input validation failed: missing url"),
			want: "provider execution failed: input validation failed: missing url",
		},
		"an error the executor already prefixed is not prefixed again": {
			err:  errors.New("provider execution failed: plugin exec exited unexpectedly while running shell: gone"),
			want: "provider execution failed: plugin exec exited unexpectedly while running shell: gone",
		},
		"the bare prefix is left alone": {
			err:  errors.New("provider execution failed"),
			want: "provider execution failed",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, providerFailureMessage(tt.err))
		})
	}
}
