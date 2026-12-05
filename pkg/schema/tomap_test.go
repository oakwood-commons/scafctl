// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package schema

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTypeInfoAndFieldInfo_ToMap(t *testing.T) {
	t.Parallel()

	def, err := GetKind("action")
	require.NoError(t, err)
	require.NotNil(t, def.TypeInfo)

	kindMap := def.TypeInfo.ToMap(def.Name, 3)
	assert.Equal(t, "action", kindMap["kind"])
	assert.NotEmpty(t, kindMap["name"])

	fields, ok := kindMap["fields"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, fields)

	retryField, err := IntrospectField(def.TypeInstance, "retry")
	require.NoError(t, err)

	retryMap := retryField.ToMap(2)
	assert.Equal(t, "retry", retryMap["name"])
	assert.NotEmpty(t, retryMap["type"])
	assert.NotEmpty(t, FormatFieldType(*retryField))

	nestedFields, ok := retryMap["fields"].([]any)
	require.True(t, ok, "nested struct fields should be exposed under 'fields'")
	require.NotEmpty(t, nestedFields)

	var nilInfo *TypeInfo
	assert.Empty(t, nilInfo.ToMap("none", 1))
}
