package mcp

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewContext(t *testing.T) {
	t.Run("defaults produce valid context", func(t *testing.T) {
		ctx := NewContext()
		lgr := logger.FromContext(ctx)
		require.NotNil(t, lgr)
		w := writer.FromContext(ctx)
		require.NotNil(t, w)
		authReg := auth.RegistryFromContext(ctx)
		require.NotNil(t, authReg)
		s, ok := settings.FromContext(ctx)
		require.True(t, ok)
		assert.True(t, s.IsQuiet)
		assert.True(t, s.NoColor)
	})

	t.Run("with config", func(t *testing.T) {
		cfg := &config.Config{Version: 1}
		ctx := NewContext(WithConfig(cfg))
		got := config.FromContext(ctx)
		require.NotNil(t, got)
		assert.Equal(t, 1, got.Version)
	})

	t.Run("with logger", func(t *testing.T) {
		lgr := logr.Discard()
		ctx := NewContext(WithLogger(lgr))
		got := logger.FromContext(ctx)
		require.NotNil(t, got)
	})

	t.Run("with auth registry", func(t *testing.T) {
		reg := auth.NewRegistry()
		ctx := NewContext(WithAuthRegistry(reg))
		got := auth.RegistryFromContext(ctx)
		assert.Equal(t, reg, got)
	})

	t.Run("with settings", func(t *testing.T) {
		s := &settings.Run{IsQuiet: false, NoColor: false}
		ctx := NewContext(WithSettings(s))
		got, ok := settings.FromContext(ctx)
		require.True(t, ok)
		assert.False(t, got.IsQuiet)
	})

	t.Run("config is nil by default", func(t *testing.T) {
		ctx := NewContext()
		got := config.FromContext(ctx)
		assert.Nil(t, got)
	})

	t.Run("with io streams", func(t *testing.T) {
		ios := &terminal.IOStreams{
			Out:    io.Discard,
			ErrOut: io.Discard,
		}
		ctx := NewContext(WithIOStreams(ios))
		w := writer.FromContext(ctx)
		require.NotNil(t, w)
	})
}

func TestRequestContextAndContextWithCwd(t *testing.T) {
	startupCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			GitHub: &config.GitHubAuthConfig{ActiveProfile: "startup-profile"},
		},
	}
	reloadedCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			GitHub: &config.GitHubAuthConfig{ActiveProfile: "reloaded-profile"},
		},
	}

	srv, err := NewServer(
		WithServerVersion("test"),
		WithServerConfig(startupCfg),
	)
	require.NoError(t, err)
	srv.cfgReloader = newConfigReloader(reloadedCfg, time.Minute, logr.Discard())

	t.Run("ResolveConfig returns reloaded config", func(t *testing.T) {
		assert.Same(t, reloadedCfg, srv.ResolveConfig())
	})

	t.Run("requestContext preserves middleware reloaded config over startup s.ctx", func(t *testing.T) {
		mwCtx := srv.freshConfigContext(context.Background())
		reqCtx, cancel := srv.requestContext(mwCtx)
		defer cancel()
		assert.Same(t, reloadedCfg, config.FromContext(reqCtx))
		assert.Equal(t, "reloaded-profile", auth.ResolveActiveProfile(reqCtx, "github"))
	})

	t.Run("requestContext applies reloaded config and profile override on bare context", func(t *testing.T) {
		override := "session-work"
		srv.profileOverride.Store(&override)
		t.Cleanup(func() { srv.profileOverride.Store((*string)(nil)) })

		assert.Equal(t, "session-work", srv.ActiveProfileOverride())
		reqCtx, cancel := srv.requestContext(context.Background())
		defer cancel()
		assert.Same(t, reloadedCfg, config.FromContext(reqCtx))
		assert.Equal(t, "session-work", auth.ResolveActiveProfile(reqCtx, "github"))
	})

	t.Run("contextWithCwd overlays reloaded config, profile override, and validated directory", func(t *testing.T) {
		override := "cwd-profile"
		srv.profileOverride.Store(&override)
		t.Cleanup(func() { srv.profileOverride.Store((*string)(nil)) })

		dir := t.TempDir()
		ctx, err := srv.contextWithCwd(dir)
		require.NoError(t, err)
		assert.Same(t, reloadedCfg, config.FromContext(ctx))
		assert.Equal(t, "cwd-profile", auth.ResolveActiveProfile(ctx, "github"))
		gotDir, ok := provider.WorkingDirectoryFromContext(ctx)
		require.True(t, ok)
		assert.NotEmpty(t, gotDir)
	})

	t.Run("requestContext preserves explicit caller profile over session override", func(t *testing.T) {
		override := "session-work"
		srv.profileOverride.Store(&override)
		t.Cleanup(func() { srv.profileOverride.Store((*string)(nil)) })

		callerDefault := auth.WithProfileResolved(auth.WithProfile(context.Background(), ""))
		reqCtx, cancel := srv.requestContext(callerDefault)
		defer cancel()
		assert.Empty(t, auth.ResolveActiveProfile(reqCtx, "github"))
	})

	t.Run("fallbackContext nil guards, cancellation inheritance, and nil Server ActiveProfileOverride", func(t *testing.T) {
		var nilSrv *Server
		assert.Empty(t, nilSrv.ActiveProfileOverride())

		var nilCtx context.Context
		valCtx := config.WithConfig(context.Background(), reloadedCfg)
		got, cancelGot := fallbackContext(nilCtx, valCtx) //nolint:staticcheck // testing nil primary guard
		defer cancelGot()
		assert.Same(t, reloadedCfg, config.FromContext(got))

		noFallback, cancelNoFallback := fallbackContext(valCtx, nil)
		defer cancelNoFallback()
		assert.Same(t, reloadedCfg, config.FromContext(noFallback))

		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		cancelled, cancelCombined := fallbackContext(cancelCtx, valCtx)
		defer cancelCombined()
		assert.ErrorIs(t, cancelled.Err(), context.Canceled)
		assert.Same(t, reloadedCfg, config.FromContext(cancelled))
	})

	t.Run("WithServerContext cancellation and deadline propagate through contextWithCwd and requestContext", func(t *testing.T) {
		deadline := time.Now().Add(5 * time.Minute)
		serverParent, cancelServer := context.WithDeadline(context.Background(), deadline)
		defer cancelServer()

		cancelableSrv, err := NewServer(
			WithServerVersion("test"),
			WithServerConfig(startupCfg),
			WithServerContext(serverParent),
		)
		require.NoError(t, err)
		cancelableSrv.cfgReloader = newConfigReloader(reloadedCfg, time.Minute, logr.Discard())

		cwdCtx, err := cancelableSrv.contextWithCwd("")
		require.NoError(t, err)
		gotDeadline, ok := cwdCtx.Deadline()
		require.True(t, ok, "contextWithCwd must preserve WithServerContext deadline")
		assert.Equal(t, deadline, gotDeadline)
		assert.Same(t, reloadedCfg, config.FromContext(cwdCtx))

		reqCtx, cancelReqCtx := cancelableSrv.requestContext(context.Background())
		defer cancelReqCtx()
		reqDeadline, reqOk := reqCtx.Deadline()
		require.True(t, reqOk, "requestContext(context.Background()) must inherit WithServerContext deadline")
		assert.Equal(t, deadline, reqDeadline)

		cancelServer()
		assert.ErrorIs(t, cwdCtx.Err(), context.Canceled, "contextWithCwd must observe WithServerContext cancellation")
		assert.ErrorIs(t, reqCtx.Err(), context.Canceled, "requestContext must observe WithServerContext cancellation")
	})

	t.Run("requestContext combines separately cancellable request and server contexts with earliest deadline", func(t *testing.T) {
		earlierServerDeadline := time.Now().Add(2 * time.Minute)
		laterReqDeadline := time.Now().Add(10 * time.Minute)

		serverParent, cancelServer := context.WithDeadline(context.Background(), earlierServerDeadline)
		defer cancelServer()

		combinedSrv, err := NewServer(
			WithServerVersion("test"),
			WithServerConfig(startupCfg),
			WithServerContext(serverParent),
		)
		require.NoError(t, err)
		combinedSrv.cfgReloader = newConfigReloader(reloadedCfg, time.Minute, logr.Discard())

		// 1. Both cancellable, server deadline is earlier -> earliest deadline wins,
		// cleanup detaches forwarding hook without cancelling either parent.
		reqWithLater, cancelLaterReq := context.WithDeadline(context.Background(), laterReqDeadline)
		defer cancelLaterReq()

		mergedEarlierSrv, releaseEarlier := combinedSrv.requestContextWithCwdTestHelper(t, reqWithLater)
		gotDeadline, ok := mergedEarlierSrv.Deadline()
		require.True(t, ok)
		assert.Equal(t, earlierServerDeadline, gotDeadline, "must report earlier server deadline")
		assert.Same(t, reloadedCfg, config.FromContext(mergedEarlierSrv))
		releaseEarlier()
		assert.NoError(t, serverParent.Err(), "releasing call context must not cancel server context")
		assert.NoError(t, reqWithLater.Err(), "releasing call context must not cancel caller request context")

		// 2. Both cancellable, request deadline is earlier -> request deadline wins
		// and request cancellation stops derived context while server stays live.
		earlierReqDeadline := time.Now().Add(30 * time.Second)
		reqWithEarlier, cancelEarlierReq := context.WithDeadline(context.Background(), earlierReqDeadline)
		mergedEarlierReq, releaseReqFirst := combinedSrv.requestContext(reqWithEarlier)
		defer releaseReqFirst()

		gotReqDeadline, ok := mergedEarlierReq.Deadline()
		require.True(t, ok)
		assert.Equal(t, earlierReqDeadline, gotReqDeadline, "must report earlier request deadline")

		cancelEarlierReq()
		select {
		case <-mergedEarlierReq.Done():
		case <-time.After(time.Second):
			t.Fatal("expected request cancellation to close combined Done channel")
		}
		assert.ErrorIs(t, mergedEarlierReq.Err(), context.Canceled)
		assert.NoError(t, serverParent.Err())

		// 3. Separately cancellable request context remains active, but server cancels ->
		// combined context cancels immediately with server cancellation error.
		activeReq, cancelActiveReq := context.WithCancel(context.Background())
		defer cancelActiveReq()

		mergedSrvCancel, releaseSrvCancel := combinedSrv.requestContext(activeReq)
		defer releaseSrvCancel()

		cancelServer()
		select {
		case <-mergedSrvCancel.Done():
		case <-time.After(time.Second):
			t.Fatal("expected server cancellation to close combined Done channel even when request is cancellable")
		}
		assert.ErrorIs(t, mergedSrvCancel.Err(), context.Canceled)
		assert.NoError(t, activeReq.Err(), "caller request context itself remains uncancelled")

		// 4. Server already expired with DeadlineExceeded before call -> synchronous Done + DeadlineExceeded.
		expiredServer, cancelExpired := context.WithTimeout(context.Background(), time.Nanosecond)
		defer cancelExpired()
		<-expiredServer.Done()

		expiredSrv, err := NewServer(
			WithServerVersion("test"),
			WithServerConfig(startupCfg),
			WithServerContext(expiredServer),
		)
		require.NoError(t, err)

		liveReq, cancelLiveReq := context.WithCancel(context.Background())
		defer cancelLiveReq()

		expiredCallCtx, releaseExpired := expiredSrv.requestContext(liveReq)
		defer releaseExpired()
		select {
		case <-expiredCallCtx.Done():
		default:
			t.Fatal("already-expired server context must close combined Done synchronously")
		}
		assert.ErrorIs(t, expiredCallCtx.Err(), context.DeadlineExceeded)

		// 5. Cancelling the request context AFTER server deadline expiry must NOT
		// overwrite Err() from DeadlineExceeded to Canceled (both after reading Err()
		// and when reading Err() only after the second parent cancels).
		shortSrvParent, cancelShortSrv := context.WithTimeout(context.Background(), 15*time.Millisecond)
		defer cancelShortSrv()
		shortSrv, err := NewServer(
			WithServerVersion("test"),
			WithServerConfig(startupCfg),
			WithServerContext(shortSrvParent),
		)
		require.NoError(t, err)

		reqReadBefore, cancelReqReadBefore := context.WithCancel(context.Background())
		ctxReadBefore, releaseReadBefore := shortSrv.requestContext(reqReadBefore)
		defer releaseReadBefore()

		reqReadAfter, cancelReqReadAfter := context.WithCancel(context.Background())
		ctxReadAfter, releaseReadAfter := shortSrv.requestContext(reqReadAfter)
		defer releaseReadAfter()

		select {
		case <-ctxReadBefore.Done():
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for server deadline expiry")
		}
		<-ctxReadAfter.Done()

		// Read Err() before cancelling request parent, then cancel request parent and re-read.
		require.ErrorIs(t, ctxReadBefore.Err(), context.DeadlineExceeded)
		cancelReqReadBefore()
		assert.ErrorIs(t, ctxReadBefore.Err(), context.DeadlineExceeded, "Err() must stay DeadlineExceeded after later request cancellation")

		// Cancel request parent even before first Err() call once server deadline already closed Done().
		cancelReqReadAfter()
		assert.ErrorIs(t, ctxReadAfter.Err(), context.DeadlineExceeded, "Err() must reflect initial server deadline expiry even if request cancels before first read")
	})
}

func (s *Server) requestContextWithCwdTestHelper(t *testing.T, reqCtx context.Context) (context.Context, context.CancelFunc) {
	t.Helper()
	_, _, badErr := s.requestContextWithCwd(reqCtx, filepath.Join(t.TempDir(), "does-not-exist"))
	require.Error(t, badErr)

	ctx, cancel, err := s.requestContextWithCwd(reqCtx, t.TempDir())
	require.NoError(t, err)
	return ctx, cancel
}
