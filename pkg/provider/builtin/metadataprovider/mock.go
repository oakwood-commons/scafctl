// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package metadataprovider

// MockOps is a test double for Ops.
type MockOps struct {
	GOOSFunc              func() string
	ParentProcessNameFunc func() string
}

// GOOS returns the mocked operating system or DefaultOps{}.GOOS().
func (m *MockOps) GOOS() string {
	if m.GOOSFunc != nil {
		return m.GOOSFunc()
	}
	return (DefaultOps{}).GOOS()
}

// ParentProcessName returns the mocked parent process name or "".
func (m *MockOps) ParentProcessName() string {
	if m.ParentProcessNameFunc != nil {
		return m.ParentProcessNameFunc()
	}
	return ""
}
