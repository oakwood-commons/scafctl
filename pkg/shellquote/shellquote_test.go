// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package shellquote

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuoteWithDialect(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		input    string
		wantBash string
		wantPWSH string
	}{
		{
			name:     "empty string",
			input:    "",
			wantBash: "''",
			wantPWSH: "''",
		},
		{
			name:     "masked secret placeholder",
			input:    tui.MaskedSecretPlaceholder,
			wantBash: "'********'",
			wantPWSH: "'********'",
		},
		{
			name:     "simple bareword",
			input:    "prod",
			wantBash: "prod",
			wantPWSH: "prod",
		},
		{
			name:     "safe path bareword",
			input:    "./path/to/file_1:v2+rc-4",
			wantBash: "./path/to/file_1:v2+rc-4",
			wantPWSH: "./path/to/file_1:v2+rc-4",
		},
		{
			name:     "comma-separated list quoted in PowerShell",
			input:    "ci,prod",
			wantBash: "ci,prod",
			wantPWSH: `"ci,prod"`,
		},
		{
			name:     "leading at sign quoted",
			input:    "@alice",
			wantBash: `"@alice"`,
			wantPWSH: `"@alice"`,
		},
		{
			name:     "spaces and single quotes use portable double quotes",
			input:    "my world is 'cool'",
			wantBash: `"my world is 'cool'"`,
			wantPWSH: `"my world is 'cool'"`,
		},
		{
			name:     "embedded double quote falls back to single quotes",
			input:    `say "hello"`,
			wantBash: `'say "hello"'`,
			wantPWSH: `'say "hello"'`,
		},
		{
			name:     "dollar expansion and single quote",
			input:    "it's $HOME",
			wantBash: `'it'\''s $HOME'`,
			wantPWSH: `'it''s $HOME'`,
		},
		{
			name:     "backtick and single quote",
			input:    "val`n'x'",
			wantBash: "'val`n'\\''x'\\'''",
			wantPWSH: "'val`n''x'''",
		},
		{
			name:     "backslash path and single quote",
			input:    `C:\Users\o'connor\file\`,
			wantBash: `'C:\Users\o'\''connor\file\'`,
			wantPWSH: `'C:\Users\o''connor\file\'`,
		},
		{
			name:     "history expansion bang and percent env",
			input:    "ok! %TEMP%",
			wantBash: `'ok! %TEMP%'`,
			wantPWSH: `'ok! %TEMP%'`,
		},
		{
			name:     "smart double quotes fall back to single quotes",
			input:    "x\u201d; Write-Output PWN; #",
			wantBash: `'x` + "\u201d" + `; Write-Output PWN; #'`,
			wantPWSH: `'x` + "\u201d" + `; Write-Output PWN; #'`,
		},
		{
			name:     "smart single quotes escaped in PowerShell",
			input:    "x\u2018a\u2019b\u201ac\u201bd $HOME",
			wantBash: "'x\u2018a\u2019b\u201ac\u201bd $HOME'",
			wantPWSH: "'x\u2018\u2018a\u2019\u2019b\u201a\u201ac\u201b\u201bd $HOME'",
		},
		{
			name:     "control characters stripped before quoting",
			input:    "hello\r\n\x1b[31m world",
			wantBash: `"hello[31m world"`,
			wantPWSH: `"hello[31m world"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.wantBash, QuoteWithDialect(tc.input, DialectPOSIX))
			assert.Equal(t, tc.wantPWSH, QuoteWithDialect(tc.input, DialectPowerShell))
		})
	}
}

func TestQuoteKeyValueWithDialect(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		key      string
		value    string
		wantBash string
		wantPWSH string
	}{
		{
			name:     "bareword key and value",
			key:      "env",
			value:    "prod",
			wantBash: "env=prod",
			wantPWSH: "env=prod",
		},
		{
			name:     "spaces and single quote value",
			key:      "user_name",
			value:    "my world is 'cool'",
			wantBash: `user_name="my world is 'cool'"`,
			wantPWSH: `"user_name=my world is 'cool'"`,
		},
		{
			name:     "dollar and single quote value",
			key:      "expr",
			value:    "it's $HOME",
			wantBash: `expr='it'\''s $HOME'`,
			wantPWSH: `'expr=it''s $HOME'`,
		},
		{
			name:     "comma value in PowerShell",
			key:      "tags",
			value:    "web,api",
			wantBash: "tags=web,api",
			wantPWSH: `"tags=web,api"`,
		},
		{
			name:     "masked secret stays quoted on right side",
			key:      "token",
			value:    tui.MaskedSecretPlaceholder,
			wantBash: "token='********'",
			wantPWSH: "token='********'",
		},
		{
			name:     "unsafe key quotes full token",
			key:      "bad key",
			value:    "val",
			wantBash: `"bad key=val"`,
			wantPWSH: `"bad key=val"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.wantBash, QuoteKeyValueWithDialect(tc.key, tc.value, DialectPOSIX))
			assert.Equal(t, tc.wantPWSH, QuoteKeyValueWithDialect(tc.key, tc.value, DialectPowerShell))
		})
	}
}

func TestStripControlRunes(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "plain text  with spaces", StripControlRunes("plain text  with spaces"))
	assert.Equal(t, "hello[31m world", StripControlRunes("hello\x1b[31m\r\n\t world\x07"))
	assert.Equal(t, "ab", StripControlRunes("a\xffb"))
}

func TestDetectAndResolveDialect(t *testing.T) {
	t.Setenv("MSYSTEM", "")
	t.Setenv("PSModulePath", "/usr/local/share/powershell/Modules")
	t.Setenv("SHELL", "/bin/zsh")
	assert.Equal(t, DialectPowerShell, DetectDialect())
	assert.Equal(t, DialectPowerShell, ResolveDialect(DialectAuto))
	assert.Equal(t, DialectPowerShell, ResolveDialect(""))
	assert.Equal(t, DialectPowerShell, ResolveDialect(Dialect("unknown")))
	assert.Equal(t, DialectPOSIX, ResolveDialect(DialectPOSIX))

	t.Setenv("MSYSTEM", "MINGW64")
	assert.Equal(t, DialectPOSIX, DetectDialect())
	assert.Equal(t, DialectPowerShell, ResolveDialect(DialectPowerShell))

	t.Setenv("MSYSTEM", "")
	t.Setenv("PSModulePath", "")
	t.Setenv("SHELL", "/bin/bash")
	expected := DialectPOSIX
	if runtime.GOOS == "windows" {
		expected = DialectPowerShell
	}
	assert.Equal(t, expected, DetectDialect())
	assert.Equal(t, QuoteWithDialect("my world is 'cool'", expected), Quote("my world is 'cool'"))
	assert.Equal(t, QuoteKeyValueWithDialect("msg", "my world is 'cool'", expected), QuoteKeyValue("msg", "my world is 'cool'"))
}

// TestShellQuoteEchoHelper acts as a subprocess echo target when
// SCAFCTL_SHELLQUOTE_ECHO_ARGS=1 is set in the environment.
func TestShellQuoteEchoHelper(t *testing.T) {
	if os.Getenv("SCAFCTL_SHELLQUOTE_ECHO_ARGS") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" && i+1 < len(os.Args) {
			for _, v := range os.Args[i+1:] {
				_, _ = os.Stdout.WriteString("ARG:" + v + "\x00")
			}
			return
		}
	}
}

func parseEchoedArgs(t *testing.T, raw []byte) []string {
	t.Helper()
	var got []string
	for _, chunk := range strings.Split(string(raw), "\x00") {
		if after, ok := strings.CutPrefix(chunk, "ARG:"); ok {
			got = append(got, after)
		}
	}
	return got
}

func TestShellQuote_RealShellRoundTrip(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	require.NoError(t, err)

	inputs := []string{
		"",
		"prod",
		"my world is 'cool'",
		"it's $HOME $(whoami)",
		`say "hello"`,
		`C:\Users\o'connor\file\`,
		"ok! %TEMP%",
		"two  spaces",
		"ci,prod",
	}

	kvValues := []string{
		"",
		"my world is 'cool'",
		"@alice",
		"it's $HOME $(whoami)",
		"ci,prod",
	}

	if shPath, lookErr := exec.LookPath("sh"); lookErr == nil {
		t.Run("posix sh", func(t *testing.T) {
			t.Parallel()
			quoted := make([]string, 0, len(inputs)+len(kvValues))
			want := make([]string, 0, len(inputs)+len(kvValues))
			for _, in := range inputs {
				quoted = append(quoted, QuoteWithDialect(in, DialectPOSIX))
				want = append(want, in)
			}
			for _, v := range kvValues {
				quoted = append(quoted, QuoteKeyValueWithDialect("greeting", v, DialectPOSIX))
				want = append(want, "greeting="+v)
			}

			cmdLine := `"$SCAFCTL_TEST_EXE" -test.run=^TestShellQuoteEchoHelper$ -- ` + strings.Join(quoted, " ")
			cmd := exec.CommandContext(t.Context(), shPath, "-c", cmdLine)
			cmd.Env = append(os.Environ(), "SCAFCTL_SHELLQUOTE_ECHO_ARGS=1", "SCAFCTL_TEST_EXE="+exe)
			out, runErr := cmd.CombinedOutput()
			require.NoError(t, runErr, "output=%s", string(out))
			assert.Equal(t, want, parseEchoedArgs(t, out))
		})
	}

	if pwshPath, lookErr := exec.LookPath("pwsh"); lookErr == nil {
		t.Run("powershell pwsh", func(t *testing.T) {
			t.Parallel()
			quoted := make([]string, 0, len(inputs)+len(kvValues))
			want := make([]string, 0, len(inputs)+len(kvValues))
			for _, in := range inputs {
				quoted = append(quoted, QuoteWithDialect(in, DialectPowerShell))
				want = append(want, in)
			}
			for _, v := range kvValues {
				quoted = append(quoted, QuoteKeyValueWithDialect("greeting", v, DialectPowerShell))
				want = append(want, "greeting="+v)
			}

			psCmd := `$PSNativeCommandArgumentPassing = 'Standard'; & $env:SCAFCTL_TEST_EXE '-test.run=^TestShellQuoteEchoHelper$' '--' ` + strings.Join(quoted, " ")
			cmd := exec.CommandContext(t.Context(), pwshPath, "-NoProfile", "-NonInteractive", "-Command", psCmd)
			cmd.Env = append(os.Environ(), "SCAFCTL_SHELLQUOTE_ECHO_ARGS=1", "SCAFCTL_TEST_EXE="+exe)
			out, runErr := cmd.CombinedOutput()
			require.NoError(t, runErr, "output=%s", string(out))
			assert.Equal(t, want, parseEchoedArgs(t, out))
		})
	}
}
