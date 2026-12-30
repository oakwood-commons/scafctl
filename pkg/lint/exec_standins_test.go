// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func execStandinsTestRegistry(t *testing.T) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))
	require.NoError(t, reg.Register(newFakeProvider("exec", nil)))
	require.NoError(t, reg.Register(newFakeProvider("shell-runner", nil)))
	return reg
}

func TestLintPreferProviderOverExec(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		yaml               string
		wantLocations      []string
		wantMessageSubstr  string
		wantSuggestSubstrs []string
	}{
		{
			name: "curl in resolver suggests http provider",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-curl-resolver
spec:
  resolvers:
    apiVersion:
      description: Fetch version via curl
      resolve:
        with:
          - provider: exec
            inputs:
              command: curl -fsSL https://api.example.com/version | jq -r .version
`,
			wantLocations:      []string{"resolvers.apiVersion.resolve.with[0].inputs.command"},
			wantMessageSubstr:  "'curl'",
			wantSuggestSubstrs: []string{"provider: http"},
		},
		{
			name: "wget in action suggests http provider",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-wget-action
spec:
  workflow:
    actions:
      fetchConfig:
        description: Download configuration via wget
        provider: exec
        inputs:
          command: /usr/bin/wget -qO- https://config.example.com/app.json
`,
			wantLocations:      []string{"workflow.actions.fetchConfig.inputs.command"},
			wantMessageSubstr:  "'wget'",
			wantSuggestSubstrs: []string{"provider: http"},
		},
		{
			name: "git rev-parse with structured args suggests git provider",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-git-rev-parse
spec:
  resolvers:
    branch:
      description: Current git branch
      resolve:
        with:
          - provider: exec
            inputs:
              command: git
              args:
                - rev-parse
                - --abbrev-ref
                - HEAD
`,
			wantLocations:      []string{"resolvers.branch.resolve.with[0].inputs.command"},
			wantMessageSubstr:  "'git rev-parse'",
			wantSuggestSubstrs: []string{"provider: git", "operation: branch", "operation: log"},
		},
		{
			name: "git status with -C flag suggests git provider",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-git-status
spec:
  resolvers:
    dirty:
      description: Git working tree status
      resolve:
        with:
          - provider: exec
            inputs:
              command: git -C ./subdir status --porcelain
`,
			wantLocations:      []string{"resolvers.dirty.resolve.with[0].inputs.command"},
			wantMessageSubstr:  "'git status'",
			wantSuggestSubstrs: []string{"provider: git", "operation: status"},
		},
		{
			name: "git branch tag and clone suggest git provider",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-git-ops
spec:
  resolvers:
    latestTag:
      description: Latest tag via pipeline
      resolve:
        with:
          - provider: exec
            inputs:
              command: git tag -l 'v*' | sort -V | tail -n 1
    currentBranch:
      description: Branch list
      resolve:
        with:
          - provider: exec
            inputs:
              command: git branch --show-current
  workflow:
    actions:
      cloneRepo:
        description: Clone repository
        provider: exec
        inputs:
          command: git clone https://github.com/oakwood-commons/scafctl.git ./repo
`,
			wantLocations: []string{
				"resolvers.currentBranch.resolve.with[0].inputs.command",
				"resolvers.latestTag.resolve.with[0].inputs.command",
				"workflow.actions.cloneRepo.inputs.command",
			},
			wantSuggestSubstrs: []string{"provider: git"},
		},
		{
			name: "git diff merge-base fetch and ls-files are not flagged",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-git-allowed
spec:
  resolvers:
    changed:
      description: Changed files relative to merge base
      resolve:
        with:
          - provider: exec
            inputs:
              command: git diff --no-relative --name-only origin/main
    mergeBase:
      description: Merge base SHA
      resolve:
        with:
          - provider: exec
            inputs:
              command: git merge-base origin/main HEAD
  workflow:
    actions:
      unshallow:
        description: Unshallow clone
        provider: exec
        inputs:
          command: git
          args:
            - fetch
            - --unshallow
`,
			wantLocations: nil,
		},
		{
			name: "gh CLI invocation suggests github provider",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-gh-cli
spec:
  workflow:
    actions:
      createRelease:
        description: Create GitHub release
        provider: exec
        inputs:
          command: gh
          args:
            - release
            - create
            - v1.0.0
`,
			wantLocations:      []string{"workflow.actions.createRelease.inputs.command"},
			wantMessageSubstr:  "'gh'",
			wantSuggestSubstrs: []string{"provider: github"},
		},
		{
			name: "standalone rm -rf and mkdir -p suggest directory and file providers",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-fs-standins
spec:
  workflow:
    actions:
      prepareOut:
        description: Create output directory
        provider: exec
        inputs:
          command: mkdir -p ./dist/out
      removeSingleFile:
        description: Delete temporary file
        provider: exec
        inputs:
          command: rm -f ./coverage.out
    finally:
      cleanTemp:
        description: Remove build directory
        provider: exec
        inputs:
          command: rm -rf ./dist
`,
			wantLocations: []string{
				"workflow.actions.prepareOut.inputs.command",
				"workflow.actions.removeSingleFile.inputs.command",
				"workflow.finally.cleanTemp.inputs.command",
			},
		},
		{
			name: "cosign crane and skopeo suggest cosign and oci providers",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-signing-and-oci
spec:
  resolvers:
    imageDigest:
      description: Resolve OCI digest via crane
      resolve:
        with:
          - provider: exec
            inputs:
              command: crane digest ghcr.io/example/app:latest
    imageManifest:
      description: Inspect image via skopeo
      resolve:
        with:
          - provider: exec
            inputs:
              command: skopeo inspect docker://ghcr.io/example/app:latest
  workflow:
    actions:
      signImage:
        description: Sign artifact via cosign
        provider: exec
        inputs:
          command: cosign sign --yes ghcr.io/example/app@sha256:deadbeef
      signDetachedBlob:
        description: Sign local blob via cosign
        provider: exec
        inputs:
          command: cosign --key cosign.key sign-blob ./artifact.tar.gz
      verifyDetachedBlob:
        description: Verify local blob via cosign
        provider: exec
        inputs:
          command: cosign verify-blob --key cosign.pub --signature artifact.sig ./artifact.tar.gz
      verifyImageUnsupported:
        description: OCI image verification has no cosign provider operation yet
        provider: exec
        inputs:
          command: cosign verify ghcr.io/example/app@sha256:deadbeef
      generateKeyPairUnsupported:
        description: Key generation has no cosign provider operation
        provider: exec
        inputs:
          command: cosign generate-key-pair
`,
			wantLocations: []string{
				"resolvers.imageDigest.resolve.with[0].inputs.command",
				"resolvers.imageManifest.resolve.with[0].inputs.command",
				"workflow.actions.signDetachedBlob.inputs.command",
				"workflow.actions.signImage.inputs.command",
				"workflow.actions.verifyDetachedBlob.inputs.command",
			},
		},
		{
			name: "standalone uname and go env GOHOSTOS suggest metadata and when",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-os-detect-standalone
spec:
  resolvers:
    kernelName:
      description: Detect kernel via uname
      resolve:
        with:
          - provider: exec
            inputs:
              command: uname -s
    hostOS:
      description: Detect Go host OS
      resolve:
        with:
          - provider: exec
            inputs:
              command: go env GOHOSTOS
    hostArch:
      description: Detect Go host arch after set -e prelude
      resolve:
        with:
          - provider: exec
            inputs:
              command: |
                set -e
                go
              args:
                - env
                - GOHOSTARCH
    wslKernelRelease:
      description: Kernel release check for WSL is not exposed by metadata provider
      resolve:
        with:
          - provider: exec
            inputs:
              command: uname -r
`,
			wantLocations: []string{
				"resolvers.hostArch.resolve.with[0].inputs.command",
				"resolvers.hostOS.resolve.with[0].inputs.command",
				"resolvers.kernelName.resolve.with[0].inputs.command",
			},
			wantSuggestSubstrs: []string{"provider: metadata", "when"},
		},
		{
			name: "multi-line OS-branching scripts with uname or GOHOSTOS are flagged once per step",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-os-branching-scripts
spec:
  workflow:
    actions:
      branchByUname:
        description: Branch on uname inside shell case
        provider: exec
        inputs:
          command: |
            set -e
            case "$(uname -s)" in
              Darwin*) EXT="" ;;
              MINGW*|MSYS*) EXT=".exe" ;;
              *) EXT="" ;;
            esac
            go build -o "dist/app${EXT}" ./cmd/app
      branchByGoHostOS:
        description: Branch on go env GOHOSTOS inside shell if
        provider: exec
        inputs:
          command: |
            if [ "$(go env GOHOSTOS)" = "windows" ]; then
              go build -o dist/app.exe ./cmd/app
            else
              go build -o dist/app ./cmd/app
            fi
`,
			wantLocations: []string{
				"workflow.actions.branchByGoHostOS.inputs.command",
				"workflow.actions.branchByUname.inputs.command",
			},
			wantSuggestSubstrs: []string{"provider: metadata", "when"},
		},
		{
			name: "spec.calls and transform.with exec stand-ins are flagged",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-calls-and-transform
spec:
  calls:
    fetchEndpoint:
      provider: exec
      args:
        url:
          type: string
          required: true
      inputs:
        command: curl
        args:
          - -fsSL
          - expr: _.args.url
  resolvers:
    transformed:
      description: Transform step invoking gh
      resolve:
        with:
          - provider: static
            inputs:
              value: main
      transform:
        with:
          - provider: exec
            inputs:
              command: gh pr list --state open
`,
			wantLocations: []string{
				"calls.fetchEndpoint.inputs.command",
				"resolvers.transformed.transform.with[0].inputs.command",
			},
		},
		{
			name: "env and command wrappers around stand-ins are unwrapped while command -v is ignored",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-wrappers
spec:
  resolvers:
    envWrapped:
      description: env wrapper around curl
      resolve:
        with:
          - provider: exec
            inputs:
              command: env -i HTTPS_PROXY="" curl -fsSL https://example.com
    cmdWrapped:
      description: command wrapper around cosign sign in resolver phase
      resolve:
        with:
          - provider: exec
            inputs:
              command: command -p cosign sign --yes ghcr.io/example/app@sha256:deadbeef
    setPreludeGitArgs:
      description: set -e prelude with structured git status args
      resolve:
        with:
          - provider: exec
            inputs:
              command: |
                set -e
                git
              args:
                - status
                - --porcelain
    probeOnly:
      description: command -v probes binary existence without running it
      resolve:
        with:
          - provider: exec
            inputs:
              command: command -v curl
    nonPosixShell:
      description: cmd shell invoking crane.exe
      resolve:
        with:
          - provider: exec
            inputs:
              shell: cmd
              command: C:\tools\crane.exe digest ghcr.io/example/app:latest
`,
			wantLocations: []string{
				"resolvers.cmdWrapped.resolve.with[0].inputs.command",
				"resolvers.envWrapped.resolve.with[0].inputs.command",
				"resolvers.nonPosixShell.resolve.with[0].inputs.command",
				"resolvers.setPreludeGitArgs.resolve.with[0].inputs.command",
			},
		},
		{
			name: "legitimate external CLI toolchains and multi-command build scripts produce zero warnings",
			yaml: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-external-toolchains
spec:
  resolvers:
    cCompiler:
      description: Query C compiler from go env
      resolve:
        with:
          - provider: exec
            inputs:
              command: go env CC
  workflow:
    actions:
      goTestWithTrapCleanup:
        description: Multi-command test script cleaning temp dir via trap
        provider: exec
        inputs:
          command: |
            set -e
            TMP_XDG="$(mktemp -d)"
            trap 'rm -rf "$TMP_XDG"' EXIT
            XDG_DATA_HOME="$TMP_XDG" go test -race ./...
      golangciLint:
        description: Run golangci-lint
        provider: exec
        inputs:
          command: golangci-lint
          args: [run, ./...]
      govulncheck:
        description: Run govulncheck
        provider: exec
        inputs:
          command: govulncheck ./...
      npmInstall:
        description: Install npm dependencies
        provider: exec
        inputs:
          command: npm ci
      goreleaserBuild:
        description: Run goreleaser snapshot
        provider: exec
        inputs:
          command: goreleaser release --snapshot --clean
      terraformPlan:
        description: Run terraform plan
        provider: exec
        inputs:
          command: terraform plan -out=tfplan
      archivePipe:
        description: Stream tarball directly into tar extractor
        provider: exec
        inputs:
          command: curl -sL https://example.com/archive.tar.gz | tar -xz -C ./bin
      customRunner:
        description: Non-exec custom plugin is never flagged
        provider: shell-runner
        inputs:
          command: curl https://example.com
`,
			wantLocations: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reg := execStandinsTestRegistry(t)

			sol, err := LoadComposedFromBytes([]byte(tt.yaml), "solution.yaml")
			require.NoError(t, err)

			res := Solution(sol, "solution.yaml", reg)
			findings := filterFindingsByRule(res, rulePreferProviderOverExec)

			var gotLocations []string
			for _, f := range findings {
				assert.Equal(t, SeverityWarning, f.Severity)
				assert.Equal(t, "provider", f.Category)
				assert.NotContains(t, f.Message, "scafctl", "message must not hardcode binary name")
				assert.NotContains(t, f.Suggestion, "scafctl", "suggestion must not hardcode binary name")
				assert.Positive(t, f.Line, "finding should be enriched with source line")
				if tt.wantMessageSubstr != "" {
					assert.Contains(t, f.Message, tt.wantMessageSubstr)
				}
				for _, sub := range tt.wantSuggestSubstrs {
					assert.Contains(t, f.Suggestion, sub)
				}
				gotLocations = append(gotLocations, f.Location)
			}
			assert.Equal(t, tt.wantLocations, gotLocations)
		})
	}
}

func TestLintPreferProviderOverExec_SuppressionAndCompose(t *testing.T) {
	t.Parallel()
	reg := execStandinsTestRegistry(t)

	t.Run("scafctl-lint-ignore suppresses at resolver, step, action, call, and command levels", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-standins-suppressed
spec:
  calls:
    # scafctl-lint-ignore: prefer-provider-over-exec
    suppressedCall:
      provider: exec
      inputs:
        command: curl -s https://example.com
  resolvers:
    # scafctl-lint-ignore: prefer-provider-over-exec
    suppressedResolver:
      description: Suppressed on resolver block
      resolve:
        with:
          - provider: exec
            inputs:
              command: git rev-parse HEAD
    suppressedStep:
      description: Suppressed on provider step
      resolve:
        with:
          # scafctl-lint-ignore: prefer-provider-over-exec
          - provider: exec
            inputs:
              command: uname -s
  workflow:
    actions:
      # scafctl-lint-ignore: prefer-provider-over-exec
      suppressedAction:
        description: Suppressed on action block
        provider: exec
        inputs:
          command: rm -rf ./dist
      suppressedCommandInline:
        description: Suppressed inline on command
        provider: exec
        inputs:
          command: gh pr list # scafctl-lint-ignore: prefer-provider-over-exec
`
		sol, err := LoadComposedFromBytes([]byte(raw), "solution.yaml")
		require.NoError(t, err)

		res := Solution(sol, "solution.yaml", reg)
		assert.Empty(t, filterFindingsByRule(res, rulePreferProviderOverExec))
		assert.Empty(t, filterFindingsByRule(res, "unused-suppression"))
	})

	t.Run("composed partial attributes source file and honors partial suppression", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		primaryPath := filepath.Join(tmpDir, "solution.yaml")
		partialPath := filepath.Join(tmpDir, "workflow.yaml")

		primaryYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: composed-exec-standins
compose:
  - workflow.yaml
spec: {}
`
		partialYAML := `spec:
  workflow:
    actions:
      unsuppressed:
        description: Flagged in composed partial
        provider: exec
        inputs:
          command: mkdir -p ./out
      # scafctl-lint-ignore: prefer-provider-over-exec
      suppressed:
        description: Suppressed in composed partial
        provider: exec
        inputs:
          command: rm -rf ./out
`
		require.NoError(t, os.WriteFile(primaryPath, []byte(primaryYAML), 0o600))
		require.NoError(t, os.WriteFile(partialPath, []byte(partialYAML), 0o600))

		sol, err := LoadComposedFromBytes([]byte(primaryYAML), primaryPath)
		require.NoError(t, err)

		res := Solution(sol, primaryPath, reg)
		findings := filterFindingsByRule(res, rulePreferProviderOverExec)
		require.Len(t, findings, 1)
		assert.Equal(t, "workflow.actions.unsuppressed.inputs.command", findings[0].Location)
		assert.Equal(t, 8, findings[0].Line)
		assert.True(t, sameSourceFile(partialPath, findings[0].SourceFile), "expected SourceFile %q to match %q", findings[0].SourceFile, partialPath)
		assert.Empty(t, filterFindingsByRule(res, "unused-suppression"))
	})
}

func TestLintPreferProviderOverExec_NilSafety(t *testing.T) {
	t.Parallel()

	result := &Result{}
	lintPreferProviderOverExec(nil, result)
	assert.Empty(t, result.Findings)

	lintPreferProviderOverExec(&solution.Solution{}, nil)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Calls: map[string]*spec.Call{
				"nilCall": nil,
			},
			Resolvers: map[string]*resolver.Resolver{
				"nilRes":     nil,
				"nilResolve": {},
				"nonStrCmd": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{Provider: "exec", Inputs: map[string]*spec.ValueRef{"command": {Literal: 42}}},
							{Provider: "exec", Inputs: map[string]*spec.ValueRef{"command": {Literal: "   "}}},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"nilAct": nil,
					"strArgs": {
						Provider: "exec",
						Inputs: map[string]*spec.ValueRef{
							"command": {Literal: "git"},
							"args":    {Literal: []string{"status"}},
						},
					},
				},
			},
		},
	}
	lintPreferProviderOverExec(sol, result)
	require.Len(t, result.Findings, 1)
	assert.Equal(t, "workflow.actions.strArgs.inputs.command", result.Findings[0].Location)
}

func TestLintPreferProviderOverExec_RmForceAndPhaseGuidance(t *testing.T) {
	t.Parallel()
	reg := execStandinsTestRegistry(t)

	raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-phase-and-rm-guidance
spec:
  resolvers:
    gitInTransform:
      description: Transform step querying git status
      resolve:
        with:
          - provider: static
            inputs:
              value: main
      transform:
        with:
          - provider: exec
            inputs:
              command: git status --porcelain
    ociInTransform:
      description: Transform step querying OCI digest
      resolve:
        with:
          - provider: static
            inputs:
              value: latest
      transform:
        with:
          - provider: exec
            inputs:
              command: crane digest ghcr.io/example/app:latest
    mkdirInTransform:
      description: Transform step creating directory
      resolve:
        with:
          - provider: static
            inputs:
              value: out
      transform:
        with:
          - provider: exec
            inputs:
              command: mkdir -p ./out
    ghMutateInResolver:
      description: Resolver step mutating GitHub state
      resolve:
        with:
          - provider: exec
            inputs:
              command: gh api -X POST repos/example/app/issues -f title=bug
    ociPushInResolver:
      description: Resolver step pushing OCI image
      resolve:
        with:
          - provider: exec
            inputs:
              command: crane copy ghcr.io/example/src:v1 ghcr.io/example/dst:v1
  workflow:
    actions:
      rmNonRecursive:
        description: Non-recursive rm omits force true
        provider: exec
        inputs:
          command: rm -f ./cache
      rmRecursive:
        description: Recursive rm includes force true
        provider: exec
        inputs:
          command: rm -rf ./cache
`
	sol, err := LoadComposedFromBytes([]byte(raw), "solution.yaml")
	require.NoError(t, err)

	res := Solution(sol, "solution.yaml", reg)
	byLoc := make(map[string]*Finding)
	for _, f := range filterFindingsByRule(res, rulePreferProviderOverExec) {
		assert.Positive(t, f.Line)
		byLoc[f.Location] = f
	}

	require.Len(t, byLoc, 7)

	assert.NotContains(t, byLoc["workflow.actions.rmNonRecursive.inputs.command"].Suggestion, "force: true",
		"non-recursive rm must not suggest force: true on directory rmdir")
	assert.Contains(t, byLoc["workflow.actions.rmNonRecursive.inputs.command"].Suggestion, "operation: rmdir")
	assert.Contains(t, byLoc["workflow.actions.rmRecursive.inputs.command"].Suggestion, "force: true",
		"recursive rm should suggest force: true on directory rmdir")

	gitTf := byLoc["resolvers.gitInTransform.transform.with[0].inputs.command"].Suggestion
	assert.Contains(t, gitTf, "resolve.with")
	assert.Contains(t, gitTf, "not 'transform'")
	assert.NotContains(t, gitTf, "Replace 'provider: exec' with 'provider: git'")

	ociTf := byLoc["resolvers.ociInTransform.transform.with[0].inputs.command"].Suggestion
	assert.Contains(t, ociTf, "resolve.with")
	assert.Contains(t, ociTf, "not 'transform'")
	assert.NotContains(t, ociTf, "Replace 'provider: exec' with 'provider: oci'")

	assert.Contains(t, byLoc["resolvers.mkdirInTransform.transform.with[0].inputs.command"].Suggestion, "workflow.actions")
	assert.Contains(t, byLoc["resolvers.ghMutateInResolver.resolve.with[0].inputs.command"].Suggestion, "workflow.actions")
	assert.Contains(t, byLoc["resolvers.ociPushInResolver.resolve.with[0].inputs.command"].Suggestion, "workflow.actions")
}

func TestLintPreferProviderOverExec_SubcommandAllowlists(t *testing.T) {
	t.Parallel()
	reg := execStandinsTestRegistry(t)

	raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-subcommand-allowlists
spec:
  resolvers:
    ghRestAPI:
      description: Supported gh REST API call
      resolve:
        with:
          - provider: exec
            inputs:
              command: gh -R example/app api repos/example/app/releases
    skopeoTags:
      description: Supported skopeo list-tags
      resolve:
        with:
          - provider: exec
            inputs:
              command: skopeo --override-os linux list-tags docker://ghcr.io/example/app
    skopeoInspectOCILayout:
      description: Local oci layout inspection not supported by oci provider
      resolve:
        with:
          - provider: exec
            inputs:
              command: skopeo inspect oci:./layout:latest
    skopeoInspectOCIArchive:
      description: Local oci-archive inspection not supported by oci provider
      resolve:
        with:
          - provider: exec
            inputs:
              command: skopeo inspect oci-archive:./bundle.tar
    skopeoInspectDir:
      description: Local dir layout inspection not supported by oci provider
      resolve:
        with:
          - provider: exec
            inputs:
              command: skopeo inspect dir:./unpacked
    craneValidateTarball:
      description: Local tarball validation not supported by remote oci validate
      resolve:
        with:
          - provider: exec
            inputs:
              command: crane validate --tarball ./image.tar
    ghExtension:
      description: Unsupported gh extension execution
      resolve:
        with:
          - provider: exec
            inputs:
              command: gh extension exec custom-tool
    ghGraphQL:
      description: Arbitrary GraphQL query not supported by github api_call
      resolve:
        with:
          - provider: exec
            inputs:
              command: gh api graphql -f query='{viewer{login}}'
  workflow:
    actions:
      ghAuthLogin:
        description: Interactive CLI auth login not supported by github provider
        provider: exec
        inputs:
          command: gh auth login --hostname github.com
      ghPrCheckout:
        description: Local git checkout via gh not supported by github provider
        provider: exec
        inputs:
          command: gh pr checkout 42
      skopeoLogin:
        description: Local registry credential persistence not supported by oci provider
        provider: exec
        inputs:
          command: skopeo login registry.example.com
      skopeoDockerDaemon:
        description: Local docker-daemon transport not supported by daemonless oci provider
        provider: exec
        inputs:
          command: skopeo copy docker://ghcr.io/example/app:v1 docker-daemon:example/app:v1
      skopeoCopyOCILayout:
        description: Copying to local oci layout not supported by oci provider
        provider: exec
        inputs:
          command: skopeo copy docker://registry.example.com/app:v1 oci:./layout:v1
      skopeoCopyOCIArchive:
        description: Copying from local oci-archive not supported by oci provider
        provider: exec
        inputs:
          command: skopeo copy oci-archive:./bundle.tar docker://registry.example.com/app:v1
      skopeoCopyDir:
        description: Copying to local dir layout not supported by oci provider
        provider: exec
        inputs:
          command: skopeo copy docker://registry.example.com/app:v1 dir:./unpacked
      skopeoCopyRemoteToRemote:
        description: Supported remote-to-remote skopeo copy
        provider: exec
        inputs:
          command: skopeo copy --all --src-creds user:token docker://ghcr.io/example/src:v1 docker://ghcr.io/example/dst:v1
      cranePullOCILayout:
        description: Pulling into local oci layout format not supported by oci provider
        provider: exec
        inputs:
          command: crane pull --format=oci ghcr.io/example/app:v1 ./layout
      cranePushIndexBare:
        description: Uploading OCI layout index with bare flag not supported by oci push
        provider: exec
        inputs:
          command: crane push --index ./layout registry.example.com/app:v1
      cranePushIndexTrue:
        description: Uploading OCI layout index with assignment flag not supported by oci push
        provider: exec
        inputs:
          command: crane push --index=true ./layout registry.example.com/app:v1
      cranePushIndexFalse:
        description: Tarball push with explicit index false remains supported by oci push
        provider: exec
        inputs:
          command: crane push --index=false ./image.tar registry.example.com/app:v1
      craneAuthLogin:
        description: Local crane credential login not supported by oci provider
        provider: exec
        inputs:
          command: crane auth login registry.example.com
`
	sol, err := LoadComposedFromBytes([]byte(raw), "solution.yaml")
	require.NoError(t, err)

	res := Solution(sol, "solution.yaml", reg)
	findings := filterFindingsByRule(res, rulePreferProviderOverExec)
	gotLocations := make([]string, 0, len(findings))
	for _, f := range findings {
		gotLocations = append(gotLocations, f.Location)
	}
	assert.Equal(t, []string{
		"resolvers.ghRestAPI.resolve.with[0].inputs.command",
		"resolvers.skopeoTags.resolve.with[0].inputs.command",
		"workflow.actions.cranePushIndexFalse.inputs.command",
		"workflow.actions.skopeoCopyRemoteToRemote.inputs.command",
	}, gotLocations)
}

func TestLintPreferProviderOverExec_PluginDefaultsMergeScope(t *testing.T) {
	t.Parallel()
	reg := execStandinsTestRegistry(t)

	t.Run("default args suppress false positive while inline override and call or finally scopes stay exact", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-defaults-args
bundle:
  plugins:
    - name: exec
      kind: provider
      version: latest
      defaults:
        args:
          - -r
spec:
  calls:
    unameCall:
      provider: exec
      inputs:
        command: uname
  resolvers:
    excludedViaDefaultArgs:
      description: Effective command is uname -r via bundle.plugins defaults
      resolve:
        with:
          - provider: exec
            inputs:
              command: uname
    inlineOverridesDefaultArgs:
      description: Inline args -s takes precedence over default args -r
      resolve:
        with:
          - provider: exec
            inputs:
              command: uname
              args:
                - -s
  workflow:
    actions:
      excludedActionViaDefaultArgs:
        description: Action inherits default args -r
        provider: exec
        inputs:
          command: uname
    finally:
      finallyDoesNotInheritDefaults:
        description: Runtime MergePluginDefaults does not merge into workflow.finally
        provider: exec
        inputs:
          command: uname
`
		sol, err := LoadComposedFromBytes([]byte(raw), "solution.yaml")
		require.NoError(t, err)

		res := Solution(sol, "solution.yaml", reg)
		findings := filterFindingsByRule(res, rulePreferProviderOverExec)
		gotLocations := make([]string, 0, len(findings))
		for _, f := range findings {
			assert.Positive(t, f.Line)
			gotLocations = append(gotLocations, f.Location)
		}
		assert.Equal(t, []string{
			"calls.unameCall.inputs.command",
			"resolvers.inlineOverridesDefaultArgs.resolve.with[0].inputs.command",
			"workflow.finally.finallyDoesNotInheritDefaults.inputs.command",
		}, gotLocations)
	})

	t.Run("command supplied entirely by bundle.plugins defaults is matched within runtime merge scope", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-defaults-command
bundle:
  plugins:
    - name: exec
      kind: provider
      version: latest
      defaults:
        command: curl -fsSL https://api.example.com/status
spec:
  resolvers:
    inheritedInResolverWithInputsMap:
      description: Non-nil inputs map inherits default command
      resolve:
        with:
          - provider: exec
            inputs: {}
    nilInputsInResolverSkippedByRuntime:
      description: Nil inputs map in resolver is not merged by bundler.MergePluginDefaults
      resolve:
        with:
          - provider: exec
  workflow:
    actions:
      inheritedInActionWithNilInputs:
        description: Action initializes nil inputs map and inherits default command
        provider: exec
    finally:
      finallyNilInputsSkippedByRuntime:
        description: Finally does not inherit plugin defaults
        provider: exec
`
		sol, err := LoadComposedFromBytes([]byte(raw), "solution.yaml")
		require.NoError(t, err)

		res := Solution(sol, "solution.yaml", reg)
		findings := filterFindingsByRule(res, rulePreferProviderOverExec)
		gotLocations := make([]string, 0, len(findings))
		for _, f := range findings {
			assert.Positive(t, f.Line, "default-command finding at %s should resolve source line", f.Location)
			gotLocations = append(gotLocations, f.Location)
		}
		assert.Equal(t, []string{
			"resolvers.inheritedInResolverWithInputsMap.resolve.with[0]",
			"workflow.actions.inheritedInActionWithNilInputs",
		}, gotLocations)
	})
}

func TestRepoSolutions_ZeroPreferProviderOverExecWarnings(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()

	actionsPath := filepath.Join("..", "..", "actions.yaml")
	rawActions, err := os.ReadFile(actionsPath) //nolint:gosec // reading repository root actions.yaml in unit test
	require.NoError(t, err)
	actionsSol, err := LoadComposedFromBytes(rawActions, actionsPath)
	require.NoError(t, err)
	actionsRes := Solution(actionsSol, actionsPath, reg)
	assert.Empty(t, filterFindingsByRule(actionsRes, rulePreferProviderOverExec), "root actions.yaml must emit zero prefer-provider-over-exec warnings")

	examplesRoot := filepath.Join("..", "..", "examples")
	checked := 0
	err = filepath.WalkDir(examplesRoot, func(fpath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		ext := filepath.Ext(fpath)
		if ext != ".yaml" && ext != ".yml" {
			return nil
		}
		rel, relErr := filepath.Rel(examplesRoot, fpath)
		require.NoError(t, relErr)
		relSlash := filepath.ToSlash(rel)
		assert.NotContains(t, relSlash, "bad-solution", "test fixtures should live under tests/testdata/, not examples/")
		assert.NotContains(t, relSlash, "lint-stress-test", "test fixtures should live under tests/testdata/, not examples/")
		raw, readErr := os.ReadFile(fpath) //nolint:gosec // walking repository examples directory
		require.NoError(t, readErr)
		if lintExampleForExecStandins(t, reg, raw, fpath, relSlash) {
			checked++
		}
		return nil
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, checked, 30, "expected to lint at least 30 example YAML files")
}

func lintExampleForExecStandins(t *testing.T, reg *provider.Registry, raw []byte, fpath, relSlash string) bool {
	t.Helper()
	sol, loadErr := LoadComposedFromBytes(raw, fpath)
	if loadErr != nil || (!sol.Spec.HasResolvers() && !sol.Spec.HasWorkflow()) {
		return false
	}
	res := Solution(sol, fpath, reg)
	for _, f := range res.Findings {
		assert.NotEqualf(t, rulePreferProviderOverExec, f.RuleName,
			"example %s emitted %s at %s: %s", relSlash, rulePreferProviderOverExec, f.Location, f.Message)
	}
	return true
}

func BenchmarkLintPreferProviderOverExec(b *testing.B) {
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"branch": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "exec",
								Inputs: map[string]*spec.ValueRef{
									"command": {Literal: "git rev-parse --abbrev-ref HEAD"},
								},
							},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"test": {
						Provider: "exec",
						Inputs: map[string]*spec.ValueRef{
							"command": {Literal: "go test -race ./..."},
						},
					},
				},
			},
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res := &Result{Findings: make([]*Finding, 0, 1)}
		lintPreferProviderOverExec(sol, res)
	}
}
