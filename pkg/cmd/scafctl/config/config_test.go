// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandConfig(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &bytes.Buffer{}, false)

	cmd := CommandConfig(cliParams, ioStreams, "scafctl")

	assert.Equal(t, "config", cmd.Use)
	assert.Equal(t, []string{"cfg"}, cmd.Aliases)
	assert.NotEmpty(t, cmd.Short)
	assert.NotEmpty(t, cmd.Long)

	// Check subcommands
	subCmds := cmd.Commands()
	subCmdNames := make([]string, len(subCmds))
	for i, c := range subCmds {
		subCmdNames[i] = c.Name()
	}

	assert.Contains(t, subCmdNames, "view")
	assert.Contains(t, subCmdNames, "get")
	assert.Contains(t, subCmdNames, "set")
	assert.Contains(t, subCmdNames, "unset")
	assert.Contains(t, subCmdNames, "reset")
	assert.NotContains(t, subCmdNames, "show", "config show was removed; use view --show-origin")
}

func TestViewOptions_Run(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	// Create a test config file
	configContent := `
catalogs:
  - name: test
    type: filesystem
    path: ./test
settings:
  defaultCatalog: test
  logLevel: 1
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
	}
	opts.Output = "yaml"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err = opts.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "test")
	assert.Contains(t, output, "filesystem")
}

func TestCommandView_DefaultOutputIsAuto(t *testing.T) {
	t.Parallel()
	// Regression guard: config view must not hardcode a specific -o default;
	// it should use the kvx idiom (auto) like every other kvx-driven command.
	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &bytes.Buffer{}, false)

	cmd := CommandView(cliParams, ioStreams, "scafctl")

	flag := cmd.Flag("output")
	require.NotNil(t, flag, "config view must expose an -o/--output flag")
	assert.Equal(t, "auto", flag.Value.String(),
		"default -o should be 'auto' so kvx picks the format; use -o yaml explicitly if that shape is wanted")
}

func TestViewOptions_Run_ShowOrigin(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv.
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
settings:
  defaultCatalog: from-file
logging:
  format: json
`), 0o600))

	t.Setenv("SCAFCTL_LOGGING_LEVEL", "debug")
	t.Setenv("SCAFCTL_GITHUB_TOKEN", "secret-value")

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		ShowOrigin: true,
	}
	opts.Output = "json"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	assert.Contains(t, out, `"sources"`, "output should include sources map")
	assert.Contains(t, out, `"envOverrides"`, "output should include envOverrides list")
	assert.Contains(t, out, `"SCAFCTL_LOGGING_LEVEL"`)
	assert.Contains(t, out, `"SCAFCTL_GITHUB_TOKEN"`)
	// Token value must be redacted; the raw value must not leak.
	assert.NotContains(t, out, "secret-value", "sensitive env value must not appear in output")
	assert.Contains(t, out, appconfig.RedactedValue)
}

func TestViewOptions_Run_SourceFilter_File(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv.
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
settings:
  defaultCatalog: from-file
`), 0o600))
	t.Setenv("SCAFCTL_LOGGING_LEVEL", "debug")

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:    ioStreams,
		CliParams:    cliParams,
		ConfigPath:   configPath,
		SourceFilter: "file",
	}
	opts.Output = "json"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	assert.Contains(t, out, "from-file", "file-sourced value should be present")
	assert.NotContains(t, out, `"level":"debug"`, "env-sourced value must be filtered out")
}

func TestViewOptions_Run_SourceFilter_Env(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv.
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
settings:
  defaultCatalog: from-file
`), 0o600))
	t.Setenv("SCAFCTL_LOGGING_LEVEL", "debug")

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:    ioStreams,
		CliParams:    cliParams,
		ConfigPath:   configPath,
		SourceFilter: "env",
	}
	opts.Output = "json"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	assert.NotContains(t, out, "from-file", "file-sourced value must be filtered out")
	assert.Contains(t, out, `"SCAFCTL_LOGGING_LEVEL"`, "envOverrides always accompanies --source=env")
	// The logging.level leaf should survive the source filter under settings.
	assert.Contains(t, out, `"debug"`)
}

func TestViewOptions_Run_SourceFilter_EnvOnSettings(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv. This test exercises the
	// FilterMapBySource path against a real settings.* env override
	// (SCAFCTL_SETTINGS_DEFAULTCATALOG), which the SCAFCTL_LOGGING_LEVEL test
	// does not cover.
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
settings:
  defaultCatalog: from-file
`), 0o600))
	t.Setenv("SCAFCTL_SETTINGS_DEFAULTCATALOG", "from-env")

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:    ioStreams,
		CliParams:    cliParams,
		ConfigPath:   configPath,
		SourceFilter: "env",
	}
	opts.Output = "json"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	assert.Contains(t, out, "from-env", "settings.defaultCatalog=from-env must survive --source=env")
	assert.NotContains(t, out, "from-file", "file-sourced value must be filtered out")
}

func TestViewOptions_Run_SourceFilter_Default(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:    ioStreams,
		CliParams:    cliParams,
		ConfigPath:   configPath,
		SourceFilter: "default",
	}
	opts.Output = "json"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	// The default settings.defaultCatalog is "official" (built-in). With no
	// user config or env override present, --source=default must include it.
	assert.Contains(t, out, `"official"`, "built-in default settings must be present under --source=default")
}

func TestViewOptions_Run_SourceFilter_DropIn(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(tmpDir, appconfig.ConfigDirName), 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(tmpDir, appconfig.ConfigDirName, "10-x.yaml"),
		[]byte("logging:\n  format: json\n"),
		0o600,
	))
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:    ioStreams,
		CliParams:    cliParams,
		ConfigPath:   configPath,
		SourceFilter: "dropin",
	}
	opts.Output = "json"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	// The dropin fragment only touches logging.format, so under --source=dropin
	// the payload must include that key and exclude the built-in default
	// settings.defaultCatalog=official.
	assert.Contains(t, out, `"json"`, "dropin-sourced logging.format=json must appear")
	assert.NotContains(t, out, `"official"`,
		"only dropin-sourced values may appear under --source=dropin")
}

func TestViewOptions_Run_ShowOrigin_ExposesAllSections(t *testing.T) {
	t.Parallel()
	// `view` emits the full Config struct (matching the pre-fold `show`
	// behavior), so every top-level section's keys must appear in `sources`.
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		ShowOrigin: true,
	}
	opts.Output = "json"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	// Spot-check keys from sections beyond settings/catalogs.
	assert.Contains(t, out, `"logging.level"`, "logging.* must appear in sources")
	assert.Contains(t, out, `"httpclient.timeout"`, "httpclient.* must appear in sources")
	assert.Contains(t, out, `"resolver.timeout"`, "resolver.* must appear in sources")
}

func TestViewOptions_Run_RedactsSensitiveConfigLeaves(t *testing.T) {
	t.Parallel()
	// Regression: `view` emits the full Config, so on-disk secrets must be
	// stripped before reaching stdout. The user-visible `auth.handlers`
	// structure and non-sensitive fields must survive intact.
	//
	// The sanitizer uses two strategies:
	//   - Drop sensitive fields entirely from the sanitized types (e.g.
	//     entra.clientSecret has no counterpart in SanitizedEntraAuth).
	//   - Replace opaque map values with RedactedValue (e.g. resolver Headers,
	//     apiServer.tls.key path, apiServer.auth.handlers plugin blobs).
	// Both patterns are exercised here.
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
auth:
  entra:
    clientId: visible-id
    clientSecret: super-secret-entra-1
  handlers:
    github:
      hostname:
        aliases:
          alias-a: https://api.github.com/
        resolver:
          source:
            url: https://inventory.example.com
            headers:
              Authorization: super-secret-bearer-2
apiServer:
  tls:
    enabled: true
    cert: /etc/ssl/cert.pem
    key: /etc/ssl/key.pem
  auth:
    handlers:
      openshift:
        clientSecret: super-secret-plugin-3
`), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
	}
	opts.Output = "json"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	// Fail-closed: no on-disk secret from any of the three locations may leak.
	assert.NotContains(t, out, "super-secret-entra-1",
		"entra.clientSecret must not appear verbatim")
	assert.NotContains(t, out, "super-secret-bearer-2",
		"resolver header value must not appear verbatim")
	assert.NotContains(t, out, "super-secret-plugin-3",
		"apiServer.auth.handlers plugin body must not appear verbatim")
	// Positive assertions: placeholder appears where the sanitizer replaces
	// opaque maps and known-secret fields.
	assert.Contains(t, out, appconfig.RedactedValue,
		"redaction placeholder must appear where opaque maps/keys are stripped")
	// Non-sensitive fields survive.
	assert.Contains(t, out, "visible-id",
		"non-sensitive auth fields must survive sanitization")
	assert.Contains(t, out, "alias-a",
		"auth.handlers structure must survive sanitization")
	assert.Contains(t, out, "/etc/ssl/cert.pem",
		"TLS cert path is public and must survive sanitization")
}

func TestViewOptions_Run_SourceFilter_Invalid(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &ViewOptions{
		IOStreams:    ioStreams,
		CliParams:    cliParams,
		ConfigPath:   configPath,
		SourceFilter: "bogus",
	}
	opts.Output = "yaml"

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --source")
}

func TestViewOptions_Run_EmbedderBinaryName(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv.
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))

	t.Setenv("MYCLI_LOGGING_LEVEL", "info")
	t.Setenv("SCAFCTL_LOGGING_LEVEL", "debug")

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	opts := &ViewOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		BinaryName: "mycli",
		ShowOrigin: true,
	}
	opts.Output = "json"

	// Wire the embedder's env prefix into the manager options via context, so
	// the domain layer uses MYCLI_ instead of SCAFCTL_.
	ctx := appconfig.WithManagerOptions(
		context.Background(),
		[]appconfig.ManagerOption{appconfig.WithEnvPrefix("MYCLI")},
	)
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

	require.NoError(t, opts.Run(ctx))

	out := stdout.String()
	assert.Contains(t, out, `"MYCLI_LOGGING_LEVEL"`, "embedder prefix should be detected")
	assert.NotContains(t, out, `"SCAFCTL_LOGGING_LEVEL"`, "default prefix should be ignored under embedder")
}

func TestGetOptions_Run(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
logging:
  level: 2
settings:
  noColor: true
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &GetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "logging.level",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err = opts.Run(ctx)
	require.NoError(t, err)

	output := stdout.String()
	assert.Contains(t, output, "2")
}

func TestGetOptions_Run_RedactsTelemetryHeaders(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
telemetry:
  endpoint: https://otel.example.com
  protocol: http/protobuf
  headers:
    X-Honeycomb-Team: raw-team-secret
`), 0o600))

	for _, key := range []string{"telemetry", "telemetry.headers", "telemetry.headers.X-Honeycomb-Team"} {
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()
		opts := &GetOptions{
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			ConfigPath: configPath,
			Key:        key,
		}
		opts.Output = "json"
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)
		require.NoError(t, opts.Run(ctx), "config get %s", key)
		assert.NotContains(t, stdout.String(), "raw-team-secret", "config get %s must not leak header secret", key)
		assert.Contains(t, stdout.String(), appconfig.RedactedValue, "config get %s must redact header secret", key)
	}
}

func TestGetOptions_Run_NotFound(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	// Create empty config
	err := os.WriteFile(configPath, []byte(""), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &GetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "nonexistent.key",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err = opts.Run(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestSetOptions_Run_PreservesTelemetryHeaderStringsAndRedactsOutput(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))

	for _, tc := range []struct {
		key string
		val string
	}{
		{key: "telemetry.headers.X-Tenant-ID", val: "123"},
		{key: "telemetry.headers.X-Debug", val: "true"},
		{key: "telemetry.headers.Authorization", val: "Bearer initial-secret"},
		{key: "telemetry.headers.authorization", val: "Bearer updated-secret"},
	} {
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()
		opts := &SetOptions{
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			ConfigPath: configPath,
			Key:        tc.key,
			Value:      tc.val,
		}
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)
		require.NoError(t, opts.Run(ctx))
		assert.Contains(t, stdout.String(), appconfig.RedactedValue)
		assert.NotContains(t, stdout.String(), "initial-secret")
		assert.NotContains(t, stdout.String(), "updated-secret")
	}

	loaded, err := appconfig.NewManager(configPath).Load()
	require.NoError(t, err)
	assert.Equal(t, "123", loaded.Telemetry.Headers["x-tenant-id"])
	assert.Equal(t, "true", loaded.Telemetry.Headers["x-debug"])
	assert.Equal(t, "Bearer updated-secret", loaded.Telemetry.Headers["authorization"])
	assert.Len(t, loaded.Telemetry.Headers, 3)
}

func TestSetOptions_Run(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	// Create empty config
	err := os.WriteFile(configPath, []byte(""), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &SetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "logging.level",
		Value:      "2",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err = opts.Run(ctx)
	require.NoError(t, err)

	// Verify the value was set
	mgr := appconfig.NewManager(configPath)
	cfg, err := mgr.Load()
	require.NoError(t, err)
	assert.Equal(t, "2", cfg.Logging.Level)
}

func TestSetOptions_parseValue(t *testing.T) {
	t.Parallel()

	opts := &SetOptions{}

	tests := []struct {
		input    string
		expected any
	}{
		{"true", true},
		{"false", false},
		{"TRUE", true},
		{"FALSE", false},
		{"42", 42},
		{"-1", -1},
		{"hello", "hello"},
		{"3.14", "3.14"}, // Floats stay as strings
	}

	for _, tt := range tests {
		result := opts.parseValue(tt.input)
		assert.Equal(t, tt.expected, result, "input: %s", tt.input)
	}
}

func TestUnsetOptions_Run(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
logging:
  level: "2"
settings:
  noColor: true
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &UnsetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "logging.level",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err = opts.Run(ctx)
	require.NoError(t, err)

	// Verify the value was reset to default
	mgr := appconfig.NewManager(configPath)
	cfg, err := mgr.Load()
	require.NoError(t, err)
	assert.Equal(t, "none", cfg.Logging.Level)
}

func TestUnsetOptions_Run_NestedArrayKey(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `auth:
  customOAuth2:
    - name: my-handler
      clientId: abc123
      scopes:
        - repo:read
        - repo:write
  github:
    clientId: test-id
settings:
  defaultCatalog: official
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &UnsetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "auth.customOAuth2",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err = opts.Run(ctx)
	require.NoError(t, err)

	// Verify the key was removed from file entirely.
	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "customOAuth2")
	assert.NotContains(t, string(data), "my-handler")
	// Other keys remain.
	assert.Contains(t, string(data), "github")
}

func TestUnsetOptions_Run_KeyNotInFile(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	// Config file exists but doesn't have the key we're unsetting.
	configContent := `settings:
  defaultCatalog: official
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &UnsetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "logging.level",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	// Should succeed (idempotent) and report that key was not present.
	err = opts.Run(ctx)
	require.NoError(t, err)
	assert.Contains(t, stdout.String(), "not present")
}

func TestUnsetOptions_Run_BrokenConfig(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	// Config file has valid YAML but would fail validation during Load()
	// (e.g., invalid catalog type). Unset should still work because it
	// operates directly on the YAML without requiring Load().
	configContent := `catalogs:
  - name: bad
    type: invalid-type-that-fails-validation
    url: something
auth:
  customOAuth2:
    - name: stale-handler
      clientId: old-value
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &UnsetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "auth.customOAuth2",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	// Should succeed even though the config would fail Load() validation.
	err = opts.Run(ctx)
	require.NoError(t, err)

	// Verify the key was removed.
	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "customOAuth2")
	assert.NotContains(t, string(data), "stale-handler")
	// Other content remains.
	assert.Contains(t, string(data), "bad")
}

// TestCommandConfig_UnknownSubcommandErrors verifies that an unknown
// subcommand errors (non-zero) while a bare invocation shows help and exits 0.
func TestCommandConfig_UnknownSubcommandErrors(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandConfig(cliParams, ioStreams, "scafctl")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandConfig(cliParams, ioStreams, "scafctl")
	cmd2.SetArgs([]string{})
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
}

// TestSetOptions_Run_InvalidCIDRIsRejectedNotPersisted proves the user-visible
// half of Manager.Save's validation: `config set` with a value the loader would
// refuse must exit with an error that names the offending key, and must leave
// the configuration file untouched -- not "succeed" and brick the next Load.
func TestSetOptions_Run_InvalidCIDRIsRejectedNotPersisted(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &SetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "httpClient.allowedPrivateCIDRs",
		Value:      "nonsense",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	err := opts.Run(ctx)
	require.Error(t, err, "an invalid CIDR must be rejected, not reported as success")
	assert.Contains(t, err.Error(), "allowedPrivateCIDRs",
		"the failure must name the key the operator set")

	// The refused value must not be on disk, and the file must still load.
	reloaded, loadErr := appconfig.NewManager(configPath).Load()
	require.NoError(t, loadErr, "a refused set must leave the config loadable")
	_, set := reloaded.HTTPClient.PrivateCIDRs()
	assert.False(t, set, "the refused value must not have persisted")
}

// TestInitOptions_Run_FullTemplateDocumentsSecuritySettings pins the other
// documentation surface for the destination-address policy: `config init
// --full` reads templates/full.yaml, and that template must document the same
// controls examples/config/full-config.yaml does, or the security posture
// this PR ships is invisible to everyone who starts from the generated file.
func TestInitOptions_Run_FullTemplateDocumentsSecuritySettings(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	outputPath := filepath.Join(tmpDir, "config.yaml")

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &InitOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		OutputFile: outputPath,
		Full:       true,
		Force:      true,
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	require.NoError(t, opts.Run(ctx))

	generated, err := os.ReadFile(outputPath)
	require.NoError(t, err)
	for _, key := range []string{"allowedPrivateCIDRs", "trustedProxy", "trustProxyResolution", "browser", "artifactKinds", "additionalFileNames"} {
		assert.Contains(t, string(generated), key,
			"config init --full must document the %s control", key)
	}

	// The generated file must actually work: it has to load back cleanly.
	_, loadErr := appconfig.NewManager(outputPath).Load()
	require.NoError(t, loadErr, "the generated full configuration must pass validation")
}

func TestCommandInit_OutputFileFlag(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &bytes.Buffer{}, false)

	cmd := CommandInit(cliParams, ioStreams, "mycli/config")
	assert.NotNil(t, cmd.Flags().Lookup("output-file"), "--output-file must be registered")
	assert.Nil(t, cmd.Flags().Lookup("output"), "--output must not be registered on config init")
	assert.Nil(t, cmd.Flags().ShorthandLookup("o"), "-o shorthand must not be registered on config init")
	assert.Contains(t, cmd.Long, "mycli config init --output-file ./my-config.yaml")

	existing := filepath.Join(t.TempDir(), "existing.yaml")
	require.NoError(t, os.WriteFile(existing, []byte("version: 1\n"), 0o600))

	var stdout, stderr bytes.Buffer
	execStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	execCmd := CommandInit(cliParams, execStreams, "mycli/config")
	execCmd.SetArgs([]string{"--output-file", existing})
	err := execCmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--output-file")
}

// TestCommandSchema_DefaultOutputIsJSON documents the deliberate deviation
// from the repo-wide "auto" convention (see TestCommandView_DefaultOutputIsAuto).
// `config schema > file.json` is the canonical usage, and `auto` on a piped
// redirect falls back to an ASCII key/value table -- that would silently break
// existing scripts.
func TestCommandSchema_DefaultOutputIsJSON(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &bytes.Buffer{}, false)

	cmd := CommandSchema(cliParams, ioStreams, "scafctl")

	flag := cmd.Flag("output")
	require.NotNil(t, flag, "config schema must expose an -o/--output flag")
	assert.Equal(t, "json", flag.Value.String(),
		"default -o should be 'json' so redirection to a schema file keeps working")
	assert.Equal(t, "json", flag.DefValue,
		"cobra's DefValue must also report json so --help shows the correct default")
}

func TestCommandSchema_HasKvxFlags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &bytes.Buffer{}, false)

	cmd := CommandSchema(cliParams, ioStreams, "scafctl")

	for _, name := range []string{"output", "interactive", "expression", "where", "compact"} {
		assert.NotNilf(t, cmd.Flag(name), "config schema must expose --%s", name)
	}
}

func TestSchemaOptions_Run_DefaultJSON(t *testing.T) {
	t.Parallel()

	stdout, _ := runSchema(t, func(o *SchemaOptions) {
		o.Output = "json"
	})

	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &out),
		"default output must be valid JSON")

	assert.Equal(t, "scafctl Configuration", out["title"])
	assert.Contains(t, out, "properties")
	assert.Contains(t, stdout, "\n  ",
		"default JSON output must be pretty-printed")
}

func TestSchemaOptions_Run_YAML(t *testing.T) {
	t.Parallel()

	stdout, _ := runSchema(t, func(o *SchemaOptions) {
		o.Output = "yaml"
	})

	assert.Contains(t, stdout, "title: scafctl Configuration")
	assert.Contains(t, stdout, "properties:")
	assert.NotContains(t, stdout, `"$id"`,
		"YAML output must not contain JSON-quoted keys")
}

func TestSchemaOptions_Run_Compact(t *testing.T) {
	t.Parallel()

	stdout, _ := runSchema(t, func(o *SchemaOptions) {
		o.Output = "json"
		o.Compact = true
	})

	trimmed := strings.TrimRight(stdout, "\n")
	assert.NotContains(t, trimmed, "\n",
		"--compact must strip all indentation newlines")
	assert.NotContains(t, trimmed, "  ",
		"--compact must strip indentation whitespace")

	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(trimmed), &out),
		"--compact output must still be valid JSON")
	assert.Equal(t, "scafctl Configuration", out["title"])
}

func TestSchemaOptions_Run_CompactIgnoredForYAML(t *testing.T) {
	t.Parallel()

	// --compact only affects JSON; passing it with -o yaml must not corrupt
	// the YAML output and must emit a stderr warning so the user notices.
	stdout, stderr := runSchema(t, func(o *SchemaOptions) {
		o.Output = "yaml"
		o.Compact = true
	})

	assert.Contains(t, stdout, "title: scafctl Configuration")
	assert.Contains(t, stderr, "--compact only affects -o json",
		"passing --compact with a non-JSON format must warn on stderr")
}

// TestSchemaOptions_Run_CompactIgnoredForInteractive pins that -i takes
// precedence over -o json for the --compact warning: the TUI never
// serializes JSON, so --compact is meaningless there regardless of format.
// The TUI itself cannot start in a non-TTY test, but the warning must still
// be emitted before Write() returns.
func TestSchemaOptions_Run_CompactIgnoredForInteractive(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &SchemaOptions{
		IOStreams: ioStreams,
		CliParams: cliParams,
	}
	opts.AppName = "scafctl config schema"
	opts.Output = "json"
	opts.Interactive = true
	opts.Compact = true

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	// -i on a non-TTY surfaces a kvx error; the warning is emitted before
	// Write runs, so we assert on stderr regardless of the Run outcome.
	_ = opts.Run(ctx)

	assert.Contains(t, stderr.String(), "--compact only affects -o json",
		"-i must trigger the --compact-ignored warning even when -o is json")
	assert.Contains(t, stderr.String(), "ignored with -i",
		"the warning must specifically call out -i, not the format")
}

func TestSchemaOptions_Run_Expression(t *testing.T) {
	t.Parallel()

	stdout, _ := runSchema(t, func(o *SchemaOptions) {
		o.Output = "json"
		o.Expression = "_.title"
	})

	// Scalars round-trip through kvx as JSON-encoded strings.
	trimmed := strings.TrimRight(stdout, "\n")
	assert.Equal(t, `"scafctl Configuration"`, trimmed)
}

// TestCommandSchema_RunE_Executes exercises the cobra RunE wiring end-to-end:
// context propagation, writer bootstrap when none is in context, and the
// AppName derivation from the embedder's binary name. The other Schema tests
// bypass RunE and call SchemaOptions.Run directly.
func TestCommandSchema_RunE_Executes(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	cmd := CommandSchema(cliParams, ioStreams, "mycli")
	cmd.SetArgs([]string{"-o", "json", "-e", "_.title"})
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	require.NoError(t, cmd.Execute(), "stderr: %s", stderr.String())

	assert.Equal(t, `"scafctl Configuration"`,
		strings.TrimRight(stdout.String(), "\n"),
		"RunE must route through SchemaOptions.Run and emit CEL-filtered output")
}

func TestSchemaOptions_Run_MissingWriter(t *testing.T) {
	t.Parallel()

	// Bare context has no writer -- Run must fail closed rather than nil-panic.
	opts := &SchemaOptions{
		IOStreams: terminal.NewIOStreams(nil, &bytes.Buffer{}, &bytes.Buffer{}, false),
		CliParams: settings.NewCliParams(),
	}
	err := opts.Run(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "writer not initialized")
}

// runSchema executes SchemaOptions.Run against a fresh in-memory IOStreams
// and returns captured stdout and stderr. Kept local to this file so each
// test stays self-contained.
func runSchema(t *testing.T, mutate func(*SchemaOptions)) (stdout, stderr string) {
	t.Helper()

	var stdoutBuf, stderrBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdoutBuf, &stderrBuf, false)
	cliParams := settings.NewCliParams()

	opts := &SchemaOptions{
		IOStreams: ioStreams,
		CliParams: cliParams,
	}
	opts.AppName = "scafctl config schema"
	mutate(opts)

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx), "stderr: %s", stderrBuf.String())

	return stdoutBuf.String(), stderrBuf.String()
}

func TestSetOptions_Run_RedactsSensitiveConfirmationValues(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	opts := &SetOptions{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		ConfigPath: configPath,
		Key:        "telemetry.headers.Authorization",
		Value:      "Bearer super-secret-collector-token",
	}

	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	require.NoError(t, opts.Run(ctx))

	assert.NotContains(t, stdout.String(), "super-secret-collector-token")
	assert.Contains(t, stdout.String(), appconfig.RedactedValue)
}

func TestGetOptions_Run_PreservesZeroValuesAndAuthProfiles(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
apiServer:
  tls:
    enabled: false
    key: /etc/ssl/private.key
auth:
  github:
    clientId: gh-public-id
    clientSecret: gh-secret-val
    activeProfile: work
    profiles:
      work:
        hostname: ghe.example.com
        clientSecret: gh-work-secret
`), 0o600))

	runGet := func(key string) string {
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()
		opts := &GetOptions{
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			ConfigPath: configPath,
			Key:        key,
		}
		opts.Output = "json"
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)
		require.NoError(t, opts.Run(ctx), "config get %s", key)
		return strings.TrimSpace(stdout.String())
	}

	assert.Equal(t, "false", runGet("apiServer.tls.enabled"))
	assert.Equal(t, `"`+appconfig.RedactedValue+`"`, runGet("apiServer.tls.key"))
	assert.Equal(t, `"work"`, runGet("auth.github.activeProfile"))
	assert.Equal(t, `"`+appconfig.RedactedValue+`"`, runGet("auth.github.clientSecret"))

	ghJSON := runGet("auth.github")
	assert.Contains(t, ghJSON, `"activeProfile": "work"`)
	assert.Contains(t, ghJSON, `"ghe.example.com"`)
	assert.NotContains(t, ghJSON, "gh-secret-val")
	assert.NotContains(t, ghJSON, "gh-work-secret")
}

func TestCommandGet_ZeroArgFullSanitizedView(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
settings:
  defaultCatalog: internal-cat
auth:
  entra:
    clientId: visible-entra-id
    clientSecret: top-secret-entra
apiServer:
  tls:
    enabled: true
    cert: /etc/ssl/cert.pem
    key: /etc/ssl/key.pem
telemetry:
  headers:
    Authorization: Bearer top-secret-otel
`), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := settings.NewCliParams()

	root := CommandConfig(cliParams, ioStreams, "scafctl")
	root.PersistentFlags().String("config", configPath, "")
	root.SetArgs([]string{"get", "-o", "json"})
	require.NoError(t, root.Execute())

	out := stdout.String()
	assert.True(t, json.Valid(stdout.Bytes()), "0-arg config get -o json must emit valid JSON")
	assert.Contains(t, out, `"internal-cat"`)
	assert.Contains(t, out, `"visible-entra-id"`)
	assert.NotContains(t, out, `"configFile"`, "0-arg config get must not inject synthetic configFile key into config map")
	assert.Contains(t, out, appconfig.RedactedValue)
	assert.NotContains(t, out, "top-secret-entra", "0-arg config get must redact entra clientSecret")
	assert.NotContains(t, out, "top-secret-otel", "0-arg config get must redact telemetry header secret")
	assert.NotContains(t, out, "/etc/ssl/key.pem", "0-arg config get must redact TLS private key path")

	// Explicit empty positional key "" must fail rather than dumping full config.
	var emptyOut, emptyErr bytes.Buffer
	emptyStreams := terminal.NewIOStreams(nil, &emptyOut, &emptyErr, false)
	rootEmpty := CommandConfig(cliParams, emptyStreams, "scafctl")
	rootEmpty.PersistentFlags().String("config", configPath, "")
	rootEmpty.SetArgs([]string{"get", ""})
	err := rootEmpty.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
	assert.Empty(t, emptyOut.String())
}

func TestCommandViewAndGet_AutoTreeAndOmitEmpty(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("settings:\n  defaultCatalog: local\n  noColor: false\n  defaultTimeout: 0\nlogging:\n  level: info\n"), 0o600))

	t.Run("config view renders tree, elides empty sections, and retains false/0 leaves", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		root := CommandConfig(cliParams, ioStreams, "scafctl")
		root.PersistentFlags().String("config", configPath, "")
		root.SetArgs([]string{"view"})
		require.NoError(t, root.Execute())

		got := stdout.String()
		assert.Contains(t, got, "├──")
		assert.Contains(t, got, "defaultCatalog: local")
		assert.Contains(t, got, "enableCircuitBreaker: false")
		assert.NotContains(t, got, "apiServer: {}")
	})

	t.Run("config get with no args renders tree with OmitEmpty and --verbose retains empty sections", func(t *testing.T) {
		t.Parallel()
		var outDefault, errDefault bytes.Buffer
		cliDefault := settings.NewCliParams()
		cliDefault.NoColor = true
		rootDefault := CommandConfig(cliDefault, terminal.NewIOStreams(nil, &outDefault, &errDefault, false), "scafctl")
		rootDefault.PersistentFlags().String("config", configPath, "")
		rootDefault.SetArgs([]string{"get"})
		require.NoError(t, rootDefault.Execute())
		assert.Contains(t, outDefault.String(), "├──")
		assert.Contains(t, outDefault.String(), "enableCircuitBreaker: false")
		assert.NotContains(t, outDefault.String(), "apiServer: {}")

		var outVerbose, errVerbose bytes.Buffer
		cliVerbose := settings.NewCliParams()
		cliVerbose.NoColor = true
		cliVerbose.Verbose = true
		rootVerbose := CommandConfig(cliVerbose, terminal.NewIOStreams(nil, &outVerbose, &errVerbose, false), "scafctl")
		rootVerbose.PersistentFlags().String("config", configPath, "")
		rootVerbose.SetArgs([]string{"get"})
		require.NoError(t, rootVerbose.Execute())
		assert.Contains(t, outVerbose.String(), "apiServer")
	})

	t.Run("config view --verbose retains empty sections in auto mode", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.Verbose = true

		root := CommandConfig(cliParams, ioStreams, "scafctl")
		root.PersistentFlags().String("config", configPath, "")
		root.SetArgs([]string{"view"})
		require.NoError(t, root.Execute())

		got := stdout.String()
		assert.Contains(t, got, "├──")
		assert.Contains(t, got, "apiServer")
	})

	t.Run("config get scalar returns bare plain text", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		root := CommandConfig(cliParams, ioStreams, "scafctl")
		root.PersistentFlags().String("config", configPath, "")
		root.SetArgs([]string{"get", "settings.defaultCatalog"})
		require.NoError(t, root.Execute())

		assert.Equal(t, "local\n", stdout.String())
	})
}
