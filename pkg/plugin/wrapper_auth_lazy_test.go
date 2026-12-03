// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLazyAuthHandlerWrapper_Name(t *testing.T) {
	lazy := NewLazyAuthHandlerWrapper(LazyAuthHandlerConfig{
		Name:    "github",
		BinPath: "/fake/path",
	})

	assert.Equal(t, "github", lazy.Name())
	assert.False(t, lazy.IsInitialized())
}

func TestLazyAuthHandlerWrapper_DisplayName_BeforeInit(t *testing.T) {
	lazy := NewLazyAuthHandlerWrapper(LazyAuthHandlerConfig{
		Name:    "entra",
		BinPath: "/fake/path",
	})

	// Before initialization, display name falls back to handler name.
	assert.Equal(t, "entra", lazy.DisplayName())
}

func TestLazyAuthHandlerWrapper_SupportedFlows_InvalidBinary_ReturnsNil(t *testing.T) {
	lazy := NewLazyAuthHandlerWrapper(LazyAuthHandlerConfig{
		Name:    "gcp",
		BinPath: "/fake/path",
	})

	// Plugin binary doesn't exist — init fails, returns nil.
	assert.Nil(t, lazy.SupportedFlows())
}

func TestLazyAuthHandlerWrapper_Capabilities_InvalidBinary_ReturnsNil(t *testing.T) {
	lazy := NewLazyAuthHandlerWrapper(LazyAuthHandlerConfig{
		Name:    "gcp",
		BinPath: "/fake/path",
	})

	assert.Nil(t, lazy.Capabilities())
}

func TestLazyAuthHandlerWrapper_Client_BeforeInit(t *testing.T) {
	lazy := NewLazyAuthHandlerWrapper(LazyAuthHandlerConfig{
		Name:    "github",
		BinPath: "/fake/path",
	})

	assert.Nil(t, lazy.Client())
}

func TestLazyAuthHandlerWrapper_InitError_PropagatesOnLogin(t *testing.T) {
	initErr := errors.New("binary not found")
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, initErr
		},
	}

	_, err := lazy.Login(context.Background(), auth.LoginOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "binary not found")
	assert.True(t, lazy.IsInitialized() == false || lazy.wrapper.Load() == nil)
}

func TestLazyAuthHandlerWrapper_InitError_PropagatesOnStatus(t *testing.T) {
	initErr := errors.New("plugin crashed")
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, initErr
		},
	}

	_, err := lazy.Status(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plugin crashed")
}

func TestLazyAuthHandlerWrapper_InitError_PropagatesOnGetToken(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("timeout")
		},
	}

	_, err := lazy.GetToken(context.Background(), auth.TokenOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout")
}

func TestLazyAuthHandlerWrapper_InitError_PropagatesOnLogout(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("not available")
		},
	}

	err := lazy.Logout(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available")
}

func TestLazyAuthHandlerWrapper_InitError_PropagatesOnListCachedTokens(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("startup failed")
		},
	}

	_, err := lazy.ListCachedTokens(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "startup failed")
}

func TestLazyAuthHandlerWrapper_InitError_PropagatesOnPurge(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("gone")
		},
	}

	_, err := lazy.PurgeExpiredTokens(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gone")
}

func TestLazyAuthHandlerWrapper_InitError_PropagatesOnDetectFlows(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("no exec permission")
		},
	}

	_, err := lazy.DetectAvailableFlows(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no exec permission")
}

func TestLazyAuthHandlerWrapper_InitCalledOnce(t *testing.T) {
	mockSvc := &mockAuthHandlerServiceClient{
		getStatusResp: &proto.GetStatusResponse{Authenticated: true},
	}
	wrapper := NewAuthHandlerWrapper(
		&AuthHandlerClient{plugin: &AuthHandlerGRPCClient{client: mockSvc}},
		AuthHandlerInfo{Name: "counter", DisplayName: "Counter"},
	)

	callCount := 0
	lazy := &LazyAuthHandlerWrapper{
		name:        "counter",
		displayName: "counter",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			callCount++
			return wrapper, nil
		},
	}

	// Once initialization succeeds, subsequent calls reuse the wrapper.
	st, err := lazy.Status(context.Background())
	require.NoError(t, err)
	assert.True(t, st.Authenticated)
	_ = lazy.SupportedFlows()
	_ = lazy.Capabilities()

	assert.Equal(t, 1, callCount)
}

func TestLazyAuthHandlerWrapper_RetriesAfterTransientFailure(t *testing.T) {
	t.Parallel()

	mockSvc := &mockAuthHandlerServiceClient{
		getStatusResp: &proto.GetStatusResponse{Authenticated: true},
	}
	wrapper := NewAuthHandlerWrapper(
		&AuthHandlerClient{plugin: &AuthHandlerGRPCClient{client: mockSvc}},
		AuthHandlerInfo{
			Name:         "github",
			DisplayName:  "GitHub",
			Flows:        []auth.Flow{auth.FlowDeviceCode},
			Capabilities: []auth.Capability{auth.CapScopesOnLogin},
		},
	)

	var attempts int
	lazy := &LazyAuthHandlerWrapper{
		name:        "github",
		displayName: "github",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			attempts++
			if attempts == 1 {
				return nil, errors.New("transient startup failure")
			}
			return wrapper, nil
		},
	}

	// First attempt fails and does not permanently latch failure state.
	_, err := lazy.Status(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "transient startup failure")
	assert.False(t, lazy.IsInitialized())

	// Second attempt retries cleanly and latches the initialized wrapper.
	st, err := lazy.Status(context.Background())
	require.NoError(t, err)
	assert.True(t, st.Authenticated)
	assert.True(t, lazy.IsInitialized())
	assert.Equal(t, "GitHub", lazy.DisplayName())

	// Third call uses the latched wrapper without re-invoking initFn.
	st2, err := lazy.Status(context.Background())
	require.NoError(t, err)
	assert.True(t, st2.Authenticated)
	assert.Equal(t, 2, attempts)
}

func TestLazyAuthHandlerWrapper_ConcurrentWaitersShareFailedAttemptThenRetry(t *testing.T) {
	t.Parallel()

	mockSvc := &mockAuthHandlerServiceClient{
		getStatusResp: &proto.GetStatusResponse{Authenticated: true},
	}
	wrapper := NewAuthHandlerWrapper(
		&AuthHandlerClient{plugin: &AuthHandlerGRPCClient{client: mockSvc}},
		AuthHandlerInfo{Name: "github", DisplayName: "GitHub"},
	)

	entered := make(chan struct{})
	var enteredOnce sync.Once
	release := make(chan struct{})
	var allowSuccess atomic.Bool
	var attempts atomic.Int32
	lazy := &LazyAuthHandlerWrapper{
		name:        "github",
		displayName: "github",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			attempts.Add(1)
			if !allowSuccess.Load() {
				enteredOnce.Do(func() { close(entered) })
				<-release
				return nil, errors.New("binary mid-install")
			}
			return wrapper, nil
		},
	}

	const callers = 8
	errs := make([]error, callers)
	doneCh := make(chan int, callers)
	for i := range callers {
		go func(idx int) {
			_, errs[idx] = lazy.Status(context.Background())
			doneCh <- idx
		}(i)
	}

	<-entered
	// Allow sibling goroutines to queue on the in-flight attempt before releasing.
	time.Sleep(10 * time.Millisecond)
	close(release)
	for range callers {
		<-doneCh
	}
	for i, err := range errs {
		require.Error(t, err, "caller %d", i)
		assert.Contains(t, err.Error(), "binary mid-install")
	}
	firstWaveAttempts := attempts.Load()
	assert.GreaterOrEqual(t, firstWaveAttempts, int32(1))

	// Retry concurrently once the underlying failure clears.
	allowSuccess.Store(true)
	retryErrs := make([]error, callers)
	for i := range callers {
		go func(idx int) {
			_, retryErrs[idx] = lazy.Status(context.Background())
			doneCh <- idx
		}(i)
	}
	for range callers {
		<-doneCh
	}
	for i, err := range retryErrs {
		require.NoError(t, err, "retry caller %d", i)
	}
	assert.Equal(t, firstWaveAttempts+1, attempts.Load())
}

func TestLazyAuthHandlerWrapper_InjectAuth_PropagatesError(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("cannot start")
		},
	}

	err := lazy.InjectAuth(context.Background(), nil, auth.TokenOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot start")
}

func TestLazyAuthHandlerWrapper_Capabilities_TriggersInit(t *testing.T) {
	wrapper := NewAuthHandlerWrapper(nil, AuthHandlerInfo{
		Name:         "entra",
		DisplayName:  "Microsoft Entra ID",
		Capabilities: []auth.Capability{auth.CapScopesOnLogin, auth.CapScopesOnTokenRequest},
	})

	initCalled := false
	lazy := &LazyAuthHandlerWrapper{
		name:        "entra",
		displayName: "entra",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			initCalled = true
			return wrapper, nil
		},
	}

	caps := lazy.Capabilities()
	assert.True(t, initCalled, "Capabilities() should trigger plugin initialization")
	assert.Contains(t, caps, auth.CapScopesOnTokenRequest)
	assert.Contains(t, caps, auth.CapScopesOnLogin)
	assert.True(t, lazy.IsInitialized())
}

func TestLazyAuthHandlerWrapper_Capabilities_InitError_ReturnsNil(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("plugin binary missing")
		},
	}

	caps := lazy.Capabilities()
	assert.Nil(t, caps)
}

func TestLazyAuthHandlerWrapper_SupportedFlows_TriggersInit(t *testing.T) {
	wrapper := NewAuthHandlerWrapper(nil, AuthHandlerInfo{
		Name:        "entra",
		DisplayName: "Microsoft Entra ID",
		Flows:       []auth.Flow{auth.FlowDeviceCode, auth.FlowInteractive},
	})

	initCalled := false
	lazy := &LazyAuthHandlerWrapper{
		name:        "entra",
		displayName: "entra",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			initCalled = true
			return wrapper, nil
		},
	}

	flows := lazy.SupportedFlows()
	assert.True(t, initCalled, "SupportedFlows() should trigger plugin initialization")
	assert.Contains(t, flows, auth.FlowDeviceCode)
	assert.Contains(t, flows, auth.FlowInteractive)
	assert.True(t, lazy.IsInitialized())
}

func TestLazyAuthHandlerWrapper_SupportedFlows_InitError_ReturnsNil(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "broken",
		displayName: "broken",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("not installed")
		},
	}

	flows := lazy.SupportedFlows()
	assert.Nil(t, flows)
}

func TestLazyAuthHandlerWrapper_ApplyOverrides_TriggersInit(t *testing.T) {
	initCalled := false
	lazy := &LazyAuthHandlerWrapper{
		name:        "entra",
		displayName: "entra",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			initCalled = true
			return nil, errors.New("no plugin for test")
		},
	}

	err := lazy.ApplyOverrides(context.Background(), map[string]string{"clientId": "custom-id"})
	assert.True(t, initCalled, "ApplyOverrides should trigger init")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no plugin for test")
}

func TestLazyAuthHandlerWrapper_ApplyOverrides_EmptyMapSkipsInit(t *testing.T) {
	initCalled := false
	lazy := &LazyAuthHandlerWrapper{
		name:        "entra",
		displayName: "entra",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			initCalled = true
			return nil, errors.New("should not reach here")
		},
	}

	err := lazy.ApplyOverrides(context.Background(), map[string]string{})
	assert.False(t, initCalled, "ApplyOverrides with empty map should not trigger init")
	assert.NoError(t, err)

	err = lazy.ApplyOverrides(context.Background(), nil)
	assert.False(t, initCalled, "ApplyOverrides with nil map should not trigger init")
	assert.NoError(t, err)
}

func TestLazyAuthHandlerWrapper_SetContext_UsedByMetadataMethods(t *testing.T) {
	type ctxKey struct{}
	wiredCtx := context.WithValue(context.Background(), ctxKey{}, "wired")

	var receivedCtx context.Context
	lazy := &LazyAuthHandlerWrapper{
		name:        "github",
		displayName: "github",
		initFn: func(ctx context.Context) (*AuthHandlerWrapper, error) {
			receivedCtx = ctx
			return nil, errors.New("init fails for test")
		},
	}

	lazy.SetContext(wiredCtx)

	// SupportedFlows uses getBaseCtx — should receive the wired context (with timeout).
	_ = lazy.SupportedFlows()
	require.NotNil(t, receivedCtx)
	assert.Equal(t, "wired", receivedCtx.Value(ctxKey{}))
}

func TestLazyAuthHandlerWrapper_SetContext_OnlyFirstCallTakesEffect(t *testing.T) {
	type ctxKey struct{}
	first := context.WithValue(context.Background(), ctxKey{}, "first")
	second := context.WithValue(context.Background(), ctxKey{}, "second")

	var receivedCtx context.Context
	lazy := &LazyAuthHandlerWrapper{
		name:        "github",
		displayName: "github",
		initFn: func(ctx context.Context) (*AuthHandlerWrapper, error) {
			receivedCtx = ctx
			return nil, errors.New("init fails for test")
		},
	}

	lazy.SetContext(first)
	lazy.SetContext(second) // should be ignored

	_ = lazy.Capabilities()
	require.NotNil(t, receivedCtx)
	assert.Equal(t, "first", receivedCtx.Value(ctxKey{}))
}

func TestLazyAuthHandlerWrapper_SetContext_IgnoresBackgroundContext(t *testing.T) {
	lazy := &LazyAuthHandlerWrapper{
		name:        "github",
		displayName: "github",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("init fails for test")
		},
	}

	// SetContext with context.Background() should be a no-op.
	lazy.SetContext(context.Background())
	assert.Nil(t, lazy.baseCtx)
}

// TestLazyAuthHandlerWrapper_SetContext_StripsCancellation is a regression test
// ensuring the captured base context retains values but is detached from the
// caller's cancellation. A transient request context must not later invalidate
// long-lived metadata calls on a shared, lazily-initialized auth handler.
func TestLazyAuthHandlerWrapper_SetContext_StripsCancellation(t *testing.T) {
	type ctxKey struct{}
	base := context.WithValue(context.Background(), ctxKey{}, "kept")
	cancelCtx, cancel := context.WithCancel(base)

	lazy := &LazyAuthHandlerWrapper{
		name:        "github",
		displayName: "github",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, errors.New("init fails for test")
		},
	}
	lazy.SetContext(cancelCtx)

	// Cancel the original request context.
	cancel()

	stored := lazy.getBaseCtx()
	require.NotNil(t, stored)
	// Value is preserved...
	assert.Equal(t, "kept", stored.Value(ctxKey{}))
	// ...but cancellation is not propagated.
	assert.NoError(t, stored.Err(), "captured context must not be cancelled by the caller")
	select {
	case <-stored.Done():
		t.Fatal("captured context should not be done after caller cancellation")
	default:
	}
}

func TestLazyAuthHandlerWrapper_ActivateServerMode_DelegatesToWrapper(t *testing.T) {
	// Create a mock gRPC client that accepts ActivateServerMode.
	mock := &mockAuthHandlerServiceClient{
		activateServerModeResp: &proto.ActivateServerModeResponse{},
	}
	wrapper := &AuthHandlerWrapper{
		handlerName: "entra",
		client:      &AuthHandlerClient{plugin: &AuthHandlerGRPCClient{client: mock}},
	}

	lazy := &LazyAuthHandlerWrapper{
		name:        "entra",
		displayName: "entra",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return wrapper, nil
		},
	}

	err := lazy.ActivateServerMode(context.Background(), json.RawMessage(`{"tenant_id":"abc"}`))
	require.NoError(t, err)
}

func TestLazyAuthHandlerWrapper_GetGroups_DelegatesAndPropagatesErrors(t *testing.T) {
	t.Parallel()

	t.Run("delegates GetGroups after lazy init", func(t *testing.T) {
		t.Parallel()
		var capturedReq *proto.GetGroupsRequest
		mock := &mockAuthHandlerServiceClient{
			getGroupsFunc: func(_ context.Context, req *proto.GetGroupsRequest) (*proto.GetGroupsResponse, error) {
				capturedReq = req
				return &proto.GetGroupsResponse{Groups: []string{"lazy-grp-1"}}, nil
			},
		}
		wrapper := NewAuthHandlerWrapper(
			&AuthHandlerClient{plugin: &AuthHandlerGRPCClient{client: mock}},
			AuthHandlerInfo{Name: "entra", DisplayName: "Microsoft Entra ID"},
		)
		initCalls := 0
		lazy := &LazyAuthHandlerWrapper{
			name:        "entra",
			displayName: "entra",
			initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
				initCalls++
				return wrapper, nil
			},
		}

		var gp auth.GroupsProvider = lazy
		groups, err := gp.GetGroups(auth.WithProfile(context.Background(), "work"))
		require.NoError(t, err)
		assert.Equal(t, 1, initCalls)
		assert.Equal(t, []string{"lazy-grp-1"}, groups)
		require.NotNil(t, capturedReq)
		assert.Equal(t, "entra", capturedReq.HandlerName)
		assert.Equal(t, "work", capturedReq.Profile)
	})

	t.Run("propagates init error", func(t *testing.T) {
		t.Parallel()
		lazy := &LazyAuthHandlerWrapper{
			name:        "broken",
			displayName: "broken",
			initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
				return nil, errors.New("binary missing")
			},
		}

		groups, err := lazy.GetGroups(context.Background())
		require.Error(t, err)
		assert.Nil(t, groups)
		assert.Contains(t, err.Error(), "binary missing")
	})

	t.Run("configureLazyWrapper retains AppConfig across both PluginCfg branches for GetGroups fallback", func(t *testing.T) {
		t.Parallel()
		appCfg := &config.Config{
			Auth: config.GlobalAuthConfig{
				Entra: &config.EntraAuthConfig{
					ClientID: "top-client",
					Profiles: map[string]*config.EntraProfileConfig{
						"work": {ClientID: "lazy-work-client"},
					},
				},
			},
		}

		for _, withPluginCfg := range []bool{true, false} {
			var capturedReq *proto.GetGroupsRequest
			mockSvc := &mockAuthHandlerServiceClient{
				configureAuthHandlerResp: &proto.ConfigureAuthHandlerResponse{},
				getGroupsFunc: func(_ context.Context, req *proto.GetGroupsRequest) (*proto.GetGroupsResponse, error) {
					capturedReq = req
					return &proto.GetGroupsResponse{Groups: []string{"g-lazy-cfg"}}, nil
				},
			}
			ahClient := &AuthHandlerClient{plugin: &AuthHandlerGRPCClient{client: mockSvc}}
			var lazyCfg LazyAuthHandlerConfig
			lazyCfg.Name = "entra"
			if withPluginCfg {
				lazyCfg.PluginCfg = &ProviderConfig{BinaryName: "mycli"}
			}

			initCtx := config.WithConfig(context.Background(), appCfg)
			wrapper, cfgErr := configureLazyWrapper(initCtx, ahClient, AuthHandlerInfo{Name: "entra"}, lazyCfg)
			require.NoError(t, cfgErr)

			// Call GetGroups with a background context lacking config.FromContext.
			groups, err := wrapper.GetGroups(auth.WithProfile(context.Background(), "work"))
			require.NoError(t, err)
			assert.Equal(t, []string{"g-lazy-cfg"}, groups)
			require.NotNil(t, capturedReq)
			assert.Equal(t, "work", capturedReq.Profile)
			var m map[string]any
			require.NoError(t, json.Unmarshal(capturedReq.Settings, &m))
			assert.Equal(t, "lazy-work-client", m["clientId"])
		}
	})

	t.Run("configureLazyWrapper preserves caller-supplied ProviderConfig.Settings across GetToken and GetGroups when AppConfig.Auth.Entra is empty", func(t *testing.T) {
		t.Parallel()
		emptyEntraAppCfg := &config.Config{
			Auth: config.GlobalAuthConfig{
				Entra: &config.EntraAuthConfig{},
			},
		}
		embedderCfg := &ProviderConfig{
			BinaryName: "mycli",
			Settings: map[string]json.RawMessage{
				"entra": json.RawMessage(`{"clientId":"embedder-lazy-client"}`),
			},
		}

		for _, useFn := range []bool{false, true} {
			var capturedGroupsReq *proto.GetGroupsRequest
			mockSvc := &mockAuthHandlerServiceClient{
				configureAuthHandlerResp: &proto.ConfigureAuthHandlerResponse{},
				getTokenResp:             &proto.GetTokenResponse{AccessToken: "tok-lazy", TokenType: "Bearer"},
				getGroupsFunc: func(_ context.Context, req *proto.GetGroupsRequest) (*proto.GetGroupsResponse, error) {
					capturedGroupsReq = req
					return &proto.GetGroupsResponse{Groups: []string{"g-lazy-embedder"}}, nil
				},
			}
			ahClient := &AuthHandlerClient{plugin: &AuthHandlerGRPCClient{client: mockSvc}}
			lazyCfg := LazyAuthHandlerConfig{Name: "entra"}
			if useFn {
				lazyCfg.PluginCfgFn = func() *ProviderConfig { return embedderCfg }
			} else {
				lazyCfg.PluginCfg = embedderCfg
			}

			initCtx := config.WithConfig(context.Background(), emptyEntraAppCfg)
			wrapper, cfgErr := configureLazyWrapper(initCtx, ahClient, AuthHandlerInfo{Name: "entra"}, lazyCfg)
			require.NoError(t, cfgErr)

			_, err := wrapper.GetToken(initCtx, auth.TokenOptions{})
			require.NoError(t, err)
			require.NotNil(t, mockSvc.capturedGetTokenReq)
			assert.JSONEq(t, `{"clientId":"embedder-lazy-client"}`, string(mockSvc.capturedGetTokenReq.Settings))

			groups, err := wrapper.GetGroups(initCtx)
			require.NoError(t, err)
			assert.Equal(t, []string{"g-lazy-embedder"}, groups)
			require.NotNil(t, capturedGroupsReq)
			assert.JSONEq(t, `{"clientId":"embedder-lazy-client"}`, string(capturedGroupsReq.Settings))
		}
	})
}

func TestLazyAuthHandlerWrapper_PluginCfgFn_DeferredAndPreservedOnApplyOverrides(t *testing.T) {
	cfgFnCalls := 0
	pages := &AuthCallbackPages{
		SuccessHTML: []byte("<!doctype html><html><body>LAZY-SUCCESS</body></html>"),
		FailureHTML: []byte("<!doctype html><html><body>LAZY-FAILURE</body></html>"),
	}
	lazyCfg := LazyAuthHandlerConfig{
		Name:    "entra",
		BinPath: "/unused/in/unit/test",
		PluginCfgFn: func() *ProviderConfig {
			cfgFnCalls++
			return &ProviderConfig{
				BinaryName:        "mycli",
				Profile:           "work",
				AuthCallbackPages: pages,
			}
		},
	}

	// Constructing NewLazyAuthHandlerWrapper MUST NOT evaluate PluginCfgFn.
	lazy := NewLazyAuthHandlerWrapper(lazyCfg)
	assert.Equal(t, 0, cfgFnCalls)
	assert.Equal(t, "entra", lazy.Name())
	assert.Equal(t, 0, cfgFnCalls)

	// When the lazy wrapper initializes and configures its underlying wrapper,
	// PluginCfgFn is evaluated and hostCfg preserves AuthCallbackPages & Profile
	// across runtime CLI overrides (--tenant / --client-id).
	mockImpl := &MockAuthHandlerPlugin{}
	ahClient := &AuthHandlerClient{plugin: mockImpl}
	info := AuthHandlerInfo{Name: "entra", DisplayName: "Microsoft Entra ID"}
	wrapper, cfgErr := configureLazyWrapper(context.Background(), ahClient, info, lazyCfg)
	require.NoError(t, cfgErr)

	assert.Equal(t, 1, cfgFnCalls)
	require.NotNil(t, mockImpl.lastConfig)
	require.NotNil(t, mockImpl.lastConfig.AuthCallbackPages)
	assert.Equal(t, pages.SuccessHTML, mockImpl.lastConfig.AuthCallbackPages.SuccessHTML)
	assert.Equal(t, "work", mockImpl.lastConfig.Profile)

	require.NoError(t, wrapper.ApplyOverrides(context.Background(), map[string]string{
		"tenantId": "11111111-2222-3333-4444-555555555555",
	}))
	require.NotNil(t, mockImpl.lastConfig.AuthCallbackPages)
	assert.Equal(t, pages.SuccessHTML, mockImpl.lastConfig.AuthCallbackPages.SuccessHTML)
	assert.Equal(t, pages.FailureHTML, mockImpl.lastConfig.AuthCallbackPages.FailureHTML)
	assert.Equal(t, "mycli", mockImpl.lastConfig.BinaryName)
	assert.Equal(t, "work", mockImpl.lastConfig.Profile)
}

func TestLazyAuthHandlerWrapper_ProfileForwardedAfterCapabilitiesInitAndFirstTouch(t *testing.T) {
	t.Parallel()

	appCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Entra: &config.EntraAuthConfig{
				ActiveProfile: "work",
				ClientID:      "default-client",
				TenantID:      "default-tenant",
				Profiles: map[string]*config.EntraProfileConfig{
					"work": {
						ClientID: "work-client",
						TenantID: "work-tenant",
					},
					"staging": {
						ClientID: "staging-client",
						TenantID: "staging-tenant",
					},
				},
			},
		},
	}

	t.Run("Capabilities initializes with baseCtx then Login and DetectAvailableFlows reconfigure for caller profile", func(t *testing.T) {
		t.Parallel()
		rec := &recordingProfilePlugin{}
		lazyCfg := LazyAuthHandlerConfig{
			Name: "entra",
			PluginCfgFn: func() *ProviderConfig {
				return &ProviderConfig{BinaryName: "mycli"}
			},
		}
		lazy := &LazyAuthHandlerWrapper{
			name:        "entra",
			displayName: "entra",
			initFn: func(ctx context.Context) (*AuthHandlerWrapper, error) {
				info := AuthHandlerInfo{
					Name:         "entra",
					DisplayName:  "Microsoft Entra ID",
					Capabilities: []auth.Capability{auth.CapTenantID, auth.CapScopesOnLogin},
				}
				return configureLazyWrapper(ctx, NewAuthHandlerClientFromPlugin(rec), info, lazyCfg)
			},
		}

		baseCtx := config.WithConfig(context.Background(), appCfg)
		lazy.SetContext(baseCtx)

		// Metadata call initializes plugin with baseCtx (activeProfile = "work").
		caps := lazy.Capabilities()
		assert.Contains(t, caps, auth.CapTenantID)
		require.Len(t, rec.configCalls, 1)
		assert.Equal(t, "work", rec.configCalls[0].Profile)

		// Subsequent command call uses --profile staging.
		stagingCtx := auth.WithProfileResolved(auth.WithProfile(baseCtx, "staging"))
		flows, err := lazy.DetectAvailableFlows(stagingCtx)
		require.NoError(t, err)
		require.Len(t, flows, 1)
		_, err = lazy.Login(stagingCtx, auth.LoginOptions{Flow: auth.FlowInteractive})
		require.NoError(t, err)

		require.Len(t, rec.configCalls, 2)
		assert.Equal(t, "staging", rec.configCalls[1].Profile)
		require.Len(t, rec.rpcRecords, 2)
		assert.Equal(t, "staging", rec.rpcRecords[0].profile)
		assert.Equal(t, `"staging-client"`, string(rec.rpcRecords[0].reqSettings["clientId"]))
		assert.Equal(t, "staging", rec.rpcRecords[1].profile)
		assert.Equal(t, `"staging-tenant"`, string(rec.rpcRecords[1].reqSettings["tenantId"]))

		// Explicit --profile default reconfigures away from staging/work to default.
		defaultCtx := auth.WithProfileResolved(auth.WithProfile(baseCtx, ""))
		st, err := lazy.Status(defaultCtx)
		require.NoError(t, err)
		assert.Equal(t, "default-client", st.ClientID)
		assert.Equal(t, "default-tenant", st.TenantID)
	})

	t.Run("First touch via Status with explicit default uses default settings immediately", func(t *testing.T) {
		t.Parallel()
		rec := &recordingProfilePlugin{}
		lazyCfg := LazyAuthHandlerConfig{
			Name:      "entra",
			PluginCfg: &ProviderConfig{BinaryName: "mycli"},
		}
		lazy := &LazyAuthHandlerWrapper{
			name:        "entra",
			displayName: "entra",
			initFn: func(ctx context.Context) (*AuthHandlerWrapper, error) {
				info := AuthHandlerInfo{Name: "entra", DisplayName: "Microsoft Entra ID"}
				return configureLazyWrapper(ctx, NewAuthHandlerClientFromPlugin(rec), info, lazyCfg)
			},
		}

		baseCtx := config.WithConfig(context.Background(), appCfg)
		defaultCtx := auth.WithProfileResolved(auth.WithProfile(baseCtx, ""))

		st, err := lazy.Status(defaultCtx)
		require.NoError(t, err)
		assert.Equal(t, "default-client", st.ClientID)
		assert.Equal(t, "default-tenant", st.TenantID)
		require.Len(t, rec.configCalls, 1)
		assert.Empty(t, rec.configCalls[0].Profile)
	})
}

type lazyInitCallbackPlugin struct {
	callbackAwareStatefulPlugin
	onConfigure func(ctx context.Context) error
}

func (p *lazyInitCallbackPlugin) ConfigureAuthHandler(ctx context.Context, handlerName string, cfg ProviderConfig) error {
	if err := p.callbackAwareStatefulPlugin.ConfigureAuthHandler(ctx, handlerName, cfg); err != nil {
		return err
	}
	if p.onConfigure != nil {
		return p.onConfigure(ctx)
	}
	return nil
}

func TestLazyAuthHandlerWrapper_ReentrantCallbackDuringInit_FailsFastWithoutDeadlock(t *testing.T) {
	t.Parallel()

	appCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Entra: &config.EntraAuthConfig{
				ActiveProfile: "work",
				ClientID:      "default-client",
				Profiles: map[string]*config.EntraProfileConfig{
					"work": {ClientID: "work-client"},
				},
			},
		},
	}
	baseCtx := config.WithConfig(context.Background(), appCfg)

	reg := auth.NewRegistry()
	deps := HostDepsFromAuthRegistry(reg)
	deps.HostConfig = appCfg
	deps.ProfileResolverFunc = func(handlerName string) string {
		return auth.ResolveActiveProfile(baseCtx, handlerName)
	}
	hostSrv := &HostServiceServer{Deps: *deps}
	hostClient := &HostServiceClient{client: &inProcHostServiceAdapter{server: hostSrv, stripWireCtx: true}}

	enteredConfigure := make(chan struct{}, 1)
	releaseConfigure := make(chan struct{})
	var callbackSummary string

	pluginImpl := &lazyInitCallbackPlugin{}
	pluginImpl.onConfigure = func(ctx context.Context) error {
		// 1. Metadata-bearing token callback (including Hostname, which exercises tokenWithHostname before Capabilities).
		_, tokErr := hostClient.GetAuthTokenWithOptions(ctx, AuthTokenRequest{
			Handler:  "entra",
			Scope:    "init-inner",
			Hostname: "login.example.com",
		})
		if tokErr == nil {
			return fmt.Errorf("expected nested GetAuthTokenWithOptions during lazy init to fail")
		}

		// 2. Metadata-bearing identity callback.
		_, idErr := hostClient.GetAuthIdentity(ctx, "entra", "")
		if idErr == nil {
			return fmt.Errorf("expected nested GetAuthIdentity during lazy init to fail")
		}

		// 3. Bare context.Background() callback (simulating SDK v0.19.0 plugin without metadata forwarding).
		bareResp, bareErr := hostSrv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
			HandlerName: "entra",
			Scope:       "bare-inner",
		})
		if bareErr != nil {
			return bareErr
		}
		if bareResp.Error == "" {
			return fmt.Errorf("expected bare nested GetAuthToken during lazy init to return response error")
		}

		callbackSummary = tokErr.Error() + " | " + idErr.Error() + " | " + bareResp.Error

		select {
		case enteredConfigure <- struct{}{}:
		default:
		}
		<-releaseConfigure
		return nil
	}

	grpcServer := &AuthHandlerGRPCServer{Impl: pluginImpl}
	wireSvc := &concurrentWireServiceClient{server: grpcServer, stripWireCtx: true}
	authClient := &AuthHandlerClient{
		plugin:   NewAuthHandlerGRPCClient(wireSvc),
		hostDeps: deps,
	}

	lazyCfg := LazyAuthHandlerConfig{
		Name:      "entra",
		PluginCfg: &ProviderConfig{BinaryName: "mycli"},
	}
	lazy := &LazyAuthHandlerWrapper{
		name:        "entra",
		displayName: "entra",
		initFn: func(ctx context.Context) (*AuthHandlerWrapper, error) {
			info := AuthHandlerInfo{
				Name:         "entra",
				DisplayName:  "Microsoft Entra ID",
				Capabilities: []auth.Capability{auth.CapTokenHostname},
			}
			return configureLazyWrapper(ctx, authClient, info, lazyCfg)
		},
	}
	require.NoError(t, reg.Register(lazy))

	outerDone := make(chan error, 1)
	go func() {
		tok, err := lazy.GetToken(baseCtx, auth.TokenOptions{Scope: "post-init"})
		if err != nil {
			outerDone <- err
			return
		}
		if tok.AccessToken != "nested:work:work-client" {
			outerDone <- fmt.Errorf("unexpected token %q", tok.AccessToken)
			return
		}
		outerDone <- nil
	}()

	select {
	case <-enteredConfigure:
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock: lazy init ConfigureAuthHandler callbacks blocked on reentrant init")
	}

	// Unrelated concurrent caller must wait cleanly for lazy init to finish rather than failing.
	unrelatedDone := make(chan error, 1)
	go func() {
		st, err := lazy.Status(baseCtx)
		if err != nil {
			unrelatedDone <- err
			return
		}
		if !st.Authenticated || st.ClientID != "work-client" {
			unrelatedDone <- fmt.Errorf("unexpected status: %+v", st)
			return
		}
		unrelatedDone <- nil
	}()

	close(releaseConfigure)

	select {
	case err := <-outerDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("outer lazy GetToken did not finish after ConfigureAuthHandler completed")
	}

	select {
	case err := <-unrelatedDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("unrelated concurrent Status caller did not finish after lazy init completed")
	}

	assert.Contains(t, callbackSummary, "cannot invoke nested callback during lazy initialization")
}

func TestLazyAuthHandlerWrapper_NilWrapperWithoutErrorReturnsError(t *testing.T) {
	t.Parallel()

	lazy := &LazyAuthHandlerWrapper{
		name:        "github",
		displayName: "github",
		initFn: func(_ context.Context) (*AuthHandlerWrapper, error) {
			return nil, nil
		},
	}

	_, err := lazy.Status(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "returned nil wrapper")
	assert.False(t, lazy.IsInitialized())
}

func TestResolveAuthHandlerCachedOrFetch_CooldownBypassAndColdFallback(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)
	platform := CurrentPlatform()
	cooldown := NewFetchCooldown(t.TempDir(), 5*time.Minute)
	dep := solution.PluginDependency{
		Name:    "github",
		Kind:    solution.PluginKindAuthHandler,
		Version: "latest",
	}

	resolveCached := func(ctx context.Context, d solution.PluginDependency) (FetchResult, bool, error) {
		return ResolveCachedPlugin(ctx, d, CachedResolveConfig{
			Cache:      cache,
			Platform:   platform,
			BinaryName: "mycli",
		})
	}

	var remoteCalls atomic.Int32

	// 1. Cold cache + failing remote fetch records failure cooldown.
	_, err := ResolveAuthHandlerCachedOrFetch(
		context.Background(),
		"github",
		dep,
		cooldown,
		resolveCached,
		func(_ context.Context, _ solution.PluginDependency) ([]FetchResult, error) {
			remoteCalls.Add(1)
			return nil, errors.New("network unreachable")
		},
	)
	require.Error(t, err)
	assert.Equal(t, int32(1), remoteCalls.Load())
	assert.True(t, cooldown.OnCooldown("github"))

	// 2. Cold cache while on cooldown blocks without calling fetchRemote.
	_, err = ResolveAuthHandlerCachedOrFetch(
		context.Background(),
		"github",
		dep,
		cooldown,
		resolveCached,
		func(_ context.Context, _ solution.PluginDependency) ([]FetchResult, error) {
			remoteCalls.Add(1)
			return nil, errors.New("should not be called")
		},
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fetch on cooldown")
	assert.Equal(t, int32(1), remoteCalls.Load())

	// 3. Out-of-band install into plugin.Cache satisfies lookup immediately
	//    even though cooldown is still active, with zero network calls.
	cacheKey := PluginCacheKey("github", solution.PluginKindAuthHandler)
	cachedPath, putErr := cache.Put(cacheKey, "1.2.0", platform, []byte("gh-auth-bin"))
	require.NoError(t, putErr)

	results, err := ResolveAuthHandlerCachedOrFetch(
		context.Background(),
		"github",
		dep,
		cooldown,
		resolveCached,
		func(_ context.Context, _ solution.PluginDependency) ([]FetchResult, error) {
			remoteCalls.Add(1)
			return nil, errors.New("should not be called when cached")
		},
	)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, cachedPath, results[0].Path)
	assert.Equal(t, "1.2.0", results[0].Version)
	assert.Equal(t, int32(1), remoteCalls.Load())
	if results[0].Release != nil {
		results[0].Release()
	}

	// 4. Uncached handler without cooldown falls through to remote fetch.
	freshCooldown := NewFetchCooldown(t.TempDir(), 5*time.Minute)
	uncachedDep := solution.PluginDependency{
		Name:    "openshift",
		Kind:    solution.PluginKindAuthHandler,
		Version: "latest",
	}
	fetched, err := ResolveAuthHandlerCachedOrFetch(
		context.Background(),
		"openshift",
		uncachedDep,
		freshCooldown,
		resolveCached,
		func(_ context.Context, d solution.PluginDependency) ([]FetchResult, error) {
			remoteCalls.Add(1)
			return []FetchResult{{Name: d.Name, Kind: d.Kind, Version: "0.4.0", Path: "/fetched/openshift"}}, nil
		},
	)
	require.NoError(t, err)
	require.Len(t, fetched, 1)
	assert.Equal(t, "0.4.0", fetched[0].Version)
	assert.Equal(t, int32(2), remoteCalls.Load())
}

func TestHostServiceDeps_EffectiveHostConfig_ReflectsLiveReload(t *testing.T) {
	t.Parallel()

	authReg := auth.NewRegistry()
	deps := HostDepsFromAuthRegistry(authReg)
	startupCfg := &config.Config{}
	deps.HostConfig = startupCfg

	assert.Same(t, startupCfg, deps.EffectiveHostConfig())

	reloadedCfg := &config.Config{}
	reloadedCfg.Plugins.Signatures.Mode = "enforce"
	unbind := BindAuthRegistryLiveHost(authReg, context.Background(), func() *config.Config {
		return reloadedCfg
	}, nil)
	defer unbind()

	assert.Same(t, reloadedCfg, deps.EffectiveHostConfig())
}
