// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestMayBeSolutionYAML(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data string
		want bool
	}{
		{
			name: "empty file",
			data: "",
			want: false,
		},
		{
			name: "whitespace and comments only",
			data: "# task runner config\n   \n# another comment\n",
			want: false,
		},
		{
			name: "plain text scalar",
			data: "hello world\n",
			want: false,
		},
		{
			name: "explicit null scalar",
			data: "---\nnull\n",
			want: false,
		},
		{
			name: "YAML list such as Ansible tasks",
			data: "- name: Install nginx\n  ansible.builtin.apt:\n    name: nginx\n",
			want: false,
		},
		{
			name: "broken YAML syntax",
			data: "apiVersion: [\n",
			want: true,
		},
		{
			name: "unrendered template breaking YAML",
			data: "apiVersion: {{ .Values.apiVersion | quote }}\nkind: Solution\n",
			want: true,
		},
		{
			name: "scafctl.io/v1 header",
			data: "apiVersion: scafctl.io/v1\nmetadata:\n  name: demo\n",
			want: true,
		},
		{
			name: "scafctl.io/v2 unsupported version header kept for error reporting",
			data: "apiVersion: scafctl.io/v2\nmetadata:\n  name: demo\n",
			want: true,
		},
		{
			name: "scafctl/v1 mistyped group header kept for error reporting",
			data: "apiVersion: scafctl/v1\nmetadata:\n  name: demo\n",
			want: true,
		},
		{
			name: "kind solution in lowercase",
			data: "kind: solution\nmetadata:\n  name: demo\n",
			want: true,
		},
		{
			name: "scafctl.io/v1 with kind Workflow kept for error reporting",
			data: "apiVersion: scafctl.io/v1\nkind: Workflow\nspec:\n  workflow:\n    actions: {}\n",
			want: true,
		},
		{
			name: "kind Actions with spec.workflow kept for error reporting",
			data: "kind: Actions\nspec:\n  workflow:\n    actions:\n      build:\n        provider: exec\n",
			want: true,
		},
		{
			name: "kind Workflow with spec.resolvers kept for error reporting",
			data: "kind: Workflow\nspec:\n  resolvers:\n    env:\n      type: string\n",
			want: true,
		},
		{
			name: "kind Workflow with compose kept for error reporting",
			data: "kind: Workflow\ncompose:\n  - ./workflow.yaml\n",
			want: true,
		},
		{
			name: "kind Workflow with only metadata skipped",
			data: "kind: Workflow\nmetadata:\n  name: foreign\n",
			want: false,
		},
		{
			name: "no header with empty spec kept",
			data: "spec:\n",
			want: true,
		},
		{
			name: "no header with metadata and compose kept",
			data: "metadata:\n  name: split-actions\ncompose:\n  - ./tasks.yaml\n",
			want: true,
		},
		{
			name: "another tool apiVersion even with spec.workflow skipped",
			data: "apiVersion: example.io/v1\nkind: Custom\nspec:\n  workflow:\n    actions: {}\n",
			want: false,
		},
		{
			name: "Argo workflow manifest skipped",
			data: "apiVersion: argoproj.io/v1alpha1\nkind: Workflow\nmetadata:\n  generateName: hello-\nspec:\n  entrypoint: whalesay\n",
			want: false,
		},
		{
			name: "Drone pipeline skipped",
			data: "kind: pipeline\ntype: docker\nname: default\nsteps:\n  - name: test\n    image: golang:1.25\n",
			want: false,
		},
		{
			name: "multi-document Drone pipeline skipped",
			data: "kind: pipeline\nname: first\n---\nkind: pipeline\nname: second\n",
			want: false,
		},
		{
			name: "go-task taskfile skipped",
			data: "version: '3'\ntasks:\n  build:\n    cmds:\n      - go build ./...\n",
			want: false,
		},
		{
			name: "plain actions list mapping skipped",
			data: "actions:\n  - name: build\n    run: make build\n",
			want: false,
		},
		{
			name: "anchor-only mapping without solution keys skipped",
			data: "base: &base\n  apiVersion: scafctl.io/v1\n  kind: Solution\n",
			want: false,
		},
		{
			name: "YAML alias to workflow spec kept",
			data: "defs: &wf\n  workflow:\n    actions: {}\nkind: Custom\nspec: *wf\n",
			want: true,
		},
		{
			name: "YAML alias to scafctl apiVersion scalar kept",
			data: "ver: &ver scafctl.io/v1\napiVersion: *ver\n",
			want: true,
		},
		{
			name: "explicit null apiVersion falls through to spec check",
			data: "apiVersion: null\nspec: {}\n",
			want: true,
		},
		{
			name: "empty string apiVersion falls through and skips when no spec",
			data: "apiVersion: \"\"\nname: other\n",
			want: false,
		},
		{
			name: "numeric or boolean apiVersion treated as foreign header and skipped",
			data: "apiVersion: 1\nspec:\n  workflow:\n    actions: {}\n",
			want: false,
		},
		{
			name: "boolean apiVersion treated as foreign header and skipped",
			data: "apiVersion: true\nspec:\n  workflow:\n    actions: {}\n",
			want: false,
		},
		{
			name: "flow JSON mapping with scafctl apiVersion kept",
			data: "{\"apiVersion\": \"scafctl.io/v1\", \"metadata\": {\"name\": \"json-tasks\"}}\n",
			want: true,
		},
		{
			name: "flow JSON mapping for unrelated tool skipped",
			data: "{\"version\": 3, \"tasks\": {}}\n",
			want: false,
		},
		{
			name: "multi-document stream with empty leading document skipped",
			data: "---\n---\napiVersion: scafctl.io/v1\nkind: Solution\n",
			want: false,
		},
		{
			name: "merged scafctl apiVersion via YAML merge key kept",
			data: "x-base: &base\n  apiVersion: scafctl.io/v1\n  kind: Solution\n<<: *base\nmetadata:\n  name: merged-hdr\n",
			want: true,
		},
		{
			name: "merged foreign apiVersion via YAML merge key skipped",
			data: "x-base: &base\n  apiVersion: example.io/v1\n  spec:\n    workflow: {}\n<<: *base\nmetadata:\n  name: foreign-merged\n",
			want: false,
		},
		{
			name: "explicit scafctl apiVersion overrides merged foreign apiVersion",
			data: "x-base: &base\n  apiVersion: example.io/v1\n<<: *base\napiVersion: scafctl.io/v1\n",
			want: true,
		},
		{
			name: "explicit foreign apiVersion overrides merged scafctl apiVersion",
			data: "x-base: &base\n  apiVersion: scafctl.io/v1\n<<: *base\napiVersion: example.io/v1\n",
			want: false,
		},
		{
			name: "explicit null apiVersion overrides merged foreign apiVersion and falls through to merged spec",
			data: "x-base: &base\n  apiVersion: example.io/v1\n  spec:\n    workflow: {}\napiVersion: null\n<<: *base\n",
			want: true,
		},
		{
			name: "sequence merge preserves first-mapping precedence",
			data: "x-first: &first\n  apiVersion: scafctl.io/v1\nx-second: &second\n  apiVersion: example.io/v1\n<<: [*first, *second]\n",
			want: true,
		},
		{
			name: "sequence merge skips when first mapping sets foreign apiVersion",
			data: "x-first: &first\n  apiVersion: example.io/v1\nx-second: &second\n  apiVersion: scafctl.io/v1\n<<: [*first, *second]\n",
			want: false,
		},
		{
			name: "headerless document inheriting spec via merge key kept",
			data: "x-base: &base\n  spec:\n    workflow:\n      actions: {}\nmetadata:\n  name: merged-spec\n<<: *base\n",
			want: true,
		},
		{
			name: "kind Workflow with workflow merged inside spec kept",
			data: "x-wf: &wf\n  workflow:\n    actions:\n      build:\n        provider: message\nkind: Workflow\nspec:\n  <<: *wf\n",
			want: true,
		},
		{
			name: "kind Workflow with resolvers merged inside spec kept",
			data: "x-res: &res\n  resolvers:\n    env:\n      type: string\nkind: Workflow\nspec:\n  <<: *res\n",
			want: true,
		},
		{
			name: "quoted merge-like string key is not resolved as YAML merge",
			data: "x-base: &base\n  apiVersion: scafctl.io/v1\n\"<<\": *base\n",
			want: false,
		},
		{
			name: "self-referential merge anchor terminates and skips",
			data: "&self\n<<: *self\n",
			want: false,
		},
		{
			name: "self-referential merge inside spec terminates and skips",
			data: "kind: Workflow\nspec: &s\n  <<: *s\n",
			want: false,
		},
		{
			name: "duplicate apiVersion keys retained so loading reports duplicate-key error",
			data: "apiVersion: example.com/v1\napiVersion: scafctl.io/v1\nmetadata:\n  name: dup\n",
			want: true,
		},
		{
			name: "duplicate keys inside merge source retained for error reporting",
			data: "x-base: &base\n  apiVersion: example.com/v1\n  apiVersion: scafctl.io/v1\n<<: *base\n",
			want: true,
		},
		{
			name: "duplicate YAML merge keys in single mapping retained for error reporting",
			data: "x-a: &a\n  foo: 1\nx-b: &b\n  bar: 2\n<<: *a\n<<: *b\n",
			want: true,
		},
		{
			name: "tagged and untagged duplicate apiVersion keys retained for error reporting",
			data: "!custom apiVersion: example.com/v1\napiVersion: scafctl.io/v1\nmetadata:\n  name: dup-tagged\n",
			want: true,
		},
		{
			name: "alias and literal duplicate apiVersion keys retained for error reporting",
			data: "x-key: &k apiVersion\n*k: example.com/v1\napiVersion: scafctl.io/v1\n",
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, MayBeSolutionYAML([]byte(tt.data)))
		})
	}
}

func TestMayBeSolutionYAML_MergeParityWithFromYAMLAndCycleGuards(t *testing.T) {
	t.Parallel()

	t.Run("merged headers and spec accepted by FromYAML are kept by MayBeSolutionYAML", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`x-hdr: &hdr
  apiVersion: scafctl.io/v1
  kind: Solution
x-wf: &wf
  workflow:
    actions:
      run:
        provider: message
        inputs:
          message: ok
metadata:
  name: merged-actions
  version: 1.0.0
<<: *hdr
spec:
  <<: *wf
`)
		var sol Solution
		require.NoError(t, sol.FromYAML(raw))
		assert.Equal(t, DefaultAPIVersion, sol.APIVersion)
		assert.Equal(t, SolutionKind, sol.Kind)
		require.NotNil(t, sol.Spec.Workflow)
		assert.Contains(t, sol.Spec.Workflow.Actions, "run")
		assert.True(t, MayBeSolutionYAML(raw))
	})

	t.Run("mutual merge cycle and alias cycle in yaml.Node terminate cleanly", func(t *testing.T) {
		t.Parallel()

		mapA := &yaml.Node{Kind: yaml.MappingNode}
		mapB := &yaml.Node{Kind: yaml.MappingNode}
		aliasToA := &yaml.Node{Kind: yaml.AliasNode, Alias: mapA}
		aliasToB := &yaml.Node{Kind: yaml.AliasNode, Alias: mapB}
		mergeKey := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!merge", Value: "<<"}

		mapA.Content = []*yaml.Node{mergeKey, aliasToB}
		mapB.Content = []*yaml.Node{mergeKey, aliasToA}

		assert.Nil(t, mappingValueNode(mapA, "apiVersion"))
		assert.False(t, mappingHasKey(mapA, "spec"))

		cyclicAlias := &yaml.Node{Kind: yaml.AliasNode}
		cyclicAlias.Alias = cyclicAlias
		assert.Nil(t, unwrapAliasNode(cyclicAlias))
		assert.False(t, hasDuplicateMappingKeys(mapA, nil))
		assert.False(t, hasDuplicateMappingKeys(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{nil, nil}}, nil))
	})
}

func BenchmarkMayBeSolutionYAML(b *testing.B) {
	input := []byte("version: '3'\ntasks:\n  build:\n    cmds:\n      - go build ./...\n")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if MayBeSolutionYAML(input) {
			b.Fatal("expected false")
		}
	}
}
