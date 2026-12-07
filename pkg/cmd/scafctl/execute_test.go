// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecute_SuccessAndEmbedderBinaryName(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	opts := &RootOptions{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
	}

	// Pass args via PreRunHook? Cobra uses os.Args when SetArgs is not called,
	// so verify Execute works with Root() customization via PreRunHook or os.Args.
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"mycli", "version", "-o", "json"}

	code := Execute(context.Background(), opts)
	assert.Equal(t, exitcode.Success, code, "stderr: %s", errBuf.String())

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
}

func TestExecute_ContextCancellationReturnsInterruptedAndPropagatesThroughPersistentPreRun(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	ctx, cancel := context.WithCancel(context.Background())

	var sawCanceled atomic.Bool
	opts := &RootOptions{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			// Cancel the parent context and verify cmd.Context() observes it
			// rather than being reset to context.Background() in PersistentPreRun.
			cancel()
			<-cmd.Context().Done()
			sawCanceled.Store(true)
			cmd.RunE = func(c *cobra.Command, _ []string) error {
				return c.Context().Err()
			}
			return nil
		},
	}

	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"mycli", "version"}

	code := Execute(ctx, opts)
	assert.True(t, sawCanceled.Load(), "subcommand context must inherit Execute context cancellation")
	assert.Equal(t, exitcode.Interrupted, code)
	assert.NotContains(t, errBuf.String(), "Error: context canceled")
}

func TestExecute_ContextCancellationReturnsInterruptedWhenCommandReturnsNil(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, _, _ := terminal.NewTestIOStreams()
	ctx, cancel := context.WithCancel(context.Background())

	opts := &RootOptions{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			cmd.RunE = func(c *cobra.Command, _ []string) error {
				cancel()
				<-c.Context().Done()
				// Watch-style commands catch context cancellation and return nil.
				return nil
			}
			return nil
		},
	}

	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"mycli", "version"}

	code := Execute(ctx, opts)
	assert.Equal(t, exitcode.Interrupted, code)
}

func TestRoot_OutputOnlyEmbedderIOStreamsFailsClosedOnStateClearWithoutYes(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))
	statePath := filepath.Join(tmpDir, "state.json")
	sd := state.NewData()
	sd.Parameters["env"] = "prod"
	require.NoError(t, state.SaveToFile(statePath, "", sd))

	var outBuf, errBuf bytes.Buffer
	cmd, cleanup := Root(&RootOptions{
		BinaryName: "mycli",
		ConfigPath: cfgPath,
		IOStreams:  &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf},
	})
	defer cleanup()

	cmd.SetArgs([]string{"state", "clear", "-f", statePath})
	err := cmd.Execute()
	require.Error(t, err, "output-only embedder IOStreams via Root must fail closed without --yes")
	assert.Contains(t, errBuf.String(), "pass --yes (-y) to confirm")
}

func TestExecute_UnhandledCobraErrorWritesToErrOut(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"scafctl", "nonexistent-subcommand-xyz"}

	code := Execute(context.Background(), &RootOptions{
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
	})
	assert.Equal(t, exitcode.GeneralError, code)
	assert.Empty(t, outBuf.String())
	assert.Contains(t, errBuf.String(), "unknown command")
	assert.True(t, strings.Contains(errBuf.String(), "✗") || strings.Contains(errBuf.String(), "[fail]"),
		"unhandled CLI error must use output.ErrorMessage formatting: %q", errBuf.String())
}

func TestRoot_StructuredOutputRoutesHumanAndWarningsToStderr(t *testing.T) {
	// Config with an invalid auth profile name triggers a startup warning in
	// PersistentPreRun; PreRunHook also emits w.Info and w.Warning.
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfgYAML := "auth:\n  entra:\n    profiles:\n      bad/profile:\n        clientId: test\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	cmd, cleanup := Root(&RootOptions{
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
		PreRunHook: func(c *cobra.Command, _ []string) error {
			w := writer.FromContext(c.Context())
			require.NotNil(t, w)
			w.Info("human status note")
			w.Warning("diagnostic warning")
			return nil
		},
	})
	defer cleanup()

	cmd.SetArgs([]string{"version", "-o", "json"})
	require.NoError(t, cmd.Execute())

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed), "stdout must remain pure JSON: %q", outBuf.String())
	assert.Contains(t, errBuf.String(), "human status note")
	assert.Contains(t, errBuf.String(), "diagnostic warning")
}

func TestExecute_NilContextAndTypedExitErrorPrecedence(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"scafctl", "version"}

	opts := &RootOptions{
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
		PreRunHook: func(cmd *cobra.Command, _ []string) error {
			cmd.RunE = func(_ *cobra.Command, _ []string) error {
				// Even if the underlying error wraps context.Canceled, an explicit
				// ExitError code must win when sigCtx itself was not canceled.
				return exitcode.WithCode(context.Canceled, exitcode.InvalidInput)
			}
			return nil
		},
	}

	//nolint:staticcheck // SA1012: intentionally exercising Execute's nil-context defensive guard
	code := Execute(nil, opts)
	assert.Equal(t, exitcode.InvalidInput, code)
	assert.NotContains(t, errBuf.String(), "Error:", "typed ExitError must not print a duplicate Error: line")
}

func TestShouldRouteHumanToStderr(t *testing.T) {
	t.Parallel()

	assert.False(t, shouldRouteHumanToStderr(nil))

	noOutCmd := &cobra.Command{Use: "noop"}
	assert.False(t, shouldRouteHumanToStderr(noOutCmd))

	newCmd := func(outputVal, outputFileVal string, snapshot bool) *cobra.Command {
		c := &cobra.Command{Use: "sample"}
		c.Flags().String("output", outputVal, "")
		c.Flags().String("output-file", outputFileVal, "")
		c.Flags().Bool("snapshot", snapshot, "")
		return c
	}

	for _, machineFmt := range []string{"json", "JSON", "yaml", "csv", "toml", "quiet", "test", "mermaid", "raw"} {
		assert.True(t, shouldRouteHumanToStderr(newCmd(machineFmt, "", false)), "format %q should route human output to stderr", machineFmt)
	}
	for _, humanFmt := range []string{"", "auto", "table", "list", "tree", "text"} {
		assert.False(t, shouldRouteHumanToStderr(newCmd(humanFmt, "", false)), "format %q should keep human output on stdout", humanFmt)
	}
	assert.False(t, shouldRouteHumanToStderr(newCmd("json", "/tmp/out.json", false)), "--output-file keeps stdout free for human confirmation")
	assert.False(t, shouldRouteHumanToStderr(newCmd("json", "", true)), "--snapshot keeps stdout free for human confirmation")
}

func TestExecute_ErrorFormatterDeduplicatesAndEmitsHintsAndHonorsOverrides(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })

	t.Run("unhandled non-ExitError formats through errfmt with embedder BinaryName", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		os.Args = []string{"mycli", "version", "--no-color"}
		code := Execute(context.Background(), &RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			ConfigPath: cfgPath,
			PreRunHook: func(cmd *cobra.Command, _ []string) error {
				cmd.RunE = func(_ *cobra.Command, _ []string) error {
					return fmt.Errorf("loading solution: %w", load.ErrNoSolutionFound)
				}
				return nil
			},
		})
		assert.Equal(t, exitcode.GeneralError, code)
		assert.Empty(t, outBuf.String())
		assert.NotContains(t, errBuf.String(), "loading solution:")
		assert.Contains(t, errBuf.String(), "[fail] no solution path provided")
		assert.Contains(t, errBuf.String(), `Hint: pass -f <path> or run 'mycli new solution <name> --description "<description>" --output-file solution.yaml' to scaffold one.`)
	})

	t.Run("--debug preserves full wrapped chain and --quiet suppresses Hint", func(t *testing.T) {
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		os.Args = []string{"mycli", "version", "--debug", "--quiet", "--no-color"}
		code := Execute(context.Background(), &RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			ConfigPath: cfgPath,
			PreRunHook: func(cmd *cobra.Command, _ []string) error {
				cmd.RunE = func(_ *cobra.Command, _ []string) error {
					return fmt.Errorf("loading solution: %w", load.ErrNoSolutionFound)
				}
				return nil
			},
		})
		assert.Equal(t, exitcode.GeneralError, code)
		assert.Contains(t, errBuf.String(), "[fail] loading solution: no solution path provided")
		assert.NotContains(t, errBuf.String(), "Hint:")
	})

	t.Run("RootOptions.ErrorFormatter overrides default formatter", func(t *testing.T) {
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		os.Args = []string{"mycli", "version", "--no-color"}
		code := Execute(context.Background(), &RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			ConfigPath: cfgPath,
			ErrorFormatter: func(err error, bin string, _ bool) writer.FormattedError {
				return writer.FormattedError{
					Message: "custom(" + bin + "): " + err.Error(),
					Hints:   []string{"custom-hint"},
				}
			},
			PreRunHook: func(cmd *cobra.Command, _ []string) error {
				cmd.RunE = func(_ *cobra.Command, _ []string) error {
					return load.ErrNoSolutionFound
				}
				return nil
			},
		})
		assert.Equal(t, exitcode.GeneralError, code)
		assert.Contains(t, errBuf.String(), "[fail] custom(mycli):")
		assert.Contains(t, errBuf.String(), "Hint: custom-hint")
	})
}

func TestRoot_SubcommandMountedEmbedderHintUsesInvocationPrefix(t *testing.T) {
	t.Parallel()

	emptyDir := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	platformCmd, cleanup := Root(&RootOptions{
		BinaryName: "acme",
		Use:        "platform",
		IOStreams:  ioStreams,
		ConfigPath: cfgPath,
	})
	defer cleanup()

	parentCmd := &cobra.Command{Use: "acme"}
	parentCmd.SilenceErrors = true
	parentCmd.SilenceUsage = true
	parentCmd.AddCommand(platformCmd)
	parentCmd.SetArgs([]string{"platform", "--cwd", emptyDir, "--no-color", "run", "solution"})

	err := parentCmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
	assert.Empty(t, outBuf.String())
	assert.Contains(t, errBuf.String(), `Hint: pass -f <path> or run 'acme platform new solution <name> --description "<description>" --output-file solution.yaml' to scaffold one.`)
}

func TestRoot_CatalogAuthProfileOverridesHint(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a")
			w.Header().Set("Content-Length", "2")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte("{}"))
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`))
	}))
	defer srv.Close()

	regHost := strings.TrimPrefix(srv.URL, "https://")
	writeCfg := func(t *testing.T, activeProfile string) string {
		t.Helper()
		var authBlock string
		if activeProfile != "" {
			authBlock = fmt.Sprintf("auth:\n  github:\n    activeProfile: %s\n", activeProfile)
		}
		cfgContent := fmt.Sprintf(`%scatalogs:
  - name: team-a
    type: oci
    url: oci://%s/team-a
    authProvider: github@team-a
    insecure: true
  - name: team-b
    type: oci
    url: oci://%s/team-b
    authProvider: github@team-b
    insecure: true
`, authBlock, regHost, regHost)
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))
		return cfgPath
	}

	runCLI := func(t *testing.T, cfgPath string, args ...string) string {
		t.Helper()
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		cmd, cleanup := Root(&RootOptions{
			BinaryName:                  "mycli",
			IOStreams:                   ioStreams,
			ConfigPath:                  cfgPath,
			DisableOfficialCatalog:      true,
			DisableOfficialProviders:    true,
			DisableOfficialAuthHandlers: true,
		})
		defer cleanup()
		cmd.SetArgs(args)
		err := cmd.Execute()
		require.Error(t, err)
		return errBuf.String()
	}

	t.Run("selected catalog profile used when no request override is set", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "")
		stderr := runCLI(t, writeCfg(t, ""), "--no-color", "catalog", "delete", "app@1.0.0", "--kind", "solution", "--catalog", "team-b", "--insecure")
		assert.Contains(t, stderr, "Hint: run 'mycli auth login github --auth-profile team-b' to authenticate.")
		assert.NotContains(t, stderr, "--auth-profile team-a")
		assert.Equal(t, 1, strings.Count(stderr, "Hint:"))
	})

	t.Run("--auth-profile flag overrides catalog profile in formatter and contextual hints", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "")
		stderr := runCLI(t, writeCfg(t, ""), "--no-color", "--auth-profile", "ci", "catalog", "delete", "app@1.0.0", "--kind", "solution", "--catalog", "team-b", "--insecure")
		assert.Contains(t, stderr, "Hint: run 'mycli auth login github --auth-profile ci' to authenticate.")
		assert.NotContains(t, stderr, "--auth-profile team-b")
		assert.Equal(t, 1, strings.Count(stderr, "Hint:"))
	})

	t.Run("AUTH_PROFILE environment variable overrides catalog profile", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "ci-env")
		stderr := runCLI(t, writeCfg(t, ""), "--no-color", "catalog", "delete", "app@1.0.0", "--kind", "solution", "--catalog", "team-b", "--insecure")
		assert.Contains(t, stderr, "Hint: run 'mycli auth login github --auth-profile ci-env' to authenticate.")
		assert.NotContains(t, stderr, "--auth-profile team-b")
		assert.Equal(t, 1, strings.Count(stderr, "Hint:"))
	})

	t.Run("explicit empty --auth-profile suppresses environment variable and retains catalog profile", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "ci-env")
		stderr := runCLI(t, writeCfg(t, ""), "--no-color", "--auth-profile=", "catalog", "delete", "app@1.0.0", "--kind", "solution", "--catalog", "team-b", "--insecure")
		assert.Contains(t, stderr, "Hint: run 'mycli auth login github --auth-profile team-b' to authenticate.")
		assert.NotContains(t, stderr, "ci-env")
		assert.Equal(t, 1, strings.Count(stderr, "Hint:"))
	})

	t.Run("explicit --auth-profile default preserves --auth-profile default even when activeProfile is unset", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "ci-env")
		stderr := runCLI(t, writeCfg(t, ""), "--no-color", "--auth-profile", "default", "catalog", "delete", "app@1.0.0", "--kind", "solution", "--catalog", "team-b", "--insecure")
		assert.Contains(t, stderr, "Hint: run 'mycli auth login github --auth-profile default' to authenticate.")
		assert.NotContains(t, stderr, "--auth-profile team-b")
		assert.NotContains(t, stderr, "ci-env")
		assert.Equal(t, 1, strings.Count(stderr, "Hint:"))
	})

	t.Run("explicit --auth-profile default emits --auth-profile default when handler activeProfile is configured", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "")
		stderr := runCLI(t, writeCfg(t, "work"), "--no-color", "--auth-profile", "default", "catalog", "delete", "app@1.0.0", "--kind", "solution", "--catalog", "team-b", "--insecure")
		assert.Contains(t, stderr, "Hint: run 'mycli auth login github --auth-profile default' to authenticate.")
		assert.NotContains(t, stderr, "--auth-profile team-b")
		assert.NotContains(t, stderr, "--auth-profile work")
		assert.Equal(t, 1, strings.Count(stderr, "Hint:"))
	})
}

func TestRoot_AuthTokenLocalProfileOverridesHint(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	runTokenGetCtx := func(t *testing.T, baseCtx context.Context, customFmt writer.ErrorFormatter, args ...string) string {
		t.Helper()
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		cmd, cleanup := Root(&RootOptions{
			BinaryName:                  "mycli",
			IOStreams:                   ioStreams,
			ConfigPath:                  cfgPath,
			ErrorFormatter:              customFmt,
			DisableOfficialCatalog:      true,
			DisableOfficialProviders:    true,
			DisableOfficialAuthHandlers: true,
			PreRunHook: func(c *cobra.Command, _ []string) error {
				reg := auth.NewRegistry()
				mock := auth.NewMockHandler("github")
				mock.GetTokenErr = auth.NewError("github", "get_token", auth.ErrNotAuthenticated)
				require.NoError(t, reg.Register(mock))
				c.SetContext(auth.WithRegistry(c.Context(), reg))
				return nil
			},
		})
		defer cleanup()
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(baseCtx)
		require.Error(t, err)
		return errBuf.String()
	}

	t.Run("local --profile work overrides --auth-profile ci in token error hints", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "")
		stderr := runTokenGetCtx(t, context.Background(), nil, "--no-color", "--auth-profile", "ci", "auth", "token", "get", "github", "--profile", "work")
		assert.Contains(t, stderr, "Hint: run 'mycli auth login github --auth-profile work' to authenticate.")
		assert.NotContains(t, stderr, "--auth-profile ci")
		assert.Equal(t, 1, strings.Count(stderr, "Hint:"))
	})

	t.Run("local --profile default overrides --auth-profile ci and emits --auth-profile default", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "ci")
		stderr := runTokenGetCtx(t, context.Background(), nil, "--no-color", "--auth-profile", "ci", "auth", "token", "get", "github", "--profile", "default")
		assert.Contains(t, stderr, "Hint: run 'mycli auth login github --auth-profile default' to authenticate.")
		assert.NotContains(t, stderr, "--auth-profile ci")
		assert.Equal(t, 1, strings.Count(stderr, "Hint:"))
	})

	t.Run("local --profile overrides embedder context ProfileFromContext for work and default", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "")
		embedderCtx := auth.WithProfile(context.Background(), "ci")

		stderrWork := runTokenGetCtx(t, embedderCtx, nil, "--no-color", "auth", "token", "get", "github", "--profile", "work")
		assert.Contains(t, stderrWork, "Hint: run 'mycli auth login github --auth-profile work' to authenticate.")
		assert.NotContains(t, stderrWork, "--auth-profile ci")
		assert.Equal(t, 1, strings.Count(stderrWork, "Hint:"))

		stderrDefault := runTokenGetCtx(t, embedderCtx, nil, "--no-color", "auth", "token", "get", "github", "--profile", "default")
		assert.Contains(t, stderrDefault, "Hint: run 'mycli auth login github --auth-profile default' to authenticate.")
		assert.NotContains(t, stderrDefault, "--auth-profile ci")
		assert.Equal(t, 1, strings.Count(stderrDefault, "Hint:"))

		stderrGlobal := runTokenGetCtx(t, embedderCtx, nil, "--no-color", "--auth-profile", "stage", "auth", "token", "get", "github")
		assert.Contains(t, stderrGlobal, "Hint: run 'mycli auth login github --auth-profile stage' to authenticate.")
		assert.NotContains(t, stderrGlobal, "--auth-profile ci")
		assert.Equal(t, 1, strings.Count(stderrGlobal, "Hint:"))

		stderrInherited := runTokenGetCtx(t, embedderCtx, nil, "--no-color", "auth", "token", "get", "github")
		assert.Contains(t, stderrInherited, "Hint: run 'mycli auth login github --auth-profile ci' to authenticate.")
		assert.Equal(t, 1, strings.Count(stderrInherited, "Hint:"))
	})

	t.Run("custom RootOptions.ErrorFormatter override is preserved with local --profile", func(t *testing.T) {
		t.Setenv("MYCLI_AUTH_PROFILE", "")
		custom := func(err error, bin string, _ bool) writer.FormattedError {
			return writer.FormattedError{
				Message: "custom(" + bin + "): " + err.Error(),
				Hints:   []string{"custom-token-hint"},
			}
		}
		stderr := runTokenGetCtx(t, context.Background(), custom, "--no-color", "--auth-profile", "ci", "auth", "token", "get", "github", "--profile", "work")
		assert.Contains(t, stderr, "custom(mycli):")
		assert.Contains(t, stderr, "Hint: custom-token-hint")
	})
}

func TestExecute_WrappedCommandErrorsPrintOnce(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	// A regular file passed as --cache-dir causes plugin cache listing to fail.
	notADir := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(notADir, []byte("x"), 0o600))

	badKubeconfig := filepath.Join(t.TempDir(), "bad-kubeconfig")
	require.NoError(t, os.WriteFile(badKubeconfig, []byte(":::not valid yaml:::["), 0o600))

	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })

	cases := []struct {
		name string
		args []string
	}{
		{
			name: "plugins list",
			args: []string{"scafctl", "--no-color", "plugins", "list", "--cache-dir", notADir},
		},
		{
			name: "plugins prune",
			args: []string{"scafctl", "--no-color", "plugins", "prune", "--all", "--cache-dir", notADir},
		},
		{
			name: "plugins remove",
			args: []string{"scafctl", "--no-color", "plugins", "remove", "nonexistent", "--cache-dir", notADir},
		},
		{
			name: "kube status",
			args: []string{"scafctl", "--no-color", "kube", "status", "--kubeconfig", badKubeconfig},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ioStreams, _, errBuf := terminal.NewTestIOStreams()
			os.Args = tc.args
			code := Execute(context.Background(), &RootOptions{
				IOStreams:  ioStreams,
				ConfigPath: cfgPath,
			})
			assert.NotEqual(t, exitcode.Success, code)
			assert.Equal(t, 1, strings.Count(errBuf.String(), "[fail]"),
				"command error must be printed exactly once: %q", errBuf.String())
		})
	}
}
