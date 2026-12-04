// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package settings

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewCliParams(t *testing.T) {
	tests := []struct {
		name string
		want *Run
	}{
		{
			name: "default CLI params",
			want: &Run{
				MinLogLevel: "none",
				EntryPointSettings: EntryPointSettings{
					FromAPI: false,
					FromCli: true,
				},
				IsQuiet:     false,
				NoColor:     false,
				ExitOnError: true,
				BinaryName:  CliBinaryName,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewCliParams()
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDefaultHTTPCacheDir(t *testing.T) {
	dir := DefaultHTTPCacheDir()
	assert.Contains(t, dir, "scafctl")
	assert.Contains(t, dir, "http-cache")
}

func TestDefaultBuildCacheDir(t *testing.T) {
	dir := DefaultBuildCacheDir()
	assert.Contains(t, dir, "scafctl")
	assert.Contains(t, dir, "build-cache")
}

func TestDefaultPluginCacheDir(t *testing.T) {
	dir := DefaultPluginCacheDir()
	assert.Contains(t, dir, "scafctl")
	assert.Contains(t, dir, "plugins")
}

func TestDefaultFingerprintCacheDir(t *testing.T) {
	dir := DefaultFingerprintCacheDir()
	assert.Contains(t, dir, "scafctl")
	assert.Contains(t, dir, "fingerprints")
}

func TestSolutionFoldersFor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		binaryName string
		want       []string
	}{
		{
			name:       "default binary name",
			binaryName: "scafctl",
			want:       []string{"scafctl", ".scafctl", ""},
		},
		{
			name:       "custom binary name",
			binaryName: "mycli",
			want:       []string{"mycli", ".mycli", ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := SolutionFoldersFor(tt.binaryName)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSolutionFileNamesFor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		binaryName  string
		wantLen     int
		mustContain []string
	}{
		{
			name:        "default binary name",
			binaryName:  "scafctl",
			wantLen:     8,
			mustContain: []string{"solution.yaml", "scafctl.yaml", "scafctl.json", "taskfile.yaml", "taskfile.yml"},
		},
		{
			name:        "custom binary name",
			binaryName:  "mycli",
			wantLen:     8,
			mustContain: []string{"solution.yaml", "mycli.yaml", "mycli.json", "taskfile.yaml", "taskfile.yml"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := SolutionFileNamesFor(tt.binaryName)
			assert.Len(t, got, tt.wantLen)
			for _, want := range tt.mustContain {
				assert.Contains(t, got, want)
			}
		})
	}
}

func TestHTTPCacheKeyPrefixFor(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "scafctl:", HTTPCacheKeyPrefixFor("scafctl"))
	assert.Equal(t, "mycli:", HTTPCacheKeyPrefixFor("mycli"))
}

func TestHTTPCacheDirFor(t *testing.T) {
	t.Parallel()
	dir := HTTPCacheDirFor("mycli")
	assert.Contains(t, dir, "mycli")
	assert.Contains(t, dir, "http-cache")
	// Verify the app directory segment is "mycli", not "scafctl".
	parts := strings.Split(dir, string(filepath.Separator))
	assert.NotContains(t, parts, "scafctl")
}

func TestBuildCacheDirFor(t *testing.T) {
	t.Parallel()
	dir := BuildCacheDirFor("mycli")
	assert.Contains(t, dir, "mycli")
	assert.Contains(t, dir, "build-cache")
	// Verify the app directory segment is "mycli", not "scafctl".
	parts := strings.Split(dir, string(filepath.Separator))
	assert.NotContains(t, parts, "scafctl")
}

func TestPluginCacheDirFor(t *testing.T) {
	t.Parallel()
	dir := PluginCacheDirFor("mycli")
	assert.Contains(t, dir, "mycli")
	assert.Contains(t, dir, "plugins")
	// Verify the app directory segment is "mycli", not "scafctl".
	parts := strings.Split(dir, string(filepath.Separator))
	assert.NotContains(t, parts, "scafctl")
}

func TestFingerprintCacheDirFor(t *testing.T) {
	t.Parallel()
	dir := FingerprintCacheDirFor("mycli")
	assert.Contains(t, dir, "mycli")
	assert.Contains(t, dir, "fingerprints")
	parts := strings.Split(dir, string(filepath.Separator))
	assert.NotContains(t, parts, "scafctl")
}

func TestCacheDirFor_HonorsEnvWithoutReload(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	assert.Equal(t, filepath.Join(cacheHome, "mycli"), CacheDirFor("mycli"))
	assert.Equal(t, filepath.Join(cacheHome, "mycli", "http-cache"), HTTPCacheDirFor("mycli"))
	assert.Equal(t, filepath.Join(cacheHome, "mycli", "build-cache"), BuildCacheDirFor("mycli"))
	assert.Equal(t, filepath.Join(cacheHome, "mycli", "plugins"), PluginCacheDirFor("mycli"))
	assert.Equal(t, filepath.Join(cacheHome, "mycli", "fingerprints"), FingerprintCacheDirFor("mycli"))
	assert.Equal(t, filepath.Join(cacheHome, CliBinaryName), CacheDirFor(""))
	assert.Equal(t, filepath.Join(cacheHome, CliBinaryName, "http-cache"), HTTPCacheDirFor(""))
	assert.Equal(t, filepath.Join(cacheHome, CliBinaryName, "build-cache"), BuildCacheDirFor(""))
	assert.Equal(t, filepath.Join(cacheHome, CliBinaryName, "plugins"), PluginCacheDirFor(""))
	assert.Equal(t, filepath.Join(cacheHome, CliBinaryName, "fingerprints"), FingerprintCacheDirFor(""))
}

func TestSanitizeBinaryName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "simple name", raw: "mycli", want: "mycli"},
		{name: "with hyphen", raw: "my-cli", want: "my-cli"},
		{name: "with path", raw: "/usr/bin/mycli", want: "mycli"},
		{name: "with extension", raw: "mycli.exe", want: "mycli"},
		{name: "path and extension", raw: "/usr/local/bin/my-tool.exe", want: "my-tool"},
		{name: "windows batch extension", raw: "mycli.bat", want: "mycli"},
		{name: "dotted binary with exe", raw: "mycli.tools.exe", want: "mycli.tools"},
		{name: "dotted cmd binary with exe", raw: "my.cmd.exe", want: "my.cmd"},
		{name: "dotted binary already normalized", raw: "mycli.tools", want: "mycli.tools"},
		{name: "repeated exe suffix", raw: "mycli.exe.exe", want: "mycli"},
		{name: "alternating exe and underscore suffixes", raw: "mycli.exe_.exe_", want: "mycli"},
		{name: "dotted binary with alternating suffixes and spaces", raw: "mycli.tools.exe .bat ", want: "mycli.tools"},
		{name: "extension only after sanitization", raw: "_.exe_", want: CliBinaryName},
		{name: "spaces replaced", raw: "my cli", want: "my_cli"},
		{name: "empty string", raw: "", want: CliBinaryName},
		{name: "dot only", raw: ".", want: CliBinaryName},
		{name: "double dot", raw: "..", want: CliBinaryName},
		{name: "path separators only", raw: "///", want: CliBinaryName},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := SanitizeBinaryName(tt.raw)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, got, SanitizeBinaryName(got), "SanitizeBinaryName must be idempotent")
		})
	}
}

func TestIsTaskFile(t *testing.T) {
	t.Parallel()
	assert.True(t, IsTaskFile("taskfile.yaml"))
	assert.True(t, IsTaskFile("taskfile.yml"))
	assert.False(t, IsTaskFile("solution.yaml"))
	assert.False(t, IsTaskFile("actions.yaml"))
	assert.False(t, IsTaskFile("taskfile.json"))
}

func TestTaskfileNotInActionMode(t *testing.T) {
	t.Parallel()
	actionFiles := ActionFileNamesFor("scafctl")
	assert.NotContains(t, actionFiles, "taskfile.yaml")
	assert.NotContains(t, actionFiles, "taskfile.yml")
}

func TestTaskfileInSolutionMode(t *testing.T) {
	t.Parallel()
	solFiles := SolutionFileNamesFor("scafctl")
	assert.Contains(t, solFiles, "taskfile.yaml")
	assert.Contains(t, solFiles, "taskfile.yml")
}

func TestTaskfilePriority(t *testing.T) {
	t.Parallel()
	files := SolutionFileNamesFor("scafctl")
	taskIdx := -1
	solutionIdx := -1
	for i, f := range files {
		switch f {
		case "taskfile.yaml":
			taskIdx = i
		case "solution.yaml":
			solutionIdx = i
		}
	}
	// taskfile.yaml should come after solution.yaml
	assert.Greater(t, taskIdx, solutionIdx, "taskfile.yaml should come after solution.yaml")
}

func TestSafeEnvPrefix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		binaryName string
		want       string
	}{
		{name: "simple", binaryName: "scafctl", want: "SCAFCTL"},
		{name: "with hyphen", binaryName: "my-cli", want: "MY_CLI"},
		{name: "with dot", binaryName: "my.cli", want: "MY_CLI"},
		{name: "already upper", binaryName: "MYCLI", want: "MYCLI"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, SafeEnvPrefix(tt.binaryName))
		})
	}
}

func TestActionFileNamesFor(t *testing.T) {
	t.Parallel()
	names := ActionFileNamesFor("mycli")
	// Action files must come first.
	assert.Equal(t, "actions.yaml", names[0])
	assert.Equal(t, "actions.yml", names[1])
	// Solution files follow as fallback.
	assert.Contains(t, names, "solution.yaml")
	assert.Contains(t, names, "mycli.yaml")
}

func TestSolutionFileNamesFor_ExcludesActionFiles(t *testing.T) {
	t.Parallel()
	names := SolutionFileNamesFor("mycli")
	for _, n := range names {
		assert.False(t, IsActionFile(n), "should not contain action files: %s", n)
	}
	assert.Contains(t, names, "solution.yaml")
	assert.Contains(t, names, "mycli.yaml")
}

func TestIsActionFile(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		want bool
	}{
		{"actions.yaml", true},
		{"actions.yml", true},
		{"solution.yaml", false},
		{"actions.json", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, IsActionFile(tt.name))
		})
	}
}

func TestActionOnlyFileNames(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"actions.yaml", "actions.yml"}, ActionOnlyFileNames(nil))
	assert.Equal(t, []string{"actions.yaml", "actions.yml"}, ActionOnlyFileNames([]string{}))

	custom := []string{"deploy.yaml", "tasks.yml"}
	got := ActionOnlyFileNames(custom)
	assert.Equal(t, custom, got)
	got[0] = "mutated.yaml"
	assert.Equal(t, "deploy.yaml", custom[0], "ActionOnlyFileNames must clone custom slice")
}

func TestFileNamesForMode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		mode              DiscoveryMode
		binaryName        string
		customActionFiles []string
		wantFirst         string
		wantContains      string
		wantNotContains   string
	}{
		{
			name:            "default mode excludes actions",
			mode:            DiscoveryModeDefault,
			binaryName:      "scafctl",
			wantFirst:       "solution.yaml",
			wantContains:    "taskfile.yaml",
			wantNotContains: "actions.yaml",
		},
		{
			name:         "action mode prefers actions",
			mode:         DiscoveryModeAction,
			binaryName:   "scafctl",
			wantFirst:    "actions.yaml",
			wantContains: "solution.yaml",
		},
		{
			name:            "solution mode excludes actions",
			mode:            DiscoveryModeSolution,
			binaryName:      "scafctl",
			wantFirst:       "solution.yaml",
			wantNotContains: "actions.yaml",
		},
		{
			name:              "action mode with custom files",
			mode:              DiscoveryModeAction,
			binaryName:        "mycli",
			customActionFiles: []string{"custom.yaml"},
			wantFirst:         "custom.yaml",
			wantContains:      "solution.yaml",
		},
		{
			name:         "resolver mode puts solution files before actions",
			mode:         DiscoveryModeResolver,
			binaryName:   "scafctl",
			wantFirst:    "solution.yaml",
			wantContains: "actions.yaml",
		},
		{
			name:              "resolver mode with custom action files",
			mode:              DiscoveryModeResolver,
			binaryName:        "mycli",
			customActionFiles: []string{"custom.yaml"},
			wantFirst:         "solution.yaml",
			wantContains:      "custom.yaml",
			wantNotContains:   "actions.yaml",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := FileNamesForMode(tt.mode, tt.binaryName, tt.customActionFiles)
			assert.NotEmpty(t, result)
			assert.Equal(t, tt.wantFirst, result[0])
			if tt.wantContains != "" {
				assert.Contains(t, result, tt.wantContains)
			}
			if tt.wantNotContains != "" {
				assert.NotContains(t, result, tt.wantNotContains)
			}
		})
	}
}

func TestDiscoveryMode_String(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode DiscoveryMode
		want string
	}{
		{DiscoveryModeDefault, "default"},
		{DiscoveryModeAction, "action"},
		{DiscoveryModeSolution, "solution"},
		{DiscoveryModeResolver, "resolver"},
		{DiscoveryMode(99), "unknown(99)"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.mode.String())
		})
	}
}

func TestFileNamesForMode_CustomActionFiles_NoMutation(t *testing.T) {
	t.Parallel()
	custom := make([]string, 1, 10) // extra capacity to detect append mutation
	custom[0] = "custom.yaml"
	original := make([]string, len(custom))
	copy(original, custom)

	_ = FileNamesForMode(DiscoveryModeAction, "scafctl", custom)
	_ = FileNamesForMode(DiscoveryModeResolver, "scafctl", custom)

	assert.Equal(t, original, custom, "FileNamesForMode must not mutate the input slice")
}

func TestParseUnknownResolverPolicy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   string
		want    UnknownResolverPolicy
		wantErr bool
	}{
		{name: "empty resolves to default", input: "", want: DefaultUnknownResolverPolicy},
		{name: "error", input: "error", want: UnknownResolverError},
		{name: "warn", input: "warn", want: UnknownResolverWarn},
		{name: "ignore", input: "ignore", want: UnknownResolverIgnore},
		{name: "uppercase normalized", input: "WARN", want: UnknownResolverWarn},
		{name: "whitespace trimmed", input: "  ignore  ", want: UnknownResolverIgnore},
		{name: "invalid value", input: "loud", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseUnknownResolverPolicy(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "valid: error, warn, ignore")
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDefaultUnknownResolverPolicy_IsStrict(t *testing.T) {
	t.Parallel()
	assert.Equal(t, UnknownResolverError, DefaultUnknownResolverPolicy)
}

func TestParseValidationErrorPolicy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   string
		want    ValidationErrorPolicy
		wantErr bool
	}{
		{name: "empty resolves to default", input: "", want: DefaultValidationErrorPolicy},
		{name: "error", input: "error", want: ValidationError},
		{name: "warn", input: "warn", want: ValidationWarn},
		{name: "ignore", input: "ignore", want: ValidationIgnore},
		{name: "uppercase normalized", input: "WARN", want: ValidationWarn},
		{name: "whitespace trimmed", input: "  ignore  ", want: ValidationIgnore},
		{name: "invalid value", input: "loud", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseValidationErrorPolicy(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "valid: error, warn, ignore")
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDefaultValidationErrorPolicy_IsError(t *testing.T) {
	t.Parallel()
	assert.Equal(t, ValidationError, DefaultValidationErrorPolicy)
}

func TestDefaultActionCIOutput(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "auto", DefaultActionCIOutput)
}

func TestIsNoColorEnv(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv.
	t.Run("unset and normal TERM returns false", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-256color")
		assert.False(t, IsNoColorEnv())
	})

	t.Run("non-empty NO_COLOR returns true", func(t *testing.T) {
		t.Setenv("TERM", "xterm-256color")
		for _, val := range []string{"1", "true", "0", "anything"} {
			t.Setenv("NO_COLOR", val)
			assert.True(t, IsNoColorEnv(), "NO_COLOR=%q must enable no-color", val)
		}
	})

	t.Run("TERM=dumb returns true even when NO_COLOR is unset", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "dumb")
		assert.True(t, IsNoColorEnv())
	})
}

func TestValidateDiscoveryFileName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantErr string
	}{
		{name: "valid yaml name", input: "pipeline.yaml"},
		{name: "valid yml name", input: "workflow.yml"},
		{name: "valid json name", input: "my-app_v2.json"},
		{name: "valid leading dot file", input: ".pipeline.yaml"},
		{name: "valid max length", input: strings.Repeat("a", MaxDiscoveryFileNameLength)},
		{name: "empty", input: "", wantErr: "must not be empty"},
		{name: "whitespace only", input: "   ", wantErr: "must not be empty"},
		{name: "leading whitespace", input: " pipeline.yaml", wantErr: "leading or trailing whitespace"},
		{name: "trailing whitespace", input: "pipeline.yaml ", wantErr: "leading or trailing whitespace"},
		{name: "exceeds max length", input: strings.Repeat("a", MaxDiscoveryFileNameLength+1), wantErr: "exceeds maximum length"},
		{name: "invalid utf8", input: string([]byte{0xff, 0xfe}), wantErr: "invalid UTF-8"},
		{name: "nul byte", input: "pipeline\x00.yaml", wantErr: "control characters"},
		{name: "newline", input: "pipeline\n.yaml", wantErr: "control characters"},
		{name: "single dot", input: ".", wantErr: "must be a bare file name"},
		{name: "double dot", input: "..", wantErr: "must be a bare file name"},
		{name: "parent traversal slash", input: "../secret.yaml", wantErr: "without path separators"},
		{name: "parent traversal backslash", input: `..\secret.yaml`, wantErr: "without path separators"},
		{name: "subdirectory slash", input: "sub/pipeline.yaml", wantErr: "without path separators"},
		{name: "subdirectory backslash", input: `sub\pipeline.yaml`, wantErr: "without path separators"},
		{name: "absolute path", input: "/etc/passwd", wantErr: "without path separators"},
		{name: "dot slash prefix", input: "./pipeline.yaml", wantErr: "without path separators"},
		{name: "windows volume prefix", input: "C:pipeline.yaml", wantErr: "without path separators"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateDiscoveryFileName(tt.input)
			if tt.wantErr != "" {
				assert.Error(t, err)
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestAppendAdditionalFileNames(t *testing.T) {
	t.Parallel()

	t.Run("appends deduplicated bare names after built-ins and preserves solution.yaml priority", func(t *testing.T) {
		t.Parallel()
		base := SolutionFileNamesFor("mycli")
		baseOrig := append([]string(nil), base...)
		additional := []string{"pipeline.yaml", "solution.yaml", "mycli.yaml", "workflow.yaml", "pipeline.yaml"}
		addOrig := append([]string(nil), additional...)

		got := AppendAdditionalFileNames(base, additional)
		assert.Equal(t, append(baseOrig, "pipeline.yaml", "workflow.yaml"), got)
		assert.Equal(t, "solution.yaml", got[0], "solution.yaml must remain highest priority")
		assert.Equal(t, baseOrig, base, "base slice must not be mutated")
		assert.Equal(t, addOrig, additional, "additional slice must not be mutated")
	})

	t.Run("empty additional returns independent clone of base", func(t *testing.T) {
		t.Parallel()
		base := []string{"solution.yaml", "mycli.yaml"}
		got := AppendAdditionalFileNames(base, nil)
		assert.Equal(t, base, got)
		got[0] = "mutated.yaml"
		assert.Equal(t, "solution.yaml", base[0])
	})

	t.Run("skips invalid traversal entries defensively", func(t *testing.T) {
		t.Parallel()
		base := []string{"solution.yaml"}
		got := AppendAdditionalFileNames(base, []string{"../evil.yaml", "", "..", `sub\bad.yaml`, "pipeline.yaml"})
		assert.Equal(t, []string{"solution.yaml", "pipeline.yaml"}, got)
	})
}

func TestActionOnlyFileNames_SkipsInvalidEntries(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"deploy.yaml"}, ActionOnlyFileNames([]string{"../evil.yaml", "deploy.yaml", "deploy.yaml"}))
	assert.Equal(t, []string{"actions.yaml", "actions.yml"}, ActionOnlyFileNames([]string{"../evil.yaml", ".."}))
	assert.Equal(t, ActionFileNamesFor("mycli"), FileNamesForMode(DiscoveryModeAction, "mycli", []string{"../evil.yaml"}))
}

func BenchmarkAppendAdditionalFileNames(b *testing.B) {
	base := SolutionFileNamesFor(CliBinaryName)
	additional := []string{"pipeline.yaml", "workflow.yaml", "solution.yaml", "release.yaml"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = AppendAdditionalFileNames(base, additional)
	}
}
