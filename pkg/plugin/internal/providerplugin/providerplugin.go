// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package providerplugin serves in-process providers through the plugin
// interface, so a test can run the same provider the way an external plugin
// process runs it and compare the two.
//
// It exists only to manufacture the second form of a provider for parity
// tests. Nothing in the host uses it, and it is internal to the plugin
// package tree on purpose: the SDK, not scafctl, owns the contract between a
// provider implementation and a plugin server.
//
// The adapter is deliberately plain. Execution forwards to Provider.Execute
// with the context the server built from the request, so whatever the wire
// does not carry is absent here exactly as it is for a real plugin. A built-in
// provider that writes to the IOStreams of its context is served the way a
// plugin must serve it: the streaming call hands it capturing streams and
// relays each write as a stdout or stderr chunk, followed by the result.
package providerplugin

import (
	"context"
	"fmt"
	"sort"

	sdkplugin "github.com/oakwood-commons/scafctl-plugin-sdk/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
)

var _ sdkplugin.ProviderPlugin = (*Adapter)(nil)

// Adapter implements the plugin interface over a fixed set of in-process
// providers, addressed by their descriptor names.
type Adapter struct {
	byName map[string]provider.Provider
	names  []string
}

// New returns an Adapter serving the given providers. A provider named like an
// earlier one replaces it.
func New(providers ...provider.Provider) *Adapter {
	a := &Adapter{byName: make(map[string]provider.Provider, len(providers))}
	for _, p := range providers {
		name := p.Descriptor().Name
		if _, dup := a.byName[name]; !dup {
			a.names = append(a.names, name)
		}
		a.byName[name] = p
	}
	sort.Strings(a.names)
	return a
}

// lookup returns the named provider. A provider whose descriptor sets Decode is
// refused: Decode turns the input map into a typed value inside the host, and
// the wire carries only the map, so serving it would silently change what the
// provider receives.
func (a *Adapter) lookup(name string) (provider.Provider, error) {
	p, ok := a.byName[name]
	if !ok {
		return nil, fmt.Errorf("unknown provider %q", name)
	}
	if p.Descriptor().Decode != nil {
		return nil, fmt.Errorf("provider %q sets Descriptor.Decode, which a plugin cannot carry", name)
	}
	return p, nil
}

// GetProviders returns the served provider names in sorted order.
func (a *Adapter) GetProviders(context.Context) ([]string, error) {
	return append([]string(nil), a.names...), nil
}

// GetProviderDescriptor returns the provider's own descriptor.
func (a *Adapter) GetProviderDescriptor(_ context.Context, name string) (*provider.Descriptor, error) {
	p, err := a.lookup(name)
	if err != nil {
		return nil, err
	}
	return p.Descriptor(), nil
}

// ConfigureProvider accepts and ignores host configuration.
func (a *Adapter) ConfigureProvider(context.Context, string, sdkplugin.ProviderConfig) error {
	return nil
}

// ExecuteProvider runs the provider with the request context and input.
func (a *Adapter) ExecuteProvider(ctx context.Context, name string, input map[string]any) (*provider.Output, error) {
	p, err := a.lookup(name)
	if err != nil {
		return nil, err
	}
	return p.Execute(ctx, input)
}

// ExecuteProviderStream runs the provider with capturing IOStreams and relays
// every write as a stdout or stderr chunk before sending the result. A provider
// that writes nothing produces only the result chunk. A nil result sends no
// result chunk, which the host reads as an empty output. The callback is safe
// for concurrent use, because the SDK's stream forwarder serializes sends, so a
// provider may write to both streams from separate goroutines.
func (a *Adapter) ExecuteProviderStream(ctx context.Context, name string, input map[string]any, cb func(sdkplugin.StreamChunk)) error {
	p, err := a.lookup(name)
	if err != nil {
		return err
	}
	streams := &provider.IOStreams{
		Out:    chunkWriter{emit: cb},
		ErrOut: chunkWriter{emit: cb, stderr: true},
	}
	out, err := p.Execute(provider.WithIOStreams(ctx, streams), input)
	if err != nil {
		return err
	}
	if out != nil {
		cb(sdkplugin.StreamChunk{Result: out})
	}
	return nil
}

// DescribeWhatIf returns the provider's WhatIf text, or an empty string when
// the provider defines none. The input map is passed on as it is, so a nil map
// reaches the provider as a nil map, which is how the host's dry-run report
// passes a step that has no inputs.
func (a *Adapter) DescribeWhatIf(ctx context.Context, name string, input map[string]any) (string, error) {
	p, err := a.lookup(name)
	if err != nil {
		return "", err
	}
	whatIf := p.Descriptor().WhatIf
	if whatIf == nil {
		return "", nil
	}
	return whatIf(ctx, input)
}

// ExtractDependencies returns the provider's own dependency extraction, or nil
// when the provider defines none.
func (a *Adapter) ExtractDependencies(_ context.Context, name string, inputs map[string]any) ([]string, error) {
	p, err := a.lookup(name)
	if err != nil {
		return nil, err
	}
	extract := p.Descriptor().ExtractDependencies
	if extract == nil {
		return nil, nil
	}
	return extract(inputs), nil
}

// StopProvider accepts and ignores a stop request.
func (a *Adapter) StopProvider(context.Context, string) error {
	return nil
}

// chunkWriter turns each Write into one stream chunk.
type chunkWriter struct {
	emit   func(sdkplugin.StreamChunk)
	stderr bool
}

func (w chunkWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b := append([]byte(nil), p...)
	if w.stderr {
		w.emit(sdkplugin.StreamChunk{Stderr: b})
	} else {
		w.emit(sdkplugin.StreamChunk{Stdout: b})
	}
	return len(p), nil
}
