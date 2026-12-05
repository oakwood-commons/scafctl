// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package formschema

import "os"

func openOverrideInRoot(root *os.Root, base string) (*os.File, error) {
	return root.Open(base)
}
