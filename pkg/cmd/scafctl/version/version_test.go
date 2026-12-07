// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package version

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersionCmdOptions_PrintVersion(t *testing.T) {
	tests := []struct {
		name             string
		buildVersion     string
		commit           string
		buildTime        string
		output           string
		getLatestVersion GetLatestVersionFunc
		wantLatest       string
		wantErr          bool
	}{
		{
			name:         "latest version not implemented (error)",
			buildVersion: "1.0.0",
			commit:       "abc123",
			buildTime:    "2024-06-01T00:00:00Z",
			output:       "",
			getLatestVersion: func(ctx context.Context) (string, error) {
				return "", errors.New("not implemented")
			},
			wantLatest: "<unable to determine>",
			wantErr:    false,
		},
		{
			name:         "latest version is same as current",
			buildVersion: "1.2.3",
			commit:       "def456",
			buildTime:    "2024-06-02T00:00:00Z",
			output:       "",
			getLatestVersion: func(ctx context.Context) (string, error) {
				return "1.2.3", nil
			},
			wantLatest: "1.2.3",
			wantErr:    false,
		},
		{
			name:         "latest version is newer",
			buildVersion: "1.2.3",
			commit:       "def456",
			buildTime:    "2024-06-02T00:00:00Z",
			output:       "",
			getLatestVersion: func(ctx context.Context) (string, error) {
				return "1.3.0", nil
			},
			wantLatest: "1.3.0",
			wantErr:    false,
		},
		{
			name:         "latest version is older",
			buildVersion: "1.2.3",
			commit:       "def456",
			buildTime:    "2024-06-02T00:00:00Z",
			output:       "",
			getLatestVersion: func(ctx context.Context) (string, error) {
				return "1.2.2", nil
			},
			wantLatest: "1.2.2",
			wantErr:    false,
		},
		{
			name:         "latest version is unparsable",
			buildVersion: "1.2.3",
			commit:       "def456",
			buildTime:    "2024-06-02T00:00:00Z",
			output:       "",
			getLatestVersion: func(ctx context.Context) (string, error) {
				return "not-a-version", nil
			},
			wantLatest: "not-a-version",
			wantErr:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Save and restore global VersionInformation
			orig := settings.VersionInformation
			settings.VersionInformation.BuildVersion = tt.buildVersion
			settings.VersionInformation.Commit = tt.commit
			settings.VersionInformation.BuildTime = tt.buildTime

			r, w, _ := os.Pipe()
			ioStreams := &terminal.IOStreams{
				In:     os.Stdin,
				Out:    w,
				ErrOut: w,
			}
			options := &CmdOptionsVersion{
				IOStreams:        ioStreams,
				CliParams:        &settings.Run{},
				KvxOutputFlags:   flags.KvxOutputFlags{Output: tt.output},
				GetLatestVersion: tt.getLatestVersion,
			}
			ctx := context.Background()
			w2 := writer.New(ioStreams, options.CliParams)
			ctx = writer.WithWriter(ctx, w2)

			err := options.PrintVersion(ctx)
			w.Close()
			if (err != nil) != tt.wantErr {
				t.Errorf("PrintVersion() error = %v, wantErr %v", err, tt.wantErr)
			}

			// Optionally, check output for expected latest version string
			outBytes, _ := io.ReadAll(r)
			outStr := string(outBytes)
			if tt.wantLatest != "" && !strings.Contains(outStr, tt.wantLatest) {
				t.Errorf("output does not contain expected latest version: got %q, want to contain %q", outStr, tt.wantLatest)
			}

			// Restore global VersionInformation
			settings.VersionInformation = orig
		})
	}
}

func TestVersionCmdOptions_PrintVersion_WithVersionExtra(t *testing.T) {
	orig := settings.VersionInformation
	defer func() { settings.VersionInformation = orig }()

	settings.VersionInformation = settings.VersionInfo{
		BuildVersion: "1.0.0",
		Commit:       "abc123",
		BuildTime:    "2024-06-01T00:00:00Z",
	}

	ioStreams, out, _ := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, &settings.Run{})
	ctx := writer.WithWriter(context.Background(), w)

	options := &CmdOptionsVersion{
		IOStreams:  ioStreams,
		CliParams:  &settings.Run{},
		BinaryName: "mycli",
		VersionExtra: &settings.VersionInfo{
			BuildVersion: "v2.0.0",
			Commit:       "embed789",
			BuildTime:    "2026-01-01T00:00:00Z",
		},
		GetLatestVersion: func(ctx context.Context) (string, error) {
			return "1.0.0", nil
		},
	}

	err := options.PrintVersion(ctx)
	require.NoError(t, err)

	output := out.String()
	assert.Contains(t, output, "mycli")
	assert.Contains(t, output, "v2.0.0")
	assert.Contains(t, output, "embed789")
	assert.Contains(t, output, "1.0.0")
}

func TestVersionCmdOptions_PrintVersion_JSONWithVersionExtra(t *testing.T) {
	orig := settings.VersionInformation
	defer func() { settings.VersionInformation = orig }()

	settings.VersionInformation = settings.VersionInfo{
		BuildVersion: "1.0.0",
		Commit:       "abc123",
		BuildTime:    "2024-06-01T00:00:00Z",
	}

	ioStreams, out, _ := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, &settings.Run{})
	ctx := writer.WithWriter(context.Background(), w)

	options := &CmdOptionsVersion{
		IOStreams:      ioStreams,
		CliParams:      &settings.Run{},
		KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		BinaryName:     "mycli",
		VersionExtra: &settings.VersionInfo{
			BuildVersion: "v2.0.0",
			Commit:       "embed789",
			BuildTime:    "2026-01-01T00:00:00Z",
		},
		GetLatestVersion: func(ctx context.Context) (string, error) {
			return "1.0.0", nil
		},
	}

	err := options.PrintVersion(ctx)
	require.NoError(t, err)

	output := out.String()
	assert.Contains(t, output, "embedder")
	assert.Contains(t, output, "mycli")
}

func TestNewVersionDetails_WithVersionExtra(t *testing.T) {
	t.Parallel()
	extra := &settings.VersionInfo{
		BuildVersion: "v2.0.0",
		Commit:       "embed789",
		BuildTime:    "2026-01-01T00:00:00Z",
	}
	details := newVersionDetails("1.0.0", "mycli", extra)

	embedder, ok := details["embedder"].(map[string]any)
	require.True(t, ok, "expected 'embedder' key in details")
	assert.Equal(t, "mycli", embedder["name"])
	assert.Equal(t, "v2.0.0", embedder["version"])
}

func TestNewVersionDetails_WithoutVersionExtra(t *testing.T) {
	t.Parallel()
	details := newVersionDetails("1.0.0", "scafctl", nil)
	assert.NotContains(t, details, "embedder")
}

func TestCommandVersion_UsesPath(t *testing.T) {
	t.Parallel()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandVersion(&settings.Run{}, ioStreams, "mycli", nil)
	assert.Contains(t, cmd.Short, "mycli")
}

func TestGetLatestVersionFromURL(t *testing.T) {
	t.Parallel()

	allowLoopbackCtx := func() context.Context {
		return config.WithConfig(context.Background(), &config.Config{
			HTTPClient: config.HTTPClientConfig{
				AllowedPrivateCIDRs: config.PrivateCIDRList("127.0.0.0/8", "::1/128"),
			},
		})
	}

	t.Run("strips v prefix on 200 release response", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "application/vnd.github+json", r.Header.Get("Accept"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v1.5.0"}`))
		}))
		defer srv.Close()

		got, err := getLatestVersionFromURL(allowLoopbackCtx(), srv.URL)
		require.NoError(t, err)
		assert.Equal(t, "1.5.0", got)
	})

	t.Run("enforces context IPPolicy and blocks loopback by default", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"tag_name":"v1.5.0"}`))
		}))
		defer srv.Close()

		_, err := getLatestVersionFromURL(context.Background(), srv.URL)
		require.Error(t, err)
		assert.ErrorIs(t, err, httpc.ErrBlockedByPolicy)
	})

	t.Run("returns error on non-200 status", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()

		_, err := getLatestVersionFromURL(allowLoopbackCtx(), srv.URL)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "status 403")
	})

	t.Run("returns error on malformed JSON", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{not-json`))
		}))
		defer srv.Close()

		_, err := getLatestVersionFromURL(allowLoopbackCtx(), srv.URL)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "decoding response")
	})
}

func TestCommandVersion_OfflineAndClientAlias(t *testing.T) {
	t.Parallel()

	for _, flagName := range []string{"--offline", "--client"} {
		t.Run(flagName+" skips GetLatestVersion and emits valid JSON", func(t *testing.T) {
			t.Parallel()
			called := false
			ioStreams, stdout, stderr := terminal.NewTestIOStreams()
			cliParams := settings.NewCliParams()

			cmd := CommandVersion(cliParams, ioStreams, "scafctl", nil, WithLatestVersionFunc(func(_ context.Context) (string, error) {
				called = true
				return "9.9.9", nil
			}))
			cmd.SetArgs([]string{flagName, "-o", "json"})

			require.NoError(t, cmd.Execute())
			assert.False(t, called, "%s must skip remote GetLatestVersion call", flagName)
			assert.Empty(t, stderr.String())

			var got map[string]any
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
			assert.Equal(t, "skipped", got["latestVersion"])
			assert.Equal(t, false, got["updateRequired"])
		})
	}
}

func TestCommandVersion_JSONStdoutCleanWhenLookupFails(t *testing.T) {
	t.Parallel()

	ioStreams, stdout, stderr := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandVersion(cliParams, ioStreams, "scafctl", nil, WithLatestVersionFunc(func(_ context.Context) (string, error) {
		return "", errors.New("network unreachable")
	}))
	cmd.SetArgs([]string{"-o", "json"})

	require.NoError(t, cmd.Execute())
	assert.Contains(t, stderr.String(), "network unreachable", "warning must be routed to stderr")
	assert.NotContains(t, stdout.String(), "network unreachable", "stdout JSON must not contain human warning text")

	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, "<unable to determine>", got["latestVersion"])
	assert.Equal(t, false, got["updateRequired"])
}

func TestCommandVersion_WithComparedVersion(t *testing.T) {
	t.Parallel()

	ioStreams, stdout, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	cmd := CommandVersion(
		cliParams,
		ioStreams,
		"mycli",
		&settings.VersionInfo{BuildVersion: "2.3.0"},
		WithComparedVersion("2.3.0"),
		WithLatestVersionFunc(func(_ context.Context) (string, error) {
			return "2.3.0", nil
		}),
	)
	cmd.SetArgs([]string{"-o", "json"})

	require.NoError(t, cmd.Execute())
	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, "2.3.0", got["latestVersion"])
	assert.Equal(t, false, got["updateRequired"])
}

func TestCommandVersion_DefaultFourLineAndKvxExpressions(t *testing.T) {
	orig := settings.VersionInformation
	defer func() { settings.VersionInformation = orig }()
	settings.VersionInformation = settings.VersionInfo{
		BuildVersion: "1.4.2",
		Commit:       "deadbeef",
		BuildTime:    "2026-03-01T00:00:00Z",
	}

	t.Run("default -o auto keeps compact borderless 4-line output", func(t *testing.T) {
		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		cmd := CommandVersion(cliParams, ioStreams, "scafctl", nil, WithDefaultOffline(true))
		cmd.SetArgs([]string{})
		require.NoError(t, cmd.Execute())

		out := strings.TrimSpace(stdout.String())
		lines := strings.Split(out, "\n")
		assert.Len(t, lines, 4, "default version output must remain 4 compact lines:\n%s", out)
		assert.NotContains(t, out, "┌")
		assert.NotContains(t, out, "╭")
		assert.NotContains(t, out, "│")
	})

	t.Run("-e _.buildVersion emits bare scalar string", func(t *testing.T) {
		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		cmd := CommandVersion(cliParams, ioStreams, "scafctl", nil, WithDefaultOffline(true))
		cmd.SetArgs([]string{"-e", "_.buildVersion"})
		require.NoError(t, cmd.Execute())

		assert.Equal(t, "1.4.2\n", stdout.String())
	})

	t.Run("-o quiet suppresses stdout", func(t *testing.T) {
		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		cmd := CommandVersion(cliParams, ioStreams, "scafctl", nil, WithDefaultOffline(true))
		cmd.SetArgs([]string{"-o", "quiet"})
		require.NoError(t, cmd.Execute())

		assert.Empty(t, stdout.String())
	})
}

func TestVersionColumnHints_BuildTimeNotFlex(t *testing.T) {
	t.Parallel()

	assert.False(t, versionColumnHints["buildTime"].Flex, "buildTime column should not stretch with Flex")
	assert.Equal(t, 28, versionColumnHints["buildTime"].MaxWidth)
}
