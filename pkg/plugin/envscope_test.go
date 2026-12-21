// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComposePluginEnv_BaseOnly(t *testing.T) {
	t.Parallel()

	environ := []string{
		"PATH=/usr/bin",
		"HOME=/home/u",
		"TMPDIR=/tmp",
		"GITHUB_TOKEN=secret",
		"AWS_SECRET_ACCESS_KEY=secret",
		"MYAPP_TOKEN=zeta",
	}
	env := composePluginEnv(nil, nil, environ)
	assert.ElementsMatch(t, []string{"PATH=/usr/bin", "HOME=/home/u", "TMPDIR=/tmp"}, env)
}

func TestComposePluginEnv_GlobalAndPluginGrants(t *testing.T) {
	t.Parallel()

	environ := []string{
		"PATH=/usr/bin",
		"MYAPP_TOKEN=zeta",
		"MYAPP_OTHER=omega",
		"OTHER_TOKEN=nope",
		"SSL_CERT_FILE=/certs.pem",
	}
	env := composePluginEnv([]string{"SSL_CERT_FILE"}, []string{"MYAPP_*"}, environ)
	assert.ElementsMatch(t, []string{
		"PATH=/usr/bin",
		"MYAPP_TOKEN=zeta",
		"MYAPP_OTHER=omega",
		"SSL_CERT_FILE=/certs.pem",
	}, env)
}

func TestComposePluginEnv_ExactGrantDoesNotInventVariables(t *testing.T) {
	t.Parallel()

	// A granted name the host does not set contributes nothing.
	env := composePluginEnv([]string{"NOT_SET"}, nil, []string{"PATH=/usr/bin"})
	assert.Equal(t, []string{"PATH=/usr/bin"}, env)
}

func TestPluginCmdSanitized_GrantsWidenEnv(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("MYAPP_TOKEN", "gran")
	t.Setenv("SECRET_X", "hidden")

	base := pluginCmdSanitized(nil)("/bin/plugin")
	assert.Contains(t, base.Env, "PATH=/usr/bin")
	assert.NotContains(t, base.Env, "MYAPP_TOKEN=gran")
	assert.NotContains(t, base.Env, "SECRET_X=hidden")

	granted := pluginCmdSanitized([]string{"MYAPP_*"})("/bin/plugin")
	assert.Contains(t, granted.Env, "PATH=/usr/bin")
	assert.Contains(t, granted.Env, "MYAPP_TOKEN=gran")
	assert.NotContains(t, granted.Env, "SECRET_X=hidden")
}

func TestWithEnvGrants_OptionComposition(t *testing.T) {
	t.Parallel()

	o := resolveClientOptions([]ClientOption{WithEnvGrants("A_*", "B"), WithSanitizedEnv()})
	assert.True(t, o.sanitizeEnv)
	assert.Equal(t, []string{"A_*", "B"}, o.envGrants)

	// A zero-argument call is a no-op, not a grant of nothing.
	o = resolveClientOptions([]ClientOption{WithEnvGrants()})
	assert.Empty(t, o.envGrants)

	// Grants accumulate across calls.
	o = resolveClientOptions([]ClientOption{WithEnvGrants("A"), WithEnvGrants("B")})
	assert.Equal(t, []string{"A", "B"}, o.envGrants)
}

func TestSafeEnvKeys_NoProxyOrCertificateDefaults(t *testing.T) {
	t.Parallel()

	// Proxy URLs can embed credentials and CA bundle locations vary by
	// provisioning, so the base allowlist never carries them. An interactive
	// CLI shares the proxy and trust-root variables through cliEnvGrants;
	// every other mode lists them under plugins.env.allow.
	for _, key := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE",
		"NODE_EXTRA_CA_CERTS", "GIT_SSL_CAINFO",
	} {
		assert.False(t, safeEnvKeys[key], "%q must be opt-in, not part of the base allowlist", key)
	}
	assert.True(t, safeEnvKeys["LC_ALL"], "locale formatting cannot carry credentials")
}

func TestWithEnvAllow_DropsInvalidEntriesAndAccumulates(t *testing.T) {
	t.Parallel()

	ctx := WithEnvAllow(context.Background(), "HTTPS_PROXY", "BAD-ENTRY", "*", "MYCLI_*")
	assert.Equal(t, []string{"HTTPS_PROXY", "MYCLI_*"}, envAllowFromContext(ctx))

	ctx = WithEnvAllow(ctx, "SSL_CERT_FILE")
	assert.Equal(t, []string{"HTTPS_PROXY", "MYCLI_*", "SSL_CERT_FILE"}, envAllowFromContext(ctx))

	// Nothing valid leaves the context untouched.
	base := context.Background()
	assert.Equal(t, base, WithEnvAllow(base, "BAD-ENTRY"))
	assert.Equal(t, base, WithEnvAllow(base))
}

func TestEnvGrantOptions_UnionOfConfigAndEmbedderGrants(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("FROM_CONFIG", "c")
	t.Setenv("FROM_EMBEDDER", "e")
	t.Setenv("UNGRANTED", "hidden")

	cfg := &config.Config{}
	cfg.Plugins.Env.Allow = []string{"FROM_CONFIG"}
	ctx := config.WithConfig(context.Background(), cfg)
	ctx = WithEnvAllow(ctx, "FROM_EMBEDDER")

	env, sanitized := SpawnEnvironment(SanitizedEnvOptions(ctx)...)
	require.True(t, sanitized)
	assert.Contains(t, env, "FROM_CONFIG=c")
	assert.Contains(t, env, "FROM_EMBEDDER=e")
	assert.NotContains(t, env, "UNGRANTED=hidden")

	// An explicit cfg wins over the context's configuration.
	explicit := &config.Config{}
	explicit.Plugins.Env.Allow = []string{"UNGRANTED"}
	env, _ = SpawnEnvironment(append([]ClientOption{WithSanitizedEnv()}, EnvGrantOptions(ctx, explicit)...)...)
	assert.Contains(t, env, "UNGRANTED=hidden")
	assert.Contains(t, env, "FROM_EMBEDDER=e")
	assert.NotContains(t, env, "FROM_CONFIG=c")
}

func TestEnvGrantOptions_NothingGranted(t *testing.T) {
	t.Parallel()

	assert.Nil(t, EnvGrantOptions(context.Background(), nil))
	assert.Nil(t, EnvGrantOptions(context.Background(), &config.Config{}))

	opts := SanitizedEnvOptions(context.Background())
	assert.Len(t, opts, 1, "no grants: only the sanitizer")
}

func TestSpawnEnvironment(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("MYAPP_TOKEN", "t")

	env, sanitized := SpawnEnvironment()
	assert.False(t, sanitized)
	assert.Nil(t, env, "an unsanitized client inherits the host environment, so there is nothing to compute")

	env, sanitized = SpawnEnvironment(WithSanitizedEnv(), WithEnvGrants("MYAPP_*"))
	assert.True(t, sanitized)
	assert.Contains(t, env, "MYAPP_TOKEN=t")
	assert.Contains(t, env, "PATH=/usr/bin")
}

func TestComposeEnv_WindowsNamesMatchWithoutRegardToCase(t *testing.T) {
	t.Parallel()

	environ := []string{
		`Path=C:\Windows\System32`,
		`SystemRoot=C:\Windows`,
		`USERPROFILE=C:\Users\u`,
		`Temp=C:\Temp`,
		`MyApp_Token=zeta`,
		`Github_Token=secret`,
	}

	t.Run("folded names reach the base allowlist and the grants", func(t *testing.T) {
		t.Parallel()
		env := composeEnv(nil, []string{"MYAPP_*"}, environ, true)
		assert.ElementsMatch(t, []string{
			`Path=C:\Windows\System32`,
			`SystemRoot=C:\Windows`,
			`USERPROFILE=C:\Users\u`,
			`Temp=C:\Temp`,
			`MyApp_Token=zeta`,
		}, env)
	})

	t.Run("an exact grant folds too", func(t *testing.T) {
		t.Parallel()
		env := composeEnv([]string{"github_token"}, nil, []string{`Github_Token=ok`}, true)
		assert.Equal(t, []string{`Github_Token=ok`}, env)
	})

	t.Run("case-sensitive platforms keep the exact spelling", func(t *testing.T) {
		t.Parallel()
		env := composeEnv(nil, []string{"MYAPP_*"}, environ, false)
		assert.ElementsMatch(t, []string{`USERPROFILE=C:\Users\u`}, env)
	})
}

func TestSafeEnvKeys_WindowsEssentialsAreBaseline(t *testing.T) {
	t.Parallel()

	for _, key := range []string{
		"USERPROFILE", "USERNAME", "HOMEDRIVE", "HOMEPATH", "TEMP", "TMP",
		"APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "SYSTEMROOT", "SYSTEMDRIVE",
		"WINDIR", "COMSPEC", "PATHEXT",
	} {
		assert.True(t, safeEnvKeys[key], "%q locates the process's own directories and must be in the base allowlist", key)
		assert.Equal(t, key, strings.ToUpper(key), "base allowlist names are spelled in upper case so a folded lookup finds them")
	}
}
