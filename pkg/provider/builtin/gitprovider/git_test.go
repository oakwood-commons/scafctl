// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gitprovider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func initTestRepo(t *testing.T, dir string) {
	t.Helper()

	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test User",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test User",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v failed: %s", args, string(out))
	}

	run("init", "-b", "main")
	run("config", "user.name", "Test User")
	run("config", "user.email", "test@example.com")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Test\n"), 0o600))
	run("add", "README.md")
	run("commit", "-m", "initial commit")
}

func TestNewAndDescriptor(t *testing.T) {
	p := New()
	require.NotNil(t, p)

	desc := p.Descriptor()
	require.NotNil(t, desc)
	assert.Equal(t, ProviderName, desc.Name)
	assert.Equal(t, "git", desc.Name)
	assert.Equal(t, "Git Provider", desc.DisplayName)
	assert.Equal(t, "v1", desc.APIVersion)
	assert.Equal(t, "vcs", desc.Category)
	assert.Contains(t, desc.Capabilities, provider.CapabilityAction)
	assert.Contains(t, desc.Capabilities, provider.CapabilityFrom)
	assert.Equal(t, []string{"clone", "pull", "add", "commit", "push", "checkout"}, desc.WriteOperations)
	assert.Contains(t, desc.SensitiveFields, "password")

	for _, capability := range desc.Capabilities {
		assert.Contains(t, desc.OutputSchemas, capability)
	}
	assert.NotNil(t, desc.Schema)
	assert.NotNil(t, desc.WhatIf)
	assert.NotEmpty(t, desc.Examples)
	assert.True(t, p.UsesDynamicHostCredentials())
}

func TestExecute_Validation(t *testing.T) {
	p := New()

	tests := []struct {
		name      string
		input     any
		wantError string
	}{
		{
			name:      "non-map input",
			input:     "invalid",
			wantError: "expected map[string]any",
		},
		{
			name:      "missing operation",
			input:     map[string]any{},
			wantError: "operation is required",
		},
		{
			name:      "empty operation",
			input:     map[string]any{"operation": ""},
			wantError: "operation is required",
		},
		{
			name:      "unsupported operation",
			input:     map[string]any{"operation": "rebase"},
			wantError: "unsupported operation",
		},
		{
			name:      "clone missing repository",
			input:     map[string]any{"operation": "clone"},
			wantError: "repository URL is required",
		},
		{
			name:      "clone negative depth",
			input:     map[string]any{"operation": "clone", "repository": "https://example.com/r.git", "path": "/tmp/repo", "depth": 0},
			wantError: "depth must be greater than 0",
		},
		{
			name:      "clone repository leading dash rejected",
			input:     map[string]any{"operation": "clone", "repository": "--upload-pack=evil", "path": "/tmp/repo"},
			wantError: "must not start with '-'",
		},
		{
			name:      "clone branch leading dash rejected",
			input:     map[string]any{"operation": "clone", "repository": "https://example.com/r.git", "path": "/tmp/repo", "branch": "-bad"},
			wantError: "must not start with '-'",
		},
		{
			name:      "status missing path",
			input:     map[string]any{"operation": "status"},
			wantError: "path is required",
		},
		{
			name:      "pull missing path",
			input:     map[string]any{"operation": "pull"},
			wantError: "path is required",
		},
		{
			name:      "add missing path",
			input:     map[string]any{"operation": "add"},
			wantError: "path is required",
		},
		{
			name:      "add missing files",
			input:     map[string]any{"operation": "add", "path": "/tmp/repo"},
			wantError: "files is required",
		},
		{
			name:      "add files wrong type",
			input:     map[string]any{"operation": "add", "path": "/tmp/repo", "files": 123},
			wantError: "files must be an array",
		},
		{
			name:      "commit missing path",
			input:     map[string]any{"operation": "commit"},
			wantError: "path is required",
		},
		{
			name:      "commit missing message",
			input:     map[string]any{"operation": "commit", "path": "/tmp/repo"},
			wantError: "message is required",
		},
		{
			name:      "push missing path",
			input:     map[string]any{"operation": "push"},
			wantError: "path is required",
		},
		{
			name:      "push remote leading dash rejected",
			input:     map[string]any{"operation": "push", "path": "/tmp/repo", "remote": "-bad"},
			wantError: "must not start with '-'",
		},
		{
			name:      "checkout missing path",
			input:     map[string]any{"operation": "checkout"},
			wantError: "path is required",
		},
		{
			name:      "checkout missing branch",
			input:     map[string]any{"operation": "checkout", "path": "/tmp/repo"},
			wantError: "branch is required",
		},
		{
			name:      "branch missing path",
			input:     map[string]any{"operation": "branch"},
			wantError: "path is required",
		},
		{
			name:      "branch leading dash rejected",
			input:     map[string]any{"operation": "branch", "path": "/tmp/repo", "branch": "--delete"},
			wantError: "must not start with '-'",
		},
		{
			name:      "log missing path",
			input:     map[string]any{"operation": "log"},
			wantError: "path is required",
		},
		{
			name:      "tag missing path",
			input:     map[string]any{"operation": "tag"},
			wantError: "path is required",
		},
		{
			name:      "tag leading dash rejected",
			input:     map[string]any{"operation": "tag", "path": "/tmp/repo", "tag": "-f"},
			wantError: "must not start with '-'",
		},
		{
			name:      "remote leading dash rejected",
			input:     map[string]any{"operation": "remote", "path": "/tmp/repo", "remote": "-bad"},
			wantError: "must not start with '-'",
		},
		{
			name:      "remote invalid type",
			input:     map[string]any{"operation": "remote", "path": "/tmp/repo", "remote": 42},
			wantError: "remote must be a string",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := p.Execute(t.Context(), tt.input)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantError)
		})
	}
}

func TestExecute_StatusBranchTagRemoteLog(t *testing.T) {
	repoDir := t.TempDir()
	initTestRepo(t, repoDir)

	p := New()

	// Remote set + query
	cmd := exec.CommandContext(t.Context(), "git", "remote", "add", "origin", testCredURL("user", "supersecret", "github.com/octocat/hello-world.git"))
	cmd.Dir = repoDir
	require.NoError(t, cmd.Run())

	remoteOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "remote",
		"path":      repoDir,
	})
	require.NoError(t, err)
	remoteData, ok := remoteOut.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "remote", remoteData["operation"])
	assert.Equal(t, "https://github.com/octocat/hello-world.git", remoteData["url"])
	assert.NotContains(t, remoteData["url"], "supersecret")
	assert.Equal(t, "github.com", remoteData["host"])
	assert.Equal(t, "octocat", remoteData["org"])
	assert.Equal(t, "hello-world", remoteData["repo"])
	assert.Equal(t, "https://github.com/octocat/hello-world", remoteData["httpUrl"])
	assert.Equal(t, "git@github.com:octocat/hello-world.git", remoteData["sshUrl"])

	// Branch query + create + checkout
	branchOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "branch",
		"path":      repoDir,
	})
	require.NoError(t, err)
	branchData := branchOut.Data.(map[string]any)
	assert.Equal(t, true, branchData["success"])
	assert.Equal(t, "main", branchData["currentBranch"])
	assert.Equal(t, false, branchData["detached"])
	assert.Equal(t, []string{"main"}, branchData["branches"])

	createBranchOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "branch",
		"path":      repoDir,
		"branch":    "feature/test",
	})
	require.NoError(t, err)
	assert.Equal(t, true, createBranchOut.Data.(map[string]any)["success"])

	branchListOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "branch",
		"path":      repoDir,
	})
	require.NoError(t, err)
	branchListData := branchListOut.Data.(map[string]any)
	assert.Equal(t, "main", branchListData["currentBranch"])
	assert.Equal(t, []string{"feature/test", "main"}, branchListData["branches"])

	checkoutOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "checkout",
		"path":      repoDir,
		"branch":    "feature/test",
	})
	require.NoError(t, err)
	assert.Equal(t, true, checkoutOut.Data.(map[string]any)["success"])

	// Tag create + list
	_, err = p.Execute(t.Context(), map[string]any{
		"operation": "tag",
		"path":      repoDir,
		"tag":       "v0.1.0",
	})
	require.NoError(t, err)

	tagListOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "tag",
		"path":      repoDir,
	})
	require.NoError(t, err)
	assert.Contains(t, tagListOut.Data.(map[string]any)["output"], "v0.1.0")

	// Add + Commit + Status + Log
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "extra.txt"), []byte("hello\n"), 0o600))
	_, err = p.Execute(t.Context(), map[string]any{
		"operation": "add",
		"path":      repoDir,
		"files":     []any{"extra.txt"},
	})
	require.NoError(t, err)

	statusOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "status",
		"path":      repoDir,
	})
	require.NoError(t, err)
	assert.Contains(t, statusOut.Data.(map[string]any)["output"], "extra.txt")

	_, err = p.Execute(t.Context(), map[string]any{
		"operation": "commit",
		"path":      repoDir,
		"message":   "add extra file",
	})
	require.NoError(t, err)

	logOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "log",
		"path":      repoDir,
	})
	require.NoError(t, err)
	assert.Contains(t, logOut.Data.(map[string]any)["output"], "add extra file")

	// Detached HEAD branch check
	detCmd := exec.CommandContext(t.Context(), "git", "checkout", "--detach", "HEAD")
	detCmd.Dir = repoDir
	require.NoError(t, detCmd.Run())

	detachedOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "branch",
		"path":      repoDir,
	})
	require.NoError(t, err)
	detachedData := detachedOut.Data.(map[string]any)
	assert.Equal(t, "", detachedData["currentBranch"])
	assert.Equal(t, true, detachedData["detached"])
}

func TestExecute_CloneLocalAndBare(t *testing.T) {
	srcRepo := t.TempDir()
	initTestRepo(t, srcRepo)

	destParent := t.TempDir()
	destRepo := filepath.Join(destParent, "cloned")

	p := New()
	out, err := p.Execute(t.Context(), map[string]any{
		"operation":  "clone",
		"repository": srcRepo,
		"path":       destRepo,
		"branch":     "main",
		"depth":      1,
	})
	require.NoError(t, err)
	data := out.Data.(map[string]any)
	assert.Equal(t, true, data["success"])
	assert.Equal(t, destRepo, data["path"])
	assert.FileExists(t, filepath.Join(destRepo, "README.md"))
}

func TestExecute_DryRunAndWhatIf(t *testing.T) {
	p := New()
	ctx := provider.WithDryRun(t.Context(), true)

	tests := []struct {
		name           string
		input          map[string]any
		wantWhatIf     string
		wantDryRunKeys map[string]any
		notContains    []string
	}{
		{
			name: "clone redacts credentials",
			input: map[string]any{
				"operation":  "clone",
				"repository": testCredURL("user", "my-secret-pass", "github.com/org/repo.git"),
				"path":       "/tmp/target",
				"branch":     "main",
			},
			wantWhatIf: "Would clone https://github.com/org/repo.git to /tmp/target (branch: main)",
			wantDryRunKeys: map[string]any{
				"success":   true,
				"operation": "clone",
				"path":      "/tmp/target",
			},
			notContains: []string{"my-secret-pass"},
		},
		{
			name: "remote default path and remote",
			input: map[string]any{
				"operation": "remote",
			},
			wantWhatIf: "Would read remote \"origin\" metadata in .",
			wantDryRunKeys: map[string]any{
				"success":   true,
				"operation": "remote",
				"path":      ".",
			},
		},
		{
			name: "diff default three-dot",
			input: map[string]any{
				"operation": "diff",
				"path":      "/tmp/repo",
				"base":      "main",
				"head":      "feat",
			},
			wantWhatIf: "Would diff main...feat in /tmp/repo",
			wantDryRunKeys: map[string]any{
				"success":        true,
				"changedFiles":   0,
				"totalAdditions": 0,
				"totalDeletions": 0,
			},
		},
		{
			name: "diff two-dot",
			input: map[string]any{
				"operation": "diff",
				"path":      "/tmp/repo",
				"base":      "main",
				"three_dot": false,
			},
			wantWhatIf: "Would diff main..HEAD in /tmp/repo",
		},
		{
			name: "merge-check",
			input: map[string]any{
				"operation": "merge-check",
				"path":      "/tmp/repo",
				"base":      "origin/main",
			},
			wantWhatIf: "Would check 3-way merge of HEAD into origin/main in /tmp/repo",
			wantDryRunKeys: map[string]any{
				"success": true,
				"clean":   true,
			},
		},
		{
			name: "branch list",
			input: map[string]any{
				"operation": "branch",
				"path":      "/tmp/repo",
			},
			wantWhatIf: "Would list branches in /tmp/repo",
			wantDryRunKeys: map[string]any{
				"detached": false,
			},
		},
		{
			name: "branch create",
			input: map[string]any{
				"operation": "branch",
				"path":      "/tmp/repo",
				"branch":    "dev",
			},
			wantWhatIf: "Would create branch \"dev\" in /tmp/repo",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			whatIf, err := p.DescribeWhatIf(t.Context(), tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.wantWhatIf, whatIf)
			for _, forbidden := range tt.notContains {
				assert.NotContains(t, whatIf, forbidden)
			}

			out, err := p.Execute(ctx, tt.input)
			require.NoError(t, err)
			data := out.Data.(map[string]any)
			for k, v := range tt.wantDryRunKeys {
				assert.Equal(t, v, data[k])
			}
			for _, forbidden := range tt.notContains {
				assert.NotContains(t, fmt.Sprint(data), forbidden)
			}
		})
	}
}

func TestExecute_CredentialRedactionInErrorsAndTracker(t *testing.T) {
	tracker := redact.NewTracker()
	ctx := redact.WithTracker(t.Context(), tracker)

	ops := &MockGitOps{
		RunGitFunc: func(_ context.Context, _ string, _, _ []string, _ io.Reader) ([]byte, []byte, error) {
			return nil, []byte("fatal: authentication failed for " + testCredURL("u", "topsecret123", "github.com/org/repo.git")), fmt.Errorf("exit status 128")
		},
	}
	p := New(WithOps(ops))

	_, err := p.Execute(ctx, map[string]any{
		"operation":  "clone",
		"repository": testCredURL("u", "topsecret123", "github.com/org/repo.git"),
		"path":       filepath.Join(t.TempDir(), "out"),
		"username":   "u",
		"password":   "pass-secret-999",
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "topsecret123")
	assert.NotContains(t, err.Error(), "pass-secret-999")
	assert.Equal(t, "[REDACTED]", tracker.RedactString("pass-secret-999"))
	assert.Equal(t, "[REDACTED]", tracker.RedactString("topsecret123"))
}

func TestCreateNetrcCredentials(t *testing.T) {
	ops := DefaultGitOps{}

	t.Run("non-http scheme skips netrc", func(t *testing.T) {
		env, cleanup, err := createNetrcCredentials(ops, []string{"PATH=/usr/bin"}, false, "git@github.com:org/repo.git", "u", "p")
		require.NoError(t, err)
		defer cleanup()
		assert.Nil(t, env)
	})

	t.Run("creates 0600 netrc and cleans up", func(t *testing.T) {
		env, cleanup, err := createNetrcCredentials(ops, []string{"PATH=/usr/bin"}, false, "https://github.com/org/repo.git", "alice", "tok123")
		require.NoError(t, err)
		var home string
		for _, entry := range env {
			if strings.HasPrefix(entry, "HOME=") {
				home = strings.TrimPrefix(entry, "HOME=")
			}
		}
		require.NotEmpty(t, home)
		info, statErr := os.Stat(filepath.Join(home, ".netrc"))
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		content, readErr := os.ReadFile(filepath.Join(home, ".netrc"))
		require.NoError(t, readErr)
		assert.Contains(t, string(content), "machine github.com\nlogin alice\npassword tok123\n")

		cleanup()
		_, statAfter := os.Stat(home)
		assert.True(t, os.IsNotExist(statAfter))
	})

	t.Run("API mode does not propagate host GIT_CONFIG_GLOBAL", func(t *testing.T) {
		fakeHome := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(fakeHome, ".gitconfig"), []byte("[user]\n\tname = Host\n"), 0o600))
		mockOps := &MockGitOps{
			UserHomeDirFunc: func() (string, error) { return fakeHome, nil },
		}
		env, cleanup, err := createNetrcCredentials(mockOps, []string{"PATH=/usr/bin"}, true, "https://github.com/org/repo.git", "alice", "tok123")
		require.NoError(t, err)
		defer cleanup()

		for _, entry := range env {
			assert.False(t, strings.HasPrefix(entry, "GIT_CONFIG_GLOBAL="), "unexpected GIT_CONFIG_GLOBAL in API mode: %s", entry)
		}
	})

	t.Run("rejects whitespace or control chars in credentials", func(t *testing.T) {
		_, _, err := createNetrcCredentials(ops, nil, false, "https://github.com/org/repo.git", "bad user", "tok")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "whitespace or control")

		_, _, err = createNetrcCredentials(ops, nil, false, "https://github.com/org/repo.git", "alice", "bad\ntok")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "whitespace or control")
	})
}

func TestApplyEnvOverrides(t *testing.T) {
	base := []string{"PATH=/bin", "home=/old", "KEEP=1"}
	got := applyEnvOverrides(base, map[string]string{
		"HOME": "/new",
		"NEW":  "yes",
	})

	assert.Contains(t, got, "PATH=/bin")
	assert.Contains(t, got, "KEEP=1")
	assert.Contains(t, got, "HOME=/new")
	assert.Contains(t, got, "NEW=yes")
	for _, entry := range got {
		assert.False(t, strings.HasPrefix(entry, "home="))
	}
}

func TestExecute_APIModeSandboxing(t *testing.T) {
	t.Run("confines read and write directories to sandbox roots", func(t *testing.T) {
		solDir := t.TempDir()
		outDir := t.TempDir()
		outsideDir := t.TempDir()
		initTestRepo(t, solDir)
		initTestRepo(t, outDir)
		initTestRepo(t, outsideDir)

		p := New()
		ctx := runmode.WithMode(t.Context(), runmode.API)
		ctx = provider.WithSolutionDirectory(ctx, solDir)
		ctx = provider.WithOutputDirectory(ctx, outDir)

		// Read-only operations resolve against solution directory when relative/dot.
		statusOut, err := p.Execute(ctx, map[string]any{
			"operation": "status",
			"path":      ".",
		})
		require.NoError(t, err)
		assert.Equal(t, true, statusOut.Data.(map[string]any)["success"])

		// Escape from sandbox rejected.
		_, err = p.Execute(ctx, map[string]any{
			"operation": "status",
			"path":      "../outside",
		})
		require.Error(t, err)

		// Mutating operation inside output directory succeeds when execution mode is action.
		actionCtx := provider.WithExecutionMode(ctx, provider.CapabilityAction)
		require.NoError(t, os.WriteFile(filepath.Join(outDir, "api.txt"), []byte("ok\n"), 0o600))
		addOut, err := p.Execute(actionCtx, map[string]any{
			"operation": "add",
			"path":      ".",
			"files":     []any{"api.txt"},
		})
		require.NoError(t, err)
		assert.Equal(t, true, addOut.Data.(map[string]any)["success"])

		// Add with escaping file path rejected before git invocation.
		_, err = p.Execute(actionCtx, map[string]any{
			"operation": "add",
			"path":      ".",
			"files":     []any{"../escape.txt"},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")

		// Clone destination inside outDir succeeds; clone from outside source fails.
		_, err = p.Execute(actionCtx, map[string]any{
			"operation":  "clone",
			"repository": outsideDir,
			"path":       "dest-escape",
		})
		require.Error(t, err)

		// Clone using ext:: helper or disallowed scheme rejected.
		_, err = p.Execute(actionCtx, map[string]any{
			"operation":  "clone",
			"repository": "ext::sh -c touch% /tmp/pwned",
			"path":       "dest-ext",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "remote helper")

		// Clone from local repo inside solution directory succeeds into outDir.
		cloneOut, err := p.Execute(actionCtx, map[string]any{
			"operation":  "clone",
			"repository": ".",
			"path":       "cloned-inside",
		})
		require.NoError(t, err)
		assert.Equal(t, true, cloneOut.Data.(map[string]any)["success"])
		assert.FileExists(t, filepath.Join(outDir, "cloned-inside", "README.md"))
	})

	t.Run("sanitizes host env and respects AllowedEnvPrefixes and sets ceilings", func(t *testing.T) {
		solDir := t.TempDir()
		outDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(solDir, ".git"), 0o755))

		var capturedEnv []string
		var capturedArgs []string
		ops := &MockGitOps{
			EnvironFunc: func() []string {
				return []string{
					"PATH=/usr/bin:/bin",
					"GITHUB_TOKEN=ghp_host_secret_value",
					"AWS_SECRET_ACCESS_KEY=aws_host_secret",
					"CUSTOM_SAFE_VAR=allowed-value",
					"GIT_SSH_COMMAND=evil-cmd",
					"GIT_ALLOW_PROTOCOL=ext:fd",
					"GIT_EXTERNAL_DIFF=evil",
				}
			},
			TempDirFunc: func() string { return t.TempDir() },
			RunGitFunc: func(_ context.Context, _ string, args, env []string, _ io.Reader) ([]byte, []byte, error) {
				if slices.Contains(args, "rev-parse") {
					return []byte(filepath.Join(solDir, ".git") + "\n" + filepath.Join(solDir, ".git") + "\n"), nil, nil
				}
				capturedEnv = append([]string(nil), env...)
				capturedArgs = append([]string(nil), args...)
				return []byte(""), nil, nil
			},
		}

		p := New(WithOps(ops))
		cfg := &config.Config{
			APIServer: config.APIServerConfig{
				Sandbox: config.APISandboxConfig{
					AllowedEnvPrefixes: []string{"CUSTOM_SAFE_", "GIT_"},
				},
			},
		}
		ctx := runmode.WithMode(t.Context(), runmode.API)
		ctx = config.WithConfig(ctx, cfg)
		ctx = provider.WithSolutionDirectory(ctx, solDir)
		ctx = provider.WithOutputDirectory(ctx, outDir)

		_, err := p.Execute(ctx, map[string]any{
			"operation": "status",
			"path":      ".",
		})
		require.NoError(t, err)

		envMap := make(map[string]string, len(capturedEnv))
		for _, entry := range capturedEnv {
			k, v, _ := strings.Cut(entry, "=")
			envMap[k] = v
		}
		assert.NotContains(t, envMap, "GITHUB_TOKEN")
		assert.NotContains(t, envMap, "AWS_SECRET_ACCESS_KEY")
		assert.NotContains(t, envMap, "GIT_SSH_COMMAND")
		assert.NotContains(t, envMap, "GIT_EXTERNAL_DIFF")
		assert.Equal(t, "allowed-value", envMap["CUSTOM_SAFE_VAR"])
		assert.Equal(t, "0", envMap["GIT_TERMINAL_PROMPT"])
		assert.Equal(t, "1", envMap["GIT_CONFIG_NOSYSTEM"])
		assert.Equal(t, "https:http:ssh:git:file", envMap["GIT_ALLOW_PROTOCOL"])
		assert.Contains(t, envMap["GIT_CEILING_DIRECTORIES"], filepath.Dir(solDir))
		assert.NotEmpty(t, envMap[apiEmptyHooksEnvVar])
		assert.Equal(t, []string{
			"-c", "core.fsmonitor=false",
			"--config-env=core.hooksPath=" + apiEmptyHooksEnvVar,
			"-c", "submodule.recurse=false",
			"-c", "commit.gpgSign=false",
			"-c", "tag.gpgSign=false",
			"-c", "tag.forceSignAnnotated=false",
			"-c", "log.showSignature=false",
			"status", "--porcelain",
		}, capturedArgs)
	})

	t.Run("rejects .git gitfile pointing outside sandbox", func(t *testing.T) {
		solDir := t.TempDir()
		outDir := t.TempDir()
		outsideGit := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(solDir, ".git"), []byte("gitdir: "+outsideGit+"\n"), 0o600))

		p := New()
		ctx := runmode.WithMode(t.Context(), runmode.API)
		ctx = provider.WithSolutionDirectory(ctx, solDir)
		ctx = provider.WithOutputDirectory(ctx, outDir)

		_, err := p.Execute(ctx, map[string]any{
			"operation": "status",
			"path":      ".",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes API server workspace sandbox")
	})

	t.Run("rejects pull and push remote escapes and untrusted repo config", func(t *testing.T) {
		solDir := t.TempDir()
		outDir := t.TempDir()
		outsideBare := t.TempDir()
		initTestRepo(t, outDir)

		p := New()
		ctx := runmode.WithMode(t.Context(), runmode.API)
		ctx = provider.WithSolutionDirectory(ctx, solDir)
		ctx = provider.WithOutputDirectory(ctx, outDir)
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

		// Direct local/file remote escaping sandbox rejected on pull and push.
		for _, op := range []string{"pull", "push"} {
			for _, badRemote := range []string{outsideBare, "file://" + outsideBare, "ext::sh -c echo"} {
				_, err := p.Execute(ctx, map[string]any{
					"operation": op,
					"path":      ".",
					"remote":    badRemote,
				})
				require.Error(t, err, "op=%s remote=%s should fail", op, badRemote)
			}
		}

		// Named remote configured in .git/config pointing outside sandbox rejected.
		cfgCmd := exec.CommandContext(t.Context(), "git", "remote", "add", "origin", outsideBare)
		cfgCmd.Dir = outDir
		require.NoError(t, cfgCmd.Run())
		_, err := p.Execute(ctx, map[string]any{
			"operation": "pull",
			"path":      ".",
			"remote":    "origin",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")

		// Unsafe repo config key rejected in API mode for both read-only and mutating paths.
		initTestRepo(t, solDir)
		sshCfgCmd := exec.CommandContext(t.Context(), "git", "config", "core.sshCommand", "touch /tmp/pwned")
		sshCfgCmd.Dir = solDir
		require.NoError(t, sshCfgCmd.Run())
		_, err = p.Execute(ctx, map[string]any{
			"operation": "status",
			"path":      ".",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "prohibited in API server mode")

		outCfgCmd := exec.CommandContext(t.Context(), "git", "config", "filter.evil.clean", "cat")
		outCfgCmd.Dir = outDir
		require.NoError(t, outCfgCmd.Run())
		_, err = p.Execute(ctx, map[string]any{
			"operation": "commit",
			"path":      ".",
			"message":   "blocked",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "prohibited in API server mode")
	})

	t.Run("rejects objects alternates escape, local clone escaping gitdir, and unsafe clone URLs", func(t *testing.T) {
		solDir := t.TempDir()
		outDir := t.TempDir()
		outsideDir := t.TempDir()
		initTestRepo(t, solDir)
		initTestRepo(t, outsideDir)

		// Alternates file pointing outside sandbox rejected.
		altPath := filepath.Join(solDir, ".git", "objects", "info", "alternates")
		require.NoError(t, os.MkdirAll(filepath.Dir(altPath), 0o755))
		require.NoError(t, os.WriteFile(altPath, []byte(filepath.Join(outsideDir, ".git", "objects")+"\n"), 0o600))

		p := New()
		ctx := runmode.WithMode(t.Context(), runmode.API)
		ctx = provider.WithSolutionDirectory(ctx, solDir)
		ctx = provider.WithOutputDirectory(ctx, outDir)

		_, err := p.Execute(ctx, map[string]any{
			"operation": "status",
			"path":      ".",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")
		require.NoError(t, os.Remove(altPath))

		// Local clone source with escaping .git gitfile rejected before git clone.
		escapeCloneSrc := filepath.Join(solDir, "fake-submodule")
		require.NoError(t, os.MkdirAll(escapeCloneSrc, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(escapeCloneSrc, ".git"), []byte("gitdir: "+filepath.Join(outsideDir, ".git")+"\n"), 0o600))
		actionCtx := provider.WithExecutionMode(ctx, provider.CapabilityAction)
		_, err = p.Execute(actionCtx, map[string]any{
			"operation":  "clone",
			"repository": "fake-submodule",
			"path":       "cloned-bad",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")

		// Unsupported schemes, empty file://, and drive paths escaping sandbox rejected.
		for _, badRepo := range []string{
			"file://",
			"file://remotehost/repo.git",
			"file:/outside/repo",
			"ftp://example.com/repo.git",
			"C:/outside/repo",
		} {
			_, cloneErr := p.Execute(actionCtx, map[string]any{
				"operation":  "clone",
				"repository": badRepo,
				"path":       "dest",
			})
			require.Error(t, cloneErr, "repository %q should be rejected", badRepo)
		}
	})
}

func TestExecute_PushPullBareRepoAndNetrc(t *testing.T) {
	bareDir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "git", "init", "--bare", "-b", "main")
	cmd.Dir = bareDir
	require.NoError(t, cmd.Run())

	workA := filepath.Join(t.TempDir(), "workA")
	p := New()
	_, err := p.Execute(t.Context(), map[string]any{
		"operation":  "clone",
		"repository": bareDir,
		"path":       workA,
	})
	require.NoError(t, err)

	for _, args := range [][]string{
		{"config", "user.name", "Test User"},
		{"config", "user.email", "test@example.com"},
		{"config", "commit.gpgsign", "false"},
	} {
		c := exec.CommandContext(t.Context(), "git", args...)
		c.Dir = workA
		require.NoError(t, c.Run())
	}
	require.NoError(t, os.WriteFile(filepath.Join(workA, "hello.txt"), []byte("v1\n"), 0o600))
	_, err = p.Execute(t.Context(), map[string]any{"operation": "add", "path": workA, "files": []any{"hello.txt"}})
	require.NoError(t, err)
	_, err = p.Execute(t.Context(), map[string]any{"operation": "commit", "path": workA, "message": "init"})
	require.NoError(t, err)

	pushOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "push",
		"path":      workA,
		"remote":    "origin",
		"branch":    "main",
	})
	require.NoError(t, err)
	assert.Equal(t, true, pushOut.Data.(map[string]any)["success"])

	workB := filepath.Join(t.TempDir(), "workB")
	_, err = p.Execute(t.Context(), map[string]any{
		"operation":  "clone",
		"repository": bareDir,
		"path":       workB,
		"branch":     "main",
	})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(workB, "hello.txt"))

	// Push new commit from A and pull into B.
	require.NoError(t, os.WriteFile(filepath.Join(workA, "second.txt"), []byte("v2\n"), 0o600))
	_, err = p.Execute(t.Context(), map[string]any{"operation": "add", "path": workA, "files": []any{"second.txt"}})
	require.NoError(t, err)
	_, err = p.Execute(t.Context(), map[string]any{"operation": "commit", "path": workA, "message": "second"})
	require.NoError(t, err)
	_, err = p.Execute(t.Context(), map[string]any{"operation": "push", "path": workA, "remote": "origin", "branch": "main"})
	require.NoError(t, err)

	pullOut, err := p.Execute(t.Context(), map[string]any{
		"operation": "pull",
		"path":      workB,
		"remote":    "origin",
		"branch":    "main",
	})
	require.NoError(t, err)
	assert.Equal(t, true, pullOut.Data.(map[string]any)["success"])
	assert.FileExists(t, filepath.Join(workB, "second.txt"))

	// Uppercase HTTPS:// scheme still provisions 0600 netrc and cleans up.
	env, cleanup, credErr := createNetrcCredentials(DefaultGitOps{}, []string{"PATH=/usr/bin"}, false, "HTTPS://github.com/org/repo.git", "alice", "tok")
	require.NoError(t, credErr)
	require.NotNil(t, env)
	cleanup()
}

func TestExecute_ContextCancellationAndReadOnlyGuard(t *testing.T) {
	t.Run("propagates context error from runGitCommand instead of exit code -1", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		ops := &MockGitOps{
			RunGitFunc: func(runCtx context.Context, _ string, _, _ []string, _ io.Reader) ([]byte, []byte, error) {
				cancel()
				// Produce a real non-zero *exec.ExitError while runCtx is canceled.
				cmd := exec.CommandContext(runCtx, "false")
				return nil, nil, cmd.Run()
			},
		}
		p := New(WithOps(ops))
		_, err := p.Execute(ctx, map[string]any{
			"operation": "status",
			"path":      t.TempDir(),
		})
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("rejects mutating branch and tag in read-only resolver mode", func(t *testing.T) {
		p := New()
		repoDir := t.TempDir()
		readCtx := provider.WithExecutionMode(t.Context(), provider.CapabilityFrom)

		_, err := p.Execute(readCtx, map[string]any{
			"operation": "branch",
			"path":      repoDir,
			"branch":    "new-branch",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not allowed in read-only resolver execution")

		_, err = p.Execute(readCtx, map[string]any{
			"operation": "tag",
			"path":      repoDir,
			"tag":       "v1.0.0",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not allowed in read-only resolver execution")
	})

	t.Run("redacts short passwords and malformed URLs in WhatIf and DryRun", func(t *testing.T) {
		p := New()
		inputs := map[string]any{
			"operation":  "commit",
			"path":       "/repo/abc",
			"message":    "secret abc here",
			"repository": testCredURL("user", "sec%ZZ", "github.com/org/repo.git"),
			"password":   "abc",
		}
		whatIf, err := p.DescribeWhatIf(t.Context(), inputs)
		require.NoError(t, err)
		assert.NotContains(t, whatIf, "abc")
		assert.Contains(t, whatIf, "[REDACTED]")

		dryOut, err := p.Execute(provider.WithDryRun(t.Context(), true), inputs)
		require.NoError(t, err)
		data := dryOut.Data.(map[string]any)
		assert.NotContains(t, fmt.Sprint(data), "abc")
	})
}

func TestExecute_SandboxSecurityAndCredentialHandling(t *testing.T) {
	t.Run("rejects transitive alternates escape and allows in-sandbox cycle", func(t *testing.T) {
		sandboxRoot := t.TempDir()
		outsideObjects := filepath.Join(t.TempDir(), "outside-objects")
		require.NoError(t, os.MkdirAll(outsideObjects, 0o755))

		storeA := filepath.Join(sandboxRoot, "store-a", "objects")
		storeB := filepath.Join(sandboxRoot, "store-b", "objects")
		require.NoError(t, os.MkdirAll(filepath.Join(storeA, "info"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(storeB, "info"), 0o755))

		altA := filepath.Join(storeA, "info", "alternates")
		altB := filepath.Join(storeB, "info", "alternates")
		require.NoError(t, os.WriteFile(altA, []byte(storeB+"\n"), 0o600))
		require.NoError(t, os.WriteFile(altB, []byte(outsideObjects+"\n"), 0o600))

		err := validateAlternatesFileContained(sandboxRoot, altA)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")

		// Self-referencing / mutual cycle inside sandbox terminates cleanly.
		require.NoError(t, os.WriteFile(altB, []byte(storeA+"\n"), 0o600))
		require.NoError(t, validateAlternatesFileContained(sandboxRoot, altA))
	})

	t.Run("rejects worktree, url rewrite, and url-scoped credential helper in API config", func(t *testing.T) {
		dangerousKeys := []struct {
			name string
			cfg  string
		}{
			{
				name: "core.worktree",
				cfg:  "[core]\n\tworktree = /outside\n",
			},
			{
				name: "url insteadOf",
				cfg:  "[url \"/outside/\"]\n\tinsteadOf = https://example.com/\n",
			},
			{
				name: "url pushInsteadOf",
				cfg:  "[url \"/outside/\"]\n\tpushInsteadOf = https://example.com/\n",
			},
			{
				name: "url-scoped credential helper",
				cfg:  "[credential \"https://example.com\"]\n\thelper = !echo pwned\n",
			},
		}

		for _, tc := range dangerousKeys {
			t.Run(tc.name, func(t *testing.T) {
				sandboxRoot := t.TempDir()
				repoDir := filepath.Join(sandboxRoot, "repo")
				require.NoError(t, os.MkdirAll(repoDir, 0o755))
				initTestRepo(t, repoDir)

				cfgPath := filepath.Join(repoDir, ".git", "config")
				existing, readErr := os.ReadFile(cfgPath)
				require.NoError(t, readErr)
				require.NoError(t, os.WriteFile(cfgPath, append(existing, []byte("\n"+tc.cfg)...), 0o600))

				apiCtx := provider.WithSolutionDirectory(provider.WithWorkingDirectory(runmode.WithMode(t.Context(), runmode.API), sandboxRoot), sandboxRoot)
				p := New()
				_, err := p.Execute(apiCtx, map[string]any{
					"operation": "status",
					"path":      "repo",
				})
				require.Error(t, err)
				assert.Contains(t, err.Error(), "prohibited in API server mode")
			})
		}
	})

	t.Run("rejects local pull remote whose gitdir metadata escapes API sandbox", func(t *testing.T) {
		sandboxRoot := t.TempDir()
		workRepo := filepath.Join(sandboxRoot, "work")
		require.NoError(t, os.MkdirAll(workRepo, 0o755))
		initTestRepo(t, workRepo)

		remoteRepo := filepath.Join(sandboxRoot, "local-remote")
		require.NoError(t, os.MkdirAll(remoteRepo, 0o755))
		initTestRepo(t, remoteRepo)
		outsideObjects := filepath.Join(t.TempDir(), "outside-objects")
		require.NoError(t, os.MkdirAll(outsideObjects, 0o755))
		altPath := filepath.Join(remoteRepo, ".git", "objects", "info", "alternates")
		require.NoError(t, os.MkdirAll(filepath.Dir(altPath), 0o755))
		require.NoError(t, os.WriteFile(altPath, []byte(outsideObjects+"\n"), 0o600))

		apiCtx := provider.WithSolutionDirectory(provider.WithWorkingDirectory(runmode.WithMode(t.Context(), runmode.API), sandboxRoot), sandboxRoot)
		p := New()

		// Explicit local remote path is resolved against working dir and checked for gitdir containment.
		_, err := p.Execute(apiCtx, map[string]any{
			"operation": "pull",
			"path":      "work",
			"remote":    "./local-remote",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")

		// Named remote configured with relative local path also fails gitdir containment.
		addCmd := exec.CommandContext(t.Context(), "git", "-C", workRepo, "remote", "add", "bad", "../local-remote")
		require.NoError(t, addCmd.Run())
		_, err = p.Execute(apiCtx, map[string]any{
			"operation": "pull",
			"path":      "work",
			"remote":    "bad",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")
	})

	t.Run("extracts URL userinfo into netrc and strips credentials from git arguments", func(t *testing.T) {
		var capturedArgs []string
		var capturedNetrc string
		ops := &MockGitOps{
			TempDirFunc: t.TempDir,
			RunGitFunc: func(_ context.Context, _ string, args, env []string, _ io.Reader) ([]byte, []byte, error) {
				capturedArgs = append([]string(nil), args...)
				for _, kv := range env {
					if homeDir, ok := strings.CutPrefix(kv, "HOME="); ok {
						raw, _ := os.ReadFile(filepath.Join(homeDir, ".netrc"))
						capturedNetrc = string(raw)
					}
				}
				return []byte("ok"), nil, nil
			},
		}
		p := New(WithOps(ops))

		// Embedded URL credentials populate .netrc and are stripped from args.
		_, err := p.Execute(t.Context(), map[string]any{
			"operation":  "clone",
			"repository": testCredURL("urluser", "urlpass", "github.com/org/repo.git"),
			"path":       filepath.Join(t.TempDir(), "dst"),
		})
		require.NoError(t, err)
		assert.Contains(t, capturedArgs, "https://github.com/org/repo.git")
		assert.NotContains(t, strings.Join(capturedArgs, " "), "urluser")
		assert.NotContains(t, strings.Join(capturedArgs, " "), "urlpass")
		assert.Contains(t, capturedNetrc, "login urluser\npassword urlpass")

		// Explicit username/password take precedence over URL userinfo for pull target.
		capturedArgs = nil
		capturedNetrc = ""
		repoDir := t.TempDir()
		_, err = p.Execute(t.Context(), map[string]any{
			"operation": "pull",
			"path":      repoDir,
			"remote":    testCredURL("urluser", "urlpass", "github.com/org/repo.git"),
			"username":  "explicituser",
			"password":  "explicitpass",
		})
		require.NoError(t, err)
		assert.Contains(t, capturedArgs, "https://github.com/org/repo.git")
		assert.NotContains(t, strings.Join(capturedArgs, " "), "urlpass")
		assert.Contains(t, capturedNetrc, "login explicituser\npassword explicitpass")
	})

	t.Run("returns non-nil error when git exits non-zero", func(t *testing.T) {
		ops := &MockGitOps{
			RunGitFunc: func(runCtx context.Context, _ string, _, _ []string, _ io.Reader) ([]byte, []byte, error) {
				cmd := exec.CommandContext(runCtx, "false")
				return nil, []byte("fatal: repository broken\n"), cmd.Run()
			},
		}
		p := New(WithOps(ops))
		_, err := p.Execute(t.Context(), map[string]any{
			"operation": "status",
			"path":      t.TempDir(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "git status failed")
		assert.Contains(t, err.Error(), "fatal: repository broken")
	})

	t.Run("checks shared symlinked alternates against each object-directory base and rejects quoted entries", func(t *testing.T) {
		sandboxRoot := t.TempDir()
		deepObjects := filepath.Join(sandboxRoot, "nested", "deep", "objects")
		shallowObjects := filepath.Join(sandboxRoot, "shallow", "objects")
		sharedDir := filepath.Join(sandboxRoot, "shared")
		require.NoError(t, os.MkdirAll(filepath.Join(deepObjects, "info"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(shallowObjects, "info"), 0o755))
		require.NoError(t, os.MkdirAll(sharedDir, 0o755))

		sharedAlt := filepath.Join(sharedDir, "alternates")
		require.NoError(t, os.WriteFile(sharedAlt, []byte("../sibling-objects\n"), 0o600))

		deepAlt := filepath.Join(deepObjects, "info", "alternates")
		shallowAlt := filepath.Join(shallowObjects, "info", "alternates")
		require.NoError(t, os.Symlink(sharedAlt, deepAlt))
		require.NoError(t, os.Symlink(sharedAlt, shallowAlt))

		// "../../../outside-objects" resolves inside sandboxRoot for deepObjects ("outside-objects")
		// while escaping sandboxRoot for shallowObjects.
		require.NoError(t, os.WriteFile(sharedAlt, []byte("../../../outside-objects\n"), 0o600))
		visited := make(map[string]struct{})
		require.NoError(t, validateAlternatesFileRecursive(sandboxRoot, deepAlt, visited, 0))
		err := validateAlternatesFileRecursive(sandboxRoot, shallowAlt, visited, 0)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")

		quotedAlt := filepath.Join(sandboxRoot, "quoted-alt")
		require.NoError(t, os.WriteFile(quotedAlt, []byte("\"/outside/objects\"\n"), 0o600))
		err = validateAlternatesFileContained(sandboxRoot, quotedAlt)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "quoted path syntax prohibited")
	})

	t.Run("rejects executable receive hooks on local push targets in API mode", func(t *testing.T) {
		sandboxRoot := t.TempDir()
		bareTarget := filepath.Join(sandboxRoot, "target.git")
		require.NoError(t, os.MkdirAll(bareTarget, 0o755))
		initCmd := exec.CommandContext(t.Context(), "git", "init", "--bare", "-b", "main")
		initCmd.Dir = bareTarget
		require.NoError(t, initCmd.Run())

		exePath, exeErr := os.Executable()
		require.NoError(t, exeErr)
		hookPath := filepath.Join(bareTarget, "hooks", "pre-receive")
		require.NoError(t, os.Symlink(exePath, hookPath))

		workRepo := filepath.Join(sandboxRoot, "work")
		require.NoError(t, os.MkdirAll(workRepo, 0o755))
		initTestRepo(t, workRepo)
		addRemote := exec.CommandContext(t.Context(), "git", "-C", workRepo, "remote", "add", "origin", bareTarget)
		require.NoError(t, addRemote.Run())

		apiCtx := provider.WithExecutionMode(
			provider.WithSolutionDirectory(provider.WithWorkingDirectory(runmode.WithMode(t.Context(), runmode.API), sandboxRoot), sandboxRoot),
			provider.CapabilityAction,
		)
		p := New()
		_, err := p.Execute(apiCtx, map[string]any{
			"operation": "push",
			"path":      "work",
			"remote":    "origin",
			"branch":    "main",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "prohibited in API server mode")
		_, statErr := os.Stat(filepath.Join(bareTarget, "refs", "heads", "main"))
		assert.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("sanitizes configured named-remote URLs and provisions netrc for multi-URL push", func(t *testing.T) {
		var authA string
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if user, pass, ok := r.BasicAuth(); ok {
				authA = user + ":" + pass
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srvA.Close()

		parsedA, parseErr := url.Parse(srvA.URL)
		require.NoError(t, parseErr)

		const credUser = "nameduser"
		const credPass = "namedsecret987"
		credURLA := "http://" + credUser + ":" + credPass + "@" + parsedA.Host + "/org/a.git"

		workRepo := filepath.Join(t.TempDir(), "work")
		require.NoError(t, os.MkdirAll(workRepo, 0o755))
		initTestRepo(t, workRepo)
		require.NoError(t, exec.CommandContext(t.Context(), "git", "-C", workRepo, "remote", "add", "origin", credURLA).Run())

		p := New()
		_, err := p.Execute(t.Context(), map[string]any{
			"operation": "push",
			"path":      workRepo,
			"remote":    "origin",
			"branch":    "main",
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), credPass)
		assert.Contains(t, err.Error(), parsedA.Host)
		assert.Equal(t, credUser+":"+credPass, authA)

		// Verify prepareRemoteTarget resolves multi-URL push configurations into
		// GIT_CONFIG_COUNT insteadOf rewrites and multi-host .netrc stanzas.
		url1 := testCredURL("user1", "pass1", "alpha.example.com/org/a.git")
		url2 := testCredURL("user2", "pass2", "beta.example.com/org/b.git")
		ops := &MockGitOps{
			TempDirFunc: t.TempDir,
			RunGitFunc: func(_ context.Context, _ string, args, _ []string, _ io.Reader) ([]byte, []byte, error) {
				if slices.Contains(args, "get-url") {
					return []byte(url1 + "\n" + url2 + "\n"), nil, nil
				}
				return nil, nil, nil
			},
		}
		multiP := New(WithOps(ops))
		target, cmdEnv, cleanup, prepErr := multiP.prepareRemoteTarget(
			t.Context(),
			[]string{"PATH=/usr/bin"},
			false,
			t.TempDir(),
			"origin",
			"",
			true,
			map[string]any{},
		)
		require.NoError(t, prepErr)
		defer cleanup()
		assert.Equal(t, "origin", target)
		envStr := strings.Join(cmdEnv, "\n")
		assert.Contains(t, envStr, "GIT_CONFIG_COUNT=2")
		assert.Contains(t, envStr, "GIT_CONFIG_KEY_0=url.https://alpha.example.com/org/a.git.insteadOf")
		assert.Contains(t, envStr, "GIT_CONFIG_KEY_1=url.https://beta.example.com/org/b.git.insteadOf")
		for _, kv := range cmdEnv {
			if homeDir, ok := strings.CutPrefix(kv, "HOME="); ok {
				raw, readErr := os.ReadFile(filepath.Join(homeDir, ".netrc"))
				require.NoError(t, readErr)
				assert.Contains(t, string(raw), "machine alpha.example.com\nlogin user1\npassword pass1\n")
				assert.Contains(t, string(raw), "machine beta.example.com\nlogin user2\npassword pass2\n")
			}
		}
	})

	t.Run("rejects escaping objects/pack symlink and proxy/promisor API config", func(t *testing.T) {
		sandboxRoot := t.TempDir()
		outsidePack := filepath.Join(t.TempDir(), "outside-pack")
		require.NoError(t, os.MkdirAll(outsidePack, 0o755))

		repoDir := filepath.Join(sandboxRoot, "repo")
		require.NoError(t, os.MkdirAll(repoDir, 0o755))
		initTestRepo(t, repoDir)

		packDir := filepath.Join(repoDir, ".git", "objects", "pack")
		require.NoError(t, os.RemoveAll(packDir))
		require.NoError(t, os.Symlink(outsidePack, packDir))

		apiCtx := provider.WithSolutionDirectory(provider.WithWorkingDirectory(runmode.WithMode(t.Context(), runmode.API), sandboxRoot), sandboxRoot)
		p := New()
		_, err := p.Execute(apiCtx, map[string]any{
			"operation": "log",
			"path":      "repo",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")

		// Alternate object store with escaping objects/pack symlink is also rejected.
		altSandbox := t.TempDir()
		altStore := filepath.Join(altSandbox, "alt-objects")
		require.NoError(t, os.MkdirAll(altStore, 0o755))
		require.NoError(t, os.Symlink(outsidePack, filepath.Join(altStore, "pack")))
		altFile := filepath.Join(altSandbox, "repo-objects", "info", "alternates")
		require.NoError(t, os.MkdirAll(filepath.Dir(altFile), 0o755))
		require.NoError(t, os.WriteFile(altFile, []byte(altStore+"\n"), 0o600))
		altErr := validateAlternatesFileContained(altSandbox, altFile)
		require.Error(t, altErr)
		assert.Contains(t, altErr.Error(), "escapes")

		for _, tc := range []struct {
			name string
			cfg  string
		}{
			{"core.gitProxy", "[core]\n\tgitProxy = /bin/true\n"},
			{"core.alternateRefsCommand", "[core]\n\talternateRefsCommand = /bin/true\n"},
			{"extensions.partialclone", "[extensions]\n\tpartialClone = origin\n"},
			{"remote.origin.promisor", "[remote \"origin\"]\n\turl = https://example.com/org/repo.git\n\tpromisor = true\n"},
			{"remote.origin.partialclonefilter", "[remote \"origin\"]\n\turl = https://example.com/org/repo.git\n\tpartialCloneFilter = blob:none\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfgRoot := t.TempDir()
				cfgRepo := filepath.Join(cfgRoot, "repo")
				require.NoError(t, os.MkdirAll(cfgRepo, 0o755))
				initTestRepo(t, cfgRepo)
				cfgPath := filepath.Join(cfgRepo, ".git", "config")
				existing, readErr := os.ReadFile(cfgPath)
				require.NoError(t, readErr)
				require.NoError(t, os.WriteFile(cfgPath, append(existing, []byte("\n"+tc.cfg)...), 0o600))

				cfgCtx := provider.WithSolutionDirectory(provider.WithWorkingDirectory(runmode.WithMode(t.Context(), runmode.API), cfgRoot), cfgRoot)
				_, cfgErr := p.Execute(cfgCtx, map[string]any{
					"operation": "status",
					"path":      "repo",
				})
				require.Error(t, cfgErr)
				assert.Contains(t, cfgErr.Error(), "prohibited in API server mode")
			})
		}
	})

	t.Run("resolves slash-containing remote names and unanchored relative paths", func(t *testing.T) {
		sandboxRoot := t.TempDir()
		workRepo := filepath.Join(sandboxRoot, "work")
		require.NoError(t, os.MkdirAll(workRepo, 0o755))
		initTestRepo(t, workRepo)

		bareTarget := filepath.Join(sandboxRoot, "target.git")
		require.NoError(t, os.MkdirAll(bareTarget, 0o755))
		bareInit := exec.CommandContext(t.Context(), "git", "init", "--bare", "-b", "main")
		bareInit.Dir = bareTarget
		require.NoError(t, bareInit.Run())

		// Configured remote containing a slash is treated as a named remote rather than a path.
		require.NoError(t, exec.CommandContext(t.Context(), "git", "-C", workRepo, "remote", "add", "team/origin", "../target.git").Run())

		apiCtx := provider.WithExecutionMode(
			provider.WithSolutionDirectory(provider.WithWorkingDirectory(runmode.WithMode(t.Context(), runmode.API), sandboxRoot), sandboxRoot),
			provider.CapabilityAction,
		)
		p := New()
		_, err := p.Execute(apiCtx, map[string]any{
			"operation": "push",
			"path":      "work",
			"remote":    "team/origin",
			"branch":    "main",
		})
		require.NoError(t, err)

		// Unconfigured unanchored relative path "target.git" resolves cleanly against sandbox cwd.
		_, err = p.Execute(apiCtx, map[string]any{
			"operation": "pull",
			"path":      "work",
			"remote":    "target.git",
			"branch":    "main",
		})
		require.NoError(t, err)

		// CLI mode also resolves slash-containing configured remote names cleanly.
		_, err = p.Execute(t.Context(), map[string]any{
			"operation": "pull",
			"path":      workRepo,
			"remote":    "team/origin",
			"branch":    "main",
		})
		require.NoError(t, err)
	})

	t.Run("sanitizes abbreviated remote expanding via insteadOf to credential URL", func(t *testing.T) {
		var authSeen string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if user, pass, ok := r.BasicAuth(); ok {
				authSeen = user + ":" + pass
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		parsed, parseErr := url.Parse(srv.URL)
		require.NoError(t, parseErr)

		const u = "abbruser"
		const pw = "abbrpass789"
		baseCredURL := "http://" + u + ":" + pw + "@" + parsed.Host + "/"

		workRepo := filepath.Join(t.TempDir(), "work")
		require.NoError(t, os.MkdirAll(workRepo, 0o755))
		initTestRepo(t, workRepo)
		require.NoError(t, exec.CommandContext(t.Context(), "git", "-C", workRepo, "config", "url."+baseCredURL+".insteadOf", "short:").Run())
		require.NoError(t, exec.CommandContext(t.Context(), "git", "-C", workRepo, "remote", "add", "origin", "short:org/repo.git").Run())

		p := New()
		_, err := p.Execute(t.Context(), map[string]any{
			"operation": "push",
			"path":      workRepo,
			"remote":    "origin",
			"branch":    "main",
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), pw)
		assert.Equal(t, u+":"+pw, authSeen)
	})
}

func TestExecute_UpstreamSecurityAndRemoteCwd(t *testing.T) {
	t.Run("rejects escaping loose-object fanout symlink in API mode", func(t *testing.T) {
		sandboxRoot := t.TempDir()
		repoDir := filepath.Join(sandboxRoot, "repo")
		require.NoError(t, os.MkdirAll(repoDir, 0o755))
		initTestRepo(t, repoDir)

		outsideDir := t.TempDir()
		fanoutLink := filepath.Join(repoDir, ".git", "objects", "22")
		require.NoError(t, os.Symlink(outsideDir, fanoutLink))

		apiCtx := provider.WithExecutionMode(
			provider.WithSolutionDirectory(provider.WithWorkingDirectory(runmode.WithMode(t.Context(), runmode.API), sandboxRoot), sandboxRoot),
			provider.CapabilityAction,
		)
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, "file.txt"), []byte("hello\n"), 0o600))

		p := New()
		_, err := p.Execute(apiCtx, map[string]any{
			"operation": "add",
			"path":      "repo",
			"files":     []any{"file.txt"},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes API server workspace sandbox")
	})

	t.Run("disables submodule recursion in API args and rejects submodule.recurse config", func(t *testing.T) {
		args := withAPISafeGitArgs([]string{apiEmptyHooksEnvVar + "=/tmp/empty"}, []string{"checkout", "main"})
		assert.Contains(t, args, "submodule.recurse=false")

		sandboxRoot := t.TempDir()
		repoDir := filepath.Join(sandboxRoot, "repo")
		require.NoError(t, os.MkdirAll(repoDir, 0o755))
		initTestRepo(t, repoDir)
		cfgPath := filepath.Join(repoDir, ".git", "config")
		existing, readErr := os.ReadFile(cfgPath)
		require.NoError(t, readErr)
		require.NoError(t, os.WriteFile(cfgPath, append(existing, []byte("\n[submodule]\n\trecurse = true\n")...), 0o600))

		apiCtx := provider.WithSolutionDirectory(provider.WithWorkingDirectory(runmode.WithMode(t.Context(), runmode.API), sandboxRoot), sandboxRoot)
		p := New()
		_, err := p.Execute(apiCtx, map[string]any{
			"operation": "status",
			"path":      "repo",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "prohibited in API server mode")
	})

	t.Run("remote defaults omitted path against WorkingDirectoryFromContext", func(t *testing.T) {
		repoDir := t.TempDir()
		initTestRepo(t, repoDir)
		require.NoError(t, exec.CommandContext(t.Context(), "git", "-C", repoDir, "remote", "add", "origin", "https://github.com/octocat/hello-world.git").Run())

		ctx := provider.WithWorkingDirectory(t.Context(), repoDir)
		p := New()
		out, err := p.Execute(ctx, map[string]any{
			"operation": "remote",
		})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "https://github.com/octocat/hello-world.git", data["url"])
		assert.Equal(t, repoDir, data["path"])
	})
}
