// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !darwin

package secrets

func defaultOSKeyringPreflight(_ string) error {
	return nil
}
