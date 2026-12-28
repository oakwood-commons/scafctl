// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

// configureAuthRegistry registers the given mock handler in an
// auth.Registry, then attaches it to ctx.
func configureAuthRegistry(ctx context.Context, t *testing.T, mock *auth.MockHandler) context.Context {
	t.Helper()
	registry := auth.NewRegistry()
	require.NoError(t, registry.Register(mock))
	ctx = auth.WithRegistry(ctx, registry)
	return ctx
}

func TestCommandLogin(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLogin(cliParams, ioStreams, "scafctl/catalog")

	require.NotNil(t, cmd)
	assert.Equal(t, "login <registry>", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
}

func TestCommandLogin_Flags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLogin(cliParams, ioStreams, "scafctl/catalog")

	flagTests := []struct {
		name         string
		defaultValue string
	}{
		{"auth-provider", ""},
		{"scope", ""},
		{"username", ""},
		{"password-stdin", "false"},
		{"password", ""},
		{"write-registry-auth", "false"},
	}

	for _, tt := range flagTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := cmd.Flags().Lookup(tt.name)
			require.NotNil(t, f, "flag %q should exist", tt.name)
			assert.Equal(t, tt.defaultValue, f.DefValue)
		})
	}

	pwFlag := cmd.Flags().Lookup("password")
	require.NotNil(t, pwFlag)
	assert.NotEmpty(t, pwFlag.Deprecated, "--password must be marked deprecated in favor of --password-stdin")
	assert.True(t, pwFlag.Hidden)
}

func TestCommandLogin_RequiresExactlyOneArg(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLogin(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing required argument: <registry>")
}

func TestReadPassword_StdinSentinel(t *testing.T) {
	t.Parallel()

	opts := &LoginOptions{
		Password: "not-stdin",
	}
	password, err := readPassword(context.Background(), opts)
	require.NoError(t, err)
	assert.Equal(t, "not-stdin", password)
}

func TestReadPassword_NeitherPasswordNorStdin_NonTTY(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	opts := &LoginOptions{
		Password:  "",
		IOStreams: ioStreams,
	}
	_, err := readPassword(context.Background(), opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--password-stdin")
}

func TestReadPassword_InteractivePromptViaContextInput(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	in := input.NewWithTestResponses(ioStreams, settings.NewCliParams(), "prompted-secret")
	ctx := input.WithInput(context.Background(), in)

	password, err := readPassword(ctx, &LoginOptions{IOStreams: ioStreams})
	require.NoError(t, err)
	assert.Equal(t, "prompted-secret", password)
	assert.Contains(t, errBuf.String(), "Password: ")
}

func TestReadPassword_PasswordStdinFlag(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	ioStreams.In = io.NopCloser(strings.NewReader("stdin-flag-token\n"))

	opts := &LoginOptions{
		PasswordStdin: true,
		IOStreams:     ioStreams,
	}
	password, err := readPassword(context.Background(), opts)
	require.NoError(t, err)
	assert.Equal(t, "stdin-flag-token", password)
}

func TestReadPassword_RejectsBothPasswordAndPasswordStdin(t *testing.T) {
	t.Parallel()

	opts := &LoginOptions{
		Password:      "raw",
		PasswordStdin: true,
	}
	_, err := readPassword(context.Background(), opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot be used together")
}

func TestReadPassword_DirectPassword(t *testing.T) {
	t.Parallel()

	opts := &LoginOptions{
		Password: "my-secret-token",
	}
	password, err := readPassword(context.Background(), opts)
	require.NoError(t, err)
	assert.Equal(t, "my-secret-token", password)
}

func TestReadPassword_StdinViaIOStreams(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	ioStreams.In = io.NopCloser(strings.NewReader("secret-from-iostreams\n"))

	opts := &LoginOptions{
		Password:  stdinRef,
		IOStreams: ioStreams,
	}
	password, err := readPassword(context.Background(), opts)
	require.NoError(t, err)
	assert.Equal(t, "secret-from-iostreams", password)
}

func TestReadPassword_StdinEmpty(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	ioStreams.In = io.NopCloser(strings.NewReader(""))

	opts := &LoginOptions{
		Password:  stdinRef,
		IOStreams: ioStreams,
	}
	_, err := readPassword(context.Background(), opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "password from stdin is empty")
}

func TestReadPassword_CanceledContextReturnsCanceledWithoutStdinHint(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	ctx = input.WithInput(ctx, input.NewWithTestResponses(ioStreams, settings.NewCliParams(), "unused"))

	_, err := readPassword(ctx, &LoginOptions{
		Username:  "deployer",
		IOStreams: ioStreams,
		CliParams: settings.NewCliParams(),
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), "--password-stdin")
}

type blockingDeadlineReader struct {
	entered chan struct{}
	once    sync.Once
	mu      sync.Mutex
	unblock chan struct{}
}

func newBlockingDeadlineReader() *blockingDeadlineReader {
	return &blockingDeadlineReader{
		entered: make(chan struct{}),
		unblock: make(chan struct{}),
	}
}

func (r *blockingDeadlineReader) Read(_ []byte) (int, error) {
	r.once.Do(func() { close(r.entered) })
	r.mu.Lock()
	ch := r.unblock
	r.mu.Unlock()
	<-ch
	return 0, os.ErrDeadlineExceeded
}

func (r *blockingDeadlineReader) Close() error {
	return nil
}

func (r *blockingDeadlineReader) SetReadDeadline(dl time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !dl.IsZero() && !dl.After(time.Now()) {
		select {
		case <-r.unblock:
		default:
			close(r.unblock)
		}
	} else if dl.IsZero() {
		r.unblock = make(chan struct{})
	}
	return nil
}

func TestReadPassword_PasswordStdinUnblocksOnContextCancellation(t *testing.T) {
	t.Parallel()

	t.Run("deadline-capable reader cancels after entering blocking Read", func(t *testing.T) {
		t.Parallel()
		br := newBlockingDeadlineReader()
		ctx, cancel := context.WithCancel(context.Background())
		ioStreams, _, _ := terminal.NewTestIOStreams()
		ioStreams.In = br

		errCh := make(chan error, 1)
		go func() {
			_, err := readPassword(ctx, &LoginOptions{
				Username:      "deployer",
				PasswordStdin: true,
				IOStreams:     ioStreams,
				CliParams:     settings.NewCliParams(),
			})
			errCh <- err
		}()

		<-br.entered
		cancel()
		require.ErrorIs(t, <-errCh, context.Canceled)
	})

	t.Run("open OS pipe stops reading on cancel without closing or stealing subsequent bytes", func(t *testing.T) {
		t.Parallel()
		pr, pw, pipeErr := os.Pipe()
		require.NoError(t, pipeErr)
		t.Cleanup(func() {
			_ = pw.Close()
			_ = pr.Close()
		})

		ctx, cancel := context.WithCancel(context.Background())
		ioStreams, _, _ := terminal.NewTestIOStreams()
		ioStreams.In = pr

		errCh := make(chan error, 1)
		go func() {
			_, err := readPassword(ctx, &LoginOptions{
				Username:      "deployer",
				PasswordStdin: true,
				IOStreams:     ioStreams,
				CliParams:     settings.NewCliParams(),
			})
			errCh <- err
		}()

		// Allow readPassword to enter its blocking poll/read on the empty pipe.
		time.Sleep(150 * time.Millisecond)
		cancel()
		require.ErrorIs(t, <-errCh, context.Canceled)

		// Subsequent input written to the shared pipe must remain intact for the next reader.
		const nextMsg = "subsequent-shared-input\n"
		_, writeErr := pw.WriteString(nextMsg)
		require.NoError(t, writeErr)
		_ = pw.Close()

		got, readErr := io.ReadAll(pr)
		require.NoError(t, readErr)
		assert.Equal(t, nextMsg, string(got))
	})

	t.Run("oversized password-stdin fails with active cancelable context", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		ioStreams, _, _ := terminal.NewTestIOStreams()
		ioStreams.In = io.NopCloser(strings.NewReader(strings.Repeat("x", maxPasswordReadSize+1)))

		_, err := readPassword(ctx, &LoginOptions{
			Username:      "deployer",
			PasswordStdin: true,
			IOStreams:     ioStreams,
			CliParams:     settings.NewCliParams(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum size")
	})
}

func BenchmarkCommandLogin(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	b.ResetTimer()
	for b.Loop() {
		_ = CommandLogin(cliParams, ioStreams, "scafctl/catalog")
	}
}

// TestRunCatalogLogin_DirectCredentials tests the direct credential path via runCatalogLogin.
func TestRunCatalogLogin_DirectCredentials(t *testing.T) {
	fakeHome := t.TempDir()
	kcDir := filepath.Join(fakeHome, "Library", "Keychains")
	require.NoError(t, os.MkdirAll(kcDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kcDir, "login.keychain-db"), []byte{}, 0o600))
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	ctx := newCatalogTestCtx(t)

	opts := &LoginOptions{
		Registry: "ghcr.io",
		Username: "myuser",
		Password: "mypassword",
	}

	err := runCatalogLogin(ctx, opts)
	require.NoError(t, err)

	// Verify credential was stored. Use the same secrets backend to retrieve it.
	ss, err := secrets.New()
	require.NoError(t, err)
	store := catalog.NewNativeCredentialStoreWithSecretsStore(ss)
	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "myuser", cred.Username)
	assert.Equal(t, "mypassword", cred.Password)
}

// TestRunCatalogLogin_NoUsernameNoHandler tests runCatalogLogin when no
// username and no auto-detectable handler exist.
func TestRunCatalogLogin_NoUsernameNoHandler(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	opts := &LoginOptions{
		Registry: "private.example.io",
	}

	err := runCatalogLogin(ctx, opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no auth handler found")
}

// TestRunDirectCredentialLogin_Success tests successful direct credential login.
func TestRunDirectCredentialLogin_Success(t *testing.T) {
	fakeHome := t.TempDir()
	kcDir := filepath.Join(fakeHome, "Library", "Keychains")
	require.NoError(t, os.MkdirAll(kcDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kcDir, "login.keychain-db"), []byte{}, 0o600))
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	ctx := newCatalogTestCtx(t)
	w := writerFromCtx(ctx)

	opts := &LoginOptions{
		Registry: "quay.io",
		Username: "robot+deployer",
		Password: "secrettoken",
	}

	err := runDirectCredentialLogin(ctx, w, opts)
	require.NoError(t, err)

	store := catalog.NewNativeCredentialStore()
	cred, err := store.GetCredential("quay.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "robot+deployer", cred.Username)
}

// TestRunDirectCredentialLogin_BadPasswordConfig tests error when non-TTY stdin cannot prompt.
func TestRunDirectCredentialLogin_BadPasswordConfig(t *testing.T) {
	ctx := newCatalogTestCtx(t)
	w := writerFromCtx(ctx)
	ioStreams, _, _ := terminal.NewTestIOStreams()

	opts := &LoginOptions{
		Registry:  "quay.io",
		Username:  "user",
		IOStreams: ioStreams,
	}

	err := runDirectCredentialLogin(ctx, w, opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--password-stdin")
}

func TestRunCatalogLogin_PasswordStdinRequiresUsername(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	err := runCatalogLogin(ctx, &LoginOptions{
		Registry:      "quay.io",
		PasswordStdin: true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--username is required")
}

// TestRunAuthHandlerLogin_NoHandlerInferred tests the error path when no handler
// can be inferred for the registry and none is explicitly provided.
func TestRunAuthHandlerLogin_NoHandlerInferred(t *testing.T) {
	ctx := newCatalogTestCtx(t)
	w := writerFromCtx(ctx)

	opts := &LoginOptions{
		Registry:     "private.unknown-vendor.io",
		AuthProvider: "",
	}

	err := runAuthHandlerLogin(ctx, w, opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no auth handler found")
}

// TestRunAuthHandlerLogin_ExplicitHandlerNotRegistered tests the error path when a
// handler name is provided but the handler is not registered in the auth registry.
func TestRunAuthHandlerLogin_ExplicitHandlerNotRegistered(t *testing.T) {
	ctx := newCatalogTestCtx(t)
	w := writerFromCtx(ctx)

	opts := &LoginOptions{
		Registry:     "quay.io",
		AuthProvider: "quay",
	}

	err := runAuthHandlerLogin(ctx, w, opts)
	require.Error(t, err)
	// Should report that the auth handler is not available
	assert.Contains(t, err.Error(), "auth handler")
}

// TestRunAuthHandlerLogin_WithMockHandler tests successful auth handler login using
// an auth handler that is registered in the context via the catalog.
func TestRunAuthHandlerLogin_WithMockHandler(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	ctx := newCatalogTestCtx(t)

	// Register a mock handler in the auth registry
	mock := auth.NewMockHandler("quay")
	mock.GetTokenResult = &auth.Token{
		AccessToken: "fake-access-token",
		TokenType:   "Bearer",
	}

	ctx = configureAuthRegistry(ctx, t, mock)

	w := writerFromCtx(ctx)

	opts := &LoginOptions{
		Registry:     "quay.io",
		AuthProvider: "quay",
	}

	err := runAuthHandlerLogin(ctx, w, opts)
	require.NoError(t, err)

	// Verify credential stored
	store := catalog.NewNativeCredentialStore()
	cred, err := store.GetCredential("quay.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
}

// TestRunAuthHandlerLogin_InferredRegistryGHCR tests auto-detection of the github handler
// for ghcr.io. The handler is registered but returns an error when fetching the token.
func TestRunAuthHandlerLogin_InferredRegistryGHCR(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	mock := auth.NewMockHandler("github")
	mock.GetTokenErr = fmt.Errorf("token expired")

	registry := auth.NewRegistry()
	require.NoError(t, registry.Register(mock))
	ctx = auth.WithRegistry(ctx, registry)

	w := writerFromCtx(ctx)

	opts := &LoginOptions{
		Registry: "ghcr.io",
	}

	err := runAuthHandlerLogin(ctx, w, opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to bridge auth to registry")
}

func TestRunAuthHandlerLogin_ScopeAutoDetectedFromConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	ctx := newCatalogTestCtx(t)

	// Add catalog config with authScope to context
	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{
				Name:      "gcp-catalog",
				Type:      "oci",
				URL:       "oci://us-docker.pkg.dev/my-project/scafctl",
				AuthScope: "https://www.googleapis.com/auth/cloud-platform",
			},
		},
	}
	ctx = config.WithConfig(ctx, cfg)

	mock := auth.NewMockHandler("gcp")
	mock.GetTokenResult = &auth.Token{
		AccessToken: "fake-gcp-token",
		TokenType:   "Bearer",
	}
	mock.CapabilitiesValue = []auth.Capability{auth.CapScopesOnTokenRequest}

	ctx = configureAuthRegistry(ctx, t, mock)

	w := writerFromCtx(ctx)

	opts := &LoginOptions{
		Registry:     "us-docker.pkg.dev",
		AuthProvider: "gcp",
		// Scope intentionally empty -- should be auto-detected from config
	}

	err := runAuthHandlerLogin(ctx, w, opts)
	require.NoError(t, err)

	// Verify the scope was auto-detected and passed to the handler
	require.Len(t, mock.GetTokenCalls, 1)
	assert.Equal(t, "https://www.googleapis.com/auth/cloud-platform", mock.GetTokenCalls[0].Scope)
}

func TestRunAuthHandlerLogin_ExplicitScopeOverridesConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	ctx := newCatalogTestCtx(t)

	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{
				Name:      "gcp-catalog",
				Type:      "oci",
				URL:       "oci://us-docker.pkg.dev/my-project/scafctl",
				AuthScope: "https://www.googleapis.com/auth/cloud-platform",
			},
		},
	}
	ctx = config.WithConfig(ctx, cfg)

	mock := auth.NewMockHandler("gcp")
	mock.GetTokenResult = &auth.Token{
		AccessToken: "fake-gcp-token",
		TokenType:   "Bearer",
	}
	mock.CapabilitiesValue = []auth.Capability{auth.CapScopesOnTokenRequest}
	ctx = configureAuthRegistry(ctx, t, mock)
	w := writerFromCtx(ctx)

	opts := &LoginOptions{
		Registry:     "us-docker.pkg.dev",
		AuthProvider: "gcp",
		Scope:        "https://custom.scope/override",
	}

	err := runAuthHandlerLogin(ctx, w, opts)
	require.NoError(t, err)

	// Explicit --scope should take precedence over config authScope
	require.Len(t, mock.GetTokenCalls, 1)
	assert.Equal(t, "https://custom.scope/override", mock.GetTokenCalls[0].Scope)
}

func TestRunCatalogLogin_HonorsContextSecretStoreAndBinaryName(t *testing.T) {
	cfgHome := t.TempDir()
	dataHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", dataHome)

	t.Run("direct credentials use custom context secrets.Store and binaryName", func(t *testing.T) {
		mockStore := secrets.NewMockStore()
		ctx := secrets.WithStore(newCatalogTestCtx(t), mockStore)

		err := runCatalogLogin(ctx, &LoginOptions{
			BinaryName: "mycli",
			Registry:   "ghcr.io",
			Username:   "octocat",
			Password:   "ghp-secret-token",
		})
		require.NoError(t, err)

		gotSecret, err := mockStore.Get(ctx, "native-reg-ghcr.io")
		require.NoError(t, err)
		assert.Equal(t, "ghp-secret-token", string(gotSecret))

		regPath := filepath.Join(cfgHome, "mycli", "registries.json")
		raw, err := os.ReadFile(regPath)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "ghp-secret-token")

		_, defaultErr := os.Stat(filepath.Join(cfgHome, "scafctl", "registries.json"))
		assert.True(t, os.IsNotExist(defaultErr))
	})

	t.Run("auth handler bridge uses custom context secrets.Store and binaryName", func(t *testing.T) {
		mockStore := secrets.NewMockStore()
		ctx := secrets.WithStore(newCatalogTestCtx(t), mockStore)

		mockHandler := auth.NewMockHandler("quay")
		mockHandler.GetTokenResult = &auth.Token{
			AccessToken: "bridged-quay-secret",
			TokenType:   "Bearer",
		}
		ctx = configureAuthRegistry(ctx, t, mockHandler)

		err := runCatalogLogin(ctx, &LoginOptions{
			BinaryName:   "mycli",
			Registry:     "quay.io",
			AuthProvider: "quay",
		})
		require.NoError(t, err)

		gotSecret, err := mockStore.Get(ctx, "native-reg-quay.io")
		require.NoError(t, err)
		assert.Equal(t, "bridged-quay-secret", string(gotSecret))

		regPath := filepath.Join(cfgHome, "mycli", "registries.json")
		raw, err := os.ReadFile(regPath)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "bridged-quay-secret")
	})
}

func TestRunCatalogLogin_RequireSecureKeyringFailsClosed(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(func() { zkeyring.MockInit() })

	fakeHome := t.TempDir()
	cfgHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "")

	cfg := &config.Config{}
	cfg.Settings.RequireSecureKeyring = true
	ctx := config.WithConfig(newCatalogTestCtx(t), cfg)

	err := runCatalogLogin(ctx, &LoginOptions{
		BinaryName: "mycli",
		Registry:   "ghcr.io",
		Username:   "octocat",
		Password:   "should-never-hit-disk",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requireSecureKeyring")

	_, statErr := os.Stat(filepath.Join(cfgHome, "mycli", "registries.json"))
	assert.True(t, os.IsNotExist(statErr), "must not write plaintext credentials when requireSecureKeyring fails")

	mockHandler := auth.NewMockHandler("quay")
	mockHandler.GetTokenResult = &auth.Token{AccessToken: "bridged-token", TokenType: "Bearer"}
	ctxBridge := configureAuthRegistry(ctx, t, mockHandler)

	errBridge := runCatalogLogin(ctxBridge, &LoginOptions{
		BinaryName:   "mycli",
		Registry:     "quay.io",
		AuthProvider: "quay",
	})
	require.Error(t, errBridge)
	assert.Contains(t, errBridge.Error(), "requireSecureKeyring")
	_, statErr = os.Stat(filepath.Join(cfgHome, "mycli", "registries.json"))
	assert.True(t, os.IsNotExist(statErr))
}
