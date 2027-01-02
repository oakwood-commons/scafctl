// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// singleHyphenSolution defines one hyphenated resolver with no references.
const singleHyphenSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: t
spec:
  resolvers:
    # a hyphenated resolver
    my-service-name:
      description: the service
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`

// multiRefHyphenSolution references the hyphenated resolver via dependsOn, a
// rslvr value ref, and a CEL bracket expression (dot notation is invalid CEL
// for hyphenated names, so bracket notation is the only in-expression form).
const multiRefHyphenSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: t
spec:
  resolvers:
    my-service-name:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
    consumer:
      dependsOn:
        - my-service-name
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: my-service-name
    celuser:
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: '_["my-service-name"] + "x"'
`

// collisionSolution renames my-service -> myService, which already exists.
const collisionSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: t
spec:
  resolvers:
    my-service:
      resolve:
        with:
          - provider: static
            inputs:
              value: a
    myService:
      resolve:
        with:
          - provider: static
            inputs:
              value: b
`

// noFixableSolution has no hyphenated resolvers.
const noFixableSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: t
spec:
  resolvers:
    myServiceName:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`

func TestComputeFixPlan_SingleHyphenated(t *testing.T) {
	plan, err := ComputeFixPlan([]byte(singleHyphenSolution), "test.yaml", provider.NewRegistry())
	require.NoError(t, err)
	require.NotNil(t, plan)

	assert.True(t, plan.Changed)
	assert.Equal(t, 1, plan.AppliedCount())
	assert.Equal(t, 0, plan.SkippedCount())
	require.Len(t, plan.Outcomes, 1)
	assert.Equal(t, "hyphenated-name", plan.Outcomes[0].RuleName)
	assert.Equal(t, "resolvers.my-service-name", plan.Outcomes[0].Location)
	assert.True(t, plan.Outcomes[0].Applied)

	out := string(plan.NewContent)
	assert.Contains(t, out, "myServiceName:")
	assert.NotContains(t, out, "my-service-name:")
	// Comment must be preserved (byte-exact edits, no YAML round-trip).
	assert.Contains(t, out, "# a hyphenated resolver")
}

func TestComputeFixPlan_MultipleReferences(t *testing.T) {
	plan, err := ComputeFixPlan([]byte(multiRefHyphenSolution), "test.yaml", provider.NewRegistry())
	require.NoError(t, err)

	assert.True(t, plan.Changed)
	assert.Equal(t, 1, plan.AppliedCount())

	out := string(plan.NewContent)
	// Definition, dependsOn, rslvr, and CEL bracket must all be rewritten.
	assert.NotContains(t, out, "my-service-name")
	assert.Contains(t, out, "myServiceName:")
	assert.Contains(t, out, "- myServiceName")
	assert.Contains(t, out, "rslvr: myServiceName")
	assert.Contains(t, out, `_["myServiceName"]`)

	// Detail reports the reference count (definition + 3 refs == 4).
	assert.Contains(t, plan.Outcomes[0].Detail, "4 reference(s)")
}

func TestComputeFixPlan_CollisionSkipped(t *testing.T) {
	plan, err := ComputeFixPlan([]byte(collisionSolution), "test.yaml", provider.NewRegistry())
	require.NoError(t, err)

	assert.False(t, plan.Changed)
	assert.Equal(t, 0, plan.AppliedCount())
	require.Len(t, plan.Outcomes, 1)
	assert.False(t, plan.Outcomes[0].Applied)
	assert.Contains(t, plan.Outcomes[0].Detail, ErrNotFixable.Error())
	// The original bytes are returned unchanged.
	assert.Equal(t, collisionSolution, string(plan.NewContent))
}

func TestComputeFixPlan_NoFixableFindings(t *testing.T) {
	plan, err := ComputeFixPlan([]byte(noFixableSolution), "test.yaml", provider.NewRegistry())
	require.NoError(t, err)

	assert.False(t, plan.Changed)
	assert.Empty(t, plan.Outcomes)
	assert.Equal(t, noFixableSolution, string(plan.NewContent))
}

func TestComputeFixPlan_Idempotent(t *testing.T) {
	first, err := ComputeFixPlan([]byte(multiRefHyphenSolution), "test.yaml", provider.NewRegistry())
	require.NoError(t, err)
	require.True(t, first.Changed)

	second, err := ComputeFixPlan(first.NewContent, "test.yaml", provider.NewRegistry())
	require.NoError(t, err)
	assert.False(t, second.Changed, "re-running fix on already-fixed content must be a no-op")
	assert.Empty(t, second.Outcomes)
}

func TestComputeFixPlan_ParseError(t *testing.T) {
	_, err := ComputeFixPlan([]byte("this: [is: not: valid: yaml"), "test.yaml", provider.NewRegistry())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse solution")
}

func TestFixPlan_UnifiedDiff(t *testing.T) {
	plan, err := ComputeFixPlan([]byte(singleHyphenSolution), "test.yaml", provider.NewRegistry())
	require.NoError(t, err)
	require.True(t, plan.Changed)

	diff, err := plan.UnifiedDiff("test.yaml", []byte(singleHyphenSolution))
	require.NoError(t, err)
	assert.Contains(t, diff, "--- a/test.yaml")
	assert.Contains(t, diff, "+++ b/test.yaml")
	assert.Contains(t, diff, "@@")
	assert.Contains(t, diff, "-    my-service-name:")
	assert.Contains(t, diff, "+    myServiceName:")
}

func TestFixPlan_UnifiedDiff_NoChange(t *testing.T) {
	plan, err := ComputeFixPlan([]byte(noFixableSolution), "test.yaml", provider.NewRegistry())
	require.NoError(t, err)

	diff, err := plan.UnifiedDiff("test.yaml", []byte(noFixableSolution))
	require.NoError(t, err)
	assert.Empty(t, diff)
}

// TestFixPlan_UnifiedDiff_HunkCountsMatch guards against the go-difflib
// SplitLines quirk that appends a trailing "\n" to the last line: for content
// ending in a newline that produces a phantom empty final line, making the last
// hunk claim one more line than the file has. BSD patch tolerates the extra EOF
// context line but GNU patch (Linux CI) rejects it, so the --diff -> patch
// round-trip breaks. Assert every hunk's declared line counts match its body so
// the emitted diff applies cleanly on both.
func TestFixPlan_UnifiedDiff_HunkCountsMatch(t *testing.T) {
	require.True(t, strings.HasSuffix(multiRefHyphenSolution, "\n"),
		"this test is meaningful only for newline-terminated content")

	plan, err := ComputeFixPlan([]byte(multiRefHyphenSolution), "test.yaml", provider.NewRegistry())
	require.NoError(t, err)
	require.True(t, plan.Changed)

	diff, err := plan.UnifiedDiff("test.yaml", []byte(multiRefHyphenSolution))
	require.NoError(t, err)
	require.NotEmpty(t, diff)

	hunkRe := regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@`)
	var wantA, wantB, gotA, gotB int
	inHunk := false
	flush := func() {
		if inHunk {
			assert.Equal(t, wantA, gotA, "hunk 'from' line count must match body:\n%s", diff)
			assert.Equal(t, wantB, gotB, "hunk 'to' line count must match body:\n%s", diff)
		}
	}
	for _, line := range strings.Split(diff, "\n") {
		if m := hunkRe.FindStringSubmatch(line); m != nil {
			flush()
			inHunk = true
			wantA, wantB, gotA, gotB = 1, 1, 0, 0
			if m[1] != "" {
				wantA, _ = strconv.Atoi(m[1])
			}
			if m[2] != "" {
				wantB, _ = strconv.Atoi(m[2])
			}
			continue
		}
		if !inHunk || line == "" {
			continue
		}
		switch line[0] {
		case ' ':
			gotA++
			gotB++
		case '-':
			gotA++
		case '+':
			gotB++
		}
	}
	flush()
}

func TestFixableRegistry(t *testing.T) {
	assert.True(t, Fixable("hyphenated-name"))
	assert.True(t, Fixable("unmarked-sensitive-credential-resolver"))
	assert.False(t, Fixable("unused-resolver"))
	assert.False(t, Fixable("nonexistent-rule"))

	ruleMeta, ok := GetRule("unmarked-sensitive-credential-resolver")
	require.True(t, ok)
	assert.True(t, ruleMeta.Fixable)
	assert.Equal(t, string(SeverityError), ruleMeta.Severity)

	names := FixableRuleNames()
	assert.Contains(t, names, "hyphenated-name")
	assert.Contains(t, names, "unmarked-sensitive-credential-resolver")
	// FixableRuleNames must be sorted.
	sorted := append([]string(nil), names...)
	require.True(t, isSorted(sorted))
}

func TestComputeFixPlan_UnmarkedSensitiveCredentialResolver(t *testing.T) {
	t.Run("inserts sensitive true and replaces explicit false while preserving comments and leaving http untouched", func(t *testing.T) {
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cred-fix-test
  version: 1.0.0
spec:
  resolvers:
    # comment above resolver
    apiKey: # inline resolver comment
      description: Direct secret resolver
      resolve:
        with:
          - provider: static
            inputs:
              value:
                scrt: api-key
    explicitFalseToken:
      sensitive: false # keep inline note
      resolve:
        with:
          - provider: go-template
            inputs:
              name: hdr
              template: "Bearer {{ .tok }}"
              data:
                tok:
                  tkn: github
    publicMetadata:
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/meta
              headers:
                Authorization:
                  tkn: github
`
		plan, err := ComputeFixPlan([]byte(raw), "solution.yaml", nil)
		require.NoError(t, err)
		require.NotNil(t, plan)
		assert.True(t, plan.Changed)
		assert.Equal(t, 2, plan.AppliedCount())
		assert.Equal(t, 0, plan.SkippedCount())

		fixed := string(plan.NewContent)
		assert.Contains(t, fixed, "# comment above resolver\n    apiKey: # inline resolver comment\n      sensitive: true\n      description: Direct secret resolver")
		assert.Contains(t, fixed, "explicitFalseToken:\n      sensitive: true # keep inline note")
		assert.NotContains(t, fixed, "sensitive: false")
		assert.NotContains(t, fixed, "publicMetadata:\n      sensitive: true")

		// Re-running ComputeFixPlan on fixed content must be idempotent with 0 errors.
		second, err := ComputeFixPlan(plan.NewContent, "solution.yaml", nil)
		require.NoError(t, err)
		assert.False(t, second.Changed)
		assert.Empty(t, second.Outcomes)

		fixedSol, err := LoadComposedFromBytes(plan.NewContent, "solution.yaml")
		require.NoError(t, err)
		res := Solution(fixedSol, "solution.yaml", nil)
		for _, f := range res.Findings {
			assert.NotEqual(t, "unmarked-sensitive-credential-resolver", f.RuleName)
		}
	})

	t.Run("flow-style resolver mapping is safely skipped with ErrNotFixable", func(t *testing.T) {
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: flow-cred
  version: 1.0.0
spec:
  resolvers:
    flowKey: { resolve: { with: [ { provider: static, inputs: { value: { scrt: api-key } } } ] } }
`
		plan, err := ComputeFixPlan([]byte(raw), "solution.yaml", nil)
		require.NoError(t, err)
		assert.False(t, plan.Changed)
		assert.Equal(t, 0, plan.AppliedCount())
		assert.Equal(t, 1, plan.SkippedCount())
		assert.Contains(t, plan.Outcomes[0].Detail, ErrNotFixable.Error())
		assert.Equal(t, raw, string(plan.NewContent))
	})

	t.Run("fixes hyphenated unmarked credential resolver in a single pass with 4-space indentation and CRLF", func(t *testing.T) {
		lfRaw := "apiVersion: scafctl.io/v1\n" +
			"kind: Solution\n" +
			"metadata:\n" +
			"    name: hyphen-and-cred\n" +
			"    version: 1.0.0\n" +
			"spec:\n" +
			"    resolvers:\n" +
			"        api-key:\n" +
			"            resolve:\n" +
			"                with:\n" +
			"                    - provider: static\n" +
			"                      inputs:\n" +
			"                          value:\n" +
			"                              scrt: api-key\n" +
			"    workflow:\n" +
			"        actions:\n" +
			"            deploy:\n" +
			"                provider: exec\n" +
			"                inputs:\n" +
			"                    command: echo ok\n" +
			"                    key:\n" +
			"                        rslvr: api-key\n"
		crlfRaw := strings.ReplaceAll(lfRaw, "\n", "\r\n")

		plan, err := ComputeFixPlan([]byte(crlfRaw), "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		assert.True(t, plan.Changed)
		assert.Equal(t, 2, plan.AppliedCount())
		assert.Equal(t, 0, plan.SkippedCount())

		fixed := string(plan.NewContent)
		assert.Contains(t, fixed, "        apiKey:\r\n            sensitive: true\r\n            resolve:\r\n")
		assert.Contains(t, fixed, "rslvr: apiKey\r\n")
		assert.NotContains(t, fixed, "api-key:")

		second, err := ComputeFixPlan(plan.NewContent, "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		assert.False(t, second.Changed)
		assert.Empty(t, second.Outcomes)
	})

	t.Run("anchored or aliased sensitive values are safely skipped with ErrNotFixable without breaking YAML", func(t *testing.T) {
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: anchor-cred
  version: 1.0.0
spec:
  resolvers:
    anchoredSecret:
      sensitive: &flag false
      resolve:
        with:
          - provider: static
            inputs:
              value:
                scrt: api-key
    aliasedPublic:
      sensitive: *flag
      resolve:
        with:
          - provider: static
            inputs:
              value: public-value
`
		plan, err := ComputeFixPlan([]byte(raw), "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		assert.False(t, plan.Changed)
		assert.Equal(t, 0, plan.AppliedCount())
		assert.Equal(t, 1, plan.SkippedCount())
		assert.Contains(t, plan.Outcomes[0].Detail, ErrNotFixable.Error())
		assert.Equal(t, raw, string(plan.NewContent))
	})

	t.Run("anchored resolver mapping shared via YAML merge key is skipped with ErrNotFixable", func(t *testing.T) {
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: anchored-resolver-mapping
  version: 1.0.0
spec:
  resolvers:
    sharedBase: &base
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                scrt: api-key
    publicConsumer:
      <<: *base
      resolve:
        with:
          - provider: static
            inputs:
              value: public-override
`
		plan, err := ComputeFixPlan([]byte(raw), "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		assert.False(t, plan.Changed)
		assert.Equal(t, 0, plan.AppliedCount())
		assert.Equal(t, 1, plan.SkippedCount())
		assert.Contains(t, plan.Outcomes[0].Detail, ErrNotFixable.Error())
		assert.Equal(t, raw, string(plan.NewContent))
	})
}

func isSorted(s []string) bool {
	for i := 1; i < len(s); i++ {
		if s[i-1] > s[i] {
			return false
		}
	}
	return true
}

func TestResolverNameFromLocation(t *testing.T) {
	tests := []struct {
		name     string
		location string
		wantName string
		wantOK   bool
	}{
		{name: "valid", location: "resolvers.my-svc", wantName: "my-svc", wantOK: true},
		{name: "no prefix", location: "actions.deploy", wantOK: false},
		{name: "empty name", location: "resolvers.", wantOK: false},
		{name: "nested path", location: "resolvers.my-svc.resolve", wantOK: false},
		{name: "empty string", location: "", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := resolverNameFromLocation(tt.location)
			assert.Equal(t, tt.wantOK, ok)
			if tt.wantOK {
				assert.Equal(t, tt.wantName, got)
			}
		})
	}
}

func TestComputeFixPlan_SplitSolutionRenamesRootOnly(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	require.NoError(t, os.MkdirAll(wfDir, 0o750))

	composedContent := `spec:
  workflow:
    actions:
      deploy:
        provider: message
        inputs:
          message:
            rslvr: my-shared
`
	composedPath := filepath.Join(wfDir, "release.yaml")
	require.NoError(t, os.WriteFile(composedPath, []byte(composedContent), 0o600))

	rootContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: split-fix
compose:
  - workflows/release.yaml
spec:
  resolvers:
    my-region:
      resolve:
        with:
          - provider: static
            inputs:
              value: us-east-1
    my-shared:
      resolve:
        with:
          - provider: static
            inputs:
              value: prod
    label:
      dependsOn:
        - my-region
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: my-region
`
	rootPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(rootPath, []byte(rootContent), 0o600))

	plan, err := ComputeFixPlan([]byte(rootContent), rootPath, provider.NewRegistry())
	require.NoError(t, err)
	require.NotNil(t, plan)
	assert.True(t, plan.Changed)
	assert.Equal(t, 1, plan.AppliedCount())
	assert.Equal(t, 1, plan.SkippedCount())

	fixed := string(plan.NewContent)
	assert.Contains(t, fixed, "myRegion:")
	assert.Contains(t, fixed, "- myRegion")
	assert.Contains(t, fixed, "rslvr: myRegion")
	assert.NotContains(t, fixed, "my-region")
	assert.Contains(t, fixed, "my-shared:", "resolver referenced in composed file must remain untouched")

	dirRoot, rErr := os.OpenRoot(dir)
	require.NoError(t, rErr)
	defer func() { _ = dirRoot.Close() }()
	composedGot, readErr := dirRoot.ReadFile("workflows/release.yaml")
	require.NoError(t, readErr)
	assert.Equal(t, composedContent, string(composedGot))
}

func TestComputeFixPlan_ComposedPartialSkipsHyphenatedRename(t *testing.T) {
	t.Parallel()

	const partialYAML = `spec:
  resolvers:
    my-region:
      description: Deployment region
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: us-east-1
`
	plan, err := ComputeFixPlan([]byte(partialYAML), "workflows/release.yaml", provider.NewRegistry())
	require.NoError(t, err)
	require.NotNil(t, plan)
	assert.False(t, plan.Changed)
	assert.Equal(t, 0, plan.AppliedCount())
	assert.Equal(t, 1, plan.SkippedCount())
	assert.Equal(t, partialYAML, string(plan.NewContent))
}

func BenchmarkComputeFixPlan(b *testing.B) {
	raw := []byte(multiRefHyphenSolution)
	reg := provider.NewRegistry()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ComputeFixPlan(raw, "bench.yaml", reg); err != nil {
			b.Fatal(err)
		}
	}
}
