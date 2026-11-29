// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package celexp

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExpressionReferencesWholeNamespace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		expr string
		want bool
	}{
		{name: "no underscore", expr: "1 + 2", want: false},
		{name: "static select", expr: "_.env + ':' + _.region", want: false},
		{name: "static string index", expr: `_["env"]`, want: false},
		{name: "optional static select", expr: `_.?env.orValue("dev")`, want: false},
		{name: "optional static index", expr: `_[?"env"].orValue("dev")`, want: false},
		{name: "whole map bare ident", expr: "size(_)", want: true},
		{name: "mixed static and whole map", expr: "_.env == 'prod' ? _ : {}", want: true},
		{name: "mixed static and dynamic key", expr: "string(_[_.lookup])", want: true},
		{name: "whole map in list", expr: "[_.env, _]", want: true},
		{name: "whole map in map literal", expr: `{"all": _}`, want: true},
		{name: "comprehension over static list", expr: "_.items.exists(x, x == 'a')", want: false},
		{name: "comprehension over whole map", expr: "_.exists(k, k == 'env')", want: true},
		{name: "comprehension body accesses whole map", expr: "_.items.exists(x, x in _)", want: true},
		{name: "shadowed underscore iter var", expr: "[1, 2].exists(_, _ == 1)", want: false},
		{name: "invalid syntax returns false", expr: "_.env +", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, ExpressionReferencesWholeNamespace(tt.expr))
		})
	}
}
