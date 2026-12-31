// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package gitprovider implements the built-in git provider for Git version
// control operations using the local git executable.
package gitprovider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/config"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
)

const (
	// ProviderName is the name of this provider.
	ProviderName = "git"
	// Version is the semantic version of this provider.
	Version = "1.0.0"
)

// Field name constants for input/output map keys.
const (
	fieldOperation  = "operation"
	fieldRepository = "repository"
	fieldPath       = "path"
	fieldBranch     = "branch"
	fieldMessage    = "message"
	fieldFiles      = "files"
	fieldTag        = "tag"
	fieldRemote     = "remote"
	fieldDepth      = "depth"
	fieldUsername   = "username"
	fieldPassword   = "password"
	fieldForce      = "force"
	fieldBase       = "base"
	fieldHead       = "head"
	fieldThreeDot   = "three_dot"

	apiEmptyHooksEnvVar = "SCAFCTL_GIT_API_EMPTY_HOOKS"
)

var urlUserinfoRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/@\r\n]+@)`)

// Ops abstracts OS, environment, and git subprocess operations for testing.
type Ops interface {
	Environ() []string
	LookupEnv(key string) (string, bool)
	UserHomeDir() (string, error)
	TempDir() string
	RunGit(ctx context.Context, workDir string, args, env []string, stdin io.Reader) (stdout, stderr []byte, err error)
	GitVersion(ctx context.Context) (string, error)
}

// DefaultGitOps implements Ops using the host operating system and git CLI.
type DefaultGitOps struct{}

// Environ returns the host process environment variables.
func (DefaultGitOps) Environ() []string {
	return os.Environ()
}

// LookupEnv looks up an environment variable in the host process environment.
func (DefaultGitOps) LookupEnv(key string) (string, bool) {
	return os.LookupEnv(key)
}

// UserHomeDir returns the current user's home directory.
func (DefaultGitOps) UserHomeDir() (string, error) {
	return os.UserHomeDir()
}

// TempDir returns the default directory for temporary files.
func (DefaultGitOps) TempDir() string {
	return os.TempDir()
}

// RunGit executes git with args in workDir using env and optional stdin.
func (DefaultGitOps) RunGit(ctx context.Context, workDir string, args, env []string, stdin io.Reader) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 //nolint:gosec // git executable with validated arguments
	if stdin != nil {
		cmd.Stdin = stdin
	}
	return runPreparedGit(cmd, workDir, env)
}

// GitVersion returns the output of `git --version` under a minimal environment.
func (d DefaultGitOps) GitVersion(ctx context.Context) (string, error) {
	out, _, err := d.RunGit(ctx, "", []string{"--version"}, minimalSafeEnv(d), nil)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// Option configures a GitProvider instance.
type Option func(*GitProvider)

// WithOps overrides the Ops implementation used by GitProvider (for testing).
func WithOps(ops Ops) Option {
	return func(p *GitProvider) {
		if ops != nil {
			p.gitOps = ops
		}
	}
}

// GitProvider implements provider.Provider for Git version control operations.
type GitProvider struct {
	gitOps     Ops
	descriptor *provider.Descriptor
}

// New creates a new built-in git provider instance.
func New(opts ...Option) *GitProvider {
	p := &GitProvider{
		gitOps: DefaultGitOps{},
	}
	for _, opt := range opts {
		opt(p)
	}
	p.descriptor = buildDescriptor()
	return p
}

func (p *GitProvider) ops() Ops {
	if p != nil && p.gitOps != nil {
		return p.gitOps
	}
	return DefaultGitOps{}
}

// UsesDynamicHostCredentials signals executors to wrap output streams up front
// because credentials passed in inputs or remote URLs are registered in the
// redaction tracker during Execute.
func (p *GitProvider) UsesDynamicHostCredentials() bool {
	return true
}

func buildDescriptor() *provider.Descriptor {
	version := semver.MustParse(Version)
	maxOp := 50
	maxRepo := 1000
	maxPath := 500
	maxBranch := 200
	maxMsg := 1000
	maxItems := 100
	maxTag := 200
	maxRemote := 100
	maxDepth := 10000.0
	maxUser := 200
	maxPass := 500
	maxRef := 250

	diffFilesOutputSchema := func() *jsonschema.Schema {
		return schemahelper.ArrayProp("Per-file change statistics (diff operation)",
			schemahelper.WithItems(schemahelper.ObjectProp("Changed file statistics",
				[]string{"path", "additions", "deletions", "binary"},
				map[string]*jsonschema.Schema{
					"path":      schemahelper.StringProp("File path relative to repository root"),
					"oldPath":   schemahelper.StringProp("Previous file path when the file was renamed or copied"),
					"additions": schemahelper.IntProp("Number of added lines (0 for binary files)"),
					"deletions": schemahelper.IntProp("Number of deleted lines (0 for binary files)"),
					"binary":    schemahelper.BoolProp("Whether the file was treated as binary by git diff"),
				},
			)))
	}

	return &provider.Descriptor{
		Name:        ProviderName,
		DisplayName: "Git Provider",
		APIVersion:  "v1",
		Version:     version,
		Category:    "vcs",
		Description: "Performs Git version control operations on local and remote repositories using the local git executable",
		Capabilities: []provider.Capability{
			provider.CapabilityAction,
			provider.CapabilityFrom,
		},
		WriteOperations: []string{"clone", "pull", "add", "commit", "push", "checkout"},
		SensitiveFields: []string{fieldPassword},
		Schema: schemahelper.ObjectSchema([]string{fieldOperation}, map[string]*jsonschema.Schema{
			fieldOperation: schemahelper.StringProp("Git operation to perform",
				schemahelper.WithExample("clone"),
				schemahelper.WithEnum("clone", "pull", "status", "add", "commit", "push", "checkout", "branch", "log", "tag", "remote", "diff", "merge-check"),
				schemahelper.WithMaxLength(maxOp)),
			fieldRepository: schemahelper.StringProp("Repository URL for clone operation",
				schemahelper.WithExample("https://github.com/user/repo.git"),
				schemahelper.WithMaxLength(maxRepo)),
			fieldPath: schemahelper.StringProp("Local path for repository (defaults to \".\" for remote, diff, and merge-check)",
				schemahelper.WithExample("/tmp/repo"),
				schemahelper.WithMaxLength(maxPath)),
			fieldBranch: schemahelper.StringProp("Branch name",
				schemahelper.WithExample("main"),
				schemahelper.WithMaxLength(maxBranch)),
			fieldMessage: schemahelper.StringProp("Commit message",
				schemahelper.WithExample("Update configuration"),
				schemahelper.WithMaxLength(maxMsg)),
			fieldFiles: schemahelper.ArrayProp("Files to add",
				schemahelper.WithMaxItems(maxItems)),
			fieldTag: schemahelper.StringProp("Tag name",
				schemahelper.WithExample("v1.0.0"),
				schemahelper.WithMaxLength(maxTag)),
			fieldRemote: schemahelper.StringProp("Remote name",
				schemahelper.WithExample("origin"),
				schemahelper.WithDefault("origin"),
				schemahelper.WithMaxLength(maxRemote)),
			fieldDepth: schemahelper.IntProp("Clone depth for shallow clone",
				schemahelper.WithExample("1"),
				schemahelper.WithMaximum(maxDepth)),
			fieldUsername: schemahelper.StringProp("Username for authentication",
				schemahelper.WithExample("user"),
				schemahelper.WithMaxLength(maxUser)),
			fieldPassword: schemahelper.StringProp("Password or token for authentication",
				schemahelper.WithExample("ghp_token"),
				schemahelper.WithWriteOnly(),
				schemahelper.WithMaxLength(maxPass)),
			fieldForce: schemahelper.BoolProp("Force the operation",
				schemahelper.WithExample("false"),
				schemahelper.WithDefault(false)),
			fieldBase: schemahelper.StringProp("Base Git revision or branch ref (optional for diff; required for merge-check)",
				schemahelper.WithExample("main"),
				schemahelper.WithMaxLength(maxRef)),
			fieldHead: schemahelper.StringProp("Head Git revision or branch ref (defaults to HEAD when omitted)",
				schemahelper.WithExample("HEAD"),
				schemahelper.WithMaxLength(maxRef)),
			fieldThreeDot: schemahelper.BoolProp("Compare against merge-base (base...head) instead of direct two-dot diff (base..head) when base is set",
				schemahelper.WithExample(true),
				schemahelper.WithDefault(true)),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"success":       schemahelper.BoolProp("Whether the operation succeeded"),
				"output":        schemahelper.StringProp("Command output"),
				"error":         schemahelper.StringProp("Error message if operation failed"),
				fieldOperation:  schemahelper.StringProp("The operation that was performed"),
				fieldPath:       schemahelper.StringProp("Repository path used"),
				"url":           schemahelper.StringProp("Raw remote URL (remote operation)"),
				"host":          schemahelper.StringProp("Remote host without userinfo or port (remote operation)"),
				"org":           schemahelper.StringProp("Owner, group, or namespace (remote operation)"),
				"repo":          schemahelper.StringProp("Repository name without the .git suffix (remote operation)"),
				"httpUrl":       schemahelper.StringProp("Canonical HTTPS URL (remote operation)"),
				"sshUrl":        schemahelper.StringProp("Canonical SSH URL (remote operation)"),
				"currentBranch": schemahelper.StringProp("Checked-out local branch name, or empty string when HEAD is detached (branch operation)"),
				"detached":      schemahelper.BoolProp("Whether HEAD is detached (branch operation)"),
				"branches": schemahelper.ArrayProp("Local branch names (branch operation)",
					schemahelper.WithItems(schemahelper.StringProp("Local branch name"))),
				fieldFiles:       diffFilesOutputSchema(),
				"changedFiles":   schemahelper.IntProp("Total number of changed files (diff operation)"),
				"totalAdditions": schemahelper.IntProp("Total added lines across non-binary files (diff operation)"),
				"totalDeletions": schemahelper.IntProp("Total deleted lines across non-binary files (diff operation)"),
				"clean":          schemahelper.BoolProp("Whether the 3-way merge succeeded without conflicts (merge-check operation)"),
				"treeOid":        schemahelper.StringProp("Resulting merged tree object ID when clean is true (merge-check operation)"),
				"conflictedFiles": schemahelper.ArrayProp("Sorted list of conflicted file paths when clean is false (merge-check operation)",
					schemahelper.WithItems(schemahelper.StringProp("Conflicted file path"))),
			}),
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"success":       schemahelper.BoolProp("Whether the operation succeeded"),
				"output":        schemahelper.StringProp("Command output"),
				"error":         schemahelper.StringProp("Error message if operation failed"),
				fieldOperation:  schemahelper.StringProp("The operation that was performed"),
				fieldPath:       schemahelper.StringProp("Repository path used"),
				"currentBranch": schemahelper.StringProp("Checked-out local branch name, or empty string when HEAD is detached (branch operation)"),
				"detached":      schemahelper.BoolProp("Whether HEAD is detached (branch operation)"),
				"branches": schemahelper.ArrayProp("Local branch names (branch operation)",
					schemahelper.WithItems(schemahelper.StringProp("Local branch name"))),
				fieldFiles:       diffFilesOutputSchema(),
				"changedFiles":   schemahelper.IntProp("Total number of changed files (diff operation)"),
				"totalAdditions": schemahelper.IntProp("Total added lines across non-binary files (diff operation)"),
				"totalDeletions": schemahelper.IntProp("Total deleted lines across non-binary files (diff operation)"),
				"clean":          schemahelper.BoolProp("Whether the 3-way merge succeeded without conflicts (merge-check operation)"),
				"treeOid":        schemahelper.StringProp("Resulting merged tree object ID when clean is true (merge-check operation)"),
				"conflictedFiles": schemahelper.ArrayProp("Sorted list of conflicted file paths when clean is false (merge-check operation)",
					schemahelper.WithItems(schemahelper.StringProp("Conflicted file path"))),
			}),
		},
		WhatIf: func(ctx context.Context, input any) (string, error) {
			inputs, ok := input.(map[string]any)
			if !ok {
				return "", nil
			}
			return describeWhatIf(ctx, inputs), nil
		},
		Examples: []provider.Example{
			{
				Name:        "Clone repository",
				Description: "Clone a Git repository to a local path",
				YAML:        "name: clone-repo\nprovider: git\ninputs:\n  operation: clone\n  repository: \"https://github.com/user/repo.git\"\n  path: /tmp/repo",
			},
			{
				Name:        "Shallow clone",
				Description: "Clone only the latest commit for faster downloads",
				YAML:        "name: shallow-clone\nprovider: git\ninputs:\n  operation: clone\n  repository: \"https://github.com/user/repo.git\"\n  path: /tmp/repo\n  depth: 1",
			},
			{
				Name:        "Commit changes",
				Description: "Add files and commit changes to the repository",
				YAML:        "name: commit-changes\nprovider: git\ninputs:\n  operation: commit\n  path: /tmp/repo\n  message: \"Update configuration files\"\n  files:\n    - config.yaml\n    - settings.json",
			},
			{
				Name:        "Checkout branch",
				Description: "Switch to a different branch in the repository",
				YAML:        "name: checkout-feature\nprovider: git\ninputs:\n  operation: checkout\n  path: /tmp/repo\n  branch: feature-branch",
			},
			{
				Name:        "Push with authentication",
				Description: "Push changes to a remote repository with token authentication",
				YAML:        "name: push-changes\nprovider: git\ninputs:\n  operation: push\n  path: /tmp/repo\n  remote: origin\n  branch: main\n  username: user\n  password: ghp_secrettoken123",
			},
			{
				Name:        "Read remote metadata",
				Description: "Resolve a repository's remote URL into structured host, org, and repo fields",
				YAML:        "name: read-remote\nprovider: git\ninputs:\n  operation: remote\n  path: .\n  remote: origin",
			},
			{
				Name:        "Inspect branches",
				Description: "Read the checked-out branch, detached HEAD state, and local branch names",
				YAML:        "name: inspect-branches\nprovider: git\ninputs:\n  operation: branch\n  path: .",
			},
			{
				Name:        "Diff changes between refs",
				Description: "Read per-file line additions, deletions, binary status, and totals between two Git refs",
				YAML:        "name: diff-changes\nprovider: git\ninputs:\n  operation: diff\n  path: .\n  base: HEAD~1\n  head: HEAD",
			},
			{
				Name:        "Check 3-way merge conflicts",
				Description: "Verify whether a branch merges cleanly into a base ref without modifying the working tree",
				YAML:        "name: check-merge\nprovider: git\ninputs:\n  operation: merge-check\n  path: .\n  base: origin/main\n  head: HEAD",
			},
		},
		Tags: []string{"git", "vcs", "version-control", "filesystem"},
	}
}

// Descriptor returns the provider descriptor.
func (p *GitProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

// DescribeWhatIf returns a human-readable description of what the operation would do.
func (p *GitProvider) DescribeWhatIf(ctx context.Context, inputs map[string]any) (string, error) {
	return describeWhatIf(ctx, inputs), nil
}

func describeWhatIf(ctx context.Context, inputs map[string]any) string {
	password, _ := inputs[fieldPassword].(string)
	return scrubGitText(ctx, describeWhatIfRaw(ctx, inputs), password)
}

func describeWhatIfRaw(ctx context.Context, inputs map[string]any) string {
	operation, _ := inputs[fieldOperation].(string)
	path, _ := inputs[fieldPath].(string)

	switch operation {
	case "clone":
		repo, _ := inputs[fieldRepository].(string)
		msg := fmt.Sprintf("Would clone %s", redactURL(repo))
		if path != "" {
			msg += fmt.Sprintf(" to %s", path)
		}
		if branch, ok := inputs[fieldBranch].(string); ok && branch != "" {
			msg += fmt.Sprintf(" (branch: %s)", branch)
		}
		return msg
	case "commit":
		message, _ := inputs[fieldMessage].(string)
		return fmt.Sprintf("Would commit in %s with message: %s", path, message)
	case "push":
		branch, _ := inputs[fieldBranch].(string)
		return fmt.Sprintf("Would push %s to branch %q", path, branch)
	case "checkout":
		branch, _ := inputs[fieldBranch].(string)
		return fmt.Sprintf("Would checkout branch %q in %s", branch, path)
	case "branch":
		if branch, ok := inputs[fieldBranch].(string); ok && branch != "" {
			if path != "" {
				return fmt.Sprintf("Would create branch %q in %s", branch, path)
			}
			return fmt.Sprintf("Would create branch %q", branch)
		}
		if path != "" {
			return fmt.Sprintf("Would list branches in %s", path)
		}
		return "Would list branches"
	case "tag":
		tag, _ := inputs[fieldTag].(string)
		return fmt.Sprintf("Would create tag %q in %s", tag, path)
	case "remote":
		remote, _ := inputs[fieldRemote].(string)
		if remote == "" {
			remote = "origin"
		}
		target := path
		if target == "" {
			target = "."
		}
		return fmt.Sprintf("Would read remote %q metadata in %s", remote, target)
	case "diff":
		target := resolveRepoPath(ctx, path)
		base, _ := inputs[fieldBase].(string)
		head, _ := inputs[fieldHead].(string)
		if base != "" {
			if head == "" {
				head = "HEAD"
			}
			sep := "..."
			if threeDot, ok := inputs[fieldThreeDot].(bool); ok && !threeDot {
				sep = ".."
			}
			return fmt.Sprintf("Would diff %s%s%s in %s", base, sep, head, target)
		}
		if head != "" {
			return fmt.Sprintf("Would diff working tree against %s in %s", head, target)
		}
		return fmt.Sprintf("Would diff working tree against HEAD in %s", target)
	case "merge-check":
		target := resolveRepoPath(ctx, path)
		base, _ := inputs[fieldBase].(string)
		head, _ := inputs[fieldHead].(string)
		if head == "" {
			head = "HEAD"
		}
		return fmt.Sprintf("Would check 3-way merge of %s into %s in %s", head, base, target)
	default:
		if path != "" {
			return fmt.Sprintf("Would perform git %s on %s", operation, path)
		}
		return fmt.Sprintf("Would perform git %s", operation)
	}
}

// Execute performs the Git operation.
func (p *GitProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
	}

	password := trackInputCredentials(ctx, inputs)
	lgr := logger.FromContext(ctx)

	operation, ok := inputs[fieldOperation].(string)
	if !ok || operation == "" {
		return nil, fmt.Errorf("%s: operation is required and must be a non-empty string", ProviderName)
	}

	if !isSupportedGitOperation(operation) {
		return nil, fmt.Errorf("%s: unsupported operation: %s", ProviderName, operation)
	}

	if !isReadOnlyGitOperation(operation, inputs) {
		if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK &&
			(mode == provider.CapabilityFrom || mode == provider.CapabilityTransform || mode == provider.CapabilityValidation) {
			return nil, fmt.Errorf("%s: mutating %s operation is not allowed in read-only resolver execution; use workflow.actions", ProviderName, operation)
		}
	}

	lgr.V(1).Info("executing provider", "provider", ProviderName, "operation", operation)

	isAPI := runmode.FromContext(ctx) == runmode.API
	dryRun := provider.DryRunFromContext(ctx)

	var sandboxRoot, resolvedPath, cloneReadRoot, cloneRepoOverride, remoteOverride string
	if isAPI {
		var err error
		sandboxRoot, resolvedPath, cloneReadRoot, cloneRepoOverride, remoteOverride, err = p.enforceAPISandboxInputs(ctx, operation, inputs, dryRun)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ProviderName, scrubGitError(ctx, err, password))
		}
	}

	if dryRun {
		result := executeDryRun(ctx, operation, inputs, resolvedPath, isAPI, password)
		lgr.V(1).Info("provider completed (dry-run)", "provider", ProviderName)
		return result, nil
	}

	var baseEnv []string
	if isAPI {
		var apiCleanup func()
		var envErr error
		baseEnv, apiCleanup, envErr = p.buildAPISanitizedEnv(ctx, sandboxRoot)
		if envErr != nil {
			return nil, fmt.Errorf("%s: %w", ProviderName, scrubGitError(ctx, envErr, password))
		}
		defer apiCleanup()

		if operation != "clone" {
			if dirErr := p.verifyRepoGitDirsContained(ctx, sandboxRoot, resolvedPath, baseEnv, false); dirErr != nil {
				return nil, fmt.Errorf("%s: %w", ProviderName, scrubGitError(ctx, dirErr, password))
			}
		} else if cloneReadRoot != "" {
			if dirErr := p.verifyRepoGitDirsContained(ctx, cloneReadRoot, cloneRepoOverride, baseEnv, false); dirErr != nil {
				return nil, fmt.Errorf("%s: %w", ProviderName, scrubGitError(ctx, dirErr, password))
			}
		}
	} else {
		baseEnv = withoutEnvKeysCaseInsensitive(p.ops().Environ(), apiEmptyHooksEnvVar)
	}

	result, err := p.executeGitOperation(ctx, baseEnv, isAPI, sandboxRoot, resolvedPath, cloneRepoOverride, remoteOverride, operation, inputs)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ProviderName, scrubGitError(ctx, err, password))
	}

	scrubOutputData(ctx, result, password)
	lgr.V(1).Info("provider completed", "provider", ProviderName)
	return result, nil
}

func isSupportedGitOperation(operation string) bool {
	switch operation {
	case "clone", "pull", "status", "add", "commit", "push", "checkout", "branch", "log", "tag", "remote", "diff", "merge-check":
		return true
	default:
		return false
	}
}

func isReadOnlyGitOperation(operation string, inputs map[string]any) bool {
	switch operation {
	case "status", "log", "remote", "diff", "merge-check":
		return true
	case "branch":
		branch, _ := inputs[fieldBranch].(string)
		return branch == ""
	case "tag":
		tag, _ := inputs[fieldTag].(string)
		return tag == ""
	default:
		return false
	}
}

func (p *GitProvider) enforceAPISandboxInputs(
	ctx context.Context,
	operation string,
	inputs map[string]any,
	dryRun bool,
) (sandboxRoot, resolvedPath, cloneReadRoot, cloneRepoOverride, remoteOverride string, err error) {
	rawPath, pathErr := optionalStringInput(inputs, fieldPath, "")
	if pathErr != nil {
		return "", "", "", "", "", pathErr
	}
	switch operation {
	case "remote", "diff", "merge-check":
		if rawPath == "" {
			rawPath = "."
		}
	default:
		if rawPath == "" {
			return "", "", "", "", "", fmt.Errorf("path is required for %s operation", operation)
		}
	}

	readOnly := isReadOnlyGitOperation(operation, inputs)
	sandboxRoot, resolvedPath, err = provider.ResolveAPISandboxDirTarget(ctx, rawPath, "", readOnly, false)
	if err != nil {
		return "", "", "", "", "", err
	}

	if operation == "clone" {
		cloneReadRoot, cloneRepoOverride, err = validateAPICloneRepository(ctx, inputs, dryRun)
		if err != nil {
			return "", "", "", "", "", err
		}
	}

	if (operation == "pull" || operation == "push") && dryRun {
		remoteOverride, err = validateAPIRemoteInput(ctx, inputs, operation == "pull")
		if err != nil {
			return "", "", "", "", "", err
		}
	}

	if operation == "add" {
		if err = validateAPIAddFiles(sandboxRoot, resolvedPath, inputs, dryRun); err != nil {
			return "", "", "", "", "", err
		}
	}

	return sandboxRoot, resolvedPath, cloneReadRoot, cloneRepoOverride, remoteOverride, nil
}

func validateAPICloneRepository(ctx context.Context, inputs map[string]any, dryRun bool) (readRoot, localOverride string, err error) {
	repo, ok := inputs[fieldRepository].(string)
	if !ok || repo == "" {
		if dryRun {
			return "", "", nil
		}
		return "", "", fmt.Errorf("repository URL is required for clone operation")
	}
	return validateAPIGitLocation(ctx, fieldRepository, repo, true)
}

func validateAPIRemoteInput(ctx context.Context, inputs map[string]any, readOnly bool) (string, error) {
	remote, err := optionalStringInput(inputs, fieldRemote, "origin")
	if err != nil {
		return "", err
	}
	if err := validateNoLeadingDash(fieldRemote, remote); err != nil {
		return "", err
	}
	if !isRemoteTransportOrAnchoredPath(remote) {
		return "", nil
	}
	_, override, err := validateAPIGitLocation(ctx, fieldRemote, remote, readOnly)
	return override, err
}

func isRelativeLocalRemotePath(raw string) bool {
	return !strings.Contains(raw, "::") &&
		!schemeRE.MatchString(raw) &&
		!strings.HasPrefix(strings.ToLower(raw), "file:") &&
		!isSCPLike(raw) &&
		!filepath.IsAbs(raw) &&
		!scafpath.HasWindowsDrivePrefix(raw)
}

func validateAPIGitLocation(ctx context.Context, field, target string, readOnly bool) (sandboxRoot, localOverride string, err error) {
	if strings.HasPrefix(target, "-") {
		return "", "", fmt.Errorf("%s %q must not start with '-'", field, redactURL(target))
	}
	if strings.Contains(target, "::") {
		return "", "", fmt.Errorf("%s %q uses unsupported remote helper syntax", field, redactURL(target))
	}

	lower := strings.ToLower(target)
	if strings.HasPrefix(lower, "file:") && !strings.HasPrefix(lower, "file://") {
		return "", "", fmt.Errorf("invalid %s file URL %q", field, redactURL(target))
	}
	if strings.HasPrefix(lower, "file://") {
		u, parseErr := url.Parse(target)
		if parseErr != nil {
			return "", "", fmt.Errorf("invalid %s URL %q: %w", field, redactURL(target), unwrapURLError(parseErr))
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			return "", "", fmt.Errorf("file:// %s URL %q must not target remote host %q", field, redactURL(target), u.Host)
		}
		if u.Path == "" {
			return "", "", fmt.Errorf("file:// %s URL %q must include a local path", field, redactURL(target))
		}
		sRoot, confined, pathErr := provider.ResolveAPISandboxDirTarget(ctx, u.Path, "", readOnly, false)
		if pathErr != nil {
			return "", "", fmt.Errorf("%s %q: %w", field, redactURL(target), pathErr)
		}
		return sRoot, confined, nil
	}

	if scafpath.HasWindowsDrivePrefix(target) {
		sRoot, confined, pathErr := provider.ResolveAPISandboxDirTarget(ctx, target, "", readOnly, false)
		if pathErr != nil {
			return "", "", fmt.Errorf("%s %q: %w", field, redactURL(target), pathErr)
		}
		return sRoot, confined, nil
	}

	if schemeRE.MatchString(target) {
		u, parseErr := url.Parse(target)
		if parseErr != nil {
			return "", "", fmt.Errorf("invalid %s URL %q: %w", field, redactURL(target), unwrapURLError(parseErr))
		}
		switch strings.ToLower(u.Scheme) {
		case "https", "http", "ssh", "git":
			return "", "", nil
		default:
			return "", "", fmt.Errorf("%s scheme %q is not permitted in API server mode", field, u.Scheme)
		}
	}

	if isSCPLike(target) {
		return "", "", nil
	}

	sRoot, confined, pathErr := provider.ResolveAPISandboxDirTarget(ctx, target, "", readOnly, false)
	if pathErr != nil {
		return "", "", fmt.Errorf("%s %q: %w", field, redactURL(target), pathErr)
	}
	return sRoot, confined, nil
}

func validateAPIAddFiles(sandboxRoot, repoDir string, inputs map[string]any, dryRun bool) error {
	filesRaw, exists := inputs[fieldFiles]
	if !exists || filesRaw == nil {
		if dryRun {
			return nil
		}
		return fmt.Errorf("files is required for add operation")
	}

	var fileList []string
	switch v := filesRaw.(type) {
	case []any:
		fileList = make([]string, 0, len(v))
		for _, item := range v {
			fileList = append(fileList, fmt.Sprint(item))
		}
	case []string:
		fileList = v
	default:
		return fmt.Errorf("files must be an array")
	}

	for _, f := range fileList {
		if f == "" {
			return fmt.Errorf("files must not contain empty paths")
		}
		if strings.HasPrefix(f, "-") || strings.HasPrefix(f, ":") {
			return fmt.Errorf("file path %q uses disallowed git flag or pathspec prefix", f)
		}
		var absFile string
		if filepath.IsAbs(f) || scafpath.HasWindowsDrivePrefix(f) || strings.HasPrefix(f, "/") || strings.HasPrefix(f, "\\") {
			absFile = filepath.Clean(f)
		} else {
			absFile = filepath.Clean(filepath.Join(repoDir, f))
		}
		if err := provider.ValidatePathContainmentStrict(sandboxRoot, absFile); err != nil {
			return fmt.Errorf("file %q escapes API server workspace sandbox: %w", f, err)
		}
		if err := provider.ValidatePathContainmentStrict(repoDir, absFile); err != nil {
			return fmt.Errorf("file %q escapes repository directory: %w", f, err)
		}
	}
	return nil
}

func (p *GitProvider) verifyRepoGitDirsContained(ctx context.Context, sandboxRoot, repoDir string, baseEnv []string, rejectHooks bool) error {
	info, statErr := os.Stat(repoDir)
	if statErr != nil || !info.IsDir() {
		return nil //nolint:nilerr // non-existent targets are validated downstream
	}

	dotGit := filepath.Join(repoDir, ".git")
	dotInfo, lstatErr := os.Lstat(dotGit)
	if lstatErr == nil {
		if err := provider.ValidatePathContainmentStrict(sandboxRoot, dotGit); err != nil {
			return fmt.Errorf("git metadata %q escapes API server workspace sandbox: %w", dotGit, err)
		}
		if dotInfo.Mode().IsRegular() {
			if rawGitFile, readErr := os.ReadFile(dotGit); readErr == nil { // #nosec G304 //nolint:gosec // dotGit is validated within sandboxRoot
				firstLine, _, _ := strings.Cut(string(rawGitFile), "\n")
				firstLine = strings.TrimRight(firstLine, "\r")
				if target, ok := strings.CutPrefix(firstLine, "gitdir:"); ok {
					target = strings.TrimSpace(target)
					if target != "" {
						if !filepath.IsAbs(target) {
							target = filepath.Join(repoDir, target)
						}
						if err := provider.ValidatePathContainmentStrict(sandboxRoot, filepath.Clean(target)); err != nil {
							return fmt.Errorf("git metadata %q escapes API server workspace sandbox: %w", target, err)
						}
					}
				}
			}
		}
	}

	out, errBytes, err := p.ops().RunGit(
		ctx,
		repoDir,
		withAPISafeGitArgs(baseEnv, []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--git-path", "objects", "--git-path", "index"}),
		baseEnv,
		nil,
	)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if lstatErr == nil || !strings.Contains(strings.ToLower(string(errBytes)), "not a git repository") {
			return fmt.Errorf("verifying repository metadata: %w", err)
		}
		return nil
	}

	var absGitDir, absCommonDir, absObjectsDir string
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	for i, rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r")
		if line == "" {
			continue
		}
		cleaned := filepath.Clean(line)
		if err := provider.ValidatePathContainmentStrict(sandboxRoot, cleaned); err != nil {
			return fmt.Errorf("git repository metadata %q escapes API server workspace sandbox: %w", line, err)
		}
		switch i {
		case 0:
			absGitDir = cleaned
		case 1:
			absCommonDir = cleaned
		case 2:
			absObjectsDir = cleaned
		}
	}

	var altCandidates []string
	var objDirCandidates []string
	if absObjectsDir != "" {
		objDirCandidates = append(objDirCandidates, absObjectsDir)
		altCandidates = append(altCandidates, filepath.Join(absObjectsDir, "info", "alternates"))
	}
	if absCommonDir != "" {
		objDirCandidates = append(objDirCandidates, filepath.Join(absCommonDir, "objects"))
		altCandidates = append(altCandidates, filepath.Join(absCommonDir, "objects", "info", "alternates"))
	}
	for _, objDir := range uniqueNonEmptyPaths(objDirCandidates...) {
		if err := validateObjectsDirContained(sandboxRoot, objDir); err != nil {
			return err
		}
	}
	for _, altFile := range uniqueNonEmptyPaths(altCandidates...) {
		if err := validateAlternatesFileContained(sandboxRoot, altFile); err != nil {
			return err
		}
	}

	var cfgCandidates []string
	if absGitDir != "" {
		cfgCandidates = append(cfgCandidates, filepath.Join(absGitDir, "config"), filepath.Join(absGitDir, "config.worktree"))
	}
	if absCommonDir != "" {
		cfgCandidates = append(cfgCandidates, filepath.Join(absCommonDir, "config"))
	}
	for _, cfgFile := range uniqueNonEmptyPaths(cfgCandidates...) {
		if err := p.inspectUntrustedRepoConfigFile(ctx, sandboxRoot, cfgFile, baseEnv); err != nil {
			return err
		}
	}

	if rejectHooks {
		var hooksCandidates []string
		if absGitDir != "" {
			hooksCandidates = append(hooksCandidates, filepath.Join(absGitDir, "hooks"))
		}
		if absCommonDir != "" {
			hooksCandidates = append(hooksCandidates, filepath.Join(absCommonDir, "hooks"))
		}
		for _, hooksDir := range uniqueNonEmptyPaths(hooksCandidates...) {
			if err := verifyNoRepoHooks(sandboxRoot, hooksDir); err != nil {
				return err
			}
		}
	}

	return nil
}

func verifyNoRepoHooks(sandboxRoot, hooksDir string) error {
	if err := provider.ValidatePathContainmentStrict(sandboxRoot, hooksDir); err != nil {
		return fmt.Errorf("git hooks directory %q escapes API server workspace sandbox: %w", hooksDir, err)
	}
	if _, lstatErr := os.Lstat(hooksDir); lstatErr != nil { // #nosec G703 //nolint:gosec // hooksDir is validated within sandboxRoot
		if os.IsNotExist(lstatErr) {
			return nil
		}
		return fmt.Errorf("inspecting git hooks directory %q: %w", hooksDir, lstatErr)
	}
	canonicalHooksDir, err := filepath.EvalSymlinks(hooksDir)
	if err != nil {
		return fmt.Errorf("resolving git hooks directory %q: %w", hooksDir, err)
	}
	if err := provider.ValidatePathContainmentStrict(sandboxRoot, canonicalHooksDir); err != nil {
		return fmt.Errorf("git hooks directory %q escapes API server workspace sandbox: %w", hooksDir, err)
	}
	entries, err := os.ReadDir(canonicalHooksDir) // #nosec G304 G703 //nolint:gosec // canonicalHooksDir is validated within sandboxRoot
	if err != nil {
		return fmt.Errorf("reading git hooks directory %q: %w", hooksDir, err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".sample") || entry.IsDir() {
			continue
		}
		return fmt.Errorf("git hook %q in local push target is prohibited in API server mode", filepath.Join(hooksDir, entry.Name()))
	}
	return nil
}

func uniqueNonEmptyPaths(paths ...string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || filepath.Base(p) == p {
			continue
		}
		cleaned := filepath.Clean(p)
		if _, exists := seen[cleaned]; !exists {
			seen[cleaned] = struct{}{}
			out = append(out, cleaned)
		}
	}
	return out
}

const maxGitAlternatesDepth = 16

func validateObjectsDirContained(sandboxRoot, objectsDir string) error {
	for _, dir := range uniqueNonEmptyPaths(
		objectsDir,
		filepath.Join(objectsDir, "pack"),
		filepath.Join(objectsDir, "info"),
	) {
		if err := provider.ValidatePathContainmentStrict(sandboxRoot, dir); err != nil {
			return fmt.Errorf("git object store directory %q escapes API server workspace sandbox: %w", dir, err)
		}
		if _, lstatErr := os.Lstat(dir); lstatErr != nil { // #nosec G703 //nolint:gosec // dir is validated within sandboxRoot
			if os.IsNotExist(lstatErr) {
				continue
			}
			return fmt.Errorf("inspecting git object store directory %q: %w", dir, lstatErr)
		}
		canonicalDir, evalErr := filepath.EvalSymlinks(dir)
		if evalErr != nil {
			return fmt.Errorf("resolving git object store directory %q: %w", dir, evalErr)
		}
		if err := provider.ValidatePathContainmentStrict(sandboxRoot, canonicalDir); err != nil {
			return fmt.Errorf("git object store directory %q escapes API server workspace sandbox: %w", dir, err)
		}
	}
	if _, lstatErr := os.Lstat(objectsDir); lstatErr != nil { // #nosec G703 //nolint:gosec // objectsDir is validated within sandboxRoot
		if os.IsNotExist(lstatErr) {
			return nil
		}
		return fmt.Errorf("inspecting git object store directory %q: %w", objectsDir, lstatErr)
	}
	return filepath.WalkDir(objectsDir, func(entryPath string, d os.DirEntry, walkErr error) error { // #nosec G703 //nolint:gosec // objectsDir is validated within sandboxRoot
		if walkErr != nil {
			return fmt.Errorf("inspecting git object store entry %q: %w", entryPath, walkErr)
		}
		if d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		canonicalEntry, evalErr := filepath.EvalSymlinks(entryPath)
		if evalErr != nil {
			return fmt.Errorf("resolving git object store entry %q: %w", entryPath, evalErr)
		}
		if err := provider.ValidatePathContainmentStrict(sandboxRoot, canonicalEntry); err != nil {
			return fmt.Errorf("git object store entry %q escapes API server workspace sandbox: %w", entryPath, err)
		}
		return nil
	})
}

func validateAlternatesFileContained(sandboxRoot, alternatesPath string) error {
	return validateAlternatesFileRecursive(sandboxRoot, alternatesPath, make(map[string]struct{}), 0)
}

func validateAlternatesFileRecursive(sandboxRoot, alternatesPath string, visited map[string]struct{}, depth int) error {
	if depth > maxGitAlternatesDepth {
		return fmt.Errorf("git alternate object store chain exceeds maximum depth (%d)", maxGitAlternatesDepth)
	}
	if err := provider.ValidatePathContainmentStrict(sandboxRoot, alternatesPath); err != nil {
		return fmt.Errorf("git alternates file %q escapes API server workspace sandbox: %w", alternatesPath, err)
	}
	if _, lstatErr := os.Lstat(alternatesPath); lstatErr != nil { // #nosec G703 //nolint:gosec // alternatesPath is validated within sandboxRoot
		return nil //nolint:nilerr // alternates file is optional
	}
	canonicalAlt, err := filepath.EvalSymlinks(alternatesPath)
	if err != nil {
		return fmt.Errorf("resolving git alternates file %q: %w", alternatesPath, err)
	}
	if err := provider.ValidatePathContainmentStrict(sandboxRoot, canonicalAlt); err != nil {
		return fmt.Errorf("git alternates file %q escapes API server workspace sandbox: %w", alternatesPath, err)
	}
	objectsDir := filepath.Dir(filepath.Dir(alternatesPath))
	canonicalObjectsDir, objErr := filepath.EvalSymlinks(objectsDir)
	if objErr != nil {
		canonicalObjectsDir = filepath.Clean(objectsDir)
	}
	visitKey := canonicalAlt + "\x00" + canonicalObjectsDir
	if _, seen := visited[visitKey]; seen {
		return nil
	}
	visited[visitKey] = struct{}{}

	raw, err := os.ReadFile(canonicalAlt) // #nosec G304 G703 //nolint:gosec // canonicalAlt is validated within sandboxRoot
	if err != nil {
		return fmt.Errorf("reading git alternates file %q: %w", alternatesPath, err)
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		entry := strings.TrimSpace(line)
		if entry == "" || strings.HasPrefix(entry, "#") {
			continue
		}
		if strings.HasPrefix(entry, "\"") {
			return fmt.Errorf("git alternates entry %q uses quoted path syntax prohibited in API server mode", entry)
		}
		if !filepath.IsAbs(entry) {
			entry = filepath.Join(objectsDir, entry)
		}
		cleanedEntry := filepath.Clean(entry)
		if err := provider.ValidatePathContainmentStrict(sandboxRoot, cleanedEntry); err != nil {
			return fmt.Errorf("git alternate object store %q escapes API server workspace sandbox: %w", entry, err)
		}
		if err := validateObjectsDirContained(sandboxRoot, cleanedEntry); err != nil {
			return err
		}
		nestedAlternates := filepath.Join(cleanedEntry, "info", "alternates")
		if err := validateAlternatesFileRecursive(sandboxRoot, nestedAlternates, visited, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (p *GitProvider) inspectUntrustedRepoConfigFile(ctx context.Context, sandboxRoot, cfgPath string, baseEnv []string) error {
	if _, lstatErr := os.Lstat(cfgPath); lstatErr != nil {
		return nil //nolint:nilerr // optional repo config file
	}
	if err := provider.ValidatePathContainmentStrict(sandboxRoot, cfgPath); err != nil {
		return fmt.Errorf("git config %q escapes API server workspace sandbox: %w", cfgPath, err)
	}
	out, _, err := p.ops().RunGit(
		ctx,
		filepath.Dir(cfgPath),
		withAPISafeGitArgs(baseEnv, []string{"config", "--file", cfgPath, "--null", "--list"}),
		baseEnv,
		nil,
	)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("inspecting repository config %q: %w", cfgPath, err)
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		key, val, _ := strings.Cut(rec, "\n")
		if isDangerousAPIGitConfigKey(key) {
			return fmt.Errorf("repository config key %q is prohibited in API server mode", key)
		}
		if strings.EqualFold(key, "remote.origin.url") || (strings.HasPrefix(strings.ToLower(key), "remote.") &&
			(strings.HasSuffix(strings.ToLower(key), ".url") || strings.HasSuffix(strings.ToLower(key), ".pushurl"))) {
			if strings.Contains(val, "::") {
				return fmt.Errorf("remote URL in %q uses unsupported remote helper syntax", key)
			}
		}
	}
	return nil
}

func isDangerousAPIGitConfigKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	switch lower {
	case "submodule.recurse",
		"core.sshcommand",
		"core.askpass",
		"core.fsmonitor",
		"core.hookspath",
		"core.worktree",
		"core.gitproxy",
		"core.alternaterefscommand",
		"credential.helper",
		"extensions.partialclone",
		"gpg.program",
		"uploadpack.packobjectshook",
		"include.path":
		return true
	}
	switch {
	case strings.HasPrefix(lower, "includeif.") && strings.HasSuffix(lower, ".path"):
		return true
	case strings.HasPrefix(lower, "credential.") && strings.HasSuffix(lower, ".helper"):
		return true
	case strings.HasPrefix(lower, "url.") && (strings.HasSuffix(lower, ".insteadof") || strings.HasSuffix(lower, ".pushinsteadof")):
		return true
	case strings.HasPrefix(lower, "gpg.") && strings.HasSuffix(lower, ".program"):
		return true
	case strings.HasPrefix(lower, "remote.") && (strings.HasSuffix(lower, ".uploadpack") || strings.HasSuffix(lower, ".receivepack") || strings.HasSuffix(lower, ".promisor") || strings.HasSuffix(lower, ".partialclonefilter")):
		return true
	case strings.HasPrefix(lower, "filter.") && (strings.HasSuffix(lower, ".clean") || strings.HasSuffix(lower, ".smudge") || strings.HasSuffix(lower, ".process")):
		return true
	case strings.HasPrefix(lower, "diff.") && (strings.HasSuffix(lower, ".command") || strings.HasSuffix(lower, ".textconv")):
		return true
	case strings.HasPrefix(lower, "merge.") && strings.HasSuffix(lower, ".driver"):
		return true
	case (strings.HasPrefix(lower, "browser.") || strings.HasPrefix(lower, "man.")) && strings.HasSuffix(lower, ".cmd"):
		return true
	}
	return false
}

// =============================================================================
// Git operation handlers
// =============================================================================

func (p *GitProvider) executeGitOperation(
	ctx context.Context,
	baseEnv []string,
	isAPI bool,
	sandboxRoot, resolvedPath, cloneRepoOverride, remoteOverride, operation string,
	inputs map[string]any,
) (*provider.Output, error) {
	switch operation {
	case "clone":
		return p.executeClone(ctx, baseEnv, isAPI, resolvedPath, cloneRepoOverride, inputs)
	case "pull":
		return p.executePull(ctx, baseEnv, isAPI, resolvedPath, remoteOverride, inputs)
	case "status":
		return p.executeStatus(ctx, baseEnv, resolvedPath, inputs)
	case "add":
		return p.executeAdd(ctx, baseEnv, resolvedPath, inputs)
	case "commit":
		return p.executeCommit(ctx, baseEnv, resolvedPath, inputs)
	case "push":
		return p.executePush(ctx, baseEnv, isAPI, resolvedPath, remoteOverride, inputs)
	case "checkout":
		return p.executeCheckout(ctx, baseEnv, resolvedPath, inputs)
	case "branch":
		return p.executeBranch(ctx, baseEnv, resolvedPath, inputs)
	case "log":
		return p.executeLog(ctx, baseEnv, resolvedPath, inputs)
	case "tag":
		return p.executeTag(ctx, baseEnv, resolvedPath, inputs)
	case "remote":
		return p.executeRemote(ctx, baseEnv, resolvedPath, inputs)
	case "diff":
		return p.executeDiff(ctx, baseEnv, sandboxRoot, resolvedPath, inputs)
	case "merge-check":
		return p.executeMergeCheck(ctx, baseEnv, sandboxRoot, resolvedPath, inputs)
	default:
		return nil, fmt.Errorf("unsupported operation: %s", operation)
	}
}

func resolveExecRepoPath(ctx context.Context, overridePath, rawPath string) string {
	if overridePath != "" {
		return overridePath
	}
	if rawPath == "" {
		return ""
	}
	if !filepath.IsAbs(rawPath) && !scafpath.HasWindowsDrivePrefix(rawPath) {
		if wd, ok := provider.WorkingDirectoryFromContext(ctx); ok && wd != "" {
			return filepath.Join(wd, rawPath)
		}
	}
	return rawPath
}

func validateNoLeadingDash(field, value string) error {
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s %q must not start with '-'", field, redactURL(value))
	}
	return nil
}

func (p *GitProvider) executeClone(
	ctx context.Context,
	baseEnv []string,
	isAPI bool,
	overridePath, cloneRepoOverride string,
	inputs map[string]any,
) (*provider.Output, error) {
	repository, ok := inputs[fieldRepository].(string)
	if !ok || repository == "" {
		return nil, fmt.Errorf("repository URL is required for clone operation")
	}
	if err := validateNoLeadingDash(fieldRepository, repository); err != nil {
		return nil, err
	}

	rawPath, _ := inputs[fieldPath].(string)
	targetPath := resolveExecRepoPath(ctx, overridePath, rawPath)
	if targetPath == "" {
		return nil, fmt.Errorf("path is required for clone operation")
	}

	args := []string{"clone"}

	if depthRaw, hasDepth := inputs[fieldDepth]; hasDepth && depthRaw != nil {
		var depth int
		switch v := depthRaw.(type) {
		case int:
			depth = v
		case float64:
			depth = int(v)
		}
		if depth <= 0 {
			return nil, fmt.Errorf("depth must be greater than 0")
		}
		args = append(args, "--depth", fmt.Sprint(depth))
	}

	if branch, hasBranch := inputs[fieldBranch].(string); hasBranch && branch != "" {
		if err := validateNoLeadingDash(fieldBranch, branch); err != nil {
			return nil, err
		}
		args = append(args, "--branch", branch)
	}

	repoURL := repository
	if cloneRepoOverride != "" {
		repoURL = cloneRepoOverride
	}

	trackURLCredentials(ctx, repoURL)
	cleanRepoURL, cmdEnv, _, credCleanup, credErr := p.prepareNetrcForURL(baseEnv, isAPI, repoURL, inputs)
	if credErr != nil {
		return nil, credErr
	}
	if credCleanup != nil {
		defer credCleanup()
	}

	if isAPI && cloneRepoOverride != "" {
		args = append(args, "--no-local")
	}
	args = append(args, "--", cleanRepoURL, targetPath)

	out, err := p.runGitCommand(ctx, cmdEnv, "", args, "clone")
	if err != nil {
		return nil, err
	}
	if data, ok := out.Data.(map[string]any); ok {
		data[fieldPath] = targetPath
	}
	return out, nil
}

type netrcEntry struct {
	host     string
	username string
	password string
}

type gitURLRewrite struct {
	raw   string
	clean string
}

func extractHTTPURLCredentials(repoURL string, inputs map[string]any) (cleanURL string, entry *netrcEntry, err error) {
	cleanURL = repoURL
	lowerURL := strings.ToLower(repoURL)
	if !strings.HasPrefix(lowerURL, "http://") && !strings.HasPrefix(lowerURL, "https://") {
		return cleanURL, nil, nil
	}

	u, parseErr := url.Parse(repoURL)
	if parseErr != nil {
		return "", nil, fmt.Errorf("parsing repository URL: %w", unwrapURLError(parseErr))
	}

	host := u.Hostname()

	var urlUser, urlPass string
	if u.User != nil {
		urlUser = u.User.Username()
		urlPass, _ = u.User.Password()
		u.User = nil
		cleanURL = u.String()
	}

	explicitUser, _ := inputs[fieldUsername].(string)
	explicitPass, _ := inputs[fieldPassword].(string)

	var credUser, credPass string
	if explicitUser != "" && explicitPass != "" {
		credUser = explicitUser
		credPass = explicitPass
	} else {
		credUser = explicitUser
		if credUser == "" {
			credUser = urlUser
		}
		credPass = explicitPass
		if credPass == "" {
			credPass = urlPass
		}
	}

	if credUser == "" || credPass == "" {
		return cleanURL, nil, nil
	}
	if host == "" {
		return "", nil, fmt.Errorf("repository URL has no hostname")
	}

	return cleanURL, &netrcEntry{host: host, username: credUser, password: credPass}, nil
}

func (p *GitProvider) prepareNetrcForURL(baseEnv []string, isAPI bool, repoURL string, inputs map[string]any) (cleanURL string, cmdEnv []string, used bool, cleanup func(), err error) {
	cleanURL, entry, parseErr := extractHTTPURLCredentials(repoURL, inputs)
	if parseErr != nil {
		return "", nil, false, nil, parseErr
	}
	if entry == nil {
		return cleanURL, baseEnv, false, func() {}, nil
	}

	netrcEnv, credCleanup, netrcErr := createNetrcCredentialsForEntries(p.ops(), baseEnv, isAPI, []netrcEntry{*entry})
	if netrcErr != nil {
		return "", nil, false, nil, fmt.Errorf("setting up git credentials: %w", netrcErr)
	}
	return cleanURL, netrcEnv, true, credCleanup, nil
}

func (p *GitProvider) prepareRemoteTarget(
	ctx context.Context,
	baseEnv []string,
	isAPI bool,
	repoDir, remoteName, remoteOverride string,
	isPush bool,
	inputs map[string]any,
) (target string, cmdEnv []string, cleanup func(), err error) {
	target = remoteName
	if remoteOverride != "" {
		target = remoteOverride
	}

	var remoteURLs []string
	var configuredURLs []string
	explicitTarget := remoteOverride != "" || isRemoteTransportOrAnchoredPath(target)
	if explicitTarget {
		remoteURLs = []string{target}
	} else {
		resolved, resErr := p.resolveRemoteURLs(ctx, baseEnv, repoDir, target, isPush)
		if resErr != nil {
			var notConfigured *remoteNotConfiguredError
			if errors.As(resErr, &notConfigured) {
				explicitTarget = true
				remoteURLs = []string{target}
			} else {
				return "", nil, nil, resErr
			}
		} else {
			remoteURLs = resolved
			configuredURLs = p.resolveConfiguredRemoteURLs(ctx, baseEnv, repoDir, target, isPush)
		}
	}

	if isAPI {
		for i, remoteURL := range remoteURLs {
			trackURLCredentials(ctx, remoteURL)
			resolvedRemote := remoteURL
			if !explicitTarget && isRelativeLocalRemotePath(resolvedRemote) {
				resolvedRemote = filepath.Join(repoDir, resolvedRemote)
			}
			matchedRoot, localTarget, locErr := validateAPIGitLocation(ctx, fieldRemote, resolvedRemote, !isPush)
			if locErr != nil {
				return "", nil, nil, locErr
			}
			if explicitTarget && i == 0 && localTarget != "" {
				target = localTarget
			}
			if localTarget != "" {
				if dirErr := p.verifyRepoGitDirsContained(ctx, matchedRoot, localTarget, baseEnv, isPush); dirErr != nil {
					return "", nil, nil, dirErr
				}
			}
		}
	}

	cmdEnv = baseEnv
	cleanup = func() {}

	var entries []netrcEntry
	var rewrites []gitURLRewrite
	seenRewrites := make(map[string]struct{})
	addRewrite := func(raw, clean string) {
		if raw == "" || clean == "" || raw == clean {
			return
		}
		key := raw + "\x00" + clean
		if _, seen := seenRewrites[key]; seen {
			return
		}
		seenRewrites[key] = struct{}{}
		rewrites = append(rewrites, gitURLRewrite{raw: raw, clean: clean})
	}

	for i, remoteURL := range remoteURLs {
		trackURLCredentials(ctx, remoteURL)
		cleanU, entry, parseErr := extractHTTPURLCredentials(remoteURL, inputs)
		if parseErr != nil {
			return "", nil, nil, parseErr
		}
		if explicitTarget && i == 0 && cleanU != "" && cleanU != remoteURL {
			target = cleanU
		} else if !explicitTarget && cleanU != "" && cleanU != remoteURL {
			addRewrite(remoteURL, cleanU)
			if i < len(configuredURLs) && configuredURLs[i] != remoteURL {
				addRewrite(configuredURLs[i], cleanU)
			}
		}
		if entry != nil {
			entries = append(entries, *entry)
		}
	}

	if len(entries) > 0 {
		netrcEnv, credCleanup, netrcErr := createNetrcCredentialsForEntries(p.ops(), cmdEnv, isAPI, entries)
		if netrcErr != nil {
			return "", nil, nil, fmt.Errorf("setting up git credentials: %w", netrcErr)
		}
		cmdEnv = netrcEnv
		cleanup = credCleanup
	}

	if len(rewrites) > 0 {
		cmdEnv = withGitURLRewritesEnv(cmdEnv, rewrites)
	}

	return target, cmdEnv, cleanup, nil
}

type remoteNotConfiguredError struct {
	err error
}

func (e *remoteNotConfiguredError) Error() string { return e.err.Error() }
func (e *remoteNotConfiguredError) Unwrap() error { return e.err }

func isRemoteTransportOrAnchoredPath(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.Contains(raw, "::") ||
		schemeRE.MatchString(raw) ||
		strings.HasPrefix(lower, "file:") ||
		scafpath.HasWindowsDrivePrefix(raw) ||
		filepath.IsAbs(raw) ||
		strings.HasPrefix(raw, "/") ||
		strings.HasPrefix(raw, "\\") ||
		raw == "." ||
		raw == ".." ||
		strings.HasPrefix(raw, "./") ||
		strings.HasPrefix(raw, "../") ||
		strings.HasPrefix(raw, ".\\") ||
		strings.HasPrefix(raw, "..\\")
}

func (p *GitProvider) resolveConfiguredRemoteURLs(ctx context.Context, baseEnv []string, repoDir, remoteName string, isPush bool) []string {
	keys := []string{"remote." + remoteName + ".url"}
	if isPush {
		keys = []string{"remote." + remoteName + ".pushurl", "remote." + remoteName + ".url"}
	}
	for _, key := range keys {
		out, _, err := p.ops().RunGit(ctx, repoDir, withAPISafeGitArgs(baseEnv, []string{"config", "--local", "--null", "--get-all", key}), baseEnv, nil)
		if err != nil {
			continue
		}
		var vals []string
		for _, rec := range strings.Split(string(out), "\x00") {
			if rec != "" {
				vals = append(vals, rec)
			}
		}
		if len(vals) > 0 {
			return vals
		}
	}
	return nil
}

func withGitURLRewritesEnv(base []string, rewrites []gitURLRewrite) []string {
	baseCount := 0
	for _, kv := range base {
		k, v, hasEq := strings.Cut(kv, "=")
		if hasEq && strings.EqualFold(k, "GIT_CONFIG_COUNT") {
			if parsed, convErr := strconv.Atoi(strings.TrimSpace(v)); convErr == nil && parsed > 0 {
				baseCount = parsed
			}
		}
	}

	overrides := make(map[string]string)
	for i, rw := range rewrites {
		idx := baseCount + i
		overrides[fmt.Sprintf("GIT_CONFIG_KEY_%d", idx)] = fmt.Sprintf("url.%s.insteadOf", rw.clean)
		overrides[fmt.Sprintf("GIT_CONFIG_VALUE_%d", idx)] = rw.raw
	}
	overrides["GIT_CONFIG_COUNT"] = strconv.Itoa(baseCount + len(rewrites))
	return applyEnvOverrides(base, overrides)
}

func (p *GitProvider) resolveRemoteURLs(ctx context.Context, baseEnv []string, repoDir, remoteName string, isPush bool) ([]string, error) {
	args := []string{"remote", "get-url"}
	if isPush {
		args = append(args, "--push")
	}
	args = append(args, "--all", "--", remoteName)
	out, errBytes, err := p.ops().RunGit(ctx, repoDir, withAPISafeGitArgs(baseEnv, args), baseEnv, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(string(errBytes))
		lowerMsg := strings.ToLower(msg)
		if strings.Contains(lowerMsg, "no such remote") || strings.Contains(lowerMsg, "not a git repository") {
			return nil, &remoteNotConfiguredError{err: fmt.Errorf("resolving remote %q: %s", remoteName, msg)}
		}
		if msg == "" {
			return nil, fmt.Errorf("resolving remote %q: %w", remoteName, err)
		}
		return nil, fmt.Errorf("resolving remote %q: %s", remoteName, msg)
	}
	var urls []string
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			urls = append(urls, trimmed)
		}
	}
	return urls, nil
}

func (p *GitProvider) executePull(ctx context.Context, baseEnv []string, isAPI bool, overridePath, remoteOverride string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for pull operation")
	}

	remote, remoteErr := optionalStringInput(inputs, fieldRemote, "origin")
	if remoteErr != nil {
		return nil, remoteErr
	}
	if err := validateNoLeadingDash(fieldRemote, remote); err != nil {
		return nil, err
	}

	target, cmdEnv, credCleanup, prepErr := p.prepareRemoteTarget(ctx, baseEnv, isAPI, path, remote, remoteOverride, false, inputs)
	if prepErr != nil {
		return nil, prepErr
	}
	defer credCleanup()

	args := []string{"pull", "--", target}

	if branch, ok := inputs[fieldBranch].(string); ok && branch != "" {
		if err := validateNoLeadingDash(fieldBranch, branch); err != nil {
			return nil, err
		}
		args = append(args, branch)
	}

	return p.runGitCommand(ctx, cmdEnv, path, args, "pull")
}

func (p *GitProvider) executeStatus(ctx context.Context, baseEnv []string, overridePath string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for status operation")
	}

	args := []string{"status", "--porcelain"}

	return p.runGitCommand(ctx, baseEnv, path, args, "status")
}

func (p *GitProvider) executeAdd(ctx context.Context, baseEnv []string, overridePath string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for add operation")
	}

	filesRaw, ok := inputs[fieldFiles]
	if !ok || filesRaw == nil {
		return nil, fmt.Errorf("files is required for add operation")
	}

	args := []string{"add", "--"}
	switch v := filesRaw.(type) {
	case []any:
		for _, file := range v {
			args = append(args, fmt.Sprint(file))
		}
	case []string:
		args = append(args, v...)
	default:
		return nil, fmt.Errorf("files must be an array")
	}

	return p.runGitCommand(ctx, baseEnv, path, args, "add")
}

func (p *GitProvider) executeCommit(ctx context.Context, baseEnv []string, overridePath string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for commit operation")
	}

	message, ok := inputs[fieldMessage].(string)
	if !ok || message == "" {
		return nil, fmt.Errorf("message is required for commit operation")
	}

	args := []string{"commit", "-m", message}

	return p.runGitCommand(ctx, baseEnv, path, args, "commit")
}

func (p *GitProvider) executePush(ctx context.Context, baseEnv []string, isAPI bool, overridePath, remoteOverride string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for push operation")
	}

	remote, remoteErr := optionalStringInput(inputs, fieldRemote, "origin")
	if remoteErr != nil {
		return nil, remoteErr
	}
	if err := validateNoLeadingDash(fieldRemote, remote); err != nil {
		return nil, err
	}

	target, cmdEnv, credCleanup, prepErr := p.prepareRemoteTarget(ctx, baseEnv, isAPI, path, remote, remoteOverride, true, inputs)
	if prepErr != nil {
		return nil, prepErr
	}
	defer credCleanup()

	args := []string{"push"}
	if force, ok := inputs[fieldForce].(bool); ok && force {
		args = append(args, "--force")
	}
	args = append(args, "--", target)

	if branch, ok := inputs[fieldBranch].(string); ok && branch != "" {
		if err := validateNoLeadingDash(fieldBranch, branch); err != nil {
			return nil, err
		}
		args = append(args, branch)
	}

	return p.runGitCommand(ctx, cmdEnv, path, args, "push")
}

func (p *GitProvider) executeCheckout(ctx context.Context, baseEnv []string, overridePath string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for checkout operation")
	}

	branch, ok := inputs[fieldBranch].(string)
	if !ok || branch == "" {
		return nil, fmt.Errorf("branch is required for checkout operation")
	}
	if err := validateNoLeadingDash(fieldBranch, branch); err != nil {
		return nil, err
	}

	args := []string{"checkout", branch}

	return p.runGitCommand(ctx, baseEnv, path, args, "checkout")
}

func (p *GitProvider) executeBranch(ctx context.Context, baseEnv []string, overridePath string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for branch operation")
	}

	if branch, ok := inputs[fieldBranch].(string); ok && branch != "" {
		if err := validateNoLeadingDash(fieldBranch, branch); err != nil {
			return nil, err
		}
		return p.runGitCommand(ctx, baseEnv, path, []string{"branch", "--", branch}, "branch")
	}

	result, err := p.runGitCommand(ctx, baseEnv, path, []string{"branch", "-a"}, "branch")
	if err != nil {
		return nil, err
	}

	data, _ := result.Data.(map[string]any)
	currentBranch, detached, branches, err := p.resolveBranchMetadata(ctx, baseEnv, path)
	if err != nil {
		return nil, err
	}

	data["currentBranch"] = currentBranch
	data["detached"] = detached
	data["branches"] = branches

	return result, nil
}

// resolveBranchMetadata inspects HEAD and refs/heads in path without relying on
// human-oriented git branch formatting prefixes such as "* " or linked-worktree "+ ".
// Stripping refs/heads/ directly and using lstrip=2 avoids "heads/<name>"
// disambiguation prefixes when a tag shares the same short name as a branch.
func (p *GitProvider) resolveBranchMetadata(ctx context.Context, baseEnv []string, path string) (currentBranch string, detached bool, branches []string, err error) {
	symOut, symErrBytes, runErr := p.ops().RunGit(ctx, path, withAPISafeGitArgs(baseEnv, []string{"symbolic-ref", "--quiet", "HEAD"}), baseEnv, nil)
	if runErr != nil {
		if ctx.Err() != nil {
			return "", false, nil, fmt.Errorf("resolving current branch: %w", ctx.Err())
		}
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) && exitErr.ExitCode() == 1 {
			currentBranch = ""
			detached = true
		} else {
			errMsg := strings.TrimSpace(string(symErrBytes))
			if errMsg != "" {
				return "", false, nil, fmt.Errorf("resolving current branch: %s: %w", errMsg, runErr)
			}
			return "", false, nil, fmt.Errorf("resolving current branch: %w", runErr)
		}
	} else {
		ref := strings.TrimRight(string(symOut), "\r\n")
		if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			currentBranch = branch
			detached = false
		} else {
			currentBranch = ""
			detached = true
		}
	}

	refOut, refErrBytes, runErr := p.ops().RunGit(ctx, path, withAPISafeGitArgs(baseEnv, []string{"for-each-ref", "--format=%(refname:lstrip=2)", "refs/heads"}), baseEnv, nil)
	if runErr != nil {
		if ctx.Err() != nil {
			return "", false, nil, fmt.Errorf("listing local branches: %w", ctx.Err())
		}
		errMsg := strings.TrimSpace(string(refErrBytes))
		if errMsg != "" {
			return "", false, nil, fmt.Errorf("listing local branches: %s: %w", errMsg, runErr)
		}
		return "", false, nil, fmt.Errorf("listing local branches: %w", runErr)
	}

	branches = []string{}
	for _, line := range strings.Split(string(refOut), "\n") {
		name := strings.TrimRight(line, "\r")
		if name != "" {
			branches = append(branches, name)
		}
	}

	return currentBranch, detached, branches, nil
}

func (p *GitProvider) executeLog(ctx context.Context, baseEnv []string, overridePath string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for log operation")
	}

	args := []string{"log", "--oneline", "-n", "10"}

	return p.runGitCommand(ctx, baseEnv, path, args, "log")
}

func (p *GitProvider) executeTag(ctx context.Context, baseEnv []string, overridePath string, inputs map[string]any) (*provider.Output, error) {
	rawPath, _ := inputs[fieldPath].(string)
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		return nil, fmt.Errorf("path is required for tag operation")
	}

	tag, ok := inputs[fieldTag].(string)
	if !ok || tag == "" {
		return p.runGitCommand(ctx, baseEnv, path, []string{"tag"}, "tag")
	}
	if err := validateNoLeadingDash(fieldTag, tag); err != nil {
		return nil, err
	}

	args := []string{"tag"}
	if message, hasMsg := inputs[fieldMessage].(string); hasMsg && message != "" {
		args = append(args, "-m", message)
	}
	args = append(args, "--", tag)

	return p.runGitCommand(ctx, baseEnv, path, args, "tag")
}

func (p *GitProvider) executeRemote(ctx context.Context, baseEnv []string, overridePath string, inputs map[string]any) (*provider.Output, error) {
	rawPath, err := optionalStringInput(inputs, fieldPath, ".")
	if err != nil {
		return nil, err
	}
	path := resolveExecRepoPath(ctx, overridePath, rawPath)
	if path == "" {
		path = "."
	}

	remote, remoteErr := optionalStringInput(inputs, fieldRemote, "origin")
	if remoteErr != nil {
		return nil, remoteErr
	}
	if err := validateNoLeadingDash(fieldRemote, remote); err != nil {
		return nil, err
	}

	if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
		return nil, fmt.Errorf("directory does not exist: %s", path)
	}

	result, err := p.runGitCommand(ctx, baseEnv, path, []string{"remote", "get-url", "--", remote}, "remote")
	if err != nil {
		return nil, err
	}

	data, _ := result.Data.(map[string]any)
	rawURL, _ := data["output"].(string)
	trackURLCredentials(ctx, rawURL)
	info, err := ParseRemoteURL(rawURL)
	if err != nil {
		return nil, err
	}

	return &provider.Output{
		Data: map[string]any{
			"url":          info.URL,
			"host":         info.Host,
			"org":          info.Org,
			"repo":         info.Repo,
			"httpUrl":      info.HTTPUrl,
			"sshUrl":       info.SSHUrl,
			fieldOperation: "remote",
			fieldPath:      path,
		},
	}, nil
}

// =============================================================================
// Git command execution
// =============================================================================

func (p *GitProvider) runGitCommand(ctx context.Context, cmdEnv []string, workDir string, args []string, operation string) (*provider.Output, error) {
	if workDir != "" && operation != "clone" {
		if _, err := os.Stat(workDir); os.IsNotExist(err) {
			return nil, fmt.Errorf("directory does not exist: %s", workDir)
		}
	}

	stdoutBytes, stderrBytes, err := p.ops().RunGit(ctx, workDir, withAPISafeGitArgs(cmdEnv, args), cmdEnv, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("executing git %s: %w", operation, ctx.Err())
		}
		exitErr := &exec.ExitError{}
		if errors.As(err, &exitErr) {
			errorMsg := strings.TrimSpace(string(stderrBytes))
			if errorMsg == "" {
				errorMsg = strings.TrimSpace(string(stdoutBytes))
			}
			if errorMsg == "" {
				errorMsg = fmt.Sprintf("git command failed with exit code %d", exitErr.ExitCode())
			}
			return nil, fmt.Errorf("git %s failed: %s: %w", operation, errorMsg, err)
		}
		return nil, fmt.Errorf("failed to execute git command: %w", err)
	}

	output := string(stdoutBytes)
	if output == "" && len(stderrBytes) > 0 {
		output = string(stderrBytes)
	}

	return &provider.Output{
		Data: map[string]any{
			"success":      true,
			"output":       strings.TrimSpace(output),
			"error":        "",
			fieldOperation: operation,
			fieldPath:      workDir,
		},
	}, nil
}

func runPreparedGit(cmd *exec.Cmd, workDir string, env []string) (stdout, stderr []byte, err error) {
	stopCancel := configureSubprocessCancel(cmd)
	defer stopCancel()
	if workDir != "" {
		cmd.Dir = workDir
	}
	if env != nil {
		cmd.Env = env
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}

// =============================================================================
// Dry-run
// =============================================================================

func executeDryRun(ctx context.Context, operation string, inputs map[string]any, resolvedPath string, useResolvedPath bool, password string) *provider.Output {
	message := fmt.Sprintf("Would execute git %s", operation)

	if repository, ok := inputs[fieldRepository].(string); ok && repository != "" {
		message += fmt.Sprintf(" on repository: %s", redactURL(repository))
	}

	displayPath := inputs[fieldPath]
	if operation == "remote" {
		rawPath, _ := inputs[fieldPath].(string)
		displayPath = resolveRepoPath(ctx, rawPath)
	}
	if useResolvedPath && resolvedPath != "" {
		displayPath = resolvedPath
	}

	if pathStr, ok := displayPath.(string); ok && pathStr != "" {
		message += fmt.Sprintf(" at path: %s", pathStr)
	}

	branch, _ := inputs[fieldBranch].(string)
	if branch != "" {
		message += fmt.Sprintf(" for branch: %s", branch)
	}

	base, _ := inputs[fieldBase].(string)
	head, _ := inputs[fieldHead].(string)
	if base != "" || head != "" {
		message += fmt.Sprintf(" (base: %s, head: %s)", base, head)
	}

	data := map[string]any{
		"success":      true,
		"output":       "",
		"error":        "",
		fieldOperation: operation,
		fieldPath:      displayPath,
		"_dryRun":      true,
		"_message":     scrubGitText(ctx, message, password),
	}

	switch {
	case operation == "branch" && branch == "":
		data["currentBranch"] = ""
		data["detached"] = false
		data["branches"] = []string{}
	case operation == "diff":
		if useResolvedPath && resolvedPath != "" {
			data[fieldPath] = resolvedPath
		} else {
			rawPath, _ := inputs[fieldPath].(string)
			data[fieldPath] = resolveRepoPath(ctx, rawPath)
		}
		data[fieldFiles] = []map[string]any{}
		data["changedFiles"] = 0
		data["totalAdditions"] = 0
		data["totalDeletions"] = 0
	case operation == "merge-check":
		if useResolvedPath && resolvedPath != "" {
			data[fieldPath] = resolvedPath
		} else {
			rawPath, _ := inputs[fieldPath].(string)
			data[fieldPath] = resolveRepoPath(ctx, rawPath)
		}
		data["clean"] = true
		data["treeOid"] = ""
		data["conflictedFiles"] = []string{}
	}

	out := &provider.Output{Data: data}
	scrubOutputData(ctx, out, password)
	return out
}

// =============================================================================
// Credential management, API env sanitization, and redaction
// =============================================================================

func trackInputCredentials(ctx context.Context, inputs map[string]any) string {
	tr := redact.FromContext(ctx)
	password, _ := inputs[fieldPassword].(string)
	if tr != nil && password != "" {
		tr.Track(password)
	}
	if repo, ok := inputs[fieldRepository].(string); ok && repo != "" {
		trackURLCredentials(ctx, repo)
	}
	return password
}

func trackURLCredentials(ctx context.Context, rawURL string) {
	tr := redact.FromContext(ctx)
	if tr == nil || rawURL == "" {
		return
	}
	trimmed := strings.TrimSpace(rawURL)
	u, err := url.Parse(trimmed)
	if err == nil && u.User != nil {
		if pw, hasPW := u.User.Password(); hasPW && pw != "" {
			tr.Track(pw)
		}
		if userInfo := u.User.String(); userInfo != "" {
			tr.Track(userInfo)
		}
		return
	}
	if m := rawURLUserinfoRe.FindStringSubmatch(trimmed); len(m) == 3 {
		userInfo := strings.TrimSuffix(m[2], "@")
		if userInfo != "" {
			tr.Track(userInfo)
			if _, pw, hasColon := strings.Cut(userInfo, ":"); hasColon && pw != "" {
				tr.Track(pw)
			}
		}
	}
}

func scrubGitText(ctx context.Context, text string, extraSecrets ...string) string {
	if text == "" {
		return ""
	}
	scrubbed := urlUserinfoRe.ReplaceAllString(text, "${1}"+redact.RedactedPlaceholder+"@")
	for _, secret := range extraSecrets {
		if secret != "" {
			scrubbed = strings.ReplaceAll(scrubbed, secret, redact.RedactedPlaceholder)
		}
	}
	if tr := redact.FromContext(ctx); tr != nil {
		scrubbed = tr.RedactString(scrubbed)
	}
	return scrubbed
}

func scrubGitError(ctx context.Context, err error, extraSecrets ...string) error {
	if err == nil {
		return nil
	}
	orig := err.Error()
	scrubbed := scrubGitText(ctx, orig, extraSecrets...)
	if scrubbed == orig {
		return err
	}
	return redact.WrapRedactedError(scrubbed, err)
}

func scrubOutputData(ctx context.Context, out *provider.Output, extraSecrets ...string) {
	if out == nil || out.Data == nil {
		return
	}
	scrubValueRecursive(ctx, out.Data, extraSecrets...)
}

func scrubValueRecursive(ctx context.Context, v any, extraSecrets ...string) any {
	switch val := v.(type) {
	case string:
		return scrubGitText(ctx, val, extraSecrets...)
	case []string:
		for i, item := range val {
			val[i] = scrubGitText(ctx, item, extraSecrets...)
		}
		return val
	case []any:
		for i, item := range val {
			val[i] = scrubValueRecursive(ctx, item, extraSecrets...)
		}
		return val
	case map[string]string:
		for k, item := range val {
			val[k] = scrubGitText(ctx, item, extraSecrets...)
		}
		return val
	case map[string]any:
		for k, item := range val {
			val[k] = scrubValueRecursive(ctx, item, extraSecrets...)
		}
		return val
	case []map[string]any:
		for _, item := range val {
			scrubValueRecursive(ctx, item, extraSecrets...)
		}
		return val
	default:
		return v
	}
}

func minimalSafeEnv(ops Ops) []string {
	var env []string
	if pathVal, ok := ops.LookupEnv("PATH"); ok && pathVal != "" {
		env = append(env, "PATH="+pathVal)
	} else if runtime.GOOS != "windows" {
		env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin")
	}
	if tmpDir := ops.TempDir(); tmpDir != "" {
		env = append(env, "TMPDIR="+tmpDir)
	}
	for _, key := range []string{"LANG", "LC_ALL", "TZ"} {
		if val, ok := ops.LookupEnv(key); ok && val != "" {
			env = append(env, key+"="+val)
		}
	}
	if runtime.GOOS == "windows" {
		for _, key := range []string{"SYSTEMROOT", "SystemRoot", "WINDIR", "COMSPEC", "TMP", "TEMP"} {
			if val, ok := ops.LookupEnv(key); ok && val != "" {
				env = append(env, key+"="+val)
			}
		}
	}
	return env
}

func ceilingDirsForSandbox(sandboxRoot string) string {
	if sandboxRoot == "" {
		return ""
	}
	cleanRoot := filepath.Clean(sandboxRoot)
	var dirs []string
	seen := make(map[string]struct{}, 2)
	addParent := func(p string) {
		parent := filepath.Dir(p)
		if parent == "" || parent == p {
			return
		}
		if _, exists := seen[parent]; !exists {
			seen[parent] = struct{}{}
			dirs = append(dirs, parent)
		}
	}
	addParent(cleanRoot)
	if realRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		addParent(realRoot)
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

// buildAPISanitizedEnv constructs a minimal subprocess environment for runmode.API
// so host secrets cannot leak to git subprocesses, while forwarding any variables
// explicitly permitted by apiServer.sandbox.allowedEnvPrefixes.
func (p *GitProvider) buildAPISanitizedEnv(ctx context.Context, sandboxRoot string) ([]string, func(), error) {
	ops := p.ops()
	apiHomeDir, err := os.MkdirTemp(ops.TempDir(), ".scafctl-git-api-home-*")
	if err != nil {
		return nil, nil, fmt.Errorf("creating isolated API git home directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(apiHomeDir) }

	emptyHooksDir := filepath.Join(apiHomeDir, "empty-hooks")
	if mkErr := os.MkdirAll(emptyHooksDir, 0o700); mkErr != nil {
		cleanup()
		return nil, nil, fmt.Errorf("creating isolated API hooks directory: %w", mkErr)
	}

	base := minimalSafeEnv(ops)
	if cfg := config.FromContext(ctx); cfg != nil && len(cfg.APIServer.Sandbox.AllowedEnvPrefixes) > 0 {
		seen := make(map[string]struct{}, len(base))
		for _, entry := range base {
			if k, _, hasEq := strings.Cut(entry, "="); hasEq {
				seen[strings.ToUpper(k)] = struct{}{}
			}
		}
		for _, entry := range ops.Environ() {
			key, _, hasEq := strings.Cut(entry, "=")
			if !hasEq || isBlockedAPIEnvKey(key) {
				continue
			}
			upper := strings.ToUpper(key)
			if _, exists := seen[upper]; exists {
				continue
			}
			if cfg.APIServer.Sandbox.IsEnvAllowed(key) {
				seen[upper] = struct{}{}
				base = append(base, entry)
			}
		}
	}

	overrides := map[string]string{
		"HOME":                apiHomeDir,
		"USERPROFILE":         apiHomeDir,
		"XDG_CONFIG_HOME":     filepath.Join(apiHomeDir, ".config"),
		"GIT_CONFIG_GLOBAL":   filepath.Join(apiHomeDir, ".gitconfig"),
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_ALLOW_PROTOCOL":  "https:http:ssh:git:file",
		apiEmptyHooksEnvVar:   emptyHooksDir,
	}
	if ceilings := ceilingDirsForSandbox(sandboxRoot); ceilings != "" {
		overrides["GIT_CEILING_DIRECTORIES"] = ceilings
	}

	return applyEnvOverrides(base, overrides), cleanup, nil
}

func isBlockedAPIEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	return strings.HasPrefix(upper, "GIT_") ||
		upper == "SSH_ASKPASS" ||
		strings.HasPrefix(upper, "LD_") ||
		strings.HasPrefix(upper, "DYLD_")
}

func withAPISafeGitArgs(env, args []string) []string {
	if !hasEnvVarCaseInsensitive(env, apiEmptyHooksEnvVar) {
		return args
	}
	safety := []string{
		"-c", "core.fsmonitor=false",
		"--config-env=core.hooksPath=" + apiEmptyHooksEnvVar,
		"-c", "submodule.recurse=false",
		"-c", "commit.gpgSign=false",
		"-c", "tag.gpgSign=false",
		"-c", "tag.forceSignAnnotated=false",
		"-c", "log.showSignature=false",
	}
	return slices.Concat(safety, args)
}

// createNetrcCredentials creates a temporary .netrc file for HTTPS git authentication
// and returns a merged environment (based on baseEnv) that sets HOME to the temp
// directory. Using a .netrc file avoids embedding credentials in process arguments
// where they would be visible via ps, /proc, or audit logs.
//
// The caller MUST invoke the returned cleanup function to remove the temp directory.
func createNetrcCredentials(ops Ops, baseEnv []string, isAPI bool, repoURL, username, password string) (env []string, cleanup func(), err error) {
	lowerURL := strings.ToLower(repoURL)
	if !strings.HasPrefix(lowerURL, "http://") && !strings.HasPrefix(lowerURL, "https://") {
		// Non-HTTP(S) scheme (e.g. SSH or local path) -- credentials not applicable via netrc.
		return nil, func() {}, nil
	}

	u, parseErr := url.Parse(repoURL)
	if parseErr != nil {
		return nil, nil, fmt.Errorf("parsing repository URL: %w", unwrapURLError(parseErr))
	}

	host := u.Hostname()
	if host == "" {
		return nil, nil, fmt.Errorf("repository URL has no hostname")
	}

	return createNetrcCredentialsForEntries(ops, baseEnv, isAPI, []netrcEntry{{
		host:     host,
		username: username,
		password: password,
	}})
}

func createNetrcCredentialsForEntries(ops Ops, baseEnv []string, isAPI bool, entries []netrcEntry) (env []string, cleanup func(), err error) {
	if len(entries) == 0 {
		return baseEnv, func() {}, nil
	}

	var netrcBuf strings.Builder
	seenHosts := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.host == "" {
			return nil, nil, fmt.Errorf("repository URL has no hostname")
		}
		// Validate that username and password do not contain whitespace or control characters.
		// The netrc format is whitespace-delimited, so embedded spaces/tabs/newlines
		// would corrupt the file and could inject additional machine entries.
		for _, field := range []struct{ name, val string }{{"username", entry.username}, {"password", entry.password}} {
			for _, r := range field.val {
				if r <= 0x20 || r == 0x7f {
					return nil, nil, fmt.Errorf("%s contains whitespace or control characters, which are not allowed in netrc credentials", field.name)
				}
			}
		}
		hostKey := strings.ToLower(entry.host)
		if _, seen := seenHosts[hostKey]; seen {
			continue
		}
		seenHosts[hostKey] = struct{}{}
		fmt.Fprintf(&netrcBuf, "machine %s\nlogin %s\npassword %s\n", entry.host, entry.username, entry.password)
	}

	tmpDir, mkErr := os.MkdirTemp(ops.TempDir(), ".scafctl-git-creds-*")
	if mkErr != nil {
		return nil, nil, fmt.Errorf("creating credential temp dir: %w", mkErr)
	}

	cleanupFn := func() { _ = os.RemoveAll(tmpDir) }

	// Write .netrc (Unix) and _netrc (Windows / Git for Windows).
	// The file names are hardcoded literals -- no path traversal is possible.
	netrcContent := netrcBuf.String()
	for _, name := range []string{".netrc", "_netrc"} {
		netrcPath := filepath.Join(tmpDir, name) //nolint:gosec // name is a hardcoded literal
		if writeErr := os.WriteFile(netrcPath, []byte(netrcContent), 0o600); writeErr != nil {
			cleanupFn()
			return nil, nil, fmt.Errorf("writing credential file: %w", writeErr)
		}
	}

	overrides := map[string]string{
		"HOME":                tmpDir,
		"USERPROFILE":         tmpDir,
		"GIT_TERMINAL_PROMPT": "0",
	}

	if !isAPI {
		if homeDir, hdErr := ops.UserHomeDir(); hdErr == nil {
			globalConfig := filepath.Join(homeDir, ".gitconfig")
			if _, statErr := os.Stat(globalConfig); statErr == nil {
				overrides["GIT_CONFIG_GLOBAL"] = globalConfig
			} else {
				xdgConfigHome, hasXDG := ops.LookupEnv("XDG_CONFIG_HOME")
				if !hasXDG || xdgConfigHome == "" {
					xdgConfigHome = filepath.Join(homeDir, ".config")
				}
				xdgGitConfig := filepath.Clean(filepath.Join(xdgConfigHome, "git", "config"))
				if _, xdgErr := os.Stat(xdgGitConfig); xdgErr == nil { //nolint:gosec // xdgConfigHome is from the user's own environment
					overrides["GIT_CONFIG_GLOBAL"] = xdgGitConfig
				}
			}
		}
	}

	mergedEnv := applyEnvOverrides(baseEnv, overrides)
	return mergedEnv, cleanupFn, nil
}

// applyEnvOverrides returns a copy of base with the specified key=value pairs
// overriding any existing entries for those keys. Key comparison is
// case-insensitive so that Windows env vars (which are case-insensitive) are
// matched correctly.
func applyEnvOverrides(base []string, overrides map[string]string) []string {
	upperOverrides := make(map[string]struct{}, len(overrides))
	for k := range overrides {
		upperOverrides[strings.ToUpper(k)] = struct{}{}
	}

	result := make([]string, 0, len(base))
	for _, e := range base {
		key := e
		if idx := strings.Index(e, "="); idx >= 0 {
			key = e[:idx]
		}
		if _, overridden := upperOverrides[strings.ToUpper(key)]; !overridden {
			result = append(result, e)
		}
	}
	for k, v := range overrides {
		result = append(result, k+"="+v)
	}
	return result
}
