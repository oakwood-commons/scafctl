// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package metadataprovider implements the built-in metadata provider returning
// runtime metadata about the host process and the currently executing solution.
package metadataprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	sdkprovider "github.com/oakwood-commons/scafctl-plugin-sdk/provider"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

const (
	// ProviderName is the unique identifier for this provider.
	ProviderName = "metadata"

	// Version is the provider version.
	Version = "3.2.0"
)

// Ops abstracts OS and parent-process inspection for testing.
type Ops interface {
	GOOS() string
	ParentProcessName() string
}

// DefaultOps provides real OS and parent-process lookups.
type DefaultOps struct{}

// GOOS returns runtime.GOOS.
func (DefaultOps) GOOS() string { return runtime.GOOS }

// ParentProcessName returns the parent process executable name on supported platforms.
func (DefaultOps) ParentProcessName() string { return parentProcessName() }

// HostMetadata holds host-supplied metadata about the running CLI/API process
// and active solution. JSON tags match prepare.buildHostMetadataSettings.
type HostMetadata struct {
	BuildVersion string       `json:"buildVersion"`
	Commit       string       `json:"commit"`
	BuildTime    string       `json:"buildTime"`
	Entrypoint   string       `json:"entrypoint"`
	Command      string       `json:"command"`
	Args         []string     `json:"args"`
	Solution     SolutionMeta `json:"solution"`
}

// SolutionMeta holds solution metadata fields embedded in HostMetadata.
type SolutionMeta struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	DisplayName string   `json:"displayName"`
	Description string   `json:"description"`
	Category    string   `json:"category"`
	Tags        []string `json:"tags"`
	Source      string   `json:"source"`
}

func (h HostMetadata) isEmpty() bool {
	s := h.Solution
	return h.BuildVersion == "" &&
		h.Commit == "" &&
		h.BuildTime == "" &&
		h.Entrypoint == "" &&
		h.Command == "" &&
		len(h.Args) == 0 &&
		s.Name == "" &&
		s.Version == "" &&
		s.DisplayName == "" &&
		s.Description == "" &&
		s.Category == "" &&
		len(s.Tags) == 0 &&
		s.Source == ""
}

// Option configures MetadataProvider.
type Option func(*MetadataProvider)

// WithHostMetadata configures static fallback host metadata on MetadataProvider.
func WithHostMetadata(meta HostMetadata) Option {
	return func(p *MetadataProvider) {
		p.host = cloneHostMetadata(meta)
	}
}

// WithOps injects a custom Ops implementation for testing.
func WithOps(ops Ops) Option {
	return func(p *MetadataProvider) {
		if ops != nil {
			p.ops = ops
		}
	}
}

func cloneHostMetadata(meta HostMetadata) HostMetadata {
	meta.Args = slices.Clone(meta.Args)
	meta.Solution.Tags = slices.Clone(meta.Solution.Tags)
	return meta
}

// MetadataProvider implements provider.Provider for runtime introspection.
type MetadataProvider struct {
	host       HostMetadata
	ops        Ops
	descriptor *provider.Descriptor
}

// New creates a new built-in metadata provider instance.
func New(opts ...Option) *MetadataProvider {
	p := &MetadataProvider{
		ops:        DefaultOps{},
		descriptor: buildDescriptor(),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

func buildDescriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:        ProviderName,
		DisplayName: "Metadata Provider",
		Description: "Returns runtime metadata about the scafctl process and the currently-executing solution. " +
			"Provides the scafctl version, CLI arguments, working directory, entrypoint type (cli/api), " +
			"command path, solution metadata, and platform information (os, arch), and the user's default shell. Requires no inputs.",
		APIVersion: "v1",
		Version:    semver.MustParse(Version),
		Category:   "Core",
		Tags:       []string{"metadata", "solution", "introspection", "runtime", "platform"},
		Capabilities: []provider.Capability{
			provider.CapabilityFrom,
		},
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.ObjectSchema(
				[]string{"version", "args", "cwd", "entrypoint", "command", "solution", "os", "arch", "shell"},
				map[string]*jsonschema.Schema{
					"version": schemahelper.ObjectProp("Build version information", nil, map[string]*jsonschema.Schema{
						"buildVersion": schemahelper.StringProp("Semantic version of the scafctl build"),
						"commit":       schemahelper.StringProp("Git commit hash of the build"),
						"buildTime":    schemahelper.StringProp("Timestamp of the build"),
					}),
					"args":       schemahelper.ArrayProp("Command-line arguments passed to scafctl", schemahelper.WithItems(sdkStringProp("A CLI argument"))),
					"cwd":        schemahelper.StringProp("Current working directory"),
					"entrypoint": schemahelper.StringProp("How scafctl was invoked", schemahelper.WithEnum("cli", "api", "unknown")),
					"command":    schemahelper.StringProp("The command path (e.g. scafctl/run/solution)"),
					"solution": schemahelper.ObjectProp("Metadata about the currently-running solution", nil, map[string]*jsonschema.Schema{
						"name":        schemahelper.StringProp("Solution name"),
						"version":     schemahelper.StringProp("Solution version"),
						"displayName": schemahelper.StringProp("Solution display name"),
						"description": schemahelper.StringProp("Solution description"),
						"category":    schemahelper.StringProp("Solution category"),
						"tags":        schemahelper.ArrayProp("Solution tags", schemahelper.WithItems(sdkStringProp("A tag"))),
						"source":      schemahelper.StringProp("Where the solution was loaded from (file path, catalog reference, or URL)"),
					}),
					"os":    schemahelper.StringProp("Operating system (runtime.GOOS)", schemahelper.WithEnum("aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "js", "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows")),
					"arch":  schemahelper.StringProp("CPU architecture (runtime.GOARCH)", schemahelper.WithEnum("386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le", "mipsle", "ppc64", "ppc64le", "riscv64", "s390x", "wasm")),
					"shell": schemahelper.StringProp("User's shell (from $SHELL on Unix; PSModulePath/parent-process heuristic on Windows; %ComSpec% fallback)"),
				},
			),
		},
		WhatIf: func(_ context.Context, _ any) (string, error) {
			return "Would return runtime metadata (version, args, cwd, entrypoint, command, solution, os, arch, shell)", nil
		},
		Examples: []provider.Example{
			{
				Name:        "Runtime metadata",
				Description: "Return all runtime metadata about the scafctl process and current solution",
				YAML:        "name: runtime-meta\ntype: metadata\nfrom:\n  inputs: {}",
			},
		},
	}
}

func sdkStringProp(desc string) *jsonschema.Schema {
	return schemahelper.StringProp(desc)
}

// Descriptor returns the provider descriptor.
func (p *MetadataProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

// Execute gathers runtime metadata from per-execution context, configured host
// metadata, and runtime environment settings.
func (p *MetadataProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	if input != nil {
		if _, ok := input.(map[string]any); !ok {
			return nil, fmt.Errorf("%s: expected map[string]any, got %T", ProviderName, input)
		}
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("executing provider", "provider", ProviderName)

	host := p.effectiveHost(ctx)
	isAPI := runmode.FromContext(ctx) == runmode.API

	version := map[string]any{
		"buildVersion": host.BuildVersion,
		"commit":       host.Commit,
		"buildTime":    host.BuildTime,
	}

	args := slices.Clone(host.Args)
	if args == nil || isAPI {
		if isAPI {
			args = []string{}
		} else {
			args = slices.Clone(os.Args)
		}
	}

	cwd := resolveCWD(ctx, isAPI)

	entrypoint := host.Entrypoint
	if entrypoint == "" {
		if isAPI {
			entrypoint = "api"
		} else {
			entrypoint = "unknown"
		}
	}

	command := host.Command
	shell := ""
	if isAPI {
		command = ""
	} else {
		shell = p.detectShell()
	}

	result := map[string]any{
		"version":    version,
		"args":       args,
		"cwd":        cwd,
		"entrypoint": entrypoint,
		"command":    command,
		"solution":   solutionData(ctx, host),
		"os":         runtime.GOOS,
		"arch":       runtime.GOARCH,
		"shell":      shell,
	}

	lgr.V(1).Info("provider completed", "provider", ProviderName)
	return &provider.Output{Data: result}, nil
}

func resolveCWD(ctx context.Context, isAPI bool) string {
	if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		return cwd
	}
	if solDir, ok := provider.SolutionDirectoryFromContext(ctx); ok && solDir != "" {
		return solDir
	}
	if isAPI {
		return ""
	}
	cwd, _ := os.Getwd()
	return cwd
}

func (p *MetadataProvider) effectiveHost(ctx context.Context) HostMetadata {
	if execSettings, ok := provider.ExecutionSettingsFromContext(ctx); ok {
		if host, parsed := parseHostSettings(execSettings); parsed {
			return host
		}
	}
	if sdkSettings, ok := sdkprovider.SettingsFromContext(ctx); ok {
		if host, parsed := parseHostSettings(sdkSettings); parsed {
			return host
		}
	}
	if !p.host.isEmpty() {
		return p.host
	}
	if runParams, ok := settings.FromContext(ctx); ok && runParams != nil {
		return hostFromRunSettings(ctx, runParams)
	}
	return p.host
}

func parseHostSettings(rawSettings map[string]json.RawMessage) (HostMetadata, bool) {
	raw, ok := rawSettings[ProviderName]
	if !ok {
		return HostMetadata{}, false
	}
	var host HostMetadata
	if err := json.Unmarshal(raw, &host); err != nil {
		return HostMetadata{}, false
	}
	if host.isEmpty() {
		return HostMetadata{}, false
	}
	return host, true
}

func hostFromRunSettings(ctx context.Context, runParams *settings.Run) HostMetadata {
	isAPI := runmode.FromContext(ctx) == runmode.API
	entrypoint := "unknown"
	switch {
	case isAPI || runParams.EntryPointSettings.FromAPI:
		entrypoint = "api"
	case runParams.EntryPointSettings.FromCli || runParams.BinaryName != "":
		entrypoint = "cli"
	}

	var args []string
	var cmdLine string
	if !isAPI && runParams.EntryPointSettings.FromCli {
		args = os.Args
		cmdLine = strings.Join(os.Args, " ")
	}

	return HostMetadata{
		BuildVersion: settings.VersionInformation.BuildVersion,
		Commit:       settings.VersionInformation.Commit,
		BuildTime:    settings.VersionInformation.BuildTime,
		Entrypoint:   entrypoint,
		Command:      cmdLine,
		Args:         args,
	}
}

func cloneNonNilTags(tags []string) []string {
	if len(tags) == 0 {
		return []string{}
	}
	return slices.Clone(tags)
}

func solutionData(ctx context.Context, host HostMetadata) map[string]any {
	if meta, ok := provider.SolutionMetadataFromContext(ctx); ok && meta != nil &&
		(meta.Name != "" || meta.Version != "") {
		return map[string]any{
			"name":        meta.Name,
			"version":     meta.Version,
			"displayName": meta.DisplayName,
			"description": meta.Description,
			"category":    meta.Category,
			"tags":        cloneNonNilTags(meta.Tags),
			"source":      meta.Source,
		}
	}

	sol := host.Solution
	if sol.Name != "" || sol.Version != "" {
		return map[string]any{
			"name":        sol.Name,
			"version":     sol.Version,
			"displayName": sol.DisplayName,
			"description": sol.Description,
			"category":    sol.Category,
			"tags":        cloneNonNilTags(sol.Tags),
			"source":      sol.Source,
		}
	}

	return map[string]any{}
}

// detectShell returns the base name of the user's shell.
func (p *MetadataProvider) detectShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return filepath.Base(shell)
	}

	if p.ops.GOOS() == "windows" {
		if os.Getenv("PSModulePath") != "" {
			return p.detectPowerShellVariant()
		}
	}

	if comspec := os.Getenv("ComSpec"); comspec != "" {
		return filepath.Base(comspec)
	}
	return ""
}

func (p *MetadataProvider) detectPowerShellVariant() string {
	name := p.ops.ParentProcessName()
	if name == "" {
		return "pwsh"
	}

	base := filepath.Base(name)
	base = strings.TrimSuffix(base, ".exe")
	switch base {
	case "powershell":
		return "powershell"
	case "pwsh":
		return "pwsh"
	}

	return "pwsh"
}
