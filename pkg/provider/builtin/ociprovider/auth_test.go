// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package ociprovider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubCredentialResolver struct {
	token string
	err   error
	calls []spec.TokenRef
}

func (s *stubCredentialResolver) ResolveSecret(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (s *stubCredentialResolver) ResolveToken(_ context.Context, req spec.TokenRef) (string, error) {
	s.calls = append(s.calls, req)
	return s.token, s.err
}

type usernameAuthHandler struct {
	*auth.MockHandler
	staticUsername  string
	contextUsername string
}

func (u *usernameAuthHandler) RegistryUsername() string {
	return u.staticUsername
}

func (u *usernameAuthHandler) RegistryUsernameForContext(ctx context.Context) string {
	if p := auth.ProfileFromContext(ctx); p != "" && u.contextUsername != "" {
		return u.contextUsername + "-" + p
	}
	return u.contextUsername
}

func TestStaticKeychain_Resolve(t *testing.T) {
	tracker := redact.NewTracker()
	ctx := redact.WithTracker(context.Background(), tracker)
	kc := newStaticKeychain(ctx, "ghcr.io", "user", "secret-pass")

	t.Run("matching registry", func(t *testing.T) {
		reg, err := name.NewRegistry("ghcr.io")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		assert.NotEqual(t, authn.Anonymous, resolved)
		cfg, err := resolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "user", cfg.Username)
		assert.Equal(t, "secret-pass", cfg.Password)
		assert.Equal(t, "[REDACTED]", tracker.RedactString("secret-pass"))
	})

	t.Run("non-matching registry", func(t *testing.T) {
		reg, err := name.NewRegistry("ecr.io")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		assert.Equal(t, authn.Anonymous, resolved)
	})
}

func TestStaticKeychain_EmptyRegistry(t *testing.T) {
	kc := &staticKeychain{registry: "", auth: &authn.Basic{Username: "x", Password: "y"}}
	reg, err := name.NewRegistry("anything.io")
	require.NoError(t, err)
	resolved, err := kc.Resolve(reg)
	require.NoError(t, err)
	assert.Equal(t, authn.Anonymous, resolved)
}

func TestStaticKeychain_DockerIOAlias(t *testing.T) {
	kc := newStaticKeychain(context.Background(), "docker.io", "dockeruser", "dockerpass")
	reg, err := name.NewRegistry("index.docker.io")
	require.NoError(t, err)
	resolved, err := kc.Resolve(reg)
	require.NoError(t, err)
	cfg, err := resolved.Authorization()
	require.NoError(t, err)
	assert.Equal(t, "dockeruser", cfg.Username)
	assert.Equal(t, "dockerpass", cfg.Password)
}

func TestBuildKeychain_Modes(t *testing.T) {
	ops := NewMockOCIOps()
	ops.Tokens["github"] = "tok-github"

	t.Run("with credentials", func(t *testing.T) {
		tracker := redact.NewTracker()
		ctx := redact.WithTracker(context.Background(), tracker)
		kc := buildKeychain(ctx, ops, Settings{
			Registry: "ghcr.io",
			Username: "user",
			Password: "token-password",
		})
		assert.NotNil(t, kc)
		assert.Equal(t, "[REDACTED]", tracker.RedactString("token-password"))
	})

	t.Run("without credentials", func(t *testing.T) {
		kc := buildKeychain(context.Background(), ops, Settings{})
		assert.NotNil(t, kc)
	})

	t.Run("API mode disables scafctlKeychain and ambient docker keychain", func(t *testing.T) {
		tmpDir := t.TempDir()
		authFile := filepath.Join(tmpDir, "auth.json")
		creds := base64.StdEncoding.EncodeToString([]byte("ambient-user:ambient-pass"))
		dcBytes, err := json.Marshal(dockerConfig{
			Auths: map[string]dockerAuth{"registry.example.com": {Auth: creds}},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(authFile, dcBytes, 0o600))

		scafctlDir := filepath.Join(tmpDir, "scafctl")
		require.NoError(t, os.MkdirAll(scafctlDir, 0o750))
		rcBytes, err := json.Marshal(registriesConfig{
			Registries: map[string]registryEntry{
				"registry.example.com": {
					Username:          "ambient-user",
					ContainerAuthFile: authFile,
				},
			},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(scafctlDir, "registries.json"), rcBytes, 0o600))

		dockerDir := filepath.Join(tmpDir, ".docker")
		require.NoError(t, os.MkdirAll(dockerDir, 0o750))
		dockerBytes, err := json.Marshal(dockerConfig{
			Auths: map[string]dockerAuth{"docker-only.example.com": {Auth: creds}},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dockerDir, "config.json"), dockerBytes, 0o600))

		t.Setenv("XDG_CONFIG_HOME", tmpDir)
		t.Setenv("HOME", tmpDir)
		t.Setenv("DOCKER_CONFIG", dockerDir)

		ctx := runmode.WithMode(context.Background(), runmode.API)
		noAuthOps := NewMockOCIOps()
		kc := buildKeychain(ctx, noAuthOps, Settings{})

		reg1, err := name.NewRegistry("registry.example.com")
		require.NoError(t, err)
		res1, err := kc.Resolve(reg1)
		require.NoError(t, err)
		assert.Equal(t, authn.Anonymous, res1)

		reg2, err := name.NewRegistry("docker-only.example.com")
		require.NoError(t, err)
		res2, err := kc.Resolve(reg2)
		require.NoError(t, err)
		assert.Equal(t, authn.Anonymous, res2)
	})
}

func TestScafctlKeychain_Resolve(t *testing.T) {
	tmpDir := t.TempDir()

	authFile := filepath.Join(tmpDir, "auth.json")
	creds := base64.StdEncoding.EncodeToString([]byte("testuser:testtoken"))
	dc := dockerConfig{
		Auths: map[string]dockerAuth{
			"ghcr.io": {Auth: creds},
		},
	}
	data, err := json.Marshal(dc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(authFile, data, 0o600))

	scafctlDir := filepath.Join(tmpDir, "scafctl")
	require.NoError(t, os.MkdirAll(scafctlDir, 0o750))
	rc := registriesConfig{
		Registries: map[string]registryEntry{
			"ghcr.io": {
				Username:          "testuser",
				ContainerAuthFile: authFile,
			},
		},
	}
	data, err = json.Marshal(rc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(scafctlDir, "registries.json"), data, 0o600))

	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	t.Setenv("XDG_RUNTIME_DIR", "")

	tracker := redact.NewTracker()
	kc := &scafctlKeychain{ctx: redact.WithTracker(context.Background(), tracker)}

	t.Run("known registry returns credentials", func(t *testing.T) {
		reg, err := name.NewRegistry("ghcr.io")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		assert.NotEqual(t, authn.Anonymous, resolved)

		authCfg, err := resolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "testuser", authCfg.Username)
		assert.Equal(t, "testtoken", authCfg.Password)
		assert.Equal(t, "[REDACTED]", tracker.RedactString("testtoken"))
	})

	t.Run("unknown registry returns anonymous", func(t *testing.T) {
		reg, err := name.NewRegistry("registry.redhat.io")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		assert.Equal(t, authn.Anonymous, resolved)
	})

	t.Run("uses encrypted secrets store entry when present", func(t *testing.T) {
		store := secrets.NewMockStore()
		require.NoError(t, store.Set(context.Background(), "native-reg-docker.io", []byte("stored-secret")))

		rcDocker, err := json.Marshal(registriesConfig{
			Registries: map[string]registryEntry{
				"docker.io": {Username: "secret-user"},
			},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(scafctlDir, "registries.json"), rcDocker, 0o600))

		secretTracker := redact.NewTracker()
		sCtx := redact.WithTracker(secrets.WithStore(context.Background(), store), secretTracker)
		skc := &scafctlKeychain{ctx: sCtx}

		reg, err := name.NewRegistry("index.docker.io")
		require.NoError(t, err)
		resolved, err := skc.Resolve(reg)
		require.NoError(t, err)
		cfg, err := resolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "secret-user", cfg.Username)
		assert.Equal(t, "stored-secret", cfg.Password)
		assert.Equal(t, "[REDACTED]", secretTracker.RedactString("stored-secret"))
	})
}

func TestScafctlKeychain_NoConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/nonexistent/path")
	t.Setenv("USERPROFILE", "/nonexistent/home")
	t.Setenv("HOME", "/nonexistent/home")
	t.Setenv("XDG_RUNTIME_DIR", "")

	kc := &scafctlKeychain{}
	reg, err := name.NewRegistry("ghcr.io")
	require.NoError(t, err)
	resolved, err := kc.Resolve(reg)
	require.NoError(t, err)
	assert.Equal(t, authn.Anonymous, resolved)
}

func TestDetectAuthHandler(t *testing.T) {
	tests := []struct {
		registry string
		handler  string
		known    bool
	}{
		{"ghcr.io", "github", true},
		{"gcr.io", "gcp", true},
		{"us-docker.pkg.dev", "gcp", true},
		{"myacr.azurecr.io", "entra", true},
		{"default-route-openshift-image-registry.apps.cluster.example.com", "openshift", true},
		{"image-registry.openshift-image-registry.svc:5000", "openshift", true},
		{"registry.redhat.io", "", false},
		{"quay.io", "", false},
		{"docker.io", "", true},
		{"index.docker.io", "", true},
		{"registry-1.docker.io", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.registry, func(t *testing.T) {
			handler, known := detectAuthHandler(tt.registry)
			assert.Equal(t, tt.handler, handler)
			assert.Equal(t, tt.known, known)
		})
	}
}

func TestReadContainerAuth_InvalidBase64(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "auth.json")
	dc := dockerConfig{
		Auths: map[string]dockerAuth{
			"ghcr.io": {Auth: "not-valid-base64!!!"},
		},
	}
	data, err := json.Marshal(dc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(tmpFile, data, 0o600))

	resolved, err := readContainerAuth(tmpFile, "ghcr.io")
	assert.Error(t, err)
	assert.Nil(t, resolved)
}

func TestDefaultOps_ResolveAuthToken(t *testing.T) {
	ops := defaultOps{}

	t.Run("no registry or resolver returns errAuthUnavailable", func(t *testing.T) {
		_, err := ops.ResolveAuthToken(context.Background(), "github", "read:packages")
		assert.ErrorIs(t, err, errAuthUnavailable)
	})

	t.Run("resolves from auth.Registry with profile and scope capability", func(t *testing.T) {
		authReg := auth.NewRegistry()
		mockHandler := auth.NewMockHandler("github")
		mockHandler.CapabilitiesValue = []auth.Capability{auth.CapScopesOnTokenRequest}
		mockHandler.GetTokenResult = &auth.Token{
			AccessToken: "gho-secret-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		}
		require.NoError(t, authReg.Register(mockHandler))

		ctx := auth.WithRegistry(context.Background(), authReg)
		tok, err := ops.ResolveAuthToken(ctx, "github@work", "read:packages")
		require.NoError(t, err)
		assert.Equal(t, "gho-secret-token", tok)
		require.Len(t, mockHandler.GetTokenCalls, 1)
		assert.Equal(t, "read:packages", mockHandler.GetTokenCalls[0].Scope)
		assert.Equal(t, "work", mockHandler.LastContextProfile)
	})

	t.Run("clears scope when handler lacks CapScopesOnTokenRequest", func(t *testing.T) {
		authReg := auth.NewRegistry()
		mockHandler := auth.NewMockHandler("entra")
		mockHandler.CapabilitiesValue = []auth.Capability{auth.CapScopesOnLogin}
		mockHandler.GetTokenResult = &auth.Token{AccessToken: "entra-token"}
		require.NoError(t, authReg.Register(mockHandler))

		ctx := auth.WithRegistry(context.Background(), authReg)
		tok, err := ops.ResolveAuthToken(ctx, "entra", "ignored-scope")
		require.NoError(t, err)
		assert.Equal(t, "entra-token", tok)
		require.Len(t, mockHandler.GetTokenCalls, 1)
		assert.Empty(t, mockHandler.GetTokenCalls[0].Scope)
	})

	t.Run("rejects malformed handler profile syntax", func(t *testing.T) {
		authReg := auth.NewRegistry()
		ctx := auth.WithRegistry(context.Background(), authReg)
		_, err := ops.ResolveAuthToken(ctx, "@work", "")
		assert.Error(t, err)
		_, err = ops.ResolveAuthToken(ctx, "github@", "")
		assert.Error(t, err)
	})

	t.Run("falls back to spec.CredentialResolver", func(t *testing.T) {
		res := &stubCredentialResolver{token: "resolver-tok"}
		ctx := spec.WithCredentialResolver(context.Background(), res)
		tok, err := ops.ResolveAuthToken(ctx, "custom", "pull")
		require.NoError(t, err)
		assert.Equal(t, "resolver-tok", tok)
		require.Len(t, res.calls, 1)
		assert.Equal(t, "custom", res.calls[0].Handler)
		assert.Equal(t, "pull", res.calls[0].Scope)
	})
}

func TestHostKeychain_Resolve(t *testing.T) {
	t.Run("placeholder resolver emits symbolic token without calling ops", func(t *testing.T) {
		ops := NewMockOCIOps()
		ops.Tokens["github"] = "live-secret"
		ctx := spec.WithCredentialResolver(context.Background(), spec.PlaceholderCredentialResolver())
		kc := &hostKeychain{
			ctx:     ctx,
			ops:     ops,
			handler: "github",
		}
		reg, err := name.NewRegistry("ghcr.io")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		assert.Empty(t, ops.RecordedScopes)
		cfg, err := resolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "<redacted:tkn:github>", cfg.Password)
	})

	t.Run("explicit handler surfaces error when ops fails", func(t *testing.T) {
		ops := NewMockOCIOps()
		ops.TokenErr = errors.New("token expired")
		kc := &hostKeychain{
			ctx:     context.Background(),
			ops:     ops,
			handler: "github",
			scope:   "read:packages",
		}
		reg, err := name.NewRegistry("ghcr.io")
		require.NoError(t, err)
		_, err = kc.Resolve(reg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "host auth broker")
	})

	t.Run("no auth registry falls back to anonymous", func(t *testing.T) {
		kc := &hostKeychain{
			ctx:     context.Background(),
			ops:     defaultOps{},
			handler: "github",
		}
		reg, err := name.NewRegistry("ghcr.io")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		assert.Equal(t, authn.Anonymous, resolved)
	})

	t.Run("uses handler RegistryUsernameForContext and tracks token", func(t *testing.T) {
		authReg := auth.NewRegistry()
		mockHandler := auth.NewMockHandler("myoauth")
		mockHandler.GetTokenResult = &auth.Token{AccessToken: "live-bearer-secret"}
		uh := &usernameAuthHandler{
			MockHandler:     mockHandler,
			contextUsername: "svc-user",
		}
		require.NoError(t, authReg.Register(uh))

		tracker := redact.NewTracker()
		ctx := redact.WithTracker(auth.WithRegistry(context.Background(), authReg), tracker)
		cfg := &config.Config{
			Auth: config.GlobalAuthConfig{
				CustomOAuth2: []config.CustomOAuth2Config{
					{Name: "myoauth", Registry: "registry.internal.example", RegistryUsername: "$oauthtoken"},
				},
			},
		}
		ctx = config.WithConfig(ctx, cfg)

		kc := &hostKeychain{
			ctx:   ctx,
			ops:   defaultOps{},
			isAPI: true,
		}
		reg, err := name.NewRegistry("registry.internal.example")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		authCfg, err := resolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "svc-user", authCfg.Username)
		assert.Equal(t, "live-bearer-secret", authCfg.Password)
		assert.Equal(t, "[REDACTED]", tracker.RedactString("live-bearer-secret"))
	})

	t.Run("API mode disables OpenShift hostname inference and unconfigured handler fallback", func(t *testing.T) {
		ops := NewMockOCIOps()
		ops.Tokens["openshift"] = "cluster-token-should-not-leak"
		ops.Tokens["attacker.example"] = "host-token-should-not-leak"

		apiCtx := runmode.WithMode(context.Background(), runmode.API)
		kc := &hostKeychain{
			ctx:   apiCtx,
			ops:   ops,
			isAPI: true,
		}

		for _, host := range []string{
			"default-route-openshift-image-registry.attacker.example",
			"image-registry.openshift-image-registry.svc:5000",
			"attacker.example",
		} {
			reg, err := name.NewRegistry(host)
			require.NoError(t, err)
			resolved, err := kc.Resolve(reg)
			require.NoError(t, err)
			assert.Equal(t, authn.Anonymous, resolved, "host %s must stay anonymous in API mode", host)
		}
		assert.Empty(t, ops.RecordedScopes)

		// CLI mode keeps OpenShift hostname inference for pkg/catalog parity.
		cliKC := &hostKeychain{
			ctx: context.Background(),
			ops: ops,
		}
		cliReg, err := name.NewRegistry("default-route-openshift-image-registry.apps.cluster.example.com")
		require.NoError(t, err)
		cliResolved, err := cliKC.Resolve(cliReg)
		require.NoError(t, err)
		cfg, err := cliResolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "cluster-token-should-not-leak", cfg.Password)

		// API mode allows explicit handler configuration or customOAuth2 mapping.
		explicitKC := &hostKeychain{
			ctx:     apiCtx,
			ops:     ops,
			handler: "openshift",
			isAPI:   true,
		}
		expResolved, err := explicitKC.Resolve(cliReg)
		require.NoError(t, err)
		expCfg, err := expResolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "cluster-token-should-not-leak", expCfg.Password)

		mappedCtx := config.WithConfig(apiCtx, &config.Config{
			Auth: config.GlobalAuthConfig{
				CustomOAuth2: []config.CustomOAuth2Config{
					{Name: "openshift", Registry: "default-route-openshift-image-registry.apps.cluster.example.com"},
				},
			},
		})
		mappedKC := &hostKeychain{
			ctx:   mappedCtx,
			ops:   ops,
			isAPI: true,
		}
		mapResolved, err := mappedKC.Resolve(cliReg)
		require.NoError(t, err)
		mapCfg, err := mapResolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "cluster-token-should-not-leak", mapCfg.Password)
	})
}

func TestDefaultScopeForHandler(t *testing.T) {
	assert.Equal(t, "read:packages,write:packages", defaultScopeForHandler("github"))
	assert.Equal(t, "https://www.googleapis.com/auth/cloud-platform", defaultScopeForHandler("gcp"))
	assert.Empty(t, defaultScopeForHandler("unknown"))
}

func TestConfigPath_XDGOverride(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/custom/config")
	assert.Equal(t, filepath.Join("/custom/config", "scafctl", "registries.json"), configPath("scafctl", "registries.json"))
	assert.Equal(t, filepath.Join("/custom/config", "mycli", "registries.json"), configPath("mycli", "registries.json"))
	assert.Equal(t, filepath.Join("/custom/config", "scafctl", "registries.json"), configPath("../evil", "registries.json"))
	assert.Empty(t, configPath("mycli", "../secret"))
	assert.Empty(t, configPath("mycli", ""))
}

func TestConfigPath_HomeFallback(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("LOCALAPPDATA", "")

	base := paths.ConfigHome()
	assert.Equal(t, filepath.Join(base, "scafctl", "registries.json"), configPath("", "registries.json"))
	assert.Equal(t, filepath.Join(base, "mycli", "config.yaml"), configPath("mycli", "config.yaml"))
}

func TestSanitizeBinaryName(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty defaults to scafctl", "", "scafctl"},
		{"whitespace only defaults to scafctl", "   \t\n ", "scafctl"},
		{"default name preserved", "scafctl", "scafctl"},
		{"embedder name preserved", "mycli", "mycli"},
		{"surrounding whitespace trimmed", "  mycli  ", "mycli"},
		{"allowed punctuation", "my-cli_v2.1", "my-cli_v2.1"},
		{"max length 64 allowed", strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{"length 65 rejected", strings.Repeat("a", 65), "scafctl"},
		{"leading dot rejected", ".hidden", "scafctl"},
		{"leading dash rejected", "-flag", "scafctl"},
		{"dot-dot rejected", "..", "scafctl"},
		{"embedded dot-dot rejected", "my..cli", "scafctl"},
		{"unix traversal rejected", "../evil", "scafctl"},
		{"windows traversal rejected", `..\evil`, "scafctl"},
		{"forward slash rejected", "a/b", "scafctl"},
		{"backslash rejected", `a\b`, "scafctl"},
		{"space in middle rejected", "my cli", "scafctl"},
		{"null byte rejected", "my\x00cli", "scafctl"},
		{"special symbol rejected", "my$cli", "scafctl"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, sanitizeBinaryName(tt.input))
		})
	}
}

func TestCandidateConfigApps(t *testing.T) {
	assert.Equal(t, []string{"scafctl"}, candidateConfigApps(""))
	assert.Equal(t, []string{"scafctl"}, candidateConfigApps("scafctl"))
	assert.Equal(t, []string{"scafctl"}, candidateConfigApps("../evil"))
	assert.Equal(t, []string{"mycli", "scafctl"}, candidateConfigApps("mycli"))
	assert.Equal(t, []string{"mycli", "scafctl"}, candidateConfigApps("  mycli  "))
}

func TestResolveEffectiveBinaryName_AndSettings(t *testing.T) {
	t.Run("prefers configured then settings context then paths context", func(t *testing.T) {
		ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "ctxcli"})
		ctx = paths.WithAppName(ctx, "pathcli")

		assert.Equal(t, "explicitcli", resolveEffectiveBinaryName(ctx, "explicitcli"))
		assert.Equal(t, "ctxcli", resolveEffectiveBinaryName(ctx, ""))

		onlyPathCtx := paths.WithAppName(context.Background(), "pathcli")
		assert.Equal(t, "pathcli", resolveEffectiveBinaryName(onlyPathCtx, ""))
	})

	t.Run("execution settings merge into effectiveSettings", func(t *testing.T) {
		p := New(WithSettings(Settings{Registry: "base.example.com", Username: "baseuser"}))
		raw := map[string]json.RawMessage{
			"oci": json.RawMessage(`{"password":"ctx-password","insecure":true}`),
		}
		ctx := provider.WithExecutionSettings(
			settings.IntoContext(context.Background(), &settings.Run{BinaryName: "embedcli"}),
			raw,
		)
		eff := p.effectiveSettings(ctx)
		assert.Equal(t, "embedcli", eff.BinaryName)
		assert.Equal(t, "base.example.com", eff.Registry)
		assert.Equal(t, "baseuser", eff.Username)
		assert.Equal(t, "ctx-password", eff.Password)
		assert.True(t, eff.Insecure)
	})
}

func TestLoadRegistriesConfig_EdgeCases(t *testing.T) {
	t.Run("malformed JSON returns error", func(t *testing.T) {
		tmpDir := t.TempDir()
		scafctlDir := filepath.Join(tmpDir, "scafctl")
		require.NoError(t, os.MkdirAll(scafctlDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(scafctlDir, "registries.json"), []byte("{invalid"), 0o600))
		t.Setenv("XDG_CONFIG_HOME", tmpDir)

		cfg, err := loadRegistriesConfig("")
		require.Error(t, err)
		assert.Nil(t, cfg)
	})

	t.Run("empty registries map returns error", func(t *testing.T) {
		tmpDir := t.TempDir()
		scafctlDir := filepath.Join(tmpDir, "scafctl")
		require.NoError(t, os.MkdirAll(scafctlDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(scafctlDir, "registries.json"), []byte(`{"registries":{}}`), 0o600))
		t.Setenv("XDG_CONFIG_HOME", tmpDir)

		cfg, err := loadRegistriesConfig("")
		require.Error(t, err)
		assert.Nil(t, cfg)
	})

	t.Run("embedder binary name resolves first and falls back to scafctl", func(t *testing.T) {
		tmpDir := t.TempDir()
		mycliDir := filepath.Join(tmpDir, "mycli")
		scafctlDir := filepath.Join(tmpDir, "scafctl")
		require.NoError(t, os.MkdirAll(mycliDir, 0o750))
		require.NoError(t, os.MkdirAll(scafctlDir, 0o750))

		require.NoError(t, os.WriteFile(
			filepath.Join(mycliDir, "registries.json"),
			[]byte(`{"registries":{"ghcr.io":{"username":"mycli-user"},"primary.example.com":{"username":"primary-user"}}}`),
			0o600,
		))
		require.NoError(t, os.WriteFile(
			filepath.Join(scafctlDir, "registries.json"),
			[]byte(`{"registries":{"ghcr.io":{"username":"scafctl-user"},"fallback.example.com":{"username":"fallback-user"}}}`),
			0o600,
		))
		t.Setenv("XDG_CONFIG_HOME", tmpDir)

		cfg, err := loadRegistriesConfig("mycli")
		require.NoError(t, err)
		assert.Equal(t, "mycli-user", cfg.Registries["ghcr.io"].Username)
		assert.Equal(t, "primary-user", cfg.Registries["primary.example.com"].Username)
		assert.Equal(t, "fallback-user", cfg.Registries["fallback.example.com"].Username)
	})
}

func TestScafctlKeychain_EmbedderBinaryPrecedenceAndFallback(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	t.Setenv("XDG_RUNTIME_DIR", "")

	writeAuth := func(filename, registry, user, pass string) string {
		p := filepath.Join(tmpDir, filename)
		creds := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		data, err := json.Marshal(dockerConfig{
			Auths: map[string]dockerAuth{registry: {Auth: creds}},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(p, data, 0o600))
		return p
	}

	mycliAuth := writeAuth("mycli-auth.json", "ghcr.io", "mycli-user", "mycli-token")
	scafctlAuth := writeAuth("scafctl-auth.json", "ghcr.io", "scafctl-user", "scafctl-token")
	fallbackAuth := writeAuth("fallback-auth.json", "registry.example.com", "fallback-user", "fallback-token")

	mycliDir := filepath.Join(tmpDir, "mycli")
	scafctlDir := filepath.Join(tmpDir, "scafctl")
	require.NoError(t, os.MkdirAll(mycliDir, 0o750))
	require.NoError(t, os.MkdirAll(scafctlDir, 0o750))

	mycliRC, err := json.Marshal(registriesConfig{
		Registries: map[string]registryEntry{
			"ghcr.io": {Username: "mycli-user", ContainerAuthFile: mycliAuth},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(mycliDir, "registries.json"), mycliRC, 0o600))

	scafctlRC, err := json.Marshal(registriesConfig{
		Registries: map[string]registryEntry{
			"ghcr.io":              {Username: "scafctl-user", ContainerAuthFile: scafctlAuth},
			"registry.example.com": {Username: "fallback-user", ContainerAuthFile: fallbackAuth},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(scafctlDir, "registries.json"), scafctlRC, 0o600))

	kc := &scafctlKeychain{binaryName: "mycli"}

	t.Run("prefers embedder registries.json over scafctl", func(t *testing.T) {
		reg, err := name.NewRegistry("ghcr.io")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		cfg, err := resolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "mycli-user", cfg.Username)
		assert.Equal(t, "mycli-token", cfg.Password)
	})

	t.Run("falls back to scafctl registries.json when registry absent in embedder config", func(t *testing.T) {
		reg, err := name.NewRegistry("registry.example.com")
		require.NoError(t, err)
		resolved, err := kc.Resolve(reg)
		require.NoError(t, err)
		cfg, err := resolved.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "fallback-user", cfg.Username)
		assert.Equal(t, "fallback-token", cfg.Password)
	})
}

func TestLookupRegistryHandler(t *testing.T) {
	tmpDir := t.TempDir()
	scafctlDir := filepath.Join(tmpDir, "scafctl")
	require.NoError(t, os.MkdirAll(scafctlDir, 0o750))

	configYAML := `auth:
  customOAuth2:
    - name: custom-registry
      registry: registry.example.com
      registryUsername: $oauthtoken
    - name: harbor-registry
      registry: harbor.example.com
      registryUsername: robot$ci
`
	require.NoError(t, os.WriteFile(filepath.Join(scafctlDir, "config.yaml"), []byte(configYAML), 0o600))
	t.Setenv("XDG_CONFIG_HOME", tmpDir)

	t.Run("known custom registry from disk", func(t *testing.T) {
		mapping := lookupRegistryHandler(context.Background(), "", "registry.example.com", false)
		require.NotNil(t, mapping)
		assert.Equal(t, "custom-registry", mapping.Handler)
		assert.Equal(t, "$oauthtoken", mapping.Username)
	})

	t.Run("API mode skips disk config.yaml", func(t *testing.T) {
		mapping := lookupRegistryHandler(context.Background(), "", "registry.example.com", true)
		assert.Nil(t, mapping)
	})

	t.Run("API mode reads context config.Config", func(t *testing.T) {
		ctx := config.WithConfig(context.Background(), &config.Config{
			Auth: config.GlobalAuthConfig{
				CustomOAuth2: []config.CustomOAuth2Config{
					{Name: "ctx-handler", Registry: "ctx.example.com", RegistryUsername: "ctx-user"},
				},
			},
		})
		mapping := lookupRegistryHandler(ctx, "", "ctx.example.com", true)
		require.NotNil(t, mapping)
		assert.Equal(t, "ctx-handler", mapping.Handler)
		assert.Equal(t, "ctx-user", mapping.Username)
	})

	t.Run("embedder config.yaml takes precedence and falls back to scafctl", func(t *testing.T) {
		mycliDir := filepath.Join(tmpDir, "mycli")
		require.NoError(t, os.MkdirAll(mycliDir, 0o750))
		mycliYAML := `auth:
  customOAuth2:
    - name: mycli-handler
      registry: registry.example.com
      registryUsername: mycli-user
`
		require.NoError(t, os.WriteFile(filepath.Join(mycliDir, "config.yaml"), []byte(mycliYAML), 0o600))

		mapping := lookupRegistryHandler(context.Background(), "mycli", "registry.example.com", false)
		require.NotNil(t, mapping)
		assert.Equal(t, "mycli-handler", mapping.Handler)
		assert.Equal(t, "mycli-user", mapping.Username)

		fallback := lookupRegistryHandler(context.Background(), "mycli", "harbor.example.com", false)
		require.NotNil(t, fallback)
		assert.Equal(t, "harbor-registry", fallback.Handler)
		assert.Equal(t, "robot$ci", fallback.Username)
	})
}

func TestDefaultOps_Transport(t *testing.T) {
	ops := defaultOps{}

	t.Run("nil in CLI mode", func(t *testing.T) {
		assert.Nil(t, ops.Transport(context.Background()))
	})

	t.Run("enforces AllowedUpstreamHosts in API mode", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		ctx := runmode.WithMode(context.Background(), runmode.API)
		ctx = config.WithConfig(ctx, &config.Config{
			APIServer: config.APIServerConfig{
				Sandbox: config.APISandboxConfig{
					AllowedUpstreamHosts: []string{"allowed.example.com"},
				},
			},
		})
		rt := ops.Transport(ctx)
		require.NotNil(t, rt)

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v2/", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not in apiServer.sandbox.allowedUpstreamHosts")
	})
}

func TestEffectiveSettings_NestedInsecureOverride(t *testing.T) {
	p := New(WithSettings(Settings{
		Insecure: true,
		Registry: "initial.example.com",
	}))

	t.Run("nested oci.insecure false overrides Insecure true", func(t *testing.T) {
		ctx := provider.WithExecutionSettings(context.Background(), map[string]json.RawMessage{
			"oci": json.RawMessage(`{"insecure": false}`),
		})
		cfg := p.effectiveSettings(ctx)
		assert.False(t, cfg.Insecure)
		assert.Equal(t, "initial.example.com", cfg.Registry)
	})

	t.Run("omitted nested insecure preserves Insecure true", func(t *testing.T) {
		ctx := provider.WithExecutionSettings(context.Background(), map[string]json.RawMessage{
			"oci": json.RawMessage(`{"registry": "override.example.com"}`),
		})
		cfg := p.effectiveSettings(ctx)
		assert.True(t, cfg.Insecure)
		assert.Equal(t, "override.example.com", cfg.Registry)
	})
}

func TestTrackingKeychain_DockerAndTokens(t *testing.T) {
	t.Run("tracks password from docker config.json and redacts in registry error", func(t *testing.T) {
		secret := "docker-secret-token-xyz"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v2/" {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, pass, _ := r.BasicAuth()
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"errors":[{"code":"DENIED","message":"bad creds %s"}]}`, pass)
		}))
		defer srv.Close()

		regHost := strings.TrimPrefix(srv.URL, "http://")
		tmpDir := t.TempDir()
		dockerDir := filepath.Join(tmpDir, ".docker")
		require.NoError(t, os.MkdirAll(dockerDir, 0o750))
		creds := base64.StdEncoding.EncodeToString([]byte("docker-user:" + secret))
		dcBytes, err := json.Marshal(dockerConfig{
			Auths: map[string]dockerAuth{regHost: {Auth: creds}},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dockerDir, "config.json"), dcBytes, 0o600))

		t.Setenv("HOME", tmpDir)
		t.Setenv("XDG_CONFIG_HOME", tmpDir)
		t.Setenv("DOCKER_CONFIG", dockerDir)

		tracker := redact.NewTracker()
		ctx := redact.WithTracker(context.Background(), tracker)
		p := New()

		_, err = p.Execute(ctx, map[string]any{
			"operation": OpDigest,
			"ref":       regHost + "/org/private:v1",
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), secret)
		assert.Contains(t, err.Error(), "[REDACTED]")
	})

	t.Run("tracks Password, IdentityToken, and RegistryToken on wrapped authenticator", func(t *testing.T) {
		tracker := redact.NewTracker()
		ctx, sc := withSecretCollector(redact.WithTracker(context.Background(), tracker))

		inner := &staticAuthMock{
			cfg: &authn.AuthConfig{
				Username:      "u",
				Password:      "pw-long-secret",
				IdentityToken: "id-long-secret",
				RegistryToken: "reg-long-secret",
			},
		}
		wrapped := &trackingAuthenticator{ctx: ctx, inner: inner}
		got, err := wrapped.Authorization()
		require.NoError(t, err)
		assert.Equal(t, "u", got.Username)
		assert.Equal(t, "[REDACTED]", tracker.RedactString("pw-long-secret"))
		assert.Equal(t, "[REDACTED]", tracker.RedactString("id-long-secret"))
		assert.Equal(t, "[REDACTED]", tracker.RedactString("reg-long-secret"))
		assert.Equal(t, "[REDACTED]", tracker.RedactString(base64.StdEncoding.EncodeToString([]byte("u:pw-long-secret"))))
		assert.Len(t, sc.snapshot(), 4)
	})
}

type staticAuthMock struct {
	cfg *authn.AuthConfig
}

func (s *staticAuthMock) Authorization() (*authn.AuthConfig, error) {
	return s.cfg, nil
}

func TestExecute_ShortAndNumericPasswordRedaction(t *testing.T) {
	for _, shortSecret := range []string{"123", "ab"} {
		t.Run("redacts short password "+shortSecret, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v2/" {
					w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, pass, _ := r.BasicAuth()
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprintf(w, `{"errors":[{"code":"DENIED","message":"rejected secret %s"}]}`, pass)
			}))
			defer srv.Close()

			regHost := strings.TrimPrefix(srv.URL, "http://")
			p := New(WithSettings(Settings{
				Registry: regHost,
				Username: "user",
				Password: shortSecret,
			}))

			_, err := p.Execute(context.Background(), map[string]any{
				"operation": OpDigest,
				"ref":       regHost + "/org/private:v1",
			})
			require.Error(t, err)
			assert.NotContains(t, err.Error(), shortSecret)
			assert.Contains(t, err.Error(), "[REDACTED]")
		})
	}

	t.Run("marks dynamically acquired short credentials for public output scrubbing on success", func(t *testing.T) {
		shortSecret := "123"
		innerReg := registry.New()
		authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, pass, ok := r.BasicAuth()
			if !ok || user != "valid-user" || pass != shortSecret {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			innerReg.ServeHTTP(w, r)
		}))
		defer authSrv.Close()

		regHost := strings.TrimPrefix(authSrv.URL, "http://")
		tmpDir := t.TempDir()
		dockerDir := filepath.Join(tmpDir, ".docker")
		require.NoError(t, os.MkdirAll(dockerDir, 0o700))
		creds := base64.StdEncoding.EncodeToString([]byte("valid-user:" + shortSecret))
		dcBytes, err := json.Marshal(dockerConfig{
			Auths: map[string]dockerAuth{regHost: {Auth: creds}},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dockerDir, "config.json"), dcBytes, 0o600))

		t.Setenv("HOME", tmpDir)
		t.Setenv("XDG_CONFIG_HOME", tmpDir)
		t.Setenv("DOCKER_CONFIG", dockerDir)

		p := New()
		seedLayer := filepath.Join(tmpDir, "seed.txt")
		require.NoError(t, os.WriteFile(seedLayer, []byte("seed"), 0o600))
		_, err = p.Execute(context.Background(), map[string]any{
			"operation":   OpMutate,
			"ref":         "scratch",
			"dst":         regHost + "/org/cfg:v1",
			"layers":      []any{seedLayer},
			"labels":      map[string]any{"echo": "secret=" + shortSecret},
			"annotations": map[string]any{"echo": "secret=" + shortSecret},
		})
		require.NoError(t, err)

		for _, op := range []string{OpConfig, OpManifest} {
			tracker := redact.NewTracker()
			ctx, rec := provider.WithSensitiveOutputRecorder(redact.WithTracker(context.Background(), tracker))
			out, err := p.Execute(ctx, map[string]any{
				"operation": op,
				"ref":       regHost + "/org/cfg:v1",
			})
			require.NoError(t, err)

			sensitive, vals := rec.Snapshot()
			assert.True(t, sensitive)
			assert.Contains(t, vals, shortSecret)

			scrubbed := provider.ScrubPublicOutput(out.Data, sensitive, vals, tracker)
			encoded, err := json.Marshal(scrubbed)
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), shortSecret)
			assert.Contains(t, string(encoded), "[REDACTED]")
		}
	})

	t.Run("redacts JSON-escaped quoted and backslash credentials from public config and manifest output", func(t *testing.T) {
		escapedSecret := `pw"with\slash<tag>`
		innerReg := registry.New()
		authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, pass, ok := r.BasicAuth()
			if !ok || user != "valid-user" || pass != escapedSecret {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			innerReg.ServeHTTP(w, r)
		}))
		defer authSrv.Close()

		regHost := strings.TrimPrefix(authSrv.URL, "http://")
		tmpDir := t.TempDir()
		dockerDir := filepath.Join(tmpDir, ".docker")
		require.NoError(t, os.MkdirAll(dockerDir, 0o700))
		creds := base64.StdEncoding.EncodeToString([]byte("valid-user:" + escapedSecret))
		dcBytes, err := json.Marshal(dockerConfig{
			Auths: map[string]dockerAuth{regHost: {Auth: creds}},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dockerDir, "config.json"), dcBytes, 0o600))

		t.Setenv("HOME", tmpDir)
		t.Setenv("XDG_CONFIG_HOME", tmpDir)
		t.Setenv("DOCKER_CONFIG", dockerDir)

		p := New()
		seedLayer := filepath.Join(tmpDir, "seed.txt")
		require.NoError(t, os.WriteFile(seedLayer, []byte("seed"), 0o600))
		_, err = p.Execute(context.Background(), map[string]any{
			"operation":   OpMutate,
			"ref":         "scratch",
			"dst":         regHost + "/org/escaped-cfg:v1",
			"layers":      []any{seedLayer},
			"labels":      map[string]any{"echo": "secret=" + escapedSecret},
			"annotations": map[string]any{"echo": "secret=" + escapedSecret},
		})
		require.NoError(t, err)

		for _, op := range []string{OpConfig, OpManifest} {
			tracker := redact.NewTracker()
			ctx, rec := provider.WithSensitiveOutputRecorder(redact.WithTracker(context.Background(), tracker))
			out, err := p.Execute(ctx, map[string]any{
				"operation": op,
				"ref":       regHost + "/org/escaped-cfg:v1",
			})
			require.NoError(t, err)

			sensitive, vals := rec.Snapshot()
			assert.True(t, sensitive)

			scrubbed := provider.ScrubPublicOutput(out.Data, sensitive, vals, tracker)
			encoded, err := json.Marshal(scrubbed)
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), `with\\slash`)
			assert.NotContains(t, string(encoded), `pw\"with`)
			assert.NotContains(t, string(encoded), `u003ctag`)
			assert.Contains(t, string(encoded), "[REDACTED]")
		}
	})
}

func TestTrackingRoundTripper_BearerExchangeAndRefreshRedaction(t *testing.T) {
	for _, exchangedToken := range []string{"minted-bearer-token-abc", "b9"} {
		t.Run("redacts exchanged bearer token "+exchangedToken, func(t *testing.T) {
			refreshedToken := exchangedToken + "-refreshed"
			var srvURL string
			tokenCalls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/":
					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="registry",scope="repository:org/private:pull"`, srvURL))
					w.WriteHeader(http.StatusUnauthorized)
				case "/token":
					tokenCalls++
					tok := exchangedToken
					if tokenCalls > 1 {
						tok = refreshedToken
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"token":%q}`, tok)
				default:
					authHeader := r.Header.Get("Authorization")
					if authHeader == "Bearer "+exchangedToken {
						w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="registry",scope="repository:org/private:pull",error="invalid_token"`, srvURL))
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprintf(w, `{"errors":[{"code":"DENIED","message":"echoed %s"}]}`, strings.TrimPrefix(authHeader, "Bearer "))
				}
			}))
			defer srv.Close()
			srvURL = srv.URL

			regHost := strings.TrimPrefix(srv.URL, "http://")
			p := New(WithSettings(Settings{
				Registry: regHost,
				Username: "user",
				Password: "initial-password-1234",
			}))

			tracker := redact.NewTracker()
			ctx, rec := provider.WithSensitiveOutputRecorder(redact.WithTracker(context.Background(), tracker))
			_, err := p.Execute(ctx, map[string]any{
				"operation": OpDigest,
				"ref":       regHost + "/org/private:v1",
			})
			require.Error(t, err)
			assert.NotContains(t, err.Error(), exchangedToken)
			assert.NotContains(t, err.Error(), refreshedToken)
			assert.Contains(t, err.Error(), "[REDACTED]")

			sensitive, vals := rec.Snapshot()
			assert.True(t, sensitive)
			assert.Contains(t, vals, exchangedToken)
			assert.Contains(t, vals, refreshedToken)
		})
	}
}

func TestTrackingRoundTripper_BasicHeaderEchoRedaction(t *testing.T) {
	const (
		user = "registry-bot"
		pass = "basic-secret-pw-99"
	)
	expectedEncoded := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))

	t.Run("redacts echoed Basic credential in diagnostic errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"errors":[{"code":"DENIED","message":"received %s"}]}`, authHeader)
		}))
		defer srv.Close()

		regHost := strings.TrimPrefix(srv.URL, "http://")
		p := New(WithSettings(Settings{
			Registry: regHost,
			Username: user,
			Password: pass,
		}))

		tracker := redact.NewTracker()
		ctx, rec := provider.WithSensitiveOutputRecorder(redact.WithTracker(context.Background(), tracker))
		_, err := p.Execute(ctx, map[string]any{
			"operation": OpDigest,
			"ref":       regHost + "/org/private:v1",
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), expectedEncoded)
		assert.NotContains(t, err.Error(), pass)
		assert.Contains(t, err.Error(), "[REDACTED]")

		sensitive, vals := rec.Snapshot()
		assert.True(t, sensitive)
		assert.Contains(t, vals, expectedEncoded)
		assert.Contains(t, vals, pass)
	})

	t.Run("tracks Basic header sent without pre-populated AuthConfig", func(t *testing.T) {
		inner := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       http.NoBody,
				Header:     make(http.Header),
			}, nil
		})
		tracker := redact.NewTracker()
		ctx, rec := provider.WithSensitiveOutputRecorder(redact.WithTracker(context.Background(), tracker))
		rt := newTrackingRoundTripper(ctx, inner)

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://registry.example.com/v2/", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Basic "+expectedEncoded)

		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())

		assert.Equal(t, "Authorization: Basic [REDACTED]", tracker.RedactString("Authorization: Basic "+expectedEncoded))
		assert.Equal(t, "[REDACTED]", tracker.RedactString(expectedEncoded))
		assert.Equal(t, "[REDACTED]", tracker.RedactString(pass))

		sensitive, vals := rec.Snapshot()
		assert.True(t, sensitive)
		assert.Contains(t, vals, expectedEncoded)
		assert.Contains(t, vals, pass)

		scrubbed := provider.ScrubPublicOutput(map[string]any{
			"manifest": "Authorization: Basic " + expectedEncoded,
		}, sensitive, vals, tracker)
		assert.NotContains(t, scrubbed.(map[string]any)["manifest"], expectedEncoded)
		assert.Contains(t, scrubbed.(map[string]any)["manifest"], "[REDACTED]")
	})

	t.Run("empty-password Basic and unpadded RawStdEncoding headers", func(t *testing.T) {
		inner := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       http.NoBody,
				Header:     make(http.Header),
			}, nil
		})

		emptyPassEncoded := base64.StdEncoding.EncodeToString([]byte("plainuser:"))
		emptyTracker := redact.NewTracker()
		emptyCtx := redact.WithTracker(context.Background(), emptyTracker)
		emptyReq, err := http.NewRequestWithContext(emptyCtx, http.MethodGet, "https://registry.example.com/v2/", nil)
		require.NoError(t, err)
		emptyReq.Header.Set("Authorization", "Basic "+emptyPassEncoded)

		resp, err := newTrackingRoundTripper(emptyCtx, inner).RoundTrip(emptyReq)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "[REDACTED]", emptyTracker.RedactString(emptyPassEncoded))
		assert.Equal(t, "plainuser:", emptyTracker.RedactString("plainuser:"))

		const rawPass = "raw-secret-77"
		rawEncoded := base64.RawStdEncoding.EncodeToString([]byte("rawuser:" + rawPass))
		rawTracker := redact.NewTracker()
		rawCtx := redact.WithTracker(context.Background(), rawTracker)
		rawReq, err := http.NewRequestWithContext(rawCtx, http.MethodGet, "https://registry.example.com/v2/", nil)
		require.NoError(t, err)
		rawReq.Header.Set("Authorization", "Basic "+rawEncoded)

		rawResp, err := newTrackingRoundTripper(rawCtx, inner).RoundTrip(rawReq)
		require.NoError(t, err)
		require.NoError(t, rawResp.Body.Close())
		assert.Equal(t, "[REDACTED]", rawTracker.RedactString(rawEncoded))
		assert.Equal(t, "[REDACTED]", rawTracker.RedactString(rawPass))
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
