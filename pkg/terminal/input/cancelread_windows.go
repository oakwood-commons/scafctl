// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package input

import (
	"context"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

const interactiveLineSupported = false

//nolint:revive // ctx/echo params keep the signature uniform across platforms
func ReadInteractiveLine(_ context.Context, _ io.Reader, _ io.Writer) (string, error) {
	return "", errors.New("interactive paste-back input is not supported on this platform")
}

func readPlatformFileBounded(_ context.Context, _ io.Reader, _ int64) ([]byte, bool, error) {
	return nil, false, nil
}

func cancelFileRead(f *os.File) bool {
	if f == nil {
		return false
	}
	err := windows.CancelIoEx(windows.Handle(f.Fd()), nil)
	return err == nil || errors.Is(err, windows.ERROR_NOT_FOUND)
}
