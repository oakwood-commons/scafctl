// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package ociprovider implements the built-in oci provider for daemonless
// OCI image and artifact operations using go-containerregistry.
package ociprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/google/go-containerregistry/pkg/v1/validate"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
)

const (
	// ProviderName is the unique identifier for this provider.
	ProviderName = "oci"
	// Version is the semantic version of this provider.
	Version = "1.0.0"
)

// Operations supported by the OCI provider.
const (
	OpDigest       = "digest"
	OpManifest     = "manifest"
	OpLs           = "ls"
	OpCatalog      = "catalog"
	OpPull         = "pull"
	OpPush         = "push"
	OpPushArtifact = "push-artifact"
	OpCopy         = "copy"
	OpAppend       = "append"
	OpMutate       = "mutate"
	OpConfig       = "config"
	OpTag          = "tag"
	OpIndex        = "index"
	OpValidate     = "validate"
	OpBlob         = "blob"
	OpExport       = "export"
	OpFlatten      = "flatten"
	OpRebase       = "rebase"
	OpDelete       = "delete"
)

// Option configures OCIProvider.
type Option func(*OCIProvider)

// WithOps injects a custom Ops implementation for unit testing.
func WithOps(ops Ops) Option {
	return func(p *OCIProvider) {
		p.ociOps = ops
	}
}

// WithSettings sets static provider settings (registry credentials, auth handler, insecure).
func WithSettings(s Settings) Option {
	return func(p *OCIProvider) {
		p.settings = s
	}
}

// OCIProvider implements provider.Provider for daemonless OCI image and artifact operations.
type OCIProvider struct {
	ociOps     Ops
	settings   Settings
	descriptor *provider.Descriptor
}

// New creates a new built-in oci provider.
func New(opts ...Option) *OCIProvider {
	p := &OCIProvider{}
	for _, opt := range opts {
		opt(p)
	}
	p.descriptor = buildDescriptor(p)
	return p
}

// UsesDynamicHostCredentials signals executors to wrap output streams up front
// because registry credentials and tokens are tracked dynamically during Execute.
func (p *OCIProvider) UsesDynamicHostCredentials() bool {
	return true
}

// ConfigureSettings updates the provider's static settings from host configuration.
func (p *OCIProvider) ConfigureSettings(binaryName string, rawSettings map[string]json.RawMessage) {
	p.settings.BinaryName = sanitizeBinaryName(binaryName)
	applyRawSettings(&p.settings, rawSettings)
}

func (p *OCIProvider) ops() Ops {
	if p.ociOps != nil {
		return p.ociOps
	}
	return defaultOps{}
}

// Descriptor returns the provider descriptor.
func (p *OCIProvider) Descriptor() *provider.Descriptor {
	return p.descriptor
}

func buildDescriptor(p *OCIProvider) *provider.Descriptor {
	return &provider.Descriptor{
		Name:        ProviderName,
		DisplayName: "OCI Image Provider",
		Description: "Daemonless OCI image and artifact operations using go-containerregistry",
		APIVersion:  "v1",
		Version:     semver.MustParse(Version),
		Category:    "container",
		Tags:        []string{"oci", "container", "image", "artifact", "registry"},
		Capabilities: []provider.Capability{
			provider.CapabilityFrom,
			provider.CapabilityAction,
		},
		WriteOperations: []string{
			OpPull, OpPush, OpPushArtifact, OpCopy, OpAppend, OpMutate,
			OpTag, OpIndex, OpExport, OpFlatten, OpRebase, OpDelete,
		},
		SensitiveFields: []string{"password"},
		Schema:          buildInputSchema(),
		OutputSchemas:   buildOutputSchemas(),
		Examples:        buildExamples(),
		WhatIf: func(ctx context.Context, input any) (string, error) {
			inputs, ok := input.(map[string]any)
			if !ok {
				return "Would perform no operation (invalid input)", nil
			}
			return p.DescribeWhatIf(ctx, inputs)
		},
	}
}

// Execute runs the requested OCI operation.
func (p *OCIProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}
	ctx, sc := withSecretCollector(ctx)

	inputs, ok := input.(map[string]any)
	if !ok || inputs == nil {
		return nil, fmt.Errorf("%s: expected map[string]any input, got %T", ProviderName, input)
	}

	op, _ := inputs["operation"].(string)
	if op == "" {
		return nil, fmt.Errorf("required field \"operation\" is missing")
	}

	if provider.DryRunFromContext(ctx) {
		out, err := p.executeDryRun(ctx, op, inputs)
		if err != nil {
			return nil, redact.DisplayError(err, sc.snapshot(), tracker)
		}
		return scrubOutput(tracker, sc.snapshot(), out), nil
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("executing provider", "provider", ProviderName, "operation", op)

	cfg := p.effectiveSettings(ctx)
	if cfg.Password != "" {
		trackSecret(ctx, cfg.Password)
	}

	var (
		out *provider.Output
		err error
	)
	switch op {
	case OpDigest:
		out, err = p.executeDigest(ctx, cfg, inputs)
	case OpManifest:
		out, err = p.executeManifest(ctx, cfg, inputs)
	case OpLs:
		out, err = p.executeLs(ctx, cfg, inputs)
	case OpCatalog:
		out, err = p.executeCatalog(ctx, cfg, inputs)
	case OpPull:
		out, err = p.executePull(ctx, cfg, inputs)
	case OpPush:
		out, err = p.executePush(ctx, cfg, inputs)
	case OpPushArtifact:
		out, err = p.executePushArtifact(ctx, cfg, inputs)
	case OpCopy:
		out, err = p.executeCopy(ctx, cfg, inputs)
	case OpConfig:
		out, err = p.executeConfig(ctx, cfg, inputs)
	case OpTag:
		out, err = p.executeTag(ctx, cfg, inputs)
	case OpAppend:
		out, err = p.executeAppend(ctx, cfg, inputs)
	case OpMutate:
		out, err = p.executeMutate(ctx, cfg, inputs)
	case OpIndex:
		out, err = p.executeIndex(ctx, cfg, inputs)
	case OpValidate:
		out, err = p.executeValidate(ctx, cfg, inputs)
	case OpBlob:
		out, err = p.executeBlob(ctx, cfg, inputs)
	case OpExport:
		out, err = p.executeExport(ctx, cfg, inputs)
	case OpFlatten:
		out, err = p.executeFlatten(ctx, cfg, inputs)
	case OpRebase:
		out, err = p.executeRebase(ctx, cfg, inputs)
	case OpDelete:
		out, err = p.executeDelete(ctx, cfg, inputs)
	default:
		return nil, fmt.Errorf("unknown operation: %s", op)
	}

	if err != nil {
		return nil, redact.DisplayError(err, sc.snapshot(), tracker)
	}
	lgr.V(1).Info("provider completed", "provider", ProviderName, "operation", op)
	return scrubOutput(tracker, sc.snapshot(), out), nil
}

func scrubOutput(tracker *redact.Tracker, sensitive []any, out *provider.Output) *provider.Output {
	if out == nil || (len(sensitive) == 0 && (tracker == nil || tracker.Count() == 0)) {
		return out
	}
	cp := *out
	if cp.Warnings != nil {
		if masked, ok := redact.DisplayAny(cp.Warnings, sensitive, tracker).([]string); ok {
			cp.Warnings = masked
		}
	}
	if cp.Metadata != nil {
		if masked, ok := redact.DisplayAny(cp.Metadata, sensitive, tracker).(map[string]any); ok {
			cp.Metadata = masked
		}
	}
	if dataMap, ok := cp.Data.(map[string]any); ok {
		if errText, hasErr := dataMap["error"].(string); hasErr && errText != "" {
			if masked, ok := redact.DisplayAny(errText, sensitive, tracker).(string); ok && masked != errText {
				cloned := maps.Clone(dataMap)
				cloned["error"] = masked
				cp.Data = cloned
			}
		}
	}
	return &cp
}

// DescribeWhatIf returns a human-readable description of what the provider would do
// without performing network, filesystem, or process mutations.
func (p *OCIProvider) DescribeWhatIf(_ context.Context, input map[string]any) (string, error) {
	if input == nil {
		return "Would perform no operation (nil input)", nil
	}

	op, _ := input["operation"].(string)
	ref, _ := input["ref"].(string)
	src, _ := input["src"].(string)
	dst, _ := input["dst"].(string)
	repository, _ := input["repository"].(string)
	registryStr, _ := input["registry"].(string)
	localPath, _ := input["path"].(string)

	switch op {
	case OpDigest:
		return fmt.Sprintf("Would get digest for %s", ref), nil
	case OpManifest:
		return fmt.Sprintf("Would get manifest for %s", ref), nil
	case OpLs:
		return fmt.Sprintf("Would list tags in %s", repository), nil
	case OpCatalog:
		return fmt.Sprintf("Would list repositories in %s", registryStr), nil
	case OpPull:
		return fmt.Sprintf("Would pull %s to %s", ref, localPath), nil
	case OpPush:
		return fmt.Sprintf("Would push %s from %s", ref, localPath), nil
	case OpPushArtifact:
		artifactType, _ := input["artifact_type"].(string)
		return fmt.Sprintf("Would push OCI 1.1 artifact to %s (artifactType %s, %d raw layer(s))",
			ref, artifactType, countArtifactLayers(input)), nil
	case OpCopy:
		plat, _, perr := parseCopyPlatform(input)
		if perr != nil {
			return "", perr
		}
		msg := fmt.Sprintf("Would copy %s to %s", src, dst)
		if plat != nil {
			msg += fmt.Sprintf(" (platform %s)", plat)
		} else {
			msg += " (full content, blobs first)"
		}
		skip, serr := wantSkip(input)
		if serr != nil {
			return "", serr
		}
		if skip {
			msg += ", skipping if destination digest already matches"
		}
		preserve, prerr := wantPreserveReferrers(input)
		if prerr != nil {
			return "", prerr
		}
		if preserve {
			msg += ", preserving referrers/signatures"
		}
		return msg, nil
	case OpAppend:
		msg := fmt.Sprintf("Would append layer(s) to %s", ref)
		output, _ := input["output"].(string)
		if output != "" {
			msg += fmt.Sprintf(" -> %s", output)
		} else if dst != "" && dst != ref {
			msg = fmt.Sprintf("Would append layer(s) to %s -> %s", ref, dst)
		}
		if lr, _ := input["layer_root"].(string); lr != "" {
			msg += fmt.Sprintf(" (layer_root: %s)", lr)
		}
		return msg, nil
	case OpMutate:
		if tag, hasTag := input["tag"]; hasTag {
			if tagStr, _ := tag.(string); tagStr != "" {
				if _, hasDst := input["dst"]; !hasDst {
					return "ERROR: mutate does not use \"tag\" to set the destination; use \"dst\" instead", nil
				}
			}
		}
		parts := []string{"Would mutate"}
		if n := countLayers(input); n > 0 {
			parts = append(parts, fmt.Sprintf("(append %d layer(s))", n))
		}
		parts = append(parts, ref)
		output, _ := input["output"].(string)
		if output != "" {
			parts = append(parts, "->", output)
		} else if dst != "" && dst != ref {
			parts = append(parts, "->", dst)
		}
		return strings.Join(parts, " "), nil
	case OpIndex:
		n := countManifests(input)
		return fmt.Sprintf("Would create multi-arch index %s with %d manifest(s)", ref, n), nil
	case OpConfig:
		return fmt.Sprintf("Would get config for %s", ref), nil
	case OpTag:
		newTag, _ := input["tag"].(string)
		return fmt.Sprintf("Would tag %s as %s", ref, newTag), nil
	case OpValidate:
		return fmt.Sprintf("Would validate image integrity for %s", ref), nil
	case OpBlob:
		digest, _ := input["digest"].(string)
		return fmt.Sprintf("Would read blob %s from %s", digest, ref), nil
	case OpExport:
		return fmt.Sprintf("Would export filesystem of %s to %s", ref, localPath), nil
	case OpFlatten:
		return fmt.Sprintf("Would flatten %s into a single layer", ref), nil
	case OpRebase:
		oldBase, _ := input["old_base"].(string)
		newBase, _ := input["new_base"].(string)
		return fmt.Sprintf("Would rebase %s from %s onto %s", ref, oldBase, newBase), nil
	case OpDelete:
		return fmt.Sprintf("Would delete %s from registry", ref), nil
	default:
		return fmt.Sprintf("Would perform unknown operation %q", op), nil
	}
}

func (p *OCIProvider) executeDryRun(ctx context.Context, op string, input map[string]any) (*provider.Output, error) {
	if !isKnownOperation(op) {
		return nil, fmt.Errorf("unknown operation: %s", op)
	}

	if runmode.FromContext(ctx) == runmode.API {
		if err := validateDryRunLocalPaths(ctx, op, input); err != nil {
			return nil, err
		}
	}

	msg, err := p.DescribeWhatIf(ctx, input)
	if err != nil {
		return nil, err
	}

	ref, _ := input["ref"].(string)
	src, _ := input["src"].(string)
	dst, _ := input["dst"].(string)
	repository, _ := input["repository"].(string)
	registryStr, _ := input["registry"].(string)
	localPath, _ := input["path"].(string)

	data := map[string]any{
		"success": true,
	}
	if ref != "" {
		data["ref"] = ref
	}
	if src != "" {
		data["src"] = src
	}
	if dst != "" {
		data["dst"] = dst
	}
	if repository != "" {
		data["repository"] = repository
	}
	if registryStr != "" {
		data["registry"] = registryStr
	}
	if localPath != "" {
		data["path"] = localPath
	}

	return &provider.Output{
		Data: data,
		Metadata: map[string]any{
			"dryRun": true,
			"whatIf": msg,
		},
	}, nil
}

func validateDryRunLocalPaths(ctx context.Context, op string, input map[string]any) error {
	switch op {
	case OpPull, OpExport:
		if p, _ := input["path"].(string); p != "" {
			if _, err := resolveLocalTarget(ctx, p, false); err != nil {
				return err
			}
		}
	case OpPush:
		if p, _ := input["path"].(string); p != "" {
			if _, err := resolveLocalTarget(ctx, p, true); err != nil {
				return err
			}
		}
	case OpBlob:
		if p, _ := input["path"].(string); p != "" {
			if err := checkBlobWriteMode(ctx); err != nil {
				return err
			}
			if _, err := resolveLocalTarget(ctx, p, false); err != nil {
				return err
			}
		}
	case OpAppend, OpMutate:
		if _, has := input["layers"]; has {
			if layerPaths, err := getStringSlice(input, "layers"); err == nil {
				for _, lp := range layerPaths {
					if _, rerr := resolveLocalTarget(ctx, lp, true); rerr != nil {
						return rerr
					}
				}
			}
		}
		if out, _ := input["output"].(string); out != "" {
			if _, err := resolveLocalTarget(ctx, out, false); err != nil {
				return err
			}
		}
	case OpPushArtifact:
		if cp, _ := input["config_path"].(string); cp != "" {
			if _, err := resolveLocalTarget(ctx, cp, true); err != nil {
				return err
			}
		}
		if raw, ok := input["artifact_layers"].([]any); ok {
			for _, item := range raw {
				if m, ok := item.(map[string]any); ok {
					if lp, _ := m["path"].(string); lp != "" {
						if _, err := resolveLocalTarget(ctx, lp, true); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

func isKnownOperation(op string) bool {
	switch op {
	case OpDigest, OpManifest, OpLs, OpCatalog, OpPull, OpPush, OpPushArtifact,
		OpCopy, OpAppend, OpMutate, OpConfig, OpTag, OpIndex, OpValidate,
		OpBlob, OpExport, OpFlatten, OpRebase, OpDelete:
		return true
	default:
		return false
	}
}

// resolveLocalTarget resolves and validates a local filesystem path, retaining
// the matched API sandbox root so subsequent reads, writes, and traversals stay
// pinned to that root via os.Root.
func resolveLocalTarget(ctx context.Context, rawPath string, readOnly bool) (localTarget, error) {
	if rawPath == "" {
		return localTarget{}, fmt.Errorf("local path must not be empty")
	}
	if runmode.FromContext(ctx) == runmode.API {
		matchedRoot, resolved, err := provider.ResolveAPISandboxDirTarget(ctx, rawPath, "", readOnly, false)
		if err != nil {
			return localTarget{}, err
		}
		rel, err := filepath.Rel(matchedRoot, resolved)
		if err != nil {
			return localTarget{}, fmt.Errorf("computing sandbox-relative path for %q: %w", rawPath, err)
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return localTarget{}, fmt.Errorf("path %q escapes the API server workspace sandbox", rawPath)
		}
		return localTarget{
			absPath:     resolved,
			sandboxRoot: matchedRoot,
			relPath:     rel,
		}, nil
	}
	var resolved string
	var err error
	if readOnly {
		resolved, err = provider.AbsFromContext(ctx, rawPath)
	} else {
		resolved, err = provider.ResolvePath(ctx, rawPath)
	}
	if err != nil {
		return localTarget{}, err
	}
	return localTarget{absPath: resolved}, nil
}

func checkBlobWriteMode(ctx context.Context) error {
	if execMode, ok := provider.ExecutionModeFromContext(ctx); ok && execMode != provider.CapabilityAction {
		return fmt.Errorf("blob \"path\" writes a file to disk and requires %q capability, not %q",
			provider.CapabilityAction, execMode)
	}
	return nil
}

func (p *OCIProvider) getKeychain(ctx context.Context, cfg Settings) authn.Keychain {
	return buildKeychain(ctx, p.ops(), cfg)
}

func (p *OCIProvider) remoteOptions(ctx context.Context, cfg Settings, opts ...remote.Option) []remote.Option {
	rt := p.ops().Transport(ctx)
	if rt == nil {
		rt = remote.DefaultTransport
	}
	base := []remote.Option{
		remote.WithAuthFromKeychain(p.getKeychain(ctx, cfg)),
		remote.WithContext(ctx),
		remote.WithTransport(newTrackingRoundTripper(ctx, rt)),
	}
	return slices.Concat(base, opts)
}

func parseReference(cfg Settings, ref string) (name.Reference, error) {
	var opts []name.Option
	if cfg.Insecure {
		opts = append(opts, name.Insecure)
	}
	parsed, err := name.ParseReference(ref, opts...)
	if err != nil {
		if strings.Contains(ref, "+") {
			return nil, fmt.Errorf("parsing reference %q: tags cannot contain '+' (try replacing with '-'): %w", ref, err)
		}
		return nil, fmt.Errorf("parsing reference %q: %w", ref, err)
	}
	return parsed, nil
}

func isUnsupported(err error) bool {
	if err == nil {
		return false
	}
	var terr *transport.Error
	if errors.As(err, &terr) {
		for _, diag := range terr.Errors {
			if diag.Code == transport.UnsupportedErrorCode {
				return true
			}
		}
	}
	return strings.Contains(err.Error(), "UNSUPPORTED")
}

func parsePlatform(s string) (*v1.Platform, error) {
	parts := strings.SplitN(s, "/", 3)
	if len(parts) < 2 {
		return nil, fmt.Errorf("invalid platform %q: expected os/arch", s)
	}
	if parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("invalid platform %q: os and arch must be non-empty", s)
	}
	platform := &v1.Platform{
		OS:           parts[0],
		Architecture: parts[1],
	}
	if len(parts) == 3 {
		if parts[2] == "" {
			return nil, fmt.Errorf("invalid platform %q: variant must be non-empty when provided", s)
		}
		platform.Variant = parts[2]
	}
	return platform, nil
}

func platformOption(input map[string]any) ([]remote.Option, error) {
	platformStr, _ := input["platform"].(string)
	if platformStr == "" {
		return nil, nil
	}
	plat, err := parsePlatform(platformStr)
	if err != nil {
		return nil, err
	}
	return []remote.Option{remote.WithPlatform(*plat)}, nil
}

func isScratch(ref string) bool {
	return ref == "scratch"
}

func newScratchImage() (v1.Image, error) {
	return mutate.MediaType(empty.Image, types.OCIManifestSchema1), nil
}

func (p *OCIProvider) resolveBaseImage(ctx context.Context, cfg Settings, input map[string]any, ref string) (v1.Image, error) {
	if isScratch(ref) {
		return newScratchImage()
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	platOpts, err := platformOption(input)
	if err != nil {
		return nil, err
	}

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg, platOpts...)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching image %q", ref), err)
	}

	img, err := desc.Image()
	if err != nil {
		return nil, fmt.Errorf("resolving image %q: %w", ref, err)
	}

	return img, nil
}

func resolveDestination(cfg Settings, ref string, input map[string]any) (string, name.Reference, error) {
	dstStr := ref
	if rawDst, hasDst := input["dst"]; hasDst {
		dst, ok := rawDst.(string)
		if !ok {
			return "", nil, fmt.Errorf("field \"dst\": expected string, got %T", rawDst)
		}
		if dst == "" {
			return "", nil, fmt.Errorf("field \"dst\": must be non-empty")
		}
		dstStr = dst
	}

	if isScratch(ref) && dstStr == ref {
		return "", nil, fmt.Errorf("\"dst\" is required when ref is \"scratch\"")
	}

	dstRef, err := parseReference(cfg, dstStr)
	if err != nil {
		return "", nil, err
	}

	return dstStr, dstRef, nil
}

func requireString(input map[string]any, field string) (string, error) {
	v, _ := input[field].(string)
	if v == "" {
		return "", fmt.Errorf("required field %q is missing or empty", field)
	}
	return v, nil
}

func (p *OCIProvider) executeDigest(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching descriptor for %q", ref), err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success":   true,
			"digest":    desc.Digest.String(),
			"size":      desc.Size,
			"mediaType": string(desc.MediaType),
		},
	}, nil
}

func (p *OCIProvider) executeManifest(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching manifest for %q", ref), err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success":   true,
			"digest":    desc.Digest.String(),
			"size":      desc.Size,
			"mediaType": string(desc.MediaType),
			"manifest":  string(desc.Manifest),
		},
	}, nil
}

func (p *OCIProvider) executeLs(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	repository, err := requireString(input, "repository")
	if err != nil {
		return nil, err
	}

	var nameOpts []name.Option
	if cfg.Insecure {
		nameOpts = append(nameOpts, name.Insecure)
	}
	repo, err := name.NewRepository(repository, nameOpts...)
	if err != nil {
		return nil, fmt.Errorf("parsing repository %q: %w", repository, err)
	}

	tags, err := remote.List(repo, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("listing tags for %q", repository), err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success":    true,
			"repository": repository,
			"tags":       tags,
		},
	}, nil
}

func (p *OCIProvider) executeCatalog(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	registryStr, err := requireString(input, "registry")
	if err != nil {
		return nil, err
	}

	var nameOpts []name.Option
	if cfg.Insecure {
		nameOpts = append(nameOpts, name.Insecure)
	}
	reg, err := name.NewRegistry(registryStr, nameOpts...)
	if err != nil {
		return nil, fmt.Errorf("parsing registry %q: %w", registryStr, err)
	}

	repos, err := remote.Catalog(ctx, reg, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("listing catalog for %q", registryStr), err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success":      true,
			"registry":     registryStr,
			"repositories": repos,
		},
	}, nil
}

func (p *OCIProvider) executePull(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	rawPath, err := requireString(input, "path")
	if err != nil {
		return nil, err
	}

	target, err := resolveLocalTarget(ctx, rawPath, false)
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	platOpts, err := platformOption(input)
	if err != nil {
		return nil, err
	}

	retryOpts, err := parseRetry(input)
	if err != nil {
		return nil, err
	}

	getOpts := slices.Concat(platOpts, retryOpts)

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg, getOpts...)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("pull: fetching image %q", ref), err)
	}

	img, err := desc.Image()
	if err != nil {
		return nil, fmt.Errorf("resolving image %q: %w", ref, err)
	}

	tag, ok := imgRef.(name.Tag)
	if !ok {
		tag = imgRef.Context().Tag("pulled")
	}

	if err := writeTarballTarget(target, tag, img); err != nil {
		return nil, fmt.Errorf("writing tarball to %q: %w", rawPath, err)
	}

	digest, err := img.Digest()
	if err != nil {
		return nil, fmt.Errorf("getting digest: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"ref":     ref,
			"digest":  digest.String(),
			"path":    target.absPath,
		},
	}, nil
}

func (p *OCIProvider) executePush(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	rawPath, err := requireString(input, "path")
	if err != nil {
		return nil, err
	}

	target, err := resolveLocalTarget(ctx, rawPath, true)
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	img, err := tarball.Image(func() (io.ReadCloser, error) {
		return openReadTarget(target)
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("reading tarball from %q: %w", rawPath, err)
	}

	retryOpts, err := parseRetry(input)
	if err != nil {
		return nil, err
	}

	if err := remote.Write(imgRef, img, p.remoteOptions(ctx, cfg, retryOpts...)...); err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("push: writing image to %q", ref), err)
	}

	digest, err := img.Digest()
	if err != nil {
		return nil, fmt.Errorf("getting digest: %w", err)
	}

	size, err := img.Size()
	if err != nil {
		return nil, fmt.Errorf("getting size: %w", err)
	}

	mediaType := ""
	if mt, mtErr := img.MediaType(); mtErr == nil {
		mediaType = string(mt)
	}

	return &provider.Output{
		Data: map[string]any{
			"success":   true,
			"ref":       ref,
			"digest":    digest.String(),
			"size":      size,
			"mediaType": mediaType,
		},
	}, nil
}

func (p *OCIProvider) executeCopy(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	src, err := requireString(input, "src")
	if err != nil {
		return nil, err
	}

	dst, err := requireString(input, "dst")
	if err != nil {
		return nil, err
	}

	srcRef, err := parseReference(cfg, src)
	if err != nil {
		return nil, err
	}

	dstRef, err := parseReference(cfg, dst)
	if err != nil {
		return nil, err
	}

	plat, _, err := parseCopyPlatform(input)
	if err != nil {
		return nil, err
	}

	retryOpts, err := parseRetry(input)
	if err != nil {
		return nil, err
	}
	opts := p.remoteOptions(ctx, cfg, retryOpts...)

	getOpts := opts
	if plat != nil {
		narrowed := append(slices.Clone(retryOpts), remote.WithPlatform(*plat))
		getOpts = p.remoteOptions(ctx, cfg, narrowed...)
	}
	desc, err := remote.Get(srcRef, getOpts...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("copy: fetching source %q", src), err)
	}

	finalDigest := desc.Digest.String()
	finalSize := desc.Size
	finalMediaType := string(desc.MediaType)

	var narrowedImg v1.Image
	if plat != nil {
		narrowedImg, err = desc.Image()
		if err != nil {
			return nil, fmt.Errorf("copy: resolving %s image for %q: %w", plat, src, err)
		}
		if d, derr := narrowedImg.Digest(); derr == nil {
			finalDigest = d.String()
		}
		if s, serr := narrowedImg.Size(); serr == nil {
			finalSize = s
		}
		if mt, mterr := narrowedImg.MediaType(); mterr == nil {
			finalMediaType = string(mt)
		}
	}

	skip, err := wantSkip(input)
	if err != nil {
		return nil, err
	}
	var warnings []string
	skipped := false
	if skip {
		if existing, herr := remote.Head(dstRef, opts...); herr == nil && existing.Digest.String() == finalDigest {
			complete, cerr := p.destinationComplete(ctx, dstRef, plat, narrowedImg, desc, opts)
			if cerr != nil {
				warnings = append(warnings, fmt.Sprintf("skip verification failed, performing full copy: %v", cerr))
			}
			skipped = complete
		}
	}

	if !skipped {
		switch {
		case plat != nil:
			if werr := remote.Write(dstRef, narrowedImg, opts...); werr != nil {
				return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("copy: writing image to %q", dst), werr)
			}
		case desc.MediaType.IsIndex():
			idx, ierr := desc.ImageIndex()
			if ierr != nil {
				return nil, fmt.Errorf("copy: resolving index for %q: %w", src, ierr)
			}
			if werr := remote.WriteIndex(dstRef, idx, opts...); werr != nil {
				return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("copy: writing index to %q", dst), werr)
			}
		case desc.MediaType.IsImage():
			img, ierr := desc.Image()
			if ierr != nil {
				return nil, fmt.Errorf("copy: resolving image for %q: %w", src, ierr)
			}
			if werr := remote.Write(dstRef, img, opts...); werr != nil {
				return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("copy: writing image to %q", dst), werr)
			}
		default:
			if werr := remote.Put(dstRef, desc, opts...); werr != nil {
				return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("copy: writing manifest to %q", dst), werr)
			}
		}
	}

	data := map[string]any{
		"success":         true,
		"skipped":         skipped,
		"src":             src,
		"dst":             dst,
		"ref":             dst,
		"digest":          finalDigest,
		"size":            finalSize,
		"mediaType":       finalMediaType,
		"referrersCopied": 0,
	}

	preserve, err := wantPreserveReferrers(input)
	if err != nil {
		return nil, err
	}
	if preserve {
		n, rerr := p.copyReferrers(ctx, cfg.BinaryName, srcRef, dstRef, finalDigest, opts)
		data["referrersCopied"] = n
		if rerr != nil {
			warnings = append(warnings, fmt.Sprintf("referrers preservation incomplete: %v", rerr))
		}
	}

	return &provider.Output{
		Warnings: warnings,
		Data:     data,
	}, nil
}

func (p *OCIProvider) executeConfig(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching descriptor for %q", ref), err)
	}

	var digest v1.Hash
	var mediaType types.MediaType
	var configBytes []byte

	if desc.MediaType.IsIndex() {
		idx, ierr := desc.ImageIndex()
		if ierr != nil {
			return nil, fmt.Errorf("reading index %q: %w", ref, ierr)
		}
		digest, err = idx.Digest()
		if err != nil {
			return nil, fmt.Errorf("getting index digest: %w", err)
		}
		mediaType, err = idx.MediaType()
		if err != nil {
			return nil, fmt.Errorf("getting index mediaType: %w", err)
		}
		configBytes, err = idx.RawManifest()
		if err != nil {
			return nil, fmt.Errorf("getting index manifest: %w", err)
		}
	} else {
		img, ierr := desc.Image()
		if ierr != nil {
			return nil, fmt.Errorf("reading image %q: %w", ref, ierr)
		}
		digest, err = img.Digest()
		if err != nil {
			return nil, fmt.Errorf("getting image digest: %w", err)
		}
		mediaType, err = img.MediaType()
		if err != nil {
			return nil, fmt.Errorf("getting image mediaType: %w", err)
		}
		configBytes, err = img.RawConfigFile()
		if err != nil {
			return nil, fmt.Errorf("getting image config: %w", err)
		}
	}

	return &provider.Output{
		Data: map[string]any{
			"success":   true,
			"ref":       ref,
			"digest":    digest.String(),
			"mediaType": string(mediaType),
			"config":    string(configBytes),
		},
	}, nil
}

func (p *OCIProvider) executeTag(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	newTag, err := requireString(input, "tag")
	if err != nil {
		return nil, err
	}

	srcRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	// Validate the new tag locally before issuing network requests.
	if _, err := parseReference(cfg, srcRef.Context().Tag(newTag).String()); err != nil {
		return nil, fmt.Errorf("invalid tag %q: %w", newTag, err)
	}

	desc, err := remote.Get(srcRef, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching image %q", ref), err)
	}

	dstTag := srcRef.Context().Tag(newTag)
	if err := remote.Tag(dstTag, desc, p.remoteOptions(ctx, cfg)...); err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("tagging %q as %q", ref, newTag), err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"ref":     ref,
			"tag":     dstTag.String(),
			"digest":  desc.Digest.String(),
		},
	}, nil
}

func (p *OCIProvider) executeAppend(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	layerPaths, err := getStringSlice(input, "layers")
	if err != nil {
		return nil, err
	}
	if len(layerPaths) == 0 {
		return nil, fmt.Errorf("at least one layer path is required")
	}

	outputPath, _ := input["output"].(string)
	var outputTarget localTarget
	var dstStr string
	var dstRef name.Reference
	if outputPath != "" {
		outputTarget, err = resolveLocalTarget(ctx, outputPath, false)
		if err != nil {
			return nil, err
		}
	} else {
		var dstErr error
		dstStr, dstRef, dstErr = resolveDestination(cfg, ref, input)
		if dstErr != nil {
			return nil, dstErr
		}
	}

	layerTargets := make([]localTarget, 0, len(layerPaths))
	for _, lp := range layerPaths {
		resolvedTarget, lerr := resolveLocalTarget(ctx, lp, true)
		if lerr != nil {
			return nil, fmt.Errorf("resolving layer path %q: %w", lp, lerr)
		}
		layerTargets = append(layerTargets, resolvedTarget)
	}

	layerRoot, _ := input["layer_root"].(string)
	layerRoot = sanitizeLayerRoot(layerRoot)

	layerMode, err := parseLayerMode(input)
	if err != nil {
		return nil, err
	}

	img, err := p.resolveBaseImage(ctx, cfg, input, ref)
	if err != nil {
		return nil, err
	}

	var warnings []string
	if runtime.GOOS == "windows" && layerMode == nil {
		warnings = append(warnings, "layer_mode is not set; raw files copied from Windows may lack execute permissions in the container. Set layer_mode=\"0755\" for binaries.")
	}

	layers := make([]v1.Layer, 0, len(layerTargets))
	for i, lt := range layerTargets {
		layer, layerErr := layerFromTarget(lt, layerRoot, layerMode)
		if layerErr != nil {
			return nil, fmt.Errorf("creating layer from %q: %w", layerPaths[i], layerErr)
		}
		layers = append(layers, layer)
	}

	newImg, err := mutate.AppendLayers(img, layers...)
	if err != nil {
		return nil, fmt.Errorf("appending layers: %w", err)
	}

	if outputTarget.absPath != "" {
		out, writeErr := writeOutputTarballTarget(cfg, newImg, ref, outputTarget)
		if writeErr != nil {
			return nil, writeErr
		}
		out.Warnings = warnings
		return out, nil
	}

	if err := remote.Write(dstRef, newImg, p.remoteOptions(ctx, cfg)...); err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("pushing appended image to %q", dstStr), err)
	}

	newDigest, err := newImg.Digest()
	if err != nil {
		return nil, fmt.Errorf("getting new digest: %w", err)
	}

	totalSize, err := totalImageSize(newImg)
	if err != nil {
		return nil, fmt.Errorf("getting image size: %w", err)
	}

	return &provider.Output{
		Warnings: warnings,
		Data: map[string]any{
			"success": true,
			"ref":     dstStr,
			"digest":  newDigest.String(),
			"size":    totalSize,
		},
	}, nil
}

func (p *OCIProvider) executeMutate(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	if tag, hasTag := input["tag"]; hasTag {
		if tagStr, _ := tag.(string); tagStr != "" {
			if _, hasDst := input["dst"]; !hasDst {
				return nil, fmt.Errorf("mutate does not use \"tag\" to set the destination; use \"dst\" instead")
			}
		}
	}

	var layerPaths []string
	if _, hasLayers := input["layers"]; hasLayers {
		var layersErr error
		layerPaths, layersErr = getStringSlice(input, "layers")
		if layersErr != nil {
			return nil, layersErr
		}
	}

	layerMode, err := parseLayerMode(input)
	if err != nil {
		return nil, err
	}

	outputPath, _ := input["output"].(string)
	var outputTarget localTarget
	var dstStr string
	var dstRef name.Reference
	if outputPath != "" {
		outputTarget, err = resolveLocalTarget(ctx, outputPath, false)
		if err != nil {
			return nil, err
		}
	} else {
		var dstErr error
		dstStr, dstRef, dstErr = resolveDestination(cfg, ref, input)
		if dstErr != nil {
			return nil, dstErr
		}
	}

	layerTargets := make([]localTarget, 0, len(layerPaths))
	for _, lp := range layerPaths {
		resolvedTarget, lerr := resolveLocalTarget(ctx, lp, true)
		if lerr != nil {
			return nil, fmt.Errorf("resolving layer path %q: %w", lp, lerr)
		}
		layerTargets = append(layerTargets, resolvedTarget)
	}

	imgCfg := mergeConvenienceConfig(input)
	_, hasAnnotations := input["annotations"]
	if len(imgCfg) == 0 && len(layerTargets) == 0 && !hasAnnotations {
		return nil, fmt.Errorf("mutate requires at least one of: config fields, convenience inputs (entrypoint, cmd, user, workdir, env, labels, exposed_ports, set_platform), layers, or annotations")
	}

	img, err := p.resolveBaseImage(ctx, cfg, input, ref)
	if err != nil {
		return nil, err
	}

	var warnings []string
	if runtime.GOOS == "windows" && layerMode == nil && len(layerTargets) > 0 {
		warnings = append(warnings, "layer_mode is not set; raw files copied from Windows may lack execute permissions in the container. Set layer_mode=\"0755\" for binaries.")
	}

	if len(layerTargets) > 0 {
		layerRoot, _ := input["layer_root"].(string)
		layerRoot = sanitizeLayerRoot(layerRoot)
		layers := make([]v1.Layer, 0, len(layerTargets))
		for i, lt := range layerTargets {
			layer, layerErr := layerFromTarget(lt, layerRoot, layerMode)
			if layerErr != nil {
				return nil, fmt.Errorf("creating layer from %q: %w", layerPaths[i], layerErr)
			}
			layers = append(layers, layer)
		}
		img, err = mutate.AppendLayers(img, layers...)
		if err != nil {
			return nil, fmt.Errorf("appending layers: %w", err)
		}
	}

	if len(imgCfg) > 0 {
		cfgFile, cfgErr := img.ConfigFile()
		if cfgErr != nil {
			return nil, fmt.Errorf("reading image config: %w", cfgErr)
		}

		if cfgErr := applyConfigMutations(cfgFile, imgCfg); cfgErr != nil {
			return nil, fmt.Errorf("invalid config mutation: %w", cfgErr)
		}

		img, err = mutate.ConfigFile(img, cfgFile)
		if err != nil {
			return nil, fmt.Errorf("applying config mutations: %w", err)
		}
	}

	if rawAnns, hasAnns := input["annotations"]; hasAnns {
		var annErr error
		img, annErr = applyAnnotations(img, rawAnns)
		if annErr != nil {
			return nil, annErr
		}
	}

	if outputTarget.absPath != "" {
		out, writeErr := writeOutputTarballTarget(cfg, img, ref, outputTarget)
		if writeErr != nil {
			return nil, writeErr
		}
		out.Warnings = warnings
		return out, nil
	}

	if err := remote.Write(dstRef, img, p.remoteOptions(ctx, cfg)...); err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("pushing mutated image to %q", dstStr), err)
	}

	newDigest, err := img.Digest()
	if err != nil {
		return nil, fmt.Errorf("getting new digest: %w", err)
	}

	totalSize, err := totalImageSize(img)
	if err != nil {
		return nil, fmt.Errorf("getting image size: %w", err)
	}

	return &provider.Output{
		Warnings: warnings,
		Data: map[string]any{
			"success": true,
			"ref":     dstStr,
			"digest":  newDigest.String(),
			"size":    totalSize,
		},
	}, nil
}

func applyAnnotations(img v1.Image, rawAnns any) (v1.Image, error) {
	annMap, err := coerceStringMap(rawAnns)
	if err != nil {
		return nil, fmt.Errorf("field \"annotations\": %w", err)
	}
	annotated := mutate.Annotations(img, annMap)
	annotatedImg, ok := annotated.(v1.Image)
	if !ok {
		return nil, fmt.Errorf("applying annotations: unexpected result type")
	}
	return annotatedImg, nil
}

func writeTarballTarget(target localTarget, tag name.Tag, img v1.Image) error {
	f, cleanup, err := openWriteTarget(target)
	if err != nil {
		return err
	}
	writeErr := tarball.Write(tag, img, f)
	closeErr := cleanup()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func writeOutputTarball(cfg Settings, img v1.Image, ref, outputPath string) (*provider.Output, error) {
	return writeOutputTarballTarget(cfg, img, ref, localTarget{absPath: outputPath})
}

func writeOutputTarballTarget(cfg Settings, img v1.Image, ref string, target localTarget) (*provider.Output, error) {
	newDigest, err := img.Digest()
	if err != nil {
		return nil, fmt.Errorf("getting digest: %w", err)
	}

	parsed, parseErr := parseReference(cfg, ref)
	if parseErr != nil {
		parsed, _ = name.ParseReference("localhost/mutated:latest")
	}
	tagRef, ok := parsed.(name.Tag)
	if !ok {
		tagRef = parsed.Context().Tag("mutated")
	}

	if err := writeTarballTarget(target, tagRef, img); err != nil {
		return nil, fmt.Errorf("writing image to %q: %w", target.absPath, err)
	}

	newSize, err := totalImageSize(img)
	if err != nil {
		return nil, fmt.Errorf("getting size: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"path":    target.absPath,
			"digest":  newDigest.String(),
			"size":    newSize,
		},
	}, nil
}

func (p *OCIProvider) executeValidate(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching descriptor for %q", ref), err)
	}

	allValid := true
	var validationErr string
	var digest v1.Hash
	var mediaType types.MediaType
	var layerCount int

	if desc.MediaType.IsIndex() {
		idx, ierr := desc.ImageIndex()
		if ierr != nil {
			return nil, fmt.Errorf("reading index %q: %w", ref, ierr)
		}
		if vErr := validateIndex(idx); vErr != nil {
			return &provider.Output{ //nolint:nilerr // validation failures are returned in structured output data
				Data: map[string]any{
					"success": false,
					"ref":     ref,
					"error":   vErr.Error(),
				},
			}, nil
		}
		digest, err = idx.Digest()
		if err != nil {
			allValid = false
			validationErr = fmt.Sprintf("getting index digest: %v", err)
		}
		mediaType, err = idx.MediaType()
		if err != nil {
			allValid = false
			if validationErr == "" {
				validationErr = fmt.Sprintf("getting index media type: %v", err)
			}
		}
		layerCount = 0

		if _, mErr := idx.IndexManifest(); mErr != nil {
			allValid = false
			if validationErr == "" {
				validationErr = fmt.Sprintf("reading index manifest: %v", mErr)
			}
		}
	} else {
		img, ierr := desc.Image()
		if ierr != nil {
			return nil, fmt.Errorf("reading image %q: %w", ref, ierr)
		}

		if vErr := validateImage(img); vErr != nil {
			return &provider.Output{ //nolint:nilerr // validation failures are returned in structured output data
				Data: map[string]any{
					"success": false,
					"ref":     ref,
					"error":   vErr.Error(),
				},
			}, nil
		}

		digest, err = img.Digest()
		if err != nil {
			allValid = false
			validationErr = fmt.Sprintf("getting image digest: %v", err)
		}
		mediaType, err = img.MediaType()
		if err != nil {
			allValid = false
			if validationErr == "" {
				validationErr = fmt.Sprintf("getting image media type: %v", err)
			}
		}
		layers, lerr := img.Layers()
		if lerr != nil {
			allValid = false
			if validationErr == "" {
				validationErr = fmt.Sprintf("getting image layers: %v", lerr)
			}
		}
		layerCount = len(layers)
	}

	result := map[string]any{
		"success":    allValid,
		"ref":        ref,
		"digest":     digest.String(),
		"mediaType":  string(mediaType),
		"layerCount": layerCount,
	}
	if validationErr != "" {
		result["error"] = validationErr
	}

	return &provider.Output{Data: result}, nil
}

func (p *OCIProvider) executeBlob(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	digestStr, err := requireString(input, "digest")
	if err != nil {
		return nil, err
	}

	var writeTarget localTarget
	if rawPath, _ := input["path"].(string); rawPath != "" {
		if modeErr := checkBlobWriteMode(ctx); modeErr != nil {
			return nil, modeErr
		}
		writeTarget, err = resolveLocalTarget(ctx, rawPath, false)
		if err != nil {
			return nil, err
		}
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	blobRef := imgRef.Context().Digest(digestStr)

	layer, err := remote.Layer(blobRef, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching blob %q from %q", digestStr, ref), err)
	}

	size, err := layer.Size()
	if err != nil {
		return nil, fmt.Errorf("getting blob size: %w", err)
	}

	mediaType, err := layer.MediaType()
	if err != nil {
		return nil, fmt.Errorf("getting blob media type: %w", err)
	}

	if writeTarget.absPath != "" {
		rc, err := layer.Compressed()
		if err != nil {
			return nil, fmt.Errorf("reading blob: %w", err)
		}
		defer func() { _ = rc.Close() }()

		f, cleanup, err := openWriteTarget(writeTarget)
		if err != nil {
			return nil, fmt.Errorf("creating blob file %q: %w", writeTarget.absPath, err)
		}

		_, copyErr := io.Copy(f, rc)
		closeErr := cleanup()
		if copyErr != nil {
			return nil, fmt.Errorf("writing blob to %q: %w", writeTarget.absPath, copyErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("closing blob file %q: %w", writeTarget.absPath, closeErr)
		}
	}

	return &provider.Output{
		Data: map[string]any{
			"success":   true,
			"ref":       ref,
			"digest":    digestStr,
			"size":      size,
			"mediaType": string(mediaType),
		},
	}, nil
}

func (p *OCIProvider) executeExport(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	rawPath, err := requireString(input, "path")
	if err != nil {
		return nil, err
	}

	target, err := resolveLocalTarget(ctx, rawPath, false)
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	platOpts, err := platformOption(input)
	if err != nil {
		return nil, err
	}

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg, platOpts...)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching image %q", ref), err)
	}

	img, err := desc.Image()
	if err != nil {
		return nil, fmt.Errorf("resolving image %q: %w", ref, err)
	}

	rc := mutate.Extract(img)
	defer func() { _ = rc.Close() }()

	f, cleanup, err := openWriteTarget(target)
	if err != nil {
		return nil, fmt.Errorf("creating output file %q: %w", rawPath, err)
	}

	written, copyErr := io.Copy(f, rc)
	closeErr := cleanup()
	if copyErr != nil {
		return nil, fmt.Errorf("exporting filesystem to %q: %w", rawPath, copyErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("closing output file %q: %w", rawPath, closeErr)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"ref":     ref,
			"path":    target.absPath,
			"size":    written,
		},
	}, nil
}

func (p *OCIProvider) executeFlatten(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	platOpts, err := platformOption(input)
	if err != nil {
		return nil, err
	}

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg, platOpts...)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching image %q", ref), err)
	}

	img, err := desc.Image()
	if err != nil {
		return nil, fmt.Errorf("resolving image %q: %w", ref, err)
	}

	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return mutate.Extract(img), nil
	})
	if err != nil {
		return nil, fmt.Errorf("creating flattened layer: %w", err)
	}

	base, err := newScratchImage()
	if err != nil {
		return nil, fmt.Errorf("creating scratch image: %w", err)
	}

	flatImg, err := mutate.AppendLayers(base, layer)
	if err != nil {
		return nil, fmt.Errorf("appending flattened layer: %w", err)
	}

	// Preserve runtime config fields while letting mutate.AppendLayers keep
	// matching RootFS.DiffIDs and History for the single flattened layer.
	srcCfg, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("reading original config: %w", err)
	}
	flatCfg, err := flatImg.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("reading flattened config: %w", err)
	}
	flatCfg.Config = srcCfg.Config
	flatCfg.OS = srcCfg.OS
	flatCfg.Architecture = srcCfg.Architecture
	flatCfg.Variant = srcCfg.Variant
	flatCfg.OSVersion = srcCfg.OSVersion
	flatCfg.OSFeatures = srcCfg.OSFeatures
	flatCfg.Author = srcCfg.Author
	flatImg, err = mutate.ConfigFile(flatImg, flatCfg)
	if err != nil {
		return nil, fmt.Errorf("applying original config: %w", err)
	}

	dstStr, dstRef, err := resolveDestination(cfg, ref, input)
	if err != nil {
		return nil, err
	}

	if err := remote.Write(dstRef, flatImg, p.remoteOptions(ctx, cfg)...); err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("pushing flattened image to %q", dstStr), err)
	}

	newDigest, err := flatImg.Digest()
	if err != nil {
		return nil, fmt.Errorf("getting digest: %w", err)
	}

	newSize, err := flatImg.Size()
	if err != nil {
		return nil, fmt.Errorf("getting size: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"ref":     dstStr,
			"digest":  newDigest.String(),
			"size":    newSize,
		},
	}, nil
}

func (p *OCIProvider) executeRebase(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	oldBaseRef, err := requireString(input, "old_base")
	if err != nil {
		return nil, err
	}

	newBaseRef, err := requireString(input, "new_base")
	if err != nil {
		return nil, err
	}

	origRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}
	oldRef, err := parseReference(cfg, oldBaseRef)
	if err != nil {
		return nil, err
	}
	newRef, err := parseReference(cfg, newBaseRef)
	if err != nil {
		return nil, err
	}

	opts := p.remoteOptions(ctx, cfg)

	origDesc, err := remote.Get(origRef, opts...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching original image %q", ref), err)
	}
	origImg, err := origDesc.Image()
	if err != nil {
		return nil, fmt.Errorf("resolving original image %q: %w", ref, err)
	}

	oldDesc, err := remote.Get(oldRef, opts...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching old base %q", oldBaseRef), err)
	}
	oldImg, err := oldDesc.Image()
	if err != nil {
		return nil, fmt.Errorf("resolving old base %q: %w", oldBaseRef, err)
	}

	newDesc, err := remote.Get(newRef, opts...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching new base %q", newBaseRef), err)
	}
	newImg, err := newDesc.Image()
	if err != nil {
		return nil, fmt.Errorf("resolving new base %q: %w", newBaseRef, err)
	}

	rebasedImg, err := mutate.Rebase(origImg, oldImg, newImg)
	if err != nil {
		return nil, fmt.Errorf("rebasing image: %w", err)
	}

	dstStr, dstRef, err := resolveDestination(cfg, ref, input)
	if err != nil {
		return nil, err
	}

	if err := remote.Write(dstRef, rebasedImg, p.remoteOptions(ctx, cfg)...); err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("pushing rebased image to %q", dstStr), err)
	}

	newDigest, err := rebasedImg.Digest()
	if err != nil {
		return nil, fmt.Errorf("getting digest: %w", err)
	}

	newSize, err := rebasedImg.Size()
	if err != nil {
		return nil, fmt.Errorf("getting size: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"ref":     dstStr,
			"digest":  newDigest.String(),
			"size":    newSize,
		},
	}, nil
}

func (p *OCIProvider) executeDelete(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	imgRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	deleteErr := remote.Delete(imgRef, p.remoteOptions(ctx, cfg)...)
	if deleteErr == nil {
		return &provider.Output{
			Data: map[string]any{
				"success": true,
				"ref":     ref,
			},
		}, nil
	}

	if !isUnsupported(deleteErr) {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("deleting %q", ref), deleteErr)
	}

	desc, err := remote.Get(imgRef, p.remoteOptions(ctx, cfg)...)
	if err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("resolving %q for digest-based delete", ref), err)
	}

	digestRef := imgRef.Context().Digest(desc.Digest.String())
	if err := remote.Delete(digestRef, p.remoteOptions(ctx, cfg)...); err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("deleting %q by digest", ref), err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"ref":     ref,
			"digest":  desc.Digest.String(),
		},
	}, nil
}

func (p *OCIProvider) executeIndex(ctx context.Context, cfg Settings, input map[string]any) (*provider.Output, error) {
	ref, err := requireString(input, "ref")
	if err != nil {
		return nil, err
	}

	idxRef, err := parseReference(cfg, ref)
	if err != nil {
		return nil, err
	}

	manifests, err := getManifestEntries(input)
	if err != nil {
		return nil, err
	}

	idx := v1.ImageIndex(empty.Index)

	for _, entry := range manifests {
		entryRef, perr := parseReference(cfg, entry.ref)
		if perr != nil {
			return nil, perr
		}

		desc, gerr := remote.Get(entryRef, p.remoteOptions(ctx, cfg)...)
		if gerr != nil {
			return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("fetching manifest %q", entry.ref), gerr)
		}

		img, ierr := desc.Image()
		if ierr != nil {
			return nil, fmt.Errorf("resolving image %q: %w", entry.ref, ierr)
		}

		platform, rerr := resolveEntryPlatform(entry, img)
		if rerr != nil {
			return nil, rerr
		}

		add := mutate.IndexAddendum{
			Add: img,
			Descriptor: v1.Descriptor{
				Platform: platform,
			},
		}

		idx = mutate.AppendManifests(idx, add)
	}

	if err := remote.WriteIndex(idxRef, idx, p.remoteOptions(ctx, cfg)...); err != nil {
		return nil, mapRegistryError(cfg.BinaryName, fmt.Sprintf("pushing index to %q", ref), err)
	}

	digest, err := idx.Digest()
	if err != nil {
		return nil, fmt.Errorf("getting index digest: %w", err)
	}

	mediaType, err := idx.MediaType()
	if err != nil {
		return nil, fmt.Errorf("getting index media type: %w", err)
	}

	return &provider.Output{
		Data: map[string]any{
			"success":   true,
			"ref":       ref,
			"digest":    digest.String(),
			"mediaType": string(mediaType),
		},
	}, nil
}

type manifestEntry struct {
	ref      string
	platform string
}

func getManifestEntries(input map[string]any) ([]manifestEntry, error) {
	raw, ok := input["manifests"]
	if !ok {
		return nil, fmt.Errorf("required field \"manifests\" is missing")
	}

	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("field \"manifests\": expected array, got %T", raw)
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("field \"manifests\": at least one manifest entry is required")
	}

	entries := make([]manifestEntry, 0, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("manifests[%d]: expected object, got %T", i, item)
		}

		ref, _ := m["ref"].(string)
		if ref == "" {
			return nil, fmt.Errorf("manifests[%d]: required field \"ref\" is missing or empty", i)
		}

		platform, _ := m["platform"].(string)
		entries = append(entries, manifestEntry{ref: ref, platform: platform})
	}

	return entries, nil
}

func resolveEntryPlatform(entry manifestEntry, img v1.Image) (*v1.Platform, error) {
	if entry.platform != "" {
		p, err := parsePlatform(entry.platform)
		if err != nil {
			return nil, fmt.Errorf("manifest %q: %w", entry.ref, err)
		}
		return p, nil
	}

	cfgFile, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("manifest %q: reading config to detect platform: %w", entry.ref, err)
	}

	if cfgFile.OS == "" || cfgFile.Architecture == "" {
		return nil, fmt.Errorf("manifest %q: platform not specified and image config lacks os/architecture", entry.ref)
	}

	return &v1.Platform{
		OS:           cfgFile.OS,
		Architecture: cfgFile.Architecture,
		Variant:      cfgFile.Variant,
	}, nil
}

func countManifests(input map[string]any) int {
	raw, ok := input["manifests"]
	if !ok {
		return 0
	}
	items, ok := raw.([]any)
	if !ok {
		return 0
	}
	return len(items)
}

func getStringSlice(input map[string]any, field string) ([]string, error) {
	raw, ok := input[field]
	if !ok {
		return nil, fmt.Errorf("required field %q is missing", field)
	}

	switch v := raw.(type) {
	case []string:
		return v, nil
	case []any:
		result := make([]string, 0, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("field %q[%d]: expected string, got %T", field, i, item)
			}
			result = append(result, s)
		}
		return result, nil
	default:
		return nil, fmt.Errorf("field %q: expected array, got %T", field, raw)
	}
}

func layerFromTarget(target localTarget, layerRoot string, mode *os.FileMode) (v1.Layer, error) {
	fi, err := statTarget(target)
	if err != nil {
		return nil, fmt.Errorf("stat %q: %w", target.absPath, err)
	}

	if fi.IsDir() {
		opener := func() (io.ReadCloser, error) {
			pr, pw := io.Pipe()
			go func() {
				pw.CloseWithError(writeTarDirTarget(pw, target, layerRoot, mode))
			}()
			return pr, nil
		}
		return tarball.LayerFromOpener(opener)
	}

	if isTarFile(target.absPath) {
		if layerRoot != "" || mode != nil {
			opener := func() (io.ReadCloser, error) {
				pr, pw := io.Pipe()
				go func() {
					pw.CloseWithError(rewriteTarTarget(pw, target, layerRoot, mode))
				}()
				return pr, nil
			}
			return tarball.LayerFromOpener(opener)
		}
		return tarball.LayerFromOpener(func() (io.ReadCloser, error) {
			return openReadTarget(target)
		})
	}

	destName := filepath.Base(target.absPath)
	if layerRoot != "" {
		destName = filepath.ToSlash(filepath.Join(layerRoot, destName))
	}
	opener := func() (io.ReadCloser, error) {
		pr, pw := io.Pipe()
		go func() {
			pw.CloseWithError(writeSingleFileTarTarget(pw, target, destName, fi, mode))
		}()
		return pr, nil
	}
	return tarball.LayerFromOpener(opener)
}

func parseLayerMode(input map[string]any) (*os.FileMode, error) {
	raw, ok := input["layer_mode"]
	if !ok {
		return nil, nil
	}

	const maxMode = 0o7777
	var mode int64
	switch v := raw.(type) {
	case string:
		if v == "" {
			return nil, nil
		}
		n, err := strconv.ParseUint(v, 0, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid layer_mode %q: expected an octal string such as \"0755\"", v)
		}
		if n > maxMode {
			return nil, fmt.Errorf("layer_mode %d (0o%o) is out of range; must be between 0 and 0o7777 (4095)", n, n)
		}
		fm := os.FileMode(n)
		return &fm, nil
	case int:
		mode = int64(v)
	case int32:
		mode = int64(v)
	case int64:
		mode = v
	case uint:
		if v > maxMode {
			return nil, fmt.Errorf("layer_mode %d (0o%o) is out of range; must be between 0 and 0o7777 (4095)", v, v)
		}
		fm := os.FileMode(v)
		return &fm, nil
	case uint32:
		if v > maxMode {
			return nil, fmt.Errorf("layer_mode %d (0o%o) is out of range; must be between 0 and 0o7777 (4095)", v, v)
		}
		fm := os.FileMode(v)
		return &fm, nil
	case uint64:
		if v > maxMode {
			return nil, fmt.Errorf("layer_mode %d (0o%o) is out of range; must be between 0 and 0o7777 (4095)", v, v)
		}
		fm := os.FileMode(v)
		return &fm, nil
	case float64:
		if v != float64(int64(v)) {
			return nil, fmt.Errorf("layer_mode must be a whole number, got %v", v)
		}
		mode = int64(v)
	default:
		return nil, fmt.Errorf("layer_mode must be a string (e.g., \"0755\") or integer, got %T", raw)
	}

	if mode < 0 || mode > maxMode {
		return nil, fmt.Errorf("layer_mode %d (0o%o) is out of range; must be between 0 and 0o7777 (4095)", mode, mode)
	}
	fm := os.FileMode(mode)
	return &fm, nil
}

func mergeConvenienceConfig(input map[string]any) map[string]any {
	cfg, _ := input["config"].(map[string]any)

	convenience := map[string]any{}
	for _, key := range []string{"entrypoint", "cmd", "user", "workdir", "env", "labels", "exposed_ports", "set_platform"} {
		if v, exists := input[key]; exists {
			convenience[key] = v
		}
	}

	if cfg == nil && len(convenience) == 0 {
		return nil
	}

	merged := make(map[string]any, len(cfg))
	for k, v := range cfg {
		merged[k] = v
	}
	for k, v := range convenience {
		merged[k] = v
	}
	return merged
}

func applyConfigMutations(cfgFile *v1.ConfigFile, cfg map[string]any) error {
	if v, exists := cfg["env"]; exists {
		env, err := coerceEnv(v)
		if err != nil {
			return fmt.Errorf("field \"env\": %w", err)
		}
		cfgFile.Config.Env = env
	}
	if v, exists := cfg["entrypoint"]; exists {
		entrypoint, ok := coerceStringOrSlice(v)
		if !ok {
			return fmt.Errorf("field \"entrypoint\": expected string or array of strings")
		}
		cfgFile.Config.Entrypoint = entrypoint
	}
	if v, exists := cfg["cmd"]; exists {
		cmd, ok := coerceStringOrSlice(v)
		if !ok {
			return fmt.Errorf("field \"cmd\": expected string or array of strings")
		}
		cfgFile.Config.Cmd = cmd
	}
	if rawUser, exists := cfg["user"]; exists {
		user, ok := rawUser.(string)
		if !ok {
			return fmt.Errorf("field \"user\": expected string")
		}
		cfgFile.Config.User = user
	}
	if rawWorkdir, exists := cfg["workdir"]; exists {
		workdir, ok := rawWorkdir.(string)
		if !ok {
			return fmt.Errorf("field \"workdir\": expected string")
		}
		cfgFile.Config.WorkingDir = workdir
	}
	if v, exists := cfg["labels"]; exists {
		labels, err := coerceStringMap(v)
		if err != nil {
			return fmt.Errorf("field \"labels\": %w", err)
		}
		if cfgFile.Config.Labels == nil {
			cfgFile.Config.Labels = make(map[string]string)
		}
		for k, val := range labels {
			cfgFile.Config.Labels[k] = val
		}
	}
	if v, exists := cfg["exposed_ports"]; exists {
		ports, ok := getStringSliceFromAny(v)
		if !ok {
			return fmt.Errorf("field \"exposed_ports\": expected array of strings")
		}
		if cfgFile.Config.ExposedPorts == nil {
			cfgFile.Config.ExposedPorts = make(map[string]struct{})
		}
		for _, port := range ports {
			cfgFile.Config.ExposedPorts[port] = struct{}{}
		}
	}
	if v, exists := cfg["set_platform"]; exists {
		platStr, ok := v.(string)
		if !ok {
			return fmt.Errorf("field \"set_platform\": expected string")
		}
		plat, err := parsePlatform(platStr)
		if err != nil {
			return fmt.Errorf("field \"set_platform\": %w", err)
		}
		cfgFile.OS = plat.OS
		cfgFile.Architecture = plat.Architecture
		cfgFile.Variant = plat.Variant
	}
	return nil
}

func getStringSliceFromAny(v any) ([]string, bool) {
	if v == nil {
		return nil, false
	}
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		result := make([]string, 0, len(s))
		for _, item := range s {
			str, ok := item.(string)
			if !ok {
				return nil, false
			}
			result = append(result, str)
		}
		return result, true
	default:
		return nil, false
	}
}

func coerceStringOrSlice(v any) ([]string, bool) {
	if s, ok := v.(string); ok {
		return []string{s}, true
	}
	return getStringSliceFromAny(v)
}

func coerceEnv(v any) ([]string, error) {
	if s, ok := v.(string); ok {
		parts := strings.Split(s, ",")
		result := make([]string, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if !strings.Contains(part, "=") {
				return nil, fmt.Errorf("env entry %q must be in KEY=VALUE format", part)
			}
			result = append(result, part)
		}
		return result, nil
	}
	if m, ok := v.(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		result := make([]string, 0, len(m))
		for _, k := range keys {
			result = append(result, fmt.Sprintf("%s=%v", k, m[k]))
		}
		return result, nil
	}
	env, ok := getStringSliceFromAny(v)
	if !ok {
		return nil, fmt.Errorf("expected array of strings or map of key-value pairs")
	}
	return env, nil
}

func sanitizeLayerRoot(root string) string {
	cleaned := path.Clean(strings.TrimLeft(root, "/"))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return cleaned
}

func coerceStringMap(v any) (map[string]string, error) {
	switch val := v.(type) {
	case map[string]any:
		m := make(map[string]string, len(val))
		for k, item := range val {
			m[k] = fmt.Sprintf("%v", item)
		}
		return m, nil
	case string:
		m := make(map[string]string)
		for _, part := range strings.Split(val, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			k, itemVal, ok := strings.Cut(part, "=")
			if !ok {
				return nil, fmt.Errorf("entry %q must be in key=value format", part)
			}
			m[strings.TrimSpace(k)] = strings.TrimSpace(itemVal)
		}
		return m, nil
	default:
		return nil, fmt.Errorf("expected object or comma-separated key=value string, got %T", v)
	}
}

func countLayers(input map[string]any) int {
	raw, ok := input["layers"]
	if !ok {
		return 0
	}
	switch v := raw.(type) {
	case []any:
		return len(v)
	case []string:
		return len(v)
	default:
		return 0
	}
}

func validateImage(img v1.Image) error {
	return validate.Image(img)
}

func validateIndex(idx v1.ImageIndex) error {
	return validate.Index(idx)
}

func stringOrArraySchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Description: description,
		OneOf: []*jsonschema.Schema{
			schemahelper.StringProp("single value"),
			schemahelper.ArrayProp("list of values", schemahelper.WithItems(schemahelper.StringProp("element"))),
		},
	}
}

func stringArrayOrMapSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Description: description,
		OneOf: []*jsonschema.Schema{
			schemahelper.StringProp("comma-separated KEY=value pairs"),
			schemahelper.ArrayProp("array of VAR=value strings", schemahelper.WithItems(schemahelper.StringProp("VAR=value"))),
			schemahelper.ObjectProp("map of key-value pairs", nil, nil),
		},
	}
}

func stringOrMapSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Description: description,
		OneOf: []*jsonschema.Schema{
			schemahelper.StringProp("comma-separated key=value pairs"),
			sdkObjectProp("map of key-value pairs", nil, nil),
		},
	}
}

func sdkObjectProp(desc string, required []string, props map[string]*jsonschema.Schema, opts ...schemahelper.PropOption) *jsonschema.Schema {
	return schemahelper.ObjectProp(desc, required, props, opts...)
}

func buildInputSchema() *jsonschema.Schema {
	return schemahelper.ObjectSchema(
		[]string{"operation"},
		map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp(
				"The operation to perform",
				schemahelper.WithEnum(
					OpDigest, OpManifest, OpConfig, OpLs, OpCatalog,
					OpPull, OpPush, OpPushArtifact, OpCopy, OpAppend, OpMutate, OpTag, OpIndex,
					OpValidate, OpBlob, OpExport, OpFlatten, OpRebase, OpDelete,
				),
			),
			"ref": schemahelper.StringProp(
				"Image reference (e.g., ghcr.io/org/repo:tag). Use \"scratch\" for an empty base image in append/mutate operations",
				schemahelper.WithExample("ghcr.io/myorg/myapp:latest"),
			),
			"src": schemahelper.StringProp(
				"Source image reference for copy operations",
				schemahelper.WithExample("ghcr.io/myorg/myapp:v1"),
			),
			"dst": schemahelper.StringProp(
				"Destination image reference to push the result to (copy, mutate, append, flatten, rebase). Defaults to ref if omitted. Required when ref is \"scratch\". Ignored when output is set (local tarball)",
				schemahelper.WithExample("ecr.io/myorg/myapp:v1"),
			),
			"repository": schemahelper.StringProp(
				"Repository path for ls operation (e.g., ghcr.io/org/repo)",
				schemahelper.WithExample("ghcr.io/myorg/myapp"),
			),
			"registry": schemahelper.StringProp(
				"Registry hostname for catalog operation",
				schemahelper.WithExample("ghcr.io"),
			),
			"path": schemahelper.StringProp(
				"Local file path for pull/push/export/blob operations",
				schemahelper.WithExample("./image.tar"),
			),
			"platform": schemahelper.StringProp(
				"Target platform (os/arch[/variant]) for pull, append, and mutate on multi-arch images. "+
					"For copy, selects a single arch from a multi-arch index; use \"all\" (the default) to copy the full index",
				schemahelper.WithExample("linux/amd64"),
			),
			"skipIfExists": schemahelper.BoolProp(
				"For copy: skip the write when the destination already holds the same content (digest compare). Makes repeated mirrors fast and cheap",
			),
			"force": schemahelper.BoolProp(
				"For copy: set to false as the inverse of skipIfExists (force=false means skip when the destination digest already matches)",
			),
			"preserveReferrers": schemahelper.BoolProp(
				"For copy: also mirror referrers (cosign signatures, attestations, SBOMs) attached to the source. Defaults to true",
			),
			"retry": schemahelper.AnyProp(
				"Retry tuning for registry operations (pull/push/copy). Accepts true to enable defaults, an integer " +
					"attempt count, or a map {attempts: int, backoff: \"1s\", maxBackoff: \"30s\"}. Defaults retry 408/429/5xx responses",
			),
			"layers": schemahelper.ArrayProp(
				"Layer paths to append (files, directories, or tarballs); supported in append and mutate operations",
				schemahelper.WithItems(schemahelper.StringProp("Layer file path")),
			),
			"layer_root": schemahelper.StringProp(
				"Destination prefix path for appended layers inside the container (e.g., /usr/local/bin). "+
					"Raw files and directories are placed under this path",
				schemahelper.WithExample("/home/default"),
			),
			"layer_mode": schemahelper.AnyProp(
				"Unix permission bits to apply to every regular file in appended layers. "+
					"Accepts an octal string (\"0755\") or integer (0755 in YAML becomes 493). "+
					"Required when cross-compiling on Windows because Go's os.FileInfo "+
					"does not set execute bits. When absent, source file permissions are preserved",
				schemahelper.WithExample("0755"),
			),
			"artifact_type": schemahelper.StringProp(
				"Top-level OCI 1.1 artifactType (push-artifact operation, required)",
				schemahelper.WithExample("application/vnd.example.thing.v1"),
			),
			"config_media_type": schemahelper.StringProp(
				"Media type of the config descriptor (push-artifact operation). Required when "+
					"config_path or config_inline is set; otherwise defaults to the OCI empty "+
					"config application/vnd.oci.empty.v1+json",
				schemahelper.WithExample("application/vnd.example.config.v1+json"),
			),
			"config_path": schemahelper.StringProp(
				"File whose raw bytes become the config blob (push-artifact operation; "+
					"mutually exclusive with config_inline)",
				schemahelper.WithExample("./artifact-config.json"),
			),
			"config_inline": schemahelper.StringProp(
				"Inline content for the config blob (push-artifact operation; mutually exclusive "+
					"with config_path). Defaults to the OCI empty config {}",
				schemahelper.WithExample("{\"kind\":\"thing\"}"),
			),
			"artifact_layers": schemahelper.ArrayProp(
				"Raw-file layers for push-artifact. Each blob is the file bytes verbatim "+
					"(no tar, no gzip), so the descriptor digest equals the file's own sha256",
				schemahelper.WithItems(schemahelper.ObjectProp(
					"An artifact layer",
					[]string{"path", "media_type"},
					map[string]*jsonschema.Schema{
						"path":        schemahelper.StringProp("File whose raw bytes become the layer blob"),
						"media_type":  schemahelper.StringProp("Layer descriptor media type", schemahelper.WithExample("application/vnd.example.payload.v1+yaml")),
						"annotations": schemahelper.ObjectProp("Per-layer descriptor annotations (e.g. org.opencontainers.image.title)", nil, nil),
					},
				)),
			),
			"manifests": schemahelper.ArrayProp(
				"List of per-platform images for the index operation",
				schemahelper.WithItems(schemahelper.ObjectProp(
					"A manifest entry",
					[]string{"ref"},
					map[string]*jsonschema.Schema{
						"ref":      schemahelper.StringProp("Image reference to include in the index"),
						"platform": schemahelper.StringProp("Platform in os/arch[/variant] format (auto-detected from image if omitted)"),
					},
				)),
			),
			"config": schemahelper.ObjectProp(
				"Image configuration mutations (alternative to convenience inputs)",
				nil,
				map[string]*jsonschema.Schema{
					"env":        schemahelper.ArrayProp("Environment variables", schemahelper.WithItems(schemahelper.StringProp("VAR=value"))),
					"labels":     schemahelper.ObjectProp("Image labels as key-value map", nil, nil),
					"entrypoint": schemahelper.ArrayProp("Image entrypoint", schemahelper.WithItems(schemahelper.StringProp("entrypoint element"))),
					"cmd":        schemahelper.ArrayProp("Image command", schemahelper.WithItems(schemahelper.StringProp("cmd element"))),
					"user":       schemahelper.StringProp("User to run as"),
					"workdir":    schemahelper.StringProp("Working directory"),
				},
			),
			"entrypoint": stringOrArraySchema(
				"Container entrypoint (convenience; overrides config.entrypoint). Accepts a string or array of strings",
			),
			"cmd": stringOrArraySchema(
				"Container command (convenience; overrides config.cmd). Accepts a string or array of strings",
			),
			"user": schemahelper.StringProp(
				"User to run as (convenience; overrides config.user)",
			),
			"workdir": schemahelper.StringProp(
				"Working directory (convenience; overrides config.workdir)",
			),
			"env": stringArrayOrMapSchema(
				"Environment variables (convenience; overrides config.env). Accepts array of VAR=value strings, a map, or a comma-separated string. Values containing literal commas must use array or map form",
			),
			"labels": stringOrMapSchema(
				"Image labels (convenience; overrides config.labels). Accepts a map or comma-separated key=value string",
			),
			"annotations": stringOrMapSchema(
				"OCI annotations (manifest-level metadata, distinct from Docker labels). Accepts a map or comma-separated key=value string",
			),
			"tag": schemahelper.StringProp(
				"New tag name for the tag operation only (retags an existing image). To set the push destination for mutate/append, use dst instead",
				schemahelper.WithExample("latest"),
			),
			"output": schemahelper.StringProp(
				"Write result to local tarball instead of pushing (append and mutate operations)",
				schemahelper.WithExample("./mutated.tar"),
			),
			"exposed_ports": schemahelper.ArrayProp(
				"Expose container ports (mutate operation, e.g., [\"8080/tcp\", \"443/tcp\"])",
				schemahelper.WithItems(schemahelper.StringProp("port/protocol")),
			),
			"set_platform": schemahelper.StringProp(
				"Set platform os/arch[/variant] on image config (mutate operation)",
				schemahelper.WithExample("linux/amd64"),
			),
			"old_base": schemahelper.StringProp(
				"Old base image reference (rebase operation)",
			),
			"new_base": schemahelper.StringProp(
				"New base image reference (rebase operation)",
			),
			"digest": schemahelper.StringProp(
				"Blob digest to read (blob operation)",
				schemahelper.WithExample("sha256:abc123..."),
			),
		},
	)
}

func buildOutputSchemas() map[provider.Capability]*jsonschema.Schema {
	return map[provider.Capability]*jsonschema.Schema{
		provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"success":         schemahelper.BoolProp("Whether the operation succeeded"),
			"skipped":         schemahelper.BoolProp("Whether the copy was skipped because the destination already matched (skipIfExists)"),
			"digest":          schemahelper.StringProp("Image digest (sha256:...)"),
			"size":            schemahelper.IntProp("Image size in bytes"),
			"mediaType":       schemahelper.StringProp("Manifest media type"),
			"artifactType":    schemahelper.StringProp("Top-level OCI 1.1 artifactType (push-artifact operation)"),
			"layerDigests":    schemahelper.ArrayProp("Raw layer blob digests in manifest order (push-artifact operation)", schemahelper.WithItems(schemahelper.StringProp("sha256:..."))),
			"manifest":        schemahelper.StringProp("Raw manifest JSON (manifest operation)"),
			"tags":            schemahelper.ArrayProp("List of tags (ls operation)", schemahelper.WithItems(schemahelper.StringProp("tag"))),
			"repository":      schemahelper.StringProp("Repository name"),
			"registry":        schemahelper.StringProp("Registry hostname"),
			"repositories":    schemahelper.ArrayProp("List of repositories (catalog operation)", schemahelper.WithItems(schemahelper.StringProp("repository"))),
			"ref":             schemahelper.StringProp("Image reference"),
			"src":             schemahelper.StringProp("Source image reference (copy operation)"),
			"dst":             schemahelper.StringProp("Destination image reference (copy operation)"),
			"path":            schemahelper.StringProp("Local file path (pull/export/output operations)"),
			"config":          schemahelper.StringProp("Raw image config JSON (config operation)"),
			"tag":             schemahelper.StringProp("Applied tag reference (tag operation)"),
			"layerCount":      schemahelper.IntProp("Number of layers (validate operation)"),
			"referrersCopied": schemahelper.IntProp("Number of referrer manifests (signatures/attestations) mirrored (copy operation)"),
			"error":           schemahelper.StringProp("Validation error message (validate operation)"),
		}),
		provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"success":      schemahelper.BoolProp("Whether the operation succeeded"),
			"digest":       schemahelper.StringProp("Image digest (sha256:...)"),
			"size":         schemahelper.IntProp("Image size in bytes"),
			"mediaType":    schemahelper.StringProp("Manifest media type"),
			"manifest":     schemahelper.StringProp("Raw manifest JSON (manifest operation)"),
			"tags":         schemahelper.ArrayProp("List of tags (ls operation)", schemahelper.WithItems(schemahelper.StringProp("tag"))),
			"repository":   schemahelper.StringProp("Repository name"),
			"registry":     schemahelper.StringProp("Registry hostname"),
			"repositories": schemahelper.ArrayProp("List of repositories (catalog operation)", schemahelper.WithItems(schemahelper.StringProp("repository"))),
			"ref":          schemahelper.StringProp("Image reference"),
			"path":         schemahelper.StringProp("Local file path (pull operation)"),
			"config":       schemahelper.StringProp("Raw image config JSON (config operation)"),
			"layerCount":   schemahelper.IntProp("Number of layers (validate operation)"),
			"error":        schemahelper.StringProp("Validation error message (validate operation)"),
		}),
	}
}

func buildExamples() []provider.Example {
	return []provider.Example{
		{
			Name:        "Get image digest",
			Description: "Resolve the SHA-256 digest of a remote OCI image",
			YAML: `name: image-digest
provider: oci
inputs:
  operation: digest
  ref: ghcr.io/myorg/myapp:latest`,
		},
		{
			Name:        "Copy image across registries",
			Description: "Mirror an image or multi-arch index with referrer preservation",
			YAML: `name: mirror-image
provider: oci
inputs:
  operation: copy
  src: ghcr.io/myorg/myapp:v1
  dst: registry.example.com/myorg/myapp:v1
  skipIfExists: true`,
		},
		{
			Name:        "Build image tarball from scratch",
			Description: "Create an OCI image tarball locally without a container daemon",
			YAML: `name: build-tarball
provider: oci
inputs:
  operation: mutate
  ref: scratch
  entrypoint: ["/app"]
  user: "1001"
  output: ./app.tar`,
		},
	}
}
