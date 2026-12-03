// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hashicorp/go-plugin"
	sdkauth "github.com/oakwood-commons/scafctl-plugin-sdk/auth"
	sdkplugin "github.com/oakwood-commons/scafctl-plugin-sdk/plugin"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// AuthHandlerPluginName is the name used to identify the auth handler plugin.
const AuthHandlerPluginName = sdkplugin.AuthHandlerPluginName

// AuthHandlerGRPCPlugin implements plugin.GRPCPlugin from hashicorp/go-plugin
// for auth handler plugins.
type AuthHandlerGRPCPlugin struct {
	plugin.Plugin
	Impl AuthHandlerPlugin
	// HostDeps holds host-side dependencies for the HostService callback server.
	// Set by the host before starting the plugin. Nil on the plugin side.
	HostDeps *HostServiceDeps

	// peer names the plugin process the host-side client talks to, so the
	// diagnostics it produces can identify the plugin. Set by the host; zero on
	// the plugin side.
	peer pluginPeer
}

// GRPCServer registers the auth handler gRPC server.
//
//nolint:revive // broker is required by go-plugin interface
func (p *AuthHandlerGRPCPlugin) GRPCServer(broker *plugin.GRPCBroker, s *grpc.Server) error {
	proto.RegisterAuthHandlerServiceServer(s, &AuthHandlerGRPCServer{Impl: p.Impl, broker: broker})
	return nil
}

// GRPCClient returns the auth handler gRPC client.
// If HostDeps is non-nil, a HostService gRPC server is started via the broker.
func (p *AuthHandlerGRPCPlugin) GRPCClient(ctx context.Context, broker *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	var hostServiceID uint32
	if p.HostDeps != nil {
		hostServiceID = broker.NextId()
		deps := p.HostDeps
		lgr := logger.FromContext(ctx)
		// AcceptAndServe blocks until the broker connection is closed, which
		// happens automatically when the plugin client is killed (Kill()).
		// The goroutine therefore does not leak.
		go func() {
			broker.AcceptAndServe(hostServiceID, func(opts []grpc.ServerOption) *grpc.Server {
				s := grpc.NewServer(opts...)
				proto.RegisterHostServiceServer(s, &HostServiceServer{Deps: *deps})
				return s
			})
			lgr.V(1).Info("auth handler HostService broker stopped", "serviceID", hostServiceID)
		}()
	}
	return &AuthHandlerGRPCClient{
		client:             proto.NewAuthHandlerServiceClient(c),
		broker:             broker,
		hostServiceID:      hostServiceID,
		supportsPromptAuth: p.HostDeps != nil && p.HostDeps.PromptBroker != nil,
		peer:               p.peer,
	}, nil
}

// ---- gRPC Server (runs inside the plugin process) ----

// AuthHandlerGRPCServer implements the gRPC server for auth handler plugins.
type AuthHandlerGRPCServer struct {
	proto.UnimplementedAuthHandlerServiceServer
	Impl   AuthHandlerPlugin
	broker *plugin.GRPCBroker
}

// GetAuthHandlers implements the GetAuthHandlers RPC.
//
//nolint:revive // req is required by gRPC interface even if unused
func (s *AuthHandlerGRPCServer) GetAuthHandlers(ctx context.Context, _ *proto.GetAuthHandlersRequest) (*proto.GetAuthHandlersResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	handlers, err := s.Impl.GetAuthHandlers(ctx)
	if err != nil {
		return nil, err
	}

	resp := &proto.GetAuthHandlersResponse{
		Handlers: make([]*proto.AuthHandlerInfo, len(handlers)),
	}
	for i, h := range handlers {
		flows := make([]string, len(h.Flows))
		for j, f := range h.Flows {
			flows[j] = string(f)
		}
		caps := make([]string, len(h.Capabilities))
		for j, c := range h.Capabilities {
			caps[j] = string(c)
		}
		resp.Handlers[i] = &proto.AuthHandlerInfo{
			Name:         h.Name,
			DisplayName:  h.DisplayName,
			Flows:        flows,
			Capabilities: caps,
		}
	}
	return resp, nil
}

// withNormalizedProfile normalizes and validates the profile from the request,
// then injects it into the context. This provides defense-in-depth validation
// at the gRPC boundary even though the host should already validate.
func withNormalizedProfile(ctx context.Context, profile string) (context.Context, error) {
	normalized := auth.NormalizeProfileName(profile)
	if normalized != "" {
		if err := auth.ValidateProfileName(normalized); err != nil {
			return ctx, err
		}
	}
	ctx = auth.WithProfile(ctx, normalized)
	ctx = sdkauth.WithProfile(ctx, normalized)
	return ctx, nil
}

// decodeRequestSettings unmarshals per-RPC JSON handler settings from a proto
// request's bytes field into an isolated map. Nil/empty/"null" returns (nil, nil).
func decodeRequestSettings(raw []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, fmt.Errorf("failed to decode request settings: %w", err)
	}
	if parsed == nil {
		return nil, nil
	}
	return cloneSettingsMap(parsed), nil
}

// encodeRequestSettings marshals per-RPC handler settings into JSON bytes for
// proto transport. Settings on the request struct take precedence over
// RequestSettingsFromContext(ctx). A non-nil empty map encodes to "{}" so
// stateless plugins distinguish an explicit empty default profile from "unset".
func encodeRequestSettings(ctx context.Context, reqSettings map[string]json.RawMessage) ([]byte, error) {
	settings := reqSettings
	if settings == nil {
		var ok bool
		settings, ok = RequestSettingsFromContext(ctx)
		if !ok {
			return nil, nil
		}
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encoding request settings: %w", err)
	}
	return raw, nil
}

func cloneSettingsMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	if in == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = json.RawMessage(bytes.Clone(v))
	}
	return out
}

// Login implements the Login RPC with server-side streaming.
func (s *AuthHandlerGRPCServer) Login(req *proto.LoginRequest, stream grpc.ServerStreamingServer[proto.LoginStreamMessage]) error {
	ctx := extractIncomingLineageToContext(stream.Context())
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		return stream.Send(&proto.LoginStreamMessage{
			Payload: &proto.LoginStreamMessage_Error{
				Error: fmt.Sprintf("invalid profile: %v", err),
			},
		})
	}
	if err := config.ValidateBrowser(req.Browser); err != nil {
		return stream.Send(&proto.LoginStreamMessage{
			Payload: &proto.LoginStreamMessage_Error{
				Error: fmt.Sprintf("invalid browser: %v", err),
			},
		})
	}
	settings, err := decodeRequestSettings(req.Settings)
	if err != nil {
		return stream.Send(&proto.LoginStreamMessage{
			Payload: &proto.LoginStreamMessage_Error{
				Error: err.Error(),
			},
		})
	}
	ctx = WithRequestSettings(ctx, settings)

	// Build the device code callback that sends prompts over the stream.
	deviceCodeCb := func(prompt DeviceCodePrompt) {
		_ = stream.Send(&proto.LoginStreamMessage{
			Payload: &proto.LoginStreamMessage_DeviceCodePrompt{
				DeviceCodePrompt: &proto.DeviceCodePrompt{
					UserCode:        prompt.UserCode,
					VerificationUri: prompt.VerificationURI,
					Message:         prompt.Message,
				},
			},
		})
	}

	loginReq := LoginRequest{
		TenantID: req.TenantId,
		Hostname: req.Hostname,
		Scopes:   req.Scopes,
		Flow:     auth.Flow(req.Flow),
		Timeout:  time.Duration(req.TimeoutSeconds) * time.Second,
		// int32 -> int is a widening conversion and always safe.
		CallbackPort: int(req.CallbackPort),
		Browser:      config.NormalizeBrowser(req.Browser),
		Settings:     cloneSettingsMap(settings),
	}

	result, err := s.Impl.Login(ctx, req.HandlerName, loginReq, deviceCodeCb)
	if err != nil {
		return stream.Send(&proto.LoginStreamMessage{
			Payload: &proto.LoginStreamMessage_Error{
				Error: err.Error(),
			},
		})
	}

	// Send the final result.
	return stream.Send(&proto.LoginStreamMessage{
		Payload: &proto.LoginStreamMessage_Result{
			Result: &proto.LoginResult{
				Claims:        claimsToProto(result.Claims),
				ExpiresAtUnix: result.ExpiresAt.Unix(),
			},
		},
	})
}

// Logout implements the Logout RPC.
func (s *AuthHandlerGRPCServer) Logout(ctx context.Context, req *proto.LogoutRequest) (*proto.LogoutResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid profile: %v", err)
	}
	if err := s.Impl.Logout(ctx, req.HandlerName, LogoutRequest{Hostname: req.Hostname}); err != nil {
		return nil, err
	}
	return &proto.LogoutResponse{}, nil
}

// GetStatus implements the GetStatus RPC.
func (s *AuthHandlerGRPCServer) GetStatus(ctx context.Context, req *proto.GetStatusRequest) (*proto.GetStatusResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid profile: %v", err)
	}
	settings, err := decodeRequestSettings(req.Settings)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}
	ctx = WithRequestSettings(ctx, settings)
	st, err := s.Impl.GetStatus(ctx, req.HandlerName, StatusRequest{
		Hostname: req.Hostname,
		Settings: cloneSettingsMap(settings),
	})
	if err != nil {
		return nil, err
	}
	return statusToProto(st), nil
}

// GetToken implements the GetToken RPC.
func (s *AuthHandlerGRPCServer) GetToken(ctx context.Context, req *proto.GetTokenRequest) (*proto.GetTokenResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid profile: %v", err)
	}
	settings, err := decodeRequestSettings(req.Settings)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}
	ctx = WithRequestSettings(ctx, settings)
	tokenReq := TokenRequest{
		Scope:         req.Scope,
		MinValidFor:   time.Duration(req.MinValidForSeconds) * time.Second,
		ForceRefresh:  req.ForceRefresh,
		ServerContext: sdkauth.ServerContext(req.ServerContext),
		Caller:        sdkauth.CallerType(req.Caller),
		Assertion:     req.Assertion,
		Hostname:      req.Hostname,
		Settings:      cloneSettingsMap(settings),
	}
	token, err := s.Impl.GetToken(ctx, req.HandlerName, tokenReq)
	if err != nil {
		return nil, err
	}
	return tokenResponseToProto(token), nil
}

// ListCachedTokens implements the ListCachedTokens RPC.
func (s *AuthHandlerGRPCServer) ListCachedTokens(ctx context.Context, req *proto.ListCachedTokensRequest) (*proto.ListCachedTokensResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid profile: %v", err)
	}
	tokens, err := s.Impl.ListCachedTokens(ctx, req.HandlerName)
	if err != nil {
		return nil, err
	}
	resp := &proto.ListCachedTokensResponse{
		Tokens: make([]*proto.CachedTokenInfo, len(tokens)),
	}
	for i, t := range tokens {
		resp.Tokens[i] = cachedTokenInfoToProto(t)
	}
	return resp, nil
}

// PurgeExpiredTokens implements the PurgeExpiredTokens RPC.
func (s *AuthHandlerGRPCServer) PurgeExpiredTokens(ctx context.Context, req *proto.PurgeExpiredTokensRequest) (*proto.PurgeExpiredTokensResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid profile: %v", err)
	}
	count, err := s.Impl.PurgeExpiredTokens(ctx, req.HandlerName)
	if err != nil {
		return nil, err
	}
	return &proto.PurgeExpiredTokensResponse{
		//nolint:gosec // count is small, overflow is acceptable
		PurgedCount: int32(count),
	}, nil
}

// DetectAvailableFlows implements the DetectAvailableFlows RPC.
func (s *AuthHandlerGRPCServer) DetectAvailableFlows(ctx context.Context, req *proto.DetectAvailableFlowsRequest) (*proto.DetectAvailableFlowsResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		//nolint:nilerr // Error is communicated via response, not gRPC error
		return &proto.DetectAvailableFlowsResponse{Error: fmt.Sprintf("invalid profile: %v", err)}, nil
	}
	settings, err := decodeRequestSettings(req.Settings)
	if err != nil {
		//nolint:nilerr // Error is communicated via response, not gRPC error
		return &proto.DetectAvailableFlowsResponse{Error: err.Error()}, nil
	}
	ctx = WithRequestSettings(ctx, settings)

	flows, err := s.Impl.DetectAvailableFlows(ctx, req.HandlerName)
	if err != nil {
		//nolint:nilerr // Error is communicated via response, not gRPC error
		return &proto.DetectAvailableFlowsResponse{Error: err.Error()}, nil
	}

	protoFlows := make([]*proto.FlowAvailability, len(flows))
	for i, f := range flows {
		protoFlows[i] = &proto.FlowAvailability{
			Flow:      string(f.Flow),
			Available: f.Available,
			Reason:    f.Reason,
		}
	}
	return &proto.DetectAvailableFlowsResponse{Flows: protoFlows}, nil
}

// ConfigureAuthHandler implements the ConfigureAuthHandler RPC.
func (s *AuthHandlerGRPCServer) ConfigureAuthHandler(ctx context.Context, req *proto.ConfigureAuthHandlerRequest) (*proto.ConfigureAuthHandlerResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		//nolint:nilerr // Error is communicated via response, not gRPC error
		return &proto.ConfigureAuthHandlerResponse{Error: fmt.Sprintf("invalid profile: %v", err)}, nil
	}

	settings := make(map[string]json.RawMessage, len(req.Settings))
	for k, v := range req.Settings {
		settings[k] = json.RawMessage(v)
	}

	cfg := ProviderConfig{
		Quiet:             req.Quiet,
		NoColor:           req.NoColor,
		BinaryName:        req.BinaryName,
		Profile:           auth.ProfileFromContext(ctx),
		Settings:          settings,
		AuthCallbackPages: authCallbackPagesFromProto(req.AuthCallbackPages),
	}
	if req.HostServiceId != 0 && s.broker != nil {
		cfg.HostServiceID = req.HostServiceId
	}

	if err := s.Impl.ConfigureAuthHandler(ctx, req.HandlerName, cfg); err != nil {
		//nolint:nilerr // Error is communicated via response, not gRPC error
		return &proto.ConfigureAuthHandlerResponse{Error: err.Error()}, nil
	}
	return &proto.ConfigureAuthHandlerResponse{
		ProtocolVersion: PluginProtocolVersion,
	}, nil
}

// StopAuthHandler implements the StopAuthHandler RPC.
func (s *AuthHandlerGRPCServer) StopAuthHandler(ctx context.Context, req *proto.StopAuthHandlerRequest) (*proto.StopAuthHandlerResponse, error) {
	if err := s.Impl.StopAuthHandler(ctx, req.HandlerName); err != nil {
		//nolint:nilerr // Error is communicated via response, not gRPC error
		return &proto.StopAuthHandlerResponse{Error: err.Error()}, nil
	}
	return &proto.StopAuthHandlerResponse{}, nil
}

// GetGroups implements the GetGroups RPC.
func (s *AuthHandlerGRPCServer) GetGroups(ctx context.Context, req *proto.GetGroupsRequest) (*proto.GetGroupsResponse, error) {
	ctx = extractIncomingLineageToContext(ctx)
	gp, ok := s.Impl.(AuthGroupsProvider)
	if !ok {
		return nil, status.Error(codes.Unimplemented, "auth handler plugin does not implement AuthGroupsProvider")
	}
	ctx, err := withNormalizedProfile(ctx, req.Profile)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid profile: %v", err)
	}
	settings, err := decodeRequestSettings(req.Settings)
	if err != nil {
		//nolint:nilerr // Error is communicated via response, not gRPC error
		return &proto.GetGroupsResponse{Error: err.Error()}, nil
	}
	ctx = WithRequestSettings(ctx, settings)
	groups, err := gp.GetGroups(ctx, req.HandlerName)
	if err != nil {
		//nolint:nilerr // Error is communicated via response, not gRPC error
		return &proto.GetGroupsResponse{Error: err.Error()}, nil
	}
	return &proto.GetGroupsResponse{Groups: groups}, nil
}

func profileFromContext(ctx context.Context) string {
	if p := auth.ProfileFromContext(ctx); p != "" || auth.IsProfileResolved(ctx) {
		return p
	}
	return sdkauth.ProfileFromContext(ctx)
}

func validatedProfileFromContext(ctx context.Context) (string, error) {
	profile := auth.NormalizeProfileName(profileFromContext(ctx))
	if profile != "" {
		if err := auth.ValidateProfileName(profile); err != nil {
			return "", fmt.Errorf("invalid profile: %w", err)
		}
	}
	return profile, nil
}

// ---- gRPC Client (runs in the scafctl host process) ----

var _ AuthGroupsProvider = (*AuthHandlerGRPCClient)(nil)

// AuthHandlerGRPCClient implements AuthHandlerPlugin by calling the gRPC service.
type AuthHandlerGRPCClient struct {
	client        proto.AuthHandlerServiceClient
	broker        *plugin.GRPCBroker
	hostServiceID uint32
	// supportsPromptAuth reports whether this client's HostService broker
	// serves PromptAuthResponse (host deps with a prompt broker). It drives
	// the HostCapabilities advertisement at configure time.
	supportsPromptAuth bool
	peer               pluginPeer
}

// NewAuthHandlerGRPCClient constructs an AuthHandlerGRPCClient over an existing
// gRPC service client (for in-memory transport and embedder test harnesses).
func NewAuthHandlerGRPCClient(client proto.AuthHandlerServiceClient) *AuthHandlerGRPCClient {
	return &AuthHandlerGRPCClient{client: client}
}

// GetAuthHandlers implements AuthHandlerPlugin.GetAuthHandlers.
func (c *AuthHandlerGRPCClient) GetAuthHandlers(ctx context.Context) ([]AuthHandlerInfo, error) {
	ctx = appendOutgoingLineageMetadata(ctx)
	resp, err := c.client.GetAuthHandlers(ctx, &proto.GetAuthHandlersRequest{})
	if err != nil {
		return nil, err
	}

	handlers := make([]AuthHandlerInfo, len(resp.Handlers))
	for i, h := range resp.Handlers {
		flows := make([]auth.Flow, len(h.Flows))
		for j, f := range h.Flows {
			flows[j] = auth.Flow(f)
		}
		caps := make([]auth.Capability, len(h.Capabilities))
		for j, cp := range h.Capabilities {
			caps[j] = auth.Capability(cp)
		}
		handlers[i] = AuthHandlerInfo{
			Name:         h.Name,
			DisplayName:  h.DisplayName,
			Flows:        flows,
			Capabilities: caps,
		}
	}
	return handlers, nil
}

// callbackPortToProto converts a host-side callback port to its wire (int32)
// form. Out-of-range values (negative, privileged, above the max TCP port, or
// beyond int32) are normalized to 0 (unset) so the narrowing conversion can
// never truncate an untrusted value into a spurious port. The bounds are the
// shared auth.MinCallbackPort/auth.MaxCallbackPort so this wire clamp cannot
// drift from the CLI's --callback-port validation.
func callbackPortToProto(port int) int32 {
	if port < auth.MinCallbackPort || port > auth.MaxCallbackPort {
		return 0
	}
	return int32(port)
}

// Login implements AuthHandlerPlugin.Login with streaming device code support.
func (c *AuthHandlerGRPCClient) Login(ctx context.Context, handlerName string, req LoginRequest, deviceCodeCb func(DeviceCodePrompt)) (*LoginResponse, error) {
	ctx = appendOutgoingLineageMetadata(ctx)
	settingsBytes, err := encodeRequestSettings(ctx, req.Settings)
	if err != nil {
		return nil, err
	}
	stream, err := c.client.Login(ctx, &proto.LoginRequest{
		HandlerName:    handlerName,
		TenantId:       req.TenantID,
		Hostname:       req.Hostname,
		Scopes:         req.Scopes,
		Flow:           string(req.Flow),
		TimeoutSeconds: int64(req.Timeout / time.Second),
		Profile:        profileFromContext(ctx),
		CallbackPort:   callbackPortToProto(req.CallbackPort),
		Browser:        req.Browser,
		Settings:       settingsBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("login RPC failed: %w", err)
	}

	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("login stream ended without result")
		}
		if err != nil {
			return nil, fmt.Errorf("login stream error: %w", err)
		}

		switch p := msg.Payload.(type) {
		case *proto.LoginStreamMessage_DeviceCodePrompt:
			if deviceCodeCb != nil {
				deviceCodeCb(DeviceCodePrompt{
					UserCode:        p.DeviceCodePrompt.UserCode,
					VerificationURI: p.DeviceCodePrompt.VerificationUri,
					Message:         p.DeviceCodePrompt.Message,
				})
			}
		case *proto.LoginStreamMessage_Result:
			return &LoginResponse{
				Claims:    protoToClaims(p.Result.Claims),
				ExpiresAt: time.Unix(p.Result.ExpiresAtUnix, 0),
			}, nil
		case *proto.LoginStreamMessage_Error:
			return nil, fmt.Errorf("plugin login error: %s", p.Error)
		}
	}
}

// Logout implements AuthHandlerPlugin.Logout.
func (c *AuthHandlerGRPCClient) Logout(ctx context.Context, handlerName string, req LogoutRequest) error {
	ctx = appendOutgoingLineageMetadata(ctx)
	_, err := c.client.Logout(ctx, &proto.LogoutRequest{HandlerName: handlerName, Hostname: req.Hostname, Profile: profileFromContext(ctx)})
	return err
}

// GetStatus implements AuthHandlerPlugin.GetStatus.
func (c *AuthHandlerGRPCClient) GetStatus(ctx context.Context, handlerName string, req StatusRequest) (*auth.Status, error) {
	ctx = appendOutgoingLineageMetadata(ctx)
	settingsBytes, err := encodeRequestSettings(ctx, req.Settings)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.GetStatus(ctx, &proto.GetStatusRequest{
		HandlerName: handlerName,
		Hostname:    req.Hostname,
		Profile:     profileFromContext(ctx),
		Settings:    settingsBytes,
	})
	if err != nil {
		return nil, err
	}
	return protoToStatus(resp), nil
}

// GetToken implements AuthHandlerPlugin.GetToken.
func (c *AuthHandlerGRPCClient) GetToken(ctx context.Context, handlerName string, req TokenRequest) (*TokenResponse, error) {
	ctx = appendOutgoingLineageMetadata(ctx)
	profile, err := validatedProfileFromContext(ctx)
	if err != nil {
		return nil, err
	}
	settingsBytes, err := encodeRequestSettings(ctx, req.Settings)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.GetToken(ctx, &proto.GetTokenRequest{
		HandlerName:        handlerName,
		Scope:              req.Scope,
		MinValidForSeconds: int64(req.MinValidFor / time.Second),
		ForceRefresh:       req.ForceRefresh,
		Profile:            profile,
		Hostname:           req.Hostname,
		ServerContext:      string(req.ServerContext),
		Caller:             string(req.Caller),
		Assertion:          req.Assertion,
		Settings:           settingsBytes,
	})
	if err != nil {
		return nil, err
	}
	return protoToTokenResponse(resp), nil
}

// ListCachedTokens implements AuthHandlerPlugin.ListCachedTokens.
func (c *AuthHandlerGRPCClient) ListCachedTokens(ctx context.Context, handlerName string) ([]*auth.CachedTokenInfo, error) {
	ctx = appendOutgoingLineageMetadata(ctx)
	resp, err := c.client.ListCachedTokens(ctx, &proto.ListCachedTokensRequest{HandlerName: handlerName, Profile: profileFromContext(ctx)})
	if err != nil {
		return nil, err
	}
	tokens := make([]*auth.CachedTokenInfo, len(resp.Tokens))
	for i, t := range resp.Tokens {
		tokens[i] = protoToCachedTokenInfo(t)
	}
	return tokens, nil
}

// PurgeExpiredTokens implements AuthHandlerPlugin.PurgeExpiredTokens.
func (c *AuthHandlerGRPCClient) PurgeExpiredTokens(ctx context.Context, handlerName string) (int, error) {
	ctx = appendOutgoingLineageMetadata(ctx)
	resp, err := c.client.PurgeExpiredTokens(ctx, &proto.PurgeExpiredTokensRequest{HandlerName: handlerName, Profile: profileFromContext(ctx)})
	if err != nil {
		return 0, err
	}
	return int(resp.PurgedCount), nil
}

// ConfigureAuthHandler implements AuthHandlerPlugin.ConfigureAuthHandler.
func (c *AuthHandlerGRPCClient) ConfigureAuthHandler(ctx context.Context, handlerName string, cfg ProviderConfig) error {
	ctx = appendOutgoingLineageMetadata(ctx)
	protoSettings := make(map[string][]byte, len(cfg.Settings))
	for k, v := range cfg.Settings {
		protoSettings[k] = []byte(v)
	}

	req := &proto.ConfigureAuthHandlerRequest{
		HandlerName:       handlerName,
		Quiet:             cfg.Quiet,
		NoColor:           cfg.NoColor,
		BinaryName:        cfg.BinaryName,
		Profile:           cfg.Profile,
		HostServiceId:     c.hostServiceID,
		Settings:          protoSettings,
		ProtocolVersion:   AuthHandlerPluginProtocolVersion,
		AuthCallbackPages: authCallbackPagesToProto(cfg.AuthCallbackPages),
	}
	// Advertise the paste-back host capability so plugin handlers can rank
	// interactive (authorization code + PKCE) flows for sessions where the
	// browser redirect may not reach this machine (remote workspaces).
	req.HostCapabilities = c.hostCapabilities()

	resp, err := c.client.ConfigureAuthHandler(ctx, req)
	if err != nil {
		// A plugin that predates ConfigureAuthHandler also predates protocol
		// versioning: it reports no version, which is accepted with a warning.
		if s, ok := status.FromError(err); ok && s.Code() == codes.Unimplemented {
			return c.peer.verifyProtocol(ctx, solution.PluginKindAuthHandler, 0)
		}
		return err
	}
	// A failed configure with no version says nothing about the plugin's
	// version, so only an error-free reply, or one that does name a version,
	// is held to the version contract.
	if resp.GetError() == "" || resp.GetProtocolVersion() != 0 {
		if vErr := c.peer.verifyProtocol(ctx, solution.PluginKindAuthHandler, resp.GetProtocolVersion()); vErr != nil {
			return vErr
		}
	}
	if resp != nil && resp.Error != "" {
		return fmt.Errorf("configure auth handler failed: %s", resp.Error)
	}
	return nil
}

// hostCapabilities returns the host-side capability advertisement for
// configure-time flow ranking, mirroring what this client's HostService
// broker actually serves.
func (c *AuthHandlerGRPCClient) hostCapabilities() *proto.HostCapabilities {
	return &proto.HostCapabilities{PromptAuthResponse: c.supportsPromptAuth}
}

func authCallbackPagesToProto(p *AuthCallbackPages) *proto.AuthCallbackPages {
	if p == nil || (len(p.SuccessHTML) == 0 && len(p.FailureHTML) == 0) {
		return nil
	}
	var out proto.AuthCallbackPages
	if len(p.SuccessHTML) > 0 && len(p.SuccessHTML) <= MaxAuthCallbackPageBytes {
		out.SuccessHtml = append([]byte(nil), p.SuccessHTML...)
	}
	if len(p.FailureHTML) > 0 && len(p.FailureHTML) <= MaxAuthCallbackPageBytes {
		out.FailureHtml = append([]byte(nil), p.FailureHTML...)
	}
	if len(out.SuccessHtml) == 0 && len(out.FailureHtml) == 0 {
		return nil
	}
	return &out
}

func authCallbackPagesFromProto(p *proto.AuthCallbackPages) *AuthCallbackPages {
	if p == nil {
		return nil
	}
	var out AuthCallbackPages
	if len(p.SuccessHtml) > 0 && len(p.SuccessHtml) <= MaxAuthCallbackPageBytes {
		out.SuccessHTML = append([]byte(nil), p.SuccessHtml...)
	}
	if len(p.FailureHtml) > 0 && len(p.FailureHtml) <= MaxAuthCallbackPageBytes {
		out.FailureHTML = append([]byte(nil), p.FailureHtml...)
	}
	if len(out.SuccessHTML) == 0 && len(out.FailureHTML) == 0 {
		return nil
	}
	return &out
}

// DetectAvailableFlows implements AuthHandlerPlugin.DetectAvailableFlows.
func (c *AuthHandlerGRPCClient) DetectAvailableFlows(ctx context.Context, handlerName string) ([]FlowAvailability, error) {
	ctx = appendOutgoingLineageMetadata(ctx)
	settingsBytes, err := encodeRequestSettings(ctx, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.DetectAvailableFlows(ctx, &proto.DetectAvailableFlowsRequest{
		HandlerName: handlerName,
		Profile:     auth.ProfileFromContext(ctx),
		Settings:    settingsBytes,
	})
	if err != nil {
		// Older plugins (SDK <0.5.0) may not implement DetectAvailableFlows.
		// Degrade gracefully: return empty list so the host falls back to
		// default flow selection.
		if s, ok := status.FromError(err); ok && s.Code() == codes.Unimplemented {
			return []FlowAvailability{}, nil
		}
		return nil, fmt.Errorf("detect available flows RPC failed: %w", err)
	}
	if resp == nil {
		return []FlowAvailability{}, nil
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("detect available flows: %s", resp.Error)
	}

	flows := make([]FlowAvailability, len(resp.Flows))
	for i, f := range resp.Flows {
		flows[i] = FlowAvailability{
			Flow:      auth.Flow(f.Flow),
			Available: f.Available,
			Reason:    f.Reason,
		}
	}
	return flows, nil
}

// StopAuthHandler implements AuthHandlerPlugin.StopAuthHandler.
func (c *AuthHandlerGRPCClient) StopAuthHandler(ctx context.Context, handlerName string) error {
	resp, err := c.client.StopAuthHandler(ctx, &proto.StopAuthHandlerRequest{
		HandlerName: handlerName,
	})
	if err != nil {
		// Older plugins may not implement StopAuthHandler.
		if s, ok := status.FromError(err); ok && s.Code() == codes.Unimplemented {
			return nil
		}
		return err
	}
	if resp.Error != "" {
		return fmt.Errorf("stop auth handler failed: %s", resp.Error)
	}
	return nil
}

// hasServerModeSettings reports whether raw carries non-empty, non-null JSON
// settings (as opposed to a nil, empty, or "null" CLI-mode no-op).
func hasServerModeSettings(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// ActivateServerMode sends server-mode settings to the plugin. When settings
// is nil, empty, or "null" the plugin stays in CLI mode. When non-empty the
// bytes are passed as-is to the plugin's ActivateServerMode RPC which
// unmarshals and validates them; older plugins returning Unimplemented fail
// when server settings are supplied so callers never assume server mode succeeded.
func (c *AuthHandlerGRPCClient) ActivateServerMode(ctx context.Context, settings json.RawMessage) error {
	ctx = appendOutgoingLineageMetadata(ctx)
	resp, err := c.client.ActivateServerMode(ctx, &proto.ActivateServerModeRequest{
		Settings: settings,
	})
	if err != nil {
		if s, ok := status.FromError(err); ok && s.Code() == codes.Unimplemented {
			if !hasServerModeSettings(settings) {
				return nil
			}
			return fmt.Errorf("activate server mode failed: plugin does not support server mode")
		}
		return err
	}
	if resp.Error != "" {
		return fmt.Errorf("activate server mode failed: %s", resp.Error)
	}
	return nil
}

// GetGroups implements AuthGroupsProvider by invoking the GetGroups RPC with
// the resolved profile and optional per-call JSON settings bytes from ctx.
// Older plugins built before SDK v0.19.0 and handlers that do not implement
// AuthGroupsProvider return gRPC codes.Unimplemented, which maps cleanly to
// auth.ErrGroupsNotSupported.
func (c *AuthHandlerGRPCClient) GetGroups(ctx context.Context, handlerName string) ([]string, error) {
	ctx = appendOutgoingLineageMetadata(ctx)
	profile, err := validatedProfileFromContext(ctx)
	if err != nil {
		return nil, err
	}
	settingsBytes, err := encodeRequestSettings(ctx, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.GetGroups(ctx, &proto.GetGroupsRequest{
		HandlerName: handlerName,
		Profile:     profile,
		Settings:    settingsBytes,
	})
	if err != nil {
		if sdkplugin.IsUnimplemented(err) {
			return nil, auth.NewGroupsNotSupportedError(handlerName)
		}
		return nil, fmt.Errorf("get groups RPC failed: %w", err)
	}
	if resp.Error != "" {
		if isGroupsNotImplementedMessage(resp.Error) {
			return nil, auth.NewGroupsNotSupportedError(handlerName)
		}
		return nil, errors.New(resp.Error)
	}
	if resp.Groups == nil {
		return []string{}, nil
	}
	return resp.Groups, nil
}

func isGroupsNotImplementedMessage(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "authgroupsprovider") ||
		strings.Contains(lower, "groupsprovider not implemented")
}

// ---- Conversion helpers ----

func claimsToProto(c *auth.Claims) *proto.Claims {
	if c == nil {
		return nil
	}
	return &proto.Claims{
		Issuer:        c.Issuer,
		Subject:       c.Subject,
		TenantId:      c.TenantID,
		ObjectId:      c.ObjectID,
		ClientId:      c.ClientID,
		Email:         c.Email,
		Name:          c.Name,
		Username:      c.Username,
		IssuedAtUnix:  c.IssuedAt.Unix(),
		ExpiresAtUnix: c.ExpiresAt.Unix(),
	}
}

func protoToClaims(c *proto.Claims) *auth.Claims {
	if c == nil {
		return nil
	}
	return &auth.Claims{
		Issuer:    c.Issuer,
		Subject:   c.Subject,
		TenantID:  c.TenantId,
		ObjectID:  c.ObjectId,
		ClientID:  c.ClientId,
		Email:     c.Email,
		Name:      c.Name,
		Username:  c.Username,
		IssuedAt:  time.Unix(c.IssuedAtUnix, 0),
		ExpiresAt: time.Unix(c.ExpiresAtUnix, 0),
	}
}

func statusToProto(s *auth.Status) *proto.GetStatusResponse {
	if s == nil {
		return &proto.GetStatusResponse{}
	}
	return &proto.GetStatusResponse{
		Authenticated:   s.Authenticated,
		Reason:          s.Reason,
		Claims:          claimsToProto(s.Claims),
		ExpiresAtUnix:   s.ExpiresAt.Unix(),
		LastRefreshUnix: s.LastRefresh.Unix(),
		TenantId:        s.TenantID,
		IdentityType:    string(s.IdentityType),
		ClientId:        s.ClientID,
		TokenFile:       s.TokenFile,
		Scopes:          s.Scopes,
		Flow:            string(s.Flow),
		Hostname:        s.Hostname,
	}
}

func protoToStatus(resp *proto.GetStatusResponse) *auth.Status {
	if resp == nil {
		return &auth.Status{}
	}
	return &auth.Status{
		Authenticated: resp.Authenticated,
		Reason:        resp.Reason,
		Claims:        protoToClaims(resp.Claims),
		ExpiresAt:     time.Unix(resp.ExpiresAtUnix, 0),
		LastRefresh:   time.Unix(resp.LastRefreshUnix, 0),
		TenantID:      resp.TenantId,
		IdentityType:  auth.IdentityType(resp.IdentityType),
		ClientID:      resp.ClientId,
		TokenFile:     resp.TokenFile,
		Scopes:        resp.Scopes,
		Flow:          auth.Flow(resp.Flow),
		Hostname:      resp.Hostname,
	}
}

func tokenResponseToProto(t *TokenResponse) *proto.GetTokenResponse {
	if t == nil {
		return &proto.GetTokenResponse{}
	}
	return &proto.GetTokenResponse{
		AccessToken:   t.AccessToken,
		TokenType:     t.TokenType,
		ExpiresAtUnix: t.ExpiresAt.Unix(),
		Scope:         t.Scope,
		CachedAtUnix:  t.CachedAt.Unix(),
		Flow:          string(t.Flow),
		SessionId:     t.SessionID,
	}
}

func protoToTokenResponse(resp *proto.GetTokenResponse) *TokenResponse {
	if resp == nil {
		return &TokenResponse{}
	}
	return &TokenResponse{
		AccessToken: resp.AccessToken,
		TokenType:   resp.TokenType,
		ExpiresAt:   time.Unix(resp.ExpiresAtUnix, 0),
		Scope:       resp.Scope,
		CachedAt:    time.Unix(resp.CachedAtUnix, 0),
		Flow:        auth.Flow(resp.Flow),
		SessionID:   resp.SessionId,
	}
}

func cachedTokenInfoToProto(t *auth.CachedTokenInfo) *proto.CachedTokenInfo {
	if t == nil {
		return &proto.CachedTokenInfo{}
	}
	p := &proto.CachedTokenInfo{
		Handler:   t.Handler,
		TokenKind: t.TokenKind,
		Scope:     t.Scope,
		TokenType: t.TokenType,
		Flow:      string(t.Flow),
		IsExpired: t.IsExpired,
		SessionId: t.SessionID,
		Hostname:  t.Hostname,
	}
	if !t.ExpiresAt.IsZero() {
		p.ExpiresAtUnix = t.ExpiresAt.Unix()
	}
	if !t.CachedAt.IsZero() {
		p.CachedAtUnix = t.CachedAt.Unix()
	}
	return p
}

func protoToCachedTokenInfo(t *proto.CachedTokenInfo) *auth.CachedTokenInfo {
	if t == nil {
		return &auth.CachedTokenInfo{}
	}
	info := &auth.CachedTokenInfo{
		Handler:   t.Handler,
		TokenKind: t.TokenKind,
		Scope:     t.Scope,
		TokenType: t.TokenType,
		Flow:      auth.Flow(t.Flow),
		IsExpired: t.IsExpired,
		SessionID: t.SessionId,
		Hostname:  t.Hostname,
	}
	if t.ExpiresAtUnix != 0 {
		info.ExpiresAt = time.Unix(t.ExpiresAtUnix, 0)
	}
	if t.CachedAtUnix != 0 {
		info.CachedAt = time.Unix(t.CachedAtUnix, 0)
	}
	return info
}
