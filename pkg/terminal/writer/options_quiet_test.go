// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package writer

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
)

func TestWithQuiet_CloneSuppressesHumanWhilePreservingErrors(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	base := New(ioStreams, params)
	quietClone := base.Clone(WithQuiet(), WithHumanToStderr())

	assert.False(t, params.IsQuiet, "original params must not be mutated")
	quietClone.Infof("hidden info")
	quietClone.Successf("hidden success")
	assert.Empty(t, outBuf.String())
	assert.Empty(t, errBuf.String())

	quietClone.Errorf("visible error")
	assert.Contains(t, errBuf.String(), "visible error")

	nilParamsWriter := New(ioStreams, nil, WithQuiet())
	nilParamsWriter.Infof("still hidden")
	assert.Empty(t, outBuf.String())
}
