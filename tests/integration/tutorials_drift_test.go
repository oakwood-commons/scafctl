// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/docsync"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const (
	tutorialsSuiteTimeout   = 3 * time.Minute
	tutorialLabTestTimeout  = 2 * time.Minute
	minSyncedTutorialMarker = 100
	minTutorialDocFiles     = 50
	minTutorialTracks       = 35
	minTutorialLabSolutions = 10
	testTutorialSecretKey   = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
)

var (
	markdownHTTPLinkRe   = regexp.MustCompile(`\[[^\]]*\]\(https?://[^)\s]+\)`)
	bareHTTPURLRe        = regexp.MustCompile("https?://[^\\s)>\\]\"'`]+")
	examplesFlagRe       = regexp.MustCompile(`(?:^|[\s` + "`" + `"'(])(?:-f|--file|--tests-path|--config|--snapshot-file|--output-dir)(?:\s+|=)["']?(?:\.\.?[\\/])*examples[\\/]`)
	scafctlExamplesArgRe = regexp.MustCompile(`(?:^|[\s` + "`" + `"'($>;|&])(?:\.[\\/]|(?:\.[\\/])?dist[\\/])?scafctl(?:\.exe)?\s+(?:run|validate|test|render|diff|build|lint|inspect|package|catalog|eval|refactor|get|-[a-zA-Z]|--[a-zA-Z])\S*.*?(?:[\s="'])(?:\.\.?[\\/])*examples[\\/]`)
	scafctlCmdStartRe    = regexp.MustCompile(`(?:^|[\s` + "`" + `"'($>;|&])(?:\.[\\/]|(?:\.[\\/])?dist[\\/])?scafctl(?:\.exe)?\b`)
	examplesRelTokenRe   = regexp.MustCompile(`(?:^|[\s="'])(?:\.\.?[\\/])*examples[\\/]`)
	inlineCodeSpanRe     = regexp.MustCompile("`+([^`]+)`+")
	fenceOpenRe          = regexp.MustCompile("^([ \\t]*)(?:(`{3,})([^`]*)|(~{3,})(.*))$")
	pathOnlySpanRe       = regexp.MustCompile(`^["']?(?:\.\.?[\\/])*examples[\\/]`)
	kindSolutionLineRe   = regexp.MustCompile(`(?m)^kind:\s*Solution\s*(?:#.*)?$`)
)

type unbundledExamplesRef struct {
	File string
	Line int
	Text string
}

// isolatedTutorialTestEnv builds an isolated subprocess environment with per-test
// HOME, USERPROFILE, and XDG data/config/state directories plus a 32-byte
// Base64 SCAFCTL_SECRET_KEY fallback, while preserving paths.CacheHome() as
// XDG_CACHE_HOME so cached plugins remain available.
func isolatedTutorialTestEnv(t *testing.T) map[string]string {
	t.Helper()

	tmpHome := t.TempDir()
	xdgData := filepath.Join(tmpHome, "xdg-data")
	xdgConfig := filepath.Join(tmpHome, "xdg-config")
	xdgState := filepath.Join(tmpHome, "xdg-state")
	for _, dir := range []string{xdgData, xdgConfig, xdgState} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}

	env := map[string]string{
		"HOME":                           tmpHome,
		"USERPROFILE":                    tmpHome,
		"XDG_DATA_HOME":                  xdgData,
		"XDG_CONFIG_HOME":                xdgConfig,
		"XDG_STATE_HOME":                 xdgState,
		"SCAFCTL_SECRET_KEY":             testTutorialSecretKey,
		"SCAFCTL_REQUIRE_SECURE_KEYRING": "false",
	}
	if cacheHome := paths.CacheHome(); filepath.IsAbs(cacheHome) {
		env["XDG_CACHE_HOME"] = cacheHome
	}
	return env
}

// findUnbundledExamplesCLIRefs scans markdown content for CLI invocations that
// reference unbundled checkout-relative examples/... paths while allowing
// GitHub HTTPS URLs, embedded "scafctl get examples", and contributor prose.
func findUnbundledExamplesCLIRefs(docPath, content string) []unbundledExamplesRef {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var refs []unbundledExamplesRef
	var fenceChar byte
	var fenceLen int
	continuedCmd := false

	for idx, line := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)

		if fenceChar != 0 {
			if isClosingMarkdownFence(trimmed, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
				continuedCmd = false
				continue
			}

			sanitized := sanitizeTutorialURLs(line)
			segs := splitShellSegments(sanitized)
			matched := matchesScafctlExamplesSegs(segs) ||
				(continuedCmd && len(segs) > 0 && (examplesFlagRe.MatchString(segs[0]) || examplesRelTokenRe.MatchString(segs[0])))
			if matched {
				refs = append(refs, unbundledExamplesRef{
					File: docPath,
					Line: lineNum,
					Text: trimmed,
				})
			}

			rtrimmed := strings.TrimRight(line, " \t")
			isContinuation := strings.HasSuffix(rtrimmed, "\\") ||
				(strings.HasSuffix(rtrimmed, "`") && !strings.HasSuffix(rtrimmed, "``"))
			if isContinuation {
				if len(segs) == 1 {
					continuedCmd = continuedCmd || scafctlCmdStartRe.MatchString(segs[0])
				} else {
					continuedCmd = scafctlCmdStartRe.MatchString(segs[len(segs)-1])
				}
			} else {
				continuedCmd = false
			}
			continue
		}

		if m := fenceOpenRe.FindStringSubmatch(line); m != nil {
			delim := m[2]
			if delim == "" {
				delim = m[4]
			}
			fenceChar = delim[0]
			fenceLen = len(delim)
			continuedCmd = false
			continue
		}

		sanitized := sanitizeTutorialURLs(line)
		matched := false
		for _, span := range inlineCodeSpanRe.FindAllStringSubmatch(sanitized, -1) {
			if matchesScafctlExamplesCmd(span[1]) {
				matched = true
				break
			}
		}
		if !matched {
			unwrapped := inlineCodeSpanRe.ReplaceAllStringFunc(sanitized, func(m string) string {
				sub := inlineCodeSpanRe.FindStringSubmatch(m)
				inner := strings.TrimSpace(sub[1])
				if inner == "" {
					return " "
				}
				if !scafctlCmdStartRe.MatchString(inner) &&
					!strings.HasPrefix(inner, "-") &&
					!pathOnlySpanRe.MatchString(inner) &&
					(examplesFlagRe.MatchString(inner) || examplesRelTokenRe.MatchString(inner)) {
					return " "
				}
				return " " + inner + " "
			})
			matched = matchesScafctlExamplesCmd(unwrapped)
		}
		if matched {
			refs = append(refs, unbundledExamplesRef{
				File: docPath,
				Line: lineNum,
				Text: trimmed,
			})
		}
	}

	return refs
}

func matchesScafctlExamplesCmd(s string) bool {
	return matchesScafctlExamplesSegs(splitShellSegments(s))
}

func matchesScafctlExamplesSegs(segs []string) bool {
	for _, seg := range segs {
		if (scafctlCmdStartRe.MatchString(seg) && examplesFlagRe.MatchString(seg)) ||
			scafctlExamplesArgRe.MatchString(seg) {
			return true
		}
	}
	return false
}

func splitShellSegments(s string) []string {
	var segs []string
	var cur strings.Builder
	var quote byte
	escaped := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if quote != 0 {
			cur.WriteByte(ch)
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || (ch == '\'' && (i == 0 || !isWordChar(s[i-1]))) {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == ';' || ch == '|' {
			segs = append(segs, cur.String())
			cur.Reset()
			if ch == '|' && i+1 < len(s) && s[i+1] == '|' {
				i++
			}
			continue
		}
		if ch == '&' && i+1 < len(s) && s[i+1] == '&' {
			segs = append(segs, cur.String())
			cur.Reset()
			i++
			continue
		}
		cur.WriteByte(ch)
	}
	segs = append(segs, cur.String())
	return segs
}

func isWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func sanitizeTutorialURLs(line string) string {
	s := markdownHTTPLinkRe.ReplaceAllString(line, " ")
	return bareHTTPURLRe.ReplaceAllString(s, " ")
}

func isClosingMarkdownFence(trimmed string, fenceChar byte, minLen int) bool {
	if len(trimmed) < minLen {
		return false
	}
	for i := range len(trimmed) {
		if trimmed[i] != fenceChar {
			return false
		}
	}
	return true
}

func checkDocsNoUnbundledExamplesCLI(t *testing.T, docsDir string) {
	t.Helper()

	var docFiles []string
	err := filepath.WalkDir(docsDir, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".md") {
			return nil
		}
		docFiles = append(docFiles, path)
		return nil
	})
	require.NoError(t, err)
	sort.Strings(docFiles)
	require.GreaterOrEqual(t, len(docFiles), minTutorialDocFiles, "expected tutorial markdown files under %s", docsDir)

	var allRefs []string
	for _, docPath := range docFiles {
		raw, readErr := os.ReadFile(docPath)
		require.NoError(t, readErr)
		rel, relErr := filepath.Rel(docsDir, docPath)
		require.NoError(t, relErr)
		for _, ref := range findUnbundledExamplesCLIRefs(filepath.ToSlash(rel), string(raw)) {
			allRefs = append(allRefs, fmt.Sprintf("%s:%d: %s", ref.File, ref.Line, ref.Text))
		}
	}
	assert.Empty(t, allRefs, "docs/tutorials/*.md must not invoke scafctl CLI commands against unbundled checkout-relative examples/... paths:\n%s", strings.Join(allRefs, "\n"))
}

// discoverTutorialLabSolutions walks filesDir for standalone kind: Solution YAML
// files that declare or compose functional tests, skipping partial fragments
// and intentionally invalid lint fixtures under core/linting/.
func discoverTutorialLabSolutions(filesDir string) ([]string, error) {
	var solutions []string

	err := filepath.WalkDir(filesDir, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".yaml" && ext != ".yml" {
			return nil
		}

		rel, relErr := filepath.Rel(filesDir, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "core/linting" || strings.HasPrefix(relSlash, "core/linting/") {
			return nil
		}

		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return fmt.Errorf("reading %s: %w", relSlash, readErr)
		}
		var header struct {
			Kind string `yaml:"kind"`
		}
		if unmarshalErr := yaml.Unmarshal(raw, &header); unmarshalErr != nil {
			if kindSolutionLineRe.Match(raw) {
				return fmt.Errorf("parsing %s: %w", relSlash, unmarshalErr)
			}
			return nil //nolint:nilerr // skip non-Solution YAML and Go-template fixtures
		}
		if header.Kind != "Solution" {
			return nil
		}

		st, discoverErr := soltesting.DiscoverFromFile(path)
		if discoverErr != nil {
			return fmt.Errorf("discovering tests in %s: %w", relSlash, discoverErr)
		}
		if st != nil && len(st.Cases) > 0 {
			solutions = append(solutions, relSlash)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Strings(solutions)
	return solutions, nil
}

func TestFindUnbundledExamplesCLIRefs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		content  string
		wantHits int
	}{
		{
			name:     "flag dash f in shell fence",
			content:  "```shell\nscafctl run solution -f examples/dryrun/basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "flag long file equals in tilde fence",
			content:  "~~~bash\nscafctl validate --file=examples/soldiff/a.yaml\n~~~",
			wantHits: 1,
		},
		{
			name:     "flag long file space with dot slash",
			content:  "```bash\nscafctl render solution --file ./examples/snapshots/basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "positional examples path",
			content:  "```shell\nscafctl diff solution examples/soldiff/a.yaml examples/soldiff/b.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "windows powershell backslash invocation",
			content:  "```powershell\n.\\scafctl.exe run solution -f examples\\dryrun\\basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "multiline backslash continuation",
			content:  "```bash\nscafctl run solution \\\n  examples/solutions/output-dir/solution.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "multiline powershell backtick continuation",
			content:  "```powershell\nscafctl run solution `\n  -f examples\\dryrun\\basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "labeled fence closes properly before subsequent prose",
			content:  "```bash\nscafctl version\n```\n\nRun `scafctl` with `--file examples/foo.yaml`.",
			wantHits: 1,
		},
		{
			name:     "quoted semicolon in scafctl argument",
			content:  "```bash\nscafctl run solution -r 'name=hello; world' -f examples/foo.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "split inline spans command then path",
			content:  "Run scafctl run solution -f `examples/foo.yaml`.",
			wantHits: 1,
		},
		{
			name:     "split inline spans flag span then path span",
			content:  "Run `scafctl run solution -f` `examples/foo.yaml`.",
			wantHits: 1,
		},
		{
			name:     "inline backtick command in prose",
			content:  "Run `scafctl test --tests-path examples/solutions/foo` locally.",
			wantHits: 1,
		},
		{
			name:     "single-line triple-backtick inline span",
			content:  "```scafctl run solution -f examples/dryrun/basic.yaml```",
			wantHits: 1,
		},
		{
			name:     "parent-relative examples path",
			content:  "```shell\nscafctl run solution -f ../../examples/dryrun/basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "table row mixing github link with unbundled cli command",
			content:  "| `a.yaml` ([source](https://github.com/oakwood-commons/scafctl/blob/main/examples/snapshots/a.yaml)) | `scafctl render solution -f examples/snapshots/a.yaml` |",
			wantHits: 1,
		},
		{
			name:     "allowed non-scafctl command in fence",
			content:  "```shell\nkubectl apply -f examples/pod.yaml\n```",
			wantHits: 0,
		},
		{
			name:     "allowed non-scafctl command in inline backticks",
			content:  "Run `kubectl apply -f examples/pod.yaml` instead of `scafctl`.",
			wantHits: 0,
		},
		{
			name:     "allowed non-scafctl command in plain text",
			content:  "Run kubectl apply -f examples/pod.yaml to deploy.",
			wantHits: 0,
		},
		{
			name:     "multiline continued chain resets context on non-scafctl command",
			content:  "```bash\nscafctl version \\\n  && kubectl apply \\\n  -f examples/pod.yaml\n```",
			wantHits: 0,
		},
		{
			name:     "allowed plain prose mentioning scafctl and examples",
			content:  "In scafctl you can inspect examples/providers/.",
			wantHits: 0,
		},
		{
			name:     "allowed github https markdown links",
			content:  "- [examples/soldiff/](https://github.com/oakwood-commons/scafctl/tree/main/examples/soldiff)\n- [`examples/dryrun/`](https://github.com/oakwood-commons/scafctl/tree/main/examples/dryrun)",
			wantHits: 0,
		},
		{
			name:     "allowed direct https url passed to cli",
			content:  "```shell\nscafctl run solution -f https://raw.githubusercontent.com/oakwood-commons/scafctl/main/examples/resolvers/hello-world.yaml\n```",
			wantHits: 0,
		},
		{
			name:     "allowed table row with github link and local filename",
			content:  "| `basic-snapshot.yaml` ([source](https://github.com/oakwood-commons/scafctl/blob/main/examples/snapshots/basic-snapshot.yaml)) | `scafctl render solution -f basic-snapshot.yaml` |",
			wantHits: 0,
		},
		{
			name:     "allowed embedded get examples command",
			content:  "```shell\nscafctl get examples resolvers/hello-world.yaml > hello.yaml\n```",
			wantHits: 0,
		},
		{
			name:     "allowed contributor prose in provider-development",
			content:  "3. **Add documentation** -- tutorial in `docs/tutorials/`, examples in `examples/providers/`.\nBuild `scafctl` and place samples in `examples/providers/`.",
			wantHits: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refs := findUnbundledExamplesCLIRefs("sample.md", tc.content)
			assert.Len(t, refs, tc.wantHits, "unexpected refs: %+v", refs)
		})
	}
}

func TestDiscoverTutorialLabSolutions(t *testing.T) {
	t.Parallel()

	filesDir := t.TempDir()

	writeFile := func(rel, body string) {
		t.Helper()
		full := filepath.Join(filesDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o600))
	}

	writeFile("core/alpha/solution.yaml", `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: alpha
  version: 1.0.0
spec:
  testing:
    cases:
      ok:
        command: [validate]
        assertions:
          - expression: __exitCode == 0
`)
	writeFile("core/alpha/no-tests.yaml", `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: no-tests
  version: 1.0.0
spec: {}
`)
	writeFile("core/compose-demo/solution.yaml", `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: compose-demo
  version: 1.0.0
compose:
  - tests/smoke.yaml
spec: {}
`)
	writeFile("core/compose-demo/tests/smoke.yaml", `spec:
  testing:
    cases:
      smoke:
        command: [validate]
        assertions:
          - expression: __exitCode == 0
`)
	writeFile("core/linting/broken-solution.yaml", `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: broken
  version: 1.0.0
spec:
  testing:
    cases:
      broken:
        command: [validate]
`)
	writeFile("core/alpha/data.yaml", "key: value\n")

	got, err := discoverTutorialLabSolutions(filesDir)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"core/alpha/solution.yaml",
		"core/compose-demo/solution.yaml",
	}, got)

	writeFile("core/broken/invalid.yaml", "kind: Solution\nspec:\n  resolvers: [\n")
	_, err = discoverTutorialLabSolutions(filesDir)
	require.Error(t, err)
}

func TestTutorialsDrift(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	tutorialsDir := filepath.Join(root, "examples", "solutions", "tutorials")
	filesDir := filepath.Join(tutorialsDir, "files")
	docsDir := filepath.Join(root, "docs", "tutorials")
	solPath := filepath.Join(tutorialsDir, "solution.yaml")
	lockPath := filepath.Join(tutorialsDir, "solution.lock")

	checkDocsNoUnbundledExamplesCLI(t, docsDir)

	summary, err := docsync.CheckDir(filesDir, docsDir)
	require.NoError(t, err, "tutorial documentation blocks must match canonical files under examples/solutions/tutorials/files")
	assert.Empty(t, summary.DriftedFiles)
	assert.GreaterOrEqual(t, summary.SyncedMarkers, minSyncedTutorialMarker)

	rawSol, err := os.ReadFile(solPath)
	require.NoError(t, err)
	var sol solution.Solution
	require.NoError(t, sol.UnmarshalFromBytes(rawSol), "tutorials solution.yaml must unmarshal cleanly")
	assert.Equal(t, "tutorials", sol.Metadata.Name)
	require.FileExists(t, lockPath, "tutorials solution.lock must be committed")

	env := isolatedTutorialTestEnv(t)

	valOut, valErr, valCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "validate", "--strict", "-f", solPath)
	require.Equal(t, 0, valCode, "tutorials solution validate --strict failed:\n%s\n%s", valOut, valErr)

	testOut, testErr, testCode := runScafctlWithTimeout(t, tutorialsSuiteTimeout, t.TempDir(), nil, env, "test", "-f", solPath)
	require.Equal(t, 0, testCode, "tutorials solution functional tests failed:\n%s\n%s", testOut, testErr)

	// 1. Default run writes all tracks to ./scafctl-tutorials/ and renders .md.tpl -> .md without leaking .tpl files.
	defaultWork := t.TempDir()
	out, errOut, code := runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath)
	require.Equal(t, 0, code, "default tutorials run failed:\n%s\n%s", out, errOut)

	wsDir := filepath.Join(defaultWork, "scafctl-tutorials")
	require.FileExists(t, filepath.Join(wsDir, "README.md"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "01-getting-started", "hello.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "01-getting-started", "action-deps.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "02-scaffolding", "my-app.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "02-scaffolding", "project-generator.yaml"))

	var expectedTracks []string
	err = filepath.WalkDir(filesDir, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Name() != "README.md.tpl" {
			return nil
		}
		rel, relErr := filepath.Rel(filesDir, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "README.md.tpl" {
			return nil
		}
		expectedTracks = append(expectedTracks, strings.TrimSuffix(relSlash, "/README.md.tpl"))
		return nil
	})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(expectedTracks), minTutorialTracks, "expected dynamically discovered tutorial tracks")
	for _, track := range expectedTracks {
		renderedReadme := filepath.Join(wsDir, filepath.FromSlash(track), "README.md")
		info, statErr := os.Stat(renderedReadme)
		require.NoError(t, statErr, "rendered README.md missing for track %s", track)
		assert.Positive(t, info.Size(), "rendered README.md must be non-empty for track %s", track)
	}

	var leakedTemplates []string
	err = filepath.WalkDir(wsDir, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".md.tpl") {
			leakedTemplates = append(leakedTemplates, path)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Empty(t, leakedTemplates, "unrendered .md.tpl files must not be written into materialized workspace")

	// 2. Single-track and category-track runs with --output-dir write only selected tracks.
	singleOut := filepath.Join(t.TempDir(), "single-track")
	out, errOut, code = runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "-f", solPath, "track=getting-started/01-getting-started", "--output-dir", singleOut)
	require.Equal(t, 0, code, "single-track tutorials run failed:\n%s\n%s", out, errOut)
	require.FileExists(t, filepath.Join(singleOut, "getting-started", "01-getting-started", "hello.yaml"))
	assert.NoFileExists(t, filepath.Join(singleOut, "README.md"))
	assert.NoDirExists(t, filepath.Join(singleOut, "getting-started", "02-scaffolding"))

	catOut := filepath.Join(t.TempDir(), "category-track")
	out, errOut, code = runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "-f", solPath, "track=getting-started", "--output-dir", catOut)
	require.Equal(t, 0, code, "category-track tutorials run failed:\n%s\n%s", out, errOut)
	require.FileExists(t, filepath.Join(catOut, "getting-started", "01-getting-started", "hello.yaml"))
	require.FileExists(t, filepath.Join(catOut, "getting-started", "02-scaffolding", "my-app.yaml"))
	assert.NoFileExists(t, filepath.Join(catOut, "README.md"))

	// 3. Clean action refuses --output-dir . and directories containing .git.
	keepWork := t.TempDir()
	keepFile := filepath.Join(keepWork, "keep.txt")
	require.NoError(t, os.WriteFile(keepFile, []byte("keep\n"), 0o600))
	_, cleanErr, cleanCode := runScafctlWithEnvInDir(t, keepWork, env, "run", "solution", "-f", solPath, "-a", "clean", "--output-dir", ".")
	require.NotEqual(t, 0, cleanCode, "clean --output-dir . must refuse to run")
	assert.Contains(t, cleanErr, "refusing to clean")
	require.FileExists(t, keepFile)

	gitDirOut := filepath.Join(t.TempDir(), "git-repo")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDirOut, ".git"), 0o755))
	_, gitCleanErr, gitCleanCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "-f", solPath, "-a", "clean", "--output-dir", gitDirOut)
	require.NotEqual(t, 0, gitCleanCode, "clean on directory containing .git must refuse to run")
	assert.Contains(t, gitCleanErr, "refusing to clean")
	require.DirExists(t, filepath.Join(gitDirOut, ".git"))

	// 4. Clean action removes the generated default workspace directory cleanly and is idempotent.
	out, errOut, code = runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath, "-a", "clean")
	require.Equal(t, 0, code, "clean tutorials workspace failed:\n%s\n%s", out, errOut)
	assert.NoDirExists(t, wsDir)

	out, errOut, code = runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath, "-a", "clean")
	require.Equal(t, 0, code, "idempotent second clean tutorials workspace failed:\n%s\n%s", out, errOut)
	assert.NoDirExists(t, wsDir)

	// 5. All standalone bundled lab solutions with inline or composed functional test suites pass scafctl test.
	labFixturesDir := t.TempDir()
	require.NoError(t, copyDir(filesDir, labFixturesDir))

	labSolutions, err := discoverTutorialLabSolutions(labFixturesDir)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(labSolutions), minTutorialLabSolutions, "expected at least %d standalone lab solutions with tests, got %v", minTutorialLabSolutions, labSolutions)
	assert.Contains(t, labSolutions, "core/functional-testing/compose-demo/solution.yaml")
	assert.NotContains(t, labSolutions, "core/functional-testing/compose-demo/tests/smoke.yaml")
	assert.NotContains(t, labSolutions, "core/functional-testing/compose-demo/tests/validation.yaml")
	assert.NotContains(t, labSolutions, "core/linting/broken-solution.yaml")

	for _, relSol := range labSolutions {
		labSolPath := filepath.Join(labFixturesDir, filepath.FromSlash(relSol))
		labEnv := isolatedTutorialTestEnv(t)
		labOut, labErr, labCode := runScafctlWithTimeout(t, tutorialLabTestTimeout, t.TempDir(), nil, labEnv, "test", "-f", labSolPath)
		require.Equal(t, 0, labCode, "lab solution tests failed for %s:\n%s\n%s", relSol, labOut, labErr)
	}
}
