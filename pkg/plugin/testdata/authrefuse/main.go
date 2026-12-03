// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Command authrefuse is an auth-handler plugin used only by tests in
// pkg/plugin. It serves one handler, "refuse-auth", and reports in its
// ConfigureAuthHandler response the protocol version named by
// SCAFCTL_TEST_AUTHREFUSE_VERSION (1 when unset) instead of the SDK's own, so
// tests can load a plugin that is older or newer than the host. When
// SCAFCTL_TEST_AUTHREFUSE_PIDFILE names a file, the process appends its id to it
// at startup, so tests can check that the process is gone.
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/oakwood-commons/scafctl-plugin-sdk/auth"
	sdkplugin "github.com/oakwood-commons/scafctl-plugin-sdk/plugin"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"google.golang.org/grpc"
)

const (
	handlerName    = "refuse-auth"
	envVersion     = "SCAFCTL_TEST_AUTHREFUSE_VERSION"
	envPIDFile     = "SCAFCTL_TEST_AUTHREFUSE_PIDFILE"
	defaultVersion = 1
)

type refuseAuthHandler struct{}

func (h *refuseAuthHandler) GetAuthHandlers(_ context.Context) ([]sdkplugin.AuthHandlerInfo, error) {
	return []sdkplugin.AuthHandlerInfo{{Name: handlerName, DisplayName: "Refuse Auth Handler"}}, nil
}

func (h *refuseAuthHandler) ConfigureAuthHandler(_ context.Context, _ string, _ sdkplugin.ProviderConfig) error {
	return nil
}

func (h *refuseAuthHandler) Login(_ context.Context, _ string, _ sdkplugin.LoginRequest, _ func(sdkplugin.DeviceCodePrompt)) (*sdkplugin.LoginResponse, error) {
	return &sdkplugin.LoginResponse{}, nil
}

func (h *refuseAuthHandler) Logout(_ context.Context, _ string, _ sdkplugin.LogoutRequest) error {
	return nil
}

func (h *refuseAuthHandler) GetStatus(_ context.Context, _ string, _ sdkplugin.StatusRequest) (*auth.Status, error) {
	return &auth.Status{}, nil
}

func (h *refuseAuthHandler) GetToken(_ context.Context, _ string, _ sdkplugin.TokenRequest) (*sdkplugin.TokenResponse, error) {
	return &sdkplugin.TokenResponse{}, nil
}

func (h *refuseAuthHandler) ListCachedTokens(_ context.Context, _ string) ([]*auth.CachedTokenInfo, error) {
	return nil, nil
}

func (h *refuseAuthHandler) PurgeExpiredTokens(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func (h *refuseAuthHandler) DetectAvailableFlows(_ context.Context, _ string) ([]sdkplugin.FlowAvailability, error) {
	return nil, nil
}

func (h *refuseAuthHandler) StopAuthHandler(_ context.Context, _ string) error { return nil }

// reportedVersion is the protocol version the plugin puts in its
// ConfigureAuthHandler response.
func reportedVersion() int32 {
	if v := os.Getenv(envVersion); v != "" {
		if n, err := strconv.ParseInt(v, 10, 32); err == nil {
			return int32(n)
		}
	}
	return defaultVersion
}

// reportVersion overrides the protocol version in ConfigureAuthHandler
// responses, which the SDK server fills with its own constant.
func reportVersion(version int32) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if configured, ok := resp.(*proto.ConfigureAuthHandlerResponse); ok && err == nil {
			configured.ProtocolVersion = version
		}
		return resp, err
	}
}

func main() {
	if path := os.Getenv(envPIDFile); path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = fmt.Fprintln(f, os.Getpid())
			_ = f.Close()
		}
	}

	hc := sdkplugin.AuthHandlerHandshakeConfig()
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: goplugin.HandshakeConfig{
			ProtocolVersion:  hc.ProtocolVersion,
			MagicCookieKey:   hc.MagicCookieKey,
			MagicCookieValue: hc.MagicCookieValue,
		},
		Plugins: map[string]goplugin.Plugin{
			sdkplugin.AuthHandlerPluginName: &sdkplugin.AuthHandlerGRPCPlugin{Impl: &refuseAuthHandler{}},
		},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			return goplugin.DefaultGRPCServer(append(opts, grpc.UnaryInterceptor(reportVersion(reportedVersion()))))
		},
	})
}
