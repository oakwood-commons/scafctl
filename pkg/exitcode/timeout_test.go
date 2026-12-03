// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package exitcode

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestIsTimeout(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		want bool
	}{
		"nil":                          {err: nil, want: false},
		"plain error":                  {err: errors.New("boom"), want: false},
		"context deadline":             {err: context.DeadlineExceeded, want: true},
		"wrapped context deadline":     {err: fmt.Errorf("resolver x: %w", context.DeadlineExceeded), want: true},
		"gRPC deadline status":         {err: status.Error(codes.DeadlineExceeded, "slow"), want: true},
		"wrapped gRPC deadline status": {err: fmt.Errorf("call: %w", status.Error(codes.DeadlineExceeded, "slow")), want: true},
		"gRPC unavailable status":      {err: status.Error(codes.Unavailable, "gone"), want: false},
		"cancelled":                    {err: context.Canceled, want: false},
		"cancelled and deadline":       {err: errors.Join(context.Canceled, context.DeadlineExceeded), want: false},
		"gRPC cancelled status":        {err: status.Error(codes.Canceled, "stop"), want: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, IsTimeout(tt.err))
		})
	}
}

func TestGetCode_Timeouts(t *testing.T) {
	t.Parallel()

	deadline := fmt.Errorf("provider execution failed: %w", context.DeadlineExceeded)
	grpcDeadline := status.Error(codes.DeadlineExceeded, "the plugin did not answer")

	tests := map[string]struct {
		err  error
		want int
	}{
		"general failure by a deadline":         {err: WithCode(deadline, GeneralError), want: TimeoutError},
		"action failure by a deadline":          {err: WithCode(deadline, ActionFailed), want: TimeoutError},
		"action failure by a gRPC deadline":     {err: WithCode(fmt.Errorf("action execution failed: %w", grpcDeadline), ActionFailed), want: TimeoutError},
		"wrapped in another error":              {err: fmt.Errorf("outer: %w", WithCode(deadline, ActionFailed)), want: TimeoutError},
		"uncoded deadline":                      {err: deadline, want: TimeoutError},
		"uncoded gRPC deadline":                 {err: grpcDeadline, want: TimeoutError},
		"general failure that is not a timeout": {err: WithCode(errors.New("boom"), GeneralError), want: GeneralError},
		"action failure that is not a timeout":  {err: WithCode(errors.New("boom"), ActionFailed), want: ActionFailed},
		"plugin crash is not a timeout":         {err: WithCode(status.Error(codes.Unavailable, "gone"), ActionFailed), want: ActionFailed},
		"uncoded cancellation stays interrupt":  {err: context.Canceled, want: Interrupted},
		"cancelled general failure is kept":     {err: WithCode(errors.Join(context.Canceled, context.DeadlineExceeded), GeneralError), want: GeneralError},
		"validation failure keeps its code":     {err: WithCode(deadline, ValidationFailed), want: ValidationFailed},
		"catalog failure keeps its code":        {err: WithCode(deadline, CatalogError), want: CatalogError},
		"config failure keeps its code":         {err: WithCode(deadline, ConfigError), want: ConfigError},
		"partial success keeps its code":        {err: WithCode(deadline, PartialSuccess), want: PartialSuccess},
		"an explicit timeout code is kept":      {err: WithCode(errors.New("slow"), TimeoutError), want: TimeoutError},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, GetCode(tt.err))
		})
	}
}
