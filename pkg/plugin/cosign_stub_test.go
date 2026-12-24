// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !cosign

package plugin

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStubVerifier_ReturnsErrCosignNotAvailable(t *testing.T) {
	t.Parallel()
	verifier := NewSignatureVerifier()
	policy := &SignaturePolicy{
		Mode:              SignatureModeEnforce,
		TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
		TrustedIdentities: []string{"https://github.com/oakwood-commons/*"},
	}

	result, err := verifier.VerifySignature(context.Background(), "ghcr.io/test/plugin@sha256:abc123", policy)
	assert.Nil(t, result)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrCosignNotAvailable))
}

// TestCosignBuildTag_Compiles verifies that the opt-in cosign build tag
// compiles and passes unit tests against the current module graph.
func TestCosignBuildTag_Compiles(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping cosign build-tag test in short mode (requires go build)")
	}
	t.Parallel()

	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not found in PATH")
	}

	const (
		maxCompileTimeout = 2 * time.Minute
		deadlineHeadroom  = 5 * time.Second
		waitDelay         = 5 * time.Second
	)

	timeout := maxCompileTimeout
	if deadline, ok := t.Deadline(); ok {
		if rem := time.Until(deadline) - deadlineHeadroom; rem > 0 && rem < timeout {
			timeout = rem
		} else if fullRem := time.Until(deadline); fullRem > 0 && fullRem < timeout {
			timeout = fullRem
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, "go", "test", "-tags", "cosign", "-run", "^TestCosignVerifier_", ".")
	cmd.WaitDelay = waitDelay
	cmd.Env = append(slices.Clone(os.Environ()), "GOWORK=off", "CGO_ENABLED=0")

	out, runErr := cmd.CombinedOutput()
	require.NoError(t, runErr, "go test -tags cosign . failed: %s", string(out))
}
