// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLintWriteOperationInResolver(t *testing.T) {
	t.Parallel()

	builtinReg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	reg := provider.NewRegistry()
	for _, p := range builtinReg.ListProviders() {
		require.NoError(t, reg.Register(p))
	}
	require.NoError(t, reg.Register(&provider.MockProvider{
		Name: "custom-ops",
		DescriptorFunc: func() *provider.Descriptor {
			return &provider.Descriptor{
				Name:         "custom-ops",
				APIVersion:   "v1",
				Version:      semver.MustParse("1.0.0"),
				Description:  "Custom provider with classified operations",
				Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform, provider.CapabilityValidation, provider.CapabilityAction},
				Operations: []provider.OperationDescriptor{
					{Name: "inspect", IsWrite: false},
					{Name: "mutate", IsWrite: true},
				},
				Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
					"operation": schemahelper.StringProp("Operation", schemahelper.WithEnum("inspect", "mutate")),
				}),
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom:      schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"result": schemahelper.StringProp("Result")}),
					provider.CapabilityTransform: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"result": schemahelper.StringProp("Result")}),
					provider.CapabilityAction:    schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"success": schemahelper.BoolProp("Success")}),
					provider.CapabilityValidation: schemahelper.ObjectSchema([]string{"valid"}, map[string]*jsonschema.Schema{
						"valid":  schemahelper.BoolProp("Valid"),
						"errors": schemahelper.ArrayProp("Errors", schemahelper.WithItems(schemahelper.StringProp("Error"))),
					}),
				},
			}
		},
	}))

	tests := []struct {
		name     string
		yaml     string
		wantLocs []string
	}{
		{
			name: "file delete in resolve errors",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    cleanup:
      description: delete file in resolver
      resolve:
        with:
          - provider: file
            inputs:
              operation: delete
              path: ./tmp.txt
`,
			wantLocs: []string{"resolvers.cleanup.resolve.with[0].inputs.operation"},
		},
		{
			name: "file write, merge, write-tree, state_save, state_delete in resolve error",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    a:
      description: write
      resolve:
        with:
          - provider: file
            inputs:
              operation: write
              path: ./a.txt
              content: hi
    b:
      description: merge
      resolve:
        with:
          - provider: file
            inputs:
              operation: merge
              path: ./b.yaml
              content: "x: 1"
    c:
      description: write-tree
      resolve:
        with:
          - provider: file
            inputs:
              operation: write-tree
              basePath: ./out
              entries: []
    d:
      description: state_save
      resolve:
        with:
          - provider: file
            inputs:
              operation: state_save
              path: ./s.json
              data: {}
    e:
      description: state_delete
      resolve:
        with:
          - provider: file
            inputs:
              operation: state_delete
              path: ./s.json
`,
			wantLocs: []string{
				"resolvers.a.resolve.with[0].inputs.operation",
				"resolvers.b.resolve.with[0].inputs.operation",
				"resolvers.c.resolve.with[0].inputs.operation",
				"resolvers.d.resolve.with[0].inputs.operation",
				"resolvers.e.resolve.with[0].inputs.operation",
			},
		},
		{
			name: "write operation in transform and validate steps error",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    item:
      description: mutates in transform and validate
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
      transform:
        with:
          - provider: custom-ops
            inputs:
              operation: mutate
      validate:
        with:
          - provider: custom-ops
            inputs:
              operation: mutate
`,
			wantLocs: []string{
				"resolvers.item.transform.with[0].inputs.operation",
				"resolvers.item.validate.with[0].inputs.operation",
			},
		},
		{
			name: "read operation in resolver passes",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    cfg:
      description: read file
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: ./cfg.yaml
    inspected:
      description: read custom op
      resolve:
        with:
          - provider: custom-ops
            inputs:
              operation: inspect
`,
			wantLocs: nil,
		},
		{
			name: "write operation in workflow actions passes",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  workflow:
    actions:
      cleanup:
        description: delete in action
        provider: file
        inputs:
          operation: delete
          path: ./tmp.txt
`,
			wantLocs: nil,
		},
		{
			name: "spec.calls binding write operation in resolver errors",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  calls:
    writeFile:
      provider: file
      args:
        op:
          type: string
          default: write
      inputs:
        operation:
          expr: _.args.op
        path: ./out.txt
        content: hi
  resolvers:
    bad:
      description: invokes call with write op
      resolve:
        with:
          - call: writeFile
`,
			wantLocs: []string{"resolvers.bad.resolve.with[0]"},
		},
		{
			name: "bundle.plugins defaults skipped when resolver inputs map is nil",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
bundle:
  plugins:
    - name: file
      version: "*"
      defaults:
        operation: write
spec:
  resolvers:
    omittedInputs:
      description: resolver step omits inputs so bundle defaults do not merge
      resolve:
        with:
          - provider: file
`,
			wantLocs: nil,
		},
		{
			name: "bundle.plugins defaults write operation in resolver errors",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
bundle:
  plugins:
    - name: file
      version: "*"
      defaults:
        operation: write
spec:
  resolvers:
    badDefault:
      description: inherits write operation from bundle.plugins defaults
      resolve:
        with:
          - provider: file
            inputs:
              path: ./out.txt
              content: hi
`,
			wantLocs: []string{"resolvers.badDefault.resolve.with[0]"},
		},
		{
			name: "dynamic operation expression is skipped",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    mode:
      description: op name
      resolve:
        with:
          - provider: static
            inputs:
              value: read
    dynamic:
      description: dynamic operation
      resolve:
        with:
          - provider: file
            inputs:
              operation:
                rslvr: mode
              path: ./tmp.txt
`,
			wantLocs: nil,
		},
		{
			name: "unloaded plugin provider degrades gracefully",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
bundle:
  plugins:
    - name: unloaded-plugin
      kind: provider
      version: latest
spec:
  resolvers:
    ext:
      description: unloaded external plugin
      resolve:
        with:
          - provider: unloaded-plugin
            inputs:
              operation: delete
`,
			wantLocs: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sol, err := LoadComposedFromBytes([]byte(tc.yaml), "solution.yaml")
			require.NoError(t, err)

			res := Solution(sol, "solution.yaml", reg)
			var gotLocs []string
			for _, f := range res.Findings {
				if f.RuleName == ruleWriteOperationInResolver {
					assert.Equal(t, SeverityError, f.Severity)
					assert.Equal(t, "provider", f.Category)
					assert.Contains(t, f.Suggestion, "spec.workflow.actions")
					gotLocs = append(gotLocs, f.Location)
				}
			}
			assert.Equal(t, tc.wantLocs, gotLocs)
		})
	}
}

func TestLintHTTPMutatingInResolver(t *testing.T) {
	t.Parallel()

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	tests := []struct {
		name              string
		yaml              string
		wantWarnLocs      []string
		wantMsgSubstrings []string
	}{
		{
			name: "GET, HEAD, OPTIONS, and omitted method are clean",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    defaultMethod:
      description: omitted method defaults to GET
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items
    getReq:
      description: explicit GET
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items
              method: GET
    headReq:
      description: HEAD
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items
              method: HEAD
    optsReq:
      description: OPTIONS
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items
              method: OPTIONS
`,
		},
		{
			name: "PUT, PATCH, and DELETE warn in resolver steps",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    a:
      description: put
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
              method: put
    b:
      description: patch
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
      transform:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
              method: PATCH
    c:
      description: delete
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
      validate:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
              method: DELETE
`,
			wantWarnLocs: []string{
				"resolvers.a.resolve.with[0].inputs.method",
				"resolvers.b.transform.with[0].inputs.method",
				"resolvers.c.validate.with[0].inputs.method",
			},
			wantMsgSubstrings: []string{"HTTP PUT", "HTTP PATCH", "HTTP DELETE"},
		},
		{
			name: "GraphQL query POST variants pass without warnings",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    userId:
      description: user id
      resolve:
        with:
          - provider: static
            inputs:
              value: "42"
    jsonNamedQuery:
      description: JSON string named GraphQL query
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query": "query GetViewer { viewer { login } }"}'
    jsonShorthandQuery:
      description: JSON string shorthand GraphQL query
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"variables":{"id":1},"query":"{ viewer { login } }"}'
    mapQuery:
      description: structured body.query map
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                query: |
                  # leading GraphQL comment
                  fragment Fields on User { login }
                  query GetUser { viewer { ...Fields } }
    mapTemplateQuery:
      description: structured body.query map with Go template
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                query:
                  tmpl: "query { user(id: \"{{ .userId }}\") { name } }"
    bodyTemplateQuery:
      description: GraphQL pagination bodyTemplate
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              pagination:
                strategy: cursor
                maxPages: 5
                bodyTemplate: |
                  '{"query":"{ viewer { repositories(first: 10, after: ' + (__cursor != "" ? '"' + __cursor + '"' : 'null') + ') { nodes { name } } } }"}'
    rawQuery:
      description: raw GraphQL query body
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: "query { viewer { login } }"
    rawShorthandQuery:
      description: raw shorthand GraphQL query body
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: "{ viewer { login } }"
    queryWithInputObjectDefault:
      description: GraphQL query with input-object variable default before selection set
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: "query Q($filter: Filter = {limit: 10}) { viewer { login } }"
    paginationQueryOverridesMutationBody:
      description: pagination bodyTemplate GraphQL query replaces mutation body
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query": "mutation { deleteItem { ok } }"}'
              pagination:
                strategy: pageNumber
                bodyTemplate: '{"query": "query { items { id } }"}'
    conditionalQueryOnlyBodyTemplate:
      description: conditional bodyTemplate with query-only GraphQL in all branches passes
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              pagination:
                strategy: pageNumber
                bodyTemplate: |
                  __page == 1 ? '{"query":"query { items { id } }"}' : '{"query":"query { nextItems { id } }"}'
    blockStringQuery:
      description: GraphQL query containing block string with braces and mutation word
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                query: |
                  query GetNote {
                    note(filter: """contains } and mutation text""") { id }
                  }
    templatedJSONQuery:
      description: templated JSON string query falling back from json.Unmarshal
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query": "query { user(id: {{ .userId }}) { name } }"}'
    bodyTemplateOverridesDynamicBody:
      description: pagination bodyTemplate GraphQL query overrides dynamic body
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                expr: _.queryPayload
              pagination:
                strategy: cursor
                maxPages: 3
                bodyTemplate: |
                  '{"query":"{ viewer { items(after: ' + __cursor + ') { id } } }"}'
    paginationEmptyBodyTemplateFallsBackToQuery:
      description: whitespace pagination bodyTemplate falls back to GraphQL query body
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query": "query { viewer { login } }"}'
              pagination:
                strategy: cursor
                bodyTemplate: "   "
`,
		},
		{
			name: "GraphQL mutation POST warns",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    jsonMutation:
      description: JSON GraphQL mutation
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query": "mutation CreateItem($name: String!) { createItem(name: $name) { id } }"}'
    mapMutation:
      description: structured body.query mutation
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                query: |
                  fragment ItemFields on Item { id }
                  mutation UpdateItem { updateItem { ...ItemFields } }
    tmplMutation:
      description: template GraphQL mutation
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                tmpl: '{"query":"mutation { deleteItem(id: 1) { ok } }"}'
    multiOpMutation:
      description: multi-operation GraphQL document containing trailing mutation
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body:
                query: |
                  query ReadFirst { item { id } }
                  mutation WriteSecond { deleteItem { ok } }
    paginationMutation:
      description: pagination bodyTemplate with GraphQL mutation warns even when body is query
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query": "query { ok }"}'
              pagination:
                strategy: pageNumber
                bodyTemplate: '{"query": "mutation { touchPage }"}'
    conditionalMutationBodyTemplate:
      description: conditional pagination bodyTemplate with mutation branch warns
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              pagination:
                strategy: pageNumber
                bodyTemplate: |
                  __page == 1 ? '{"query":"query { items { id } }"}' : '{"query":"mutation { deleteItem { ok } }"}'
`,
			wantWarnLocs: []string{
				"resolvers.conditionalMutationBodyTemplate.resolve.with[0].inputs.method",
				"resolvers.jsonMutation.resolve.with[0].inputs.method",
				"resolvers.mapMutation.resolve.with[0].inputs.method",
				"resolvers.multiOpMutation.resolve.with[0].inputs.method",
				"resolvers.paginationMutation.resolve.with[0].inputs.method",
				"resolvers.tmplMutation.resolve.with[0].inputs.method",
			},
			wantMsgSubstrings: []string{
				"GraphQL mutation",
				"GraphQL mutation",
				"GraphQL mutation",
				"GraphQL mutation",
				"GraphQL mutation",
				"GraphQL mutation",
			},
		},
		{
			name: "spec.calls invoking mutating http in resolver warns",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  calls:
    deleteEndpoint:
      provider: http
      inputs:
        url: https://api.example.com/items/1
        method: DELETE
  resolvers:
    badCall:
      description: resolver invokes deleting HTTP call
      resolve:
        with:
          - call: deleteEndpoint
`,
			wantWarnLocs:      []string{"resolvers.badCall.resolve.with[0]"},
			wantMsgSubstrings: []string{"HTTP DELETE"},
		},
		{
			name: "GraphQL subscription POST and nested variables.query warn",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    nestedQueryVar:
      description: invalid JSON with nested variables.query must not be treated as top-level GraphQL query
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/rpc
              method: POST
              body: '{"variables":{"query":"{ a }"},"payload":'
    paginationRestOverridesQueryBody:
      description: generic REST pagination bodyTemplate replaces query body and warns
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/search
              method: POST
              body: '{"query": "query { ok }"}'
              pagination:
                strategy: pageNumber
                bodyTemplate: '{"page": __page}'
    paginationDynamicBodyTemplateOverridesQueryBody:
      description: dynamic map pagination bodyTemplate overrides query body and warns
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query": "query { ok }"}'
              pagination:
                strategy: pageNumber
                bodyTemplate:
                  expr: _.nextBody
    conditionalRestBodyTemplate:
      description: conditional pagination bodyTemplate with non-GraphQL JSON branch warns
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/search
              method: POST
              pagination:
                strategy: pageNumber
                bodyTemplate: |
                  __page == 1 ? '{"query":"query { items { id } }"}' : '{"action":"delete"}'
    conditionalDynamicBodyTemplate:
      description: conditional pagination bodyTemplate with dynamic fallback branch warns
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/search
              method: POST
              pagination:
                strategy: pageNumber
                bodyTemplate: |
                  __page == 1 ? '{"query":"query { items { id } }"}' : _.fallbackBody
    subPost:
      description: GraphQL subscription over POST
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: "subscription { events { id } }"
`,
			wantWarnLocs: []string{
				"resolvers.conditionalDynamicBodyTemplate.resolve.with[0].inputs.method",
				"resolvers.conditionalRestBodyTemplate.resolve.with[0].inputs.method",
				"resolvers.nestedQueryVar.resolve.with[0].inputs.method",
				"resolvers.paginationDynamicBodyTemplateOverridesQueryBody.resolve.with[0].inputs.method",
				"resolvers.paginationRestOverridesQueryBody.resolve.with[0].inputs.method",
				"resolvers.subPost.resolve.with[0].inputs.method",
			},
			wantMsgSubstrings: []string{"HTTP POST", "HTTP POST", "HTTP POST", "HTTP POST", "HTTP POST", "HTTP POST"},
		},
		{
			name: "generic REST POST and non-GraphQL search payloads warn",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    restPost:
      description: REST POST
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items
              method: POST
              body: '{"name":"item"}'
    elasticSearch:
      description: Elasticsearch query object is not GraphQL
      resolve:
        with:
          - provider: http
            inputs:
              url: https://es.example.com/_search
              method: POST
              body:
                query:
                  match_all: {}
    searchStringQuery:
      description: plain query prose without GraphQL braces still warns
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/search
              method: POST
              body:
                query: "query items by name"
`,
			wantWarnLocs: []string{
				"resolvers.elasticSearch.resolve.with[0].inputs.method",
				"resolvers.restPost.resolve.with[0].inputs.method",
				"resolvers.searchStringQuery.resolve.with[0].inputs.method",
			},
			wantMsgSubstrings: []string{"HTTP POST", "HTTP POST", "HTTP POST"},
		},
		{
			name: "suppression directive silences http-mutating-in-resolver cleanly",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  resolvers:
    # scafctl-lint-ignore: http-mutating-in-resolver
    rpcSearch:
      description: block-suppressed read-only POST
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/search
              method: POST
              body: '{"filter":"active"}'
    inlineSuppressed:
      description: inline-suppressed POST
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/echo
              method: POST # scafctl-lint-ignore: http-mutating-in-resolver
              body: '{"ping":true}'
`,
		},
		{
			name: "mutating HTTP methods in workflow actions pass without warning",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
spec:
  workflow:
    actions:
      create:
        description: POST in action
        provider: http
        inputs:
          url: https://api.example.com/items
          method: POST
          body: '{"name":"x"}'
      remove:
        description: DELETE in action
        dependsOn: [create]
        provider: http
        inputs:
          url: https://api.example.com/items/1
          method: DELETE
`,
		},
		{
			name: "bundle.plugins http defaults skipped when resolver inputs map is nil",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
bundle:
  plugins:
    - name: http
      kind: provider
      version: "*"
      defaults:
        method: DELETE
spec:
  resolvers:
    omittedInputs:
      description: omitted inputs map is not merged with plugin defaults
      resolve:
        with:
          - provider: http
`,
		},
		{
			name: "bundle.plugins http defaults mutating methods warn across phases and inline overrides win",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
bundle:
  plugins:
    - name: http
      kind: provider
      version: "*"
      defaults:
        method: DELETE
spec:
  resolvers:
    fromDefaultResolve:
      description: inherits DELETE from plugin defaults
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
    fromDefaultTransform:
      description: inherits DELETE in transform phase
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
      transform:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/2
    fromDefaultValidate:
      description: inherits DELETE in validate phase
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
      validate:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/3
    overriddenByInlineGet:
      description: inline GET overrides default DELETE
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items
              method: GET
`,
			wantWarnLocs: []string{
				"resolvers.fromDefaultResolve.resolve.with[0]",
				"resolvers.fromDefaultTransform.transform.with[0]",
				"resolvers.fromDefaultValidate.validate.with[0]",
			},
			wantMsgSubstrings: []string{"HTTP DELETE", "HTTP DELETE", "HTTP DELETE"},
		},
		{
			name: "bundle.plugins http default GET overridden by inline DELETE warns at inputs.method",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
bundle:
  plugins:
    - name: http
      kind: provider
      version: "*"
      defaults:
        method: GET
spec:
  resolvers:
    inlineDelete:
      description: inline DELETE overrides default GET
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
              method: DELETE
`,
			wantWarnLocs:      []string{"resolvers.inlineDelete.resolve.with[0].inputs.method"},
			wantMsgSubstrings: []string{"HTTP DELETE"},
		},
		{
			name: "bundle.plugins http default POST respects GraphQL query vs mutation bodies",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test
bundle:
  plugins:
    - name: http
      kind: provider
      version: "*"
      defaults:
        method: POST
spec:
  resolvers:
    graphqlQuery:
      description: inherited POST with GraphQL query body passes
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              body: '{"query": "query { viewer { login } }"}'
    graphqlMutation:
      description: inherited POST with GraphQL mutation body warns at step location
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              body: '{"query": "mutation { deleteItem { ok } }"}'
`,
			wantWarnLocs:      []string{"resolvers.graphqlMutation.resolve.with[0]"},
			wantMsgSubstrings: []string{"GraphQL mutation"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sol, err := LoadComposedFromBytes([]byte(tc.yaml), "solution.yaml")
			require.NoError(t, err)

			res := Solution(sol, "solution.yaml", reg)
			var gotLocs []string
			var gotMsgs []string
			for _, f := range res.Findings {
				assert.NotEqual(t, "unused-suppression", f.RuleName, "unexpected unused-suppression: %+v", f)
				if f.RuleName == ruleHTTPMutatingInResolver {
					assert.Equal(t, SeverityWarning, f.Severity)
					assert.Equal(t, "provider", f.Category)
					gotLocs = append(gotLocs, f.Location)
					gotMsgs = append(gotMsgs, f.Message)
				}
			}
			assert.Equal(t, tc.wantWarnLocs, gotLocs)
			for i, substr := range tc.wantMsgSubstrings {
				require.Less(t, i, len(gotMsgs))
				assert.Contains(t, gotMsgs[i], substr)
			}
		})
	}
}

func TestLintWithDescriptorCache(t *testing.T) {
	tmpRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	const bin = "mycli"
	cache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	descCache := plugin.NewDescriptorCacheFor(bin, 0)

	binV1, err := cache.Put("acme-deploy", "1.0.0", plugin.CurrentPlatform(), []byte("non-executable-stub-v1"))
	require.NoError(t, err)
	require.NoError(t, descCache.PutForBinary("acme-deploy", binV1, provider.Descriptor{
		Name:            "acme-deploy",
		APIVersion:      "v1",
		Version:         semver.MustParse("1.0.0"),
		Description:     "Cached acme plugin",
		Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		WriteOperations: []string{"apply"},
		Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Operation", schemahelper.WithEnum("plan", "apply")),
		}),
	}))

	hostReg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cached-plugin-lint
bundle:
  plugins:
    - name: acme-deploy
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    badOp:
      description: write operation on cached plugin
      resolve:
        with:
          - provider: acme-deploy
            inputs:
              operation: apply
              bogusInput: nope
`
	sol, err := LoadComposedFromBytes([]byte(solYAML), "solution.yaml")
	require.NoError(t, err)

	ctx := config.WithConfig(context.Background(), &config.Config{})
	res := SolutionWithContext(ctx, sol, "solution.yaml", hostReg,
		WithOfficialFromContext(ctx),
		WithDescriptorCache(plugin.OfflineDescriptorConfig{BinaryName: bin}),
	)

	rules := make(map[string]bool)
	for _, f := range res.Findings {
		rules[f.RuleName] = true
	}
	assert.True(t, rules["write-operation-in-resolver"], "expected write-operation-in-resolver from cached plugin descriptor")
	assert.True(t, rules["unknown-provider-input"], "expected unknown-provider-input from cached plugin descriptor")
	assert.False(t, rules["missing-provider"], "declared plugin must not be flagged as missing-provider")

	// Strict mode still catches undeclared official providers even if cached.
	execBin, err := cache.Put("exec", "1.0.0", plugin.CurrentPlatform(), []byte("non-executable-exec-stub"))
	require.NoError(t, err)
	require.NoError(t, descCache.PutForBinary("exec", execBin, provider.Descriptor{
		Name:         "exec",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Description:  "Exec",
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		Schema: schemahelper.ObjectSchema([]string{"command"}, map[string]*jsonschema.Schema{
			"command": schemahelper.StringProp("Command"),
		}),
	}))

	strictYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: strict-official
spec:
  resolvers:
    out:
      description: run cmd
      resolve:
        with:
          - provider: exec
            inputs:
              command: echo hi
              unknownArg: 1
`
	strictSol, err := LoadComposedFromBytes([]byte(strictYAML), "solution.yaml")
	require.NoError(t, err)

	offCtx := official.WithRegistry(ctx, official.NewRegistry())
	strictRes := SolutionWithContext(offCtx, strictSol, "solution.yaml", hostReg,
		WithOfficialFromContext(offCtx),
		WithStrict(true),
		WithDescriptorCache(plugin.OfflineDescriptorConfig{BinaryName: bin}),
	)
	strictRules := make(map[string]bool)
	for _, f := range strictRes.Findings {
		strictRules[f.RuleName] = true
	}
	assert.True(t, strictRules["missing-provider"], "strict mode must still report undeclared official provider")
	assert.False(t, strictRules["unknown-provider-input"], "undeclared official provider under strict must not load offline descriptor")

	// Non-strict mode resolves undeclared official provider from offline DescriptorCache.
	nonStrictRes := SolutionWithContext(offCtx, strictSol, "solution.yaml", hostReg,
		WithOfficialFromContext(offCtx),
		WithDescriptorCache(plugin.OfflineDescriptorConfig{BinaryName: bin}),
	)
	nonStrictRules := make(map[string]bool)
	for _, f := range nonStrictRes.Findings {
		nonStrictRules[f.RuleName] = true
	}
	assert.False(t, nonStrictRules["missing-provider"])
	assert.True(t, nonStrictRules["unknown-provider-input"])

	// Omitted bundle.plugins kind defaults to provider during offline descriptor lookup.
	noKindYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cached-plugin-omitted-kind
bundle:
  plugins:
    - name: acme-deploy
      version: "^1.0.0"
spec:
  resolvers:
    badOp:
      description: write operation with omitted plugin kind
      resolve:
        with:
          - provider: acme-deploy
            inputs:
              operation: apply
              bogusInput: nope
`
	noKindSol, err := LoadComposedFromBytes([]byte(noKindYAML), "solution.yaml")
	require.NoError(t, err)
	noKindRes := SolutionWithContext(ctx, noKindSol, "solution.yaml", hostReg,
		WithOfficialFromContext(ctx),
		WithDescriptorCache(plugin.OfflineDescriptorConfig{BinaryName: bin}),
	)
	noKindRules := make(map[string]bool)
	for _, f := range noKindRes.Findings {
		noKindRules[f.RuleName] = true
	}
	assert.True(t, noKindRules["write-operation-in-resolver"])
	assert.True(t, noKindRules["unknown-provider-input"])
}

func TestExamplesAndIntegrationSolutions_ZeroResolverMutationFindings(t *testing.T) {
	t.Parallel()

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	roots := []string{
		filepath.Join("..", "..", "examples"),
		filepath.Join("..", "..", "tests", "integration", "solutions"),
	}

	checked := 0
	for _, root := range roots {
		err = filepath.WalkDir(root, func(fpath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			ext := filepath.Ext(fpath)
			if ext != ".yaml" && ext != ".yml" {
				return nil
			}
			rel, relErr := filepath.Rel(root, fpath)
			require.NoError(t, relErr)
			relSlash := filepath.ToSlash(rel)
			if strings.Contains(relSlash, "bad-solution") || strings.Contains(relSlash, "lint-stress-test") {
				return nil
			}
			raw, readErr := os.ReadFile(fpath) //nolint:gosec // walking repository fixtures
			require.NoError(t, readErr)
			sol, loadErr := LoadComposedFromBytes(raw, fpath)
			if loadErr != nil || (!sol.Spec.HasResolvers() && !sol.Spec.HasWorkflow()) {
				return nil //nolint:nilerr // non-solution YAML files fail composition and are skipped
			}
			checked++
			res := Solution(sol, fpath, reg)
			for _, f := range res.Findings {
				assert.NotEqualf(t, ruleWriteOperationInResolver, f.RuleName,
					"%s emitted %s at %s: %s", fpath, ruleWriteOperationInResolver, f.Location, f.Message)
				assert.NotEqualf(t, ruleHTTPMutatingInResolver, f.RuleName,
					"%s emitted %s at %s: %s", fpath, ruleHTTPMutatingInResolver, f.Location, f.Message)
				assert.NotEqualf(t, "unused-suppression", f.RuleName,
					"%s emitted unused-suppression at line %d: %s", fpath, f.Line, f.Message)
			}
			return nil
		})
		require.NoError(t, err)
	}
	assert.GreaterOrEqual(t, checked, 50)
}
