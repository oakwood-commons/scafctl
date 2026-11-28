// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Command provider is a minimal provider plugin used by unit tests. It derives
// its default provider name from its executable filename and its default
// semantic version from its cache/parent directory when valid (falling back to
// 1.0.0), with optional SCAFCTL_TEST_PROVIDER_NAME and
// SCAFCTL_TEST_PROVIDER_VERSION environment overrides.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	sdkplugin "github.com/oakwood-commons/scafctl-plugin-sdk/plugin"
	sdkprovider "github.com/oakwood-commons/scafctl-plugin-sdk/provider"
)

var defaultVersion = "1.0.0"

type testProviderPlugin struct{}

func resolvedName() string {
	if n := os.Getenv("SCAFCTL_TEST_PROVIDER_NAME"); n != "" {
		return n
	}
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	base := strings.TrimSuffix(filepath.Base(exe), ".exe")
	if base == "" || base == "provider" {
		return "test-provider"
	}
	return base
}

func resolvedVersion() *semver.Version {
	if v := os.Getenv("SCAFCTL_TEST_PROVIDER_VERSION"); v != "" {
		if parsed, err := semver.NewVersion(v); err == nil {
			return parsed
		}
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Base(filepath.Dir(filepath.Dir(exe)))
		if parsed, parseErr := semver.NewVersion(candidate); parseErr == nil {
			return parsed
		}
	}
	return semver.MustParse(defaultVersion)
}

func (p *testProviderPlugin) GetProviders(_ context.Context) ([]string, error) {
	return []string{resolvedName()}, nil
}

func (p *testProviderPlugin) GetProviderDescriptor(_ context.Context, providerName string) (*sdkprovider.Descriptor, error) {
	name := resolvedName()
	if providerName != name {
		return nil, fmt.Errorf("unknown provider %q", providerName)
	}
	ver := resolvedVersion()
	return &sdkprovider.Descriptor{
		Name:         name,
		DisplayName:  "Test Provider " + name,
		Description:  "Minimal test provider plugin",
		APIVersion:   "v1",
		Version:      ver,
		Category:     "test",
		Capabilities: []sdkprovider.Capability{sdkprovider.CapabilityFrom},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"message": {Type: "string", Description: "Test message input"},
			},
		},
		OutputSchemas: map[sdkprovider.Capability]*jsonschema.Schema{
			sdkprovider.CapabilityFrom: {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"echo":     {Type: "string", Description: "Echoed message"},
					"provider": {Type: "string", Description: "Provider name"},
					"version":  {Type: "string", Description: "Provider version"},
				},
			},
		},
	}, nil
}

func (p *testProviderPlugin) ExecuteProvider(_ context.Context, providerName string, input map[string]any) (*sdkprovider.Output, error) {
	msg, _ := input["message"].(string)
	return &sdkprovider.Output{
		Data: map[string]any{
			"echo":     msg,
			"provider": providerName,
			"version":  resolvedVersion().String(),
		},
	}, nil
}

func (p *testProviderPlugin) DescribeWhatIf(_ context.Context, providerName string, _ map[string]any) (string, error) {
	return fmt.Sprintf("Would execute %s", providerName), nil
}

func (p *testProviderPlugin) ConfigureProvider(_ context.Context, _ string, _ sdkplugin.ProviderConfig) error {
	return nil
}

func (p *testProviderPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(sdkplugin.StreamChunk)) error {
	return sdkplugin.ErrStreamingNotSupported
}

func (p *testProviderPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func (p *testProviderPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}

func main() {
	sdkplugin.Serve(&testProviderPlugin{})
}
