// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// Two numbers decide whether the host and a plugin can talk, and they fail in
// different ways:
//
//   - The go-plugin handshake version (HandshakeConfig, AuthHandlerHandshakeConfig)
//     is announced on the plugin's stdout before any RPC. go-plugin itself refuses
//     a mismatch. The numbers are frozen: changing one breaks every plugin built
//     before the change, so they are never bumped to signal protocol evolution.
//   - The application protocol version travels in the protocol_version field of the
//     Configure RPC. The host sends its own version and reads the one the plugin
//     reports. Fields are only ever added to the schema, which protobuf tolerates
//     in both directions, so this number is a floor below which the host stops
//     supporting a plugin rather than a lockstep requirement.
//
// docs/design/plugin-protocol-contract.md is the authoritative description of the
// resulting compatibility table.

const (
	// MinProviderProtocolVersion is the oldest application protocol version a
	// provider plugin may report and still be loaded.
	MinProviderProtocolVersion int32 = 2

	// MinAuthHandlerProtocolVersion is the oldest application protocol version an
	// auth handler plugin may report and still be loaded.
	MinAuthHandlerProtocolVersion = AuthHandlerPluginProtocolVersion

	// newestProtocolVersion is the newest application protocol version this host
	// implements. A plugin that reports a higher one is accepted. It is the
	// maximum of both constants, not the auth one alone, because every SDK server
	// answers Configure with PluginProtocolVersion, auth handlers included: using
	// each kind's own constant here would make every current auth handler plugin
	// look newer than the host.
	newestProtocolVersion = max(PluginProtocolVersion, AuthHandlerPluginProtocolVersion)
)

// ProtocolVersionError reports a plugin whose application protocol version the
// host does not support, because it is older than the oldest version the host
// still speaks. The host does not use such a plugin. Match it with errors.As.
// It always carries StageHandshake.
type ProtocolVersionError struct {
	// Plugin is the plugin's name, derived from its binary path. It is empty
	// when the host does not know it.
	Plugin string

	// Path is the plugin binary's path. It is empty when the host does not
	// know it.
	Path string

	// Kind is the kind of plugin that reported the version.
	Kind solution.PluginKind

	// Reported is the version the plugin reported.
	Reported int32

	// Min is the oldest version the host accepts for Kind.
	Min int32

	// Newest is the newest version this host implements. Versions above it are
	// accepted; they are not part of the error.
	Newest int32
}

// Error describes the rejection and how to resolve it. The text is matched by
// the error explainer, so keep the two in step.
func (e *ProtocolVersionError) Error() string {
	return fmt.Sprintf("protocol version %d reported by %s is not supported: %s plugins must report version %d or later (this application implements version %d); upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk",
		e.Reported, pluginLabel(e.Plugin, e.Path), kindLabel(e.Kind), e.Min, e.Newest)
}

// HandshakeVersionError reports a plugin whose go-plugin handshake version is
// not the one the host requires for its kind of plugin, so the host and plugin
// could not even start talking. The handshake numbers are fixed per plugin
// kind and never change to signal protocol evolution, so a mismatch means the
// plugin was built for a different plugin generation than this host. Match it
// with errors.As. It always carries StageHandshake.
type HandshakeVersionError struct {
	// Plugin is the plugin's name, derived from its binary path.
	Plugin string

	// Path is the plugin binary's path.
	Path string

	// Kind is the kind of plugin the host was loading.
	Kind solution.PluginKind

	// Reported is the handshake version the plugin announced.
	Reported uint

	// Expected is the handshake version the host requires for Kind.
	Expected uint
}

// Error describes the mismatch and how to resolve it. The text is matched by
// the error explainer, so keep the two in step.
func (e *HandshakeVersionError) Error() string {
	return fmt.Sprintf("handshake version %d announced by %s does not match the version %d this application requires of %s plugins; the plugin and this application are from incompatible plugin generations, so rebuild the plugin with a scafctl-plugin-sdk release that matches this application, or use the release of this application that the plugin was built for",
		e.Reported, pluginLabel(e.Plugin, e.Path), e.Expected, kindLabel(e.Kind))
}

// protocolVerdict is how the host treats a reported version that it does not
// reject.
type protocolVerdict int

const (
	// protocolCurrent is a version inside the range this host implements.
	protocolCurrent protocolVerdict = iota

	// protocolNewer is a version above what this host implements. The plugin is
	// accepted: protobuf drops fields it does not know, so a newer plugin still
	// works against an older host.
	protocolNewer

	// protocolUnversioned is no version at all: the plugin reported zero or does
	// not implement Configure. It predates protocol versioning and is accepted
	// with a warning.
	protocolUnversioned
)

// checkProtocolVersion applies the version contract to the protocol version a
// plugin of the given kind reported. It returns a verdict for an acceptable
// plugin, or the error that rejects it. Zero means "no version reported" and
// is never an error; every other value below the minimum for the kind is,
// including a negative one.
func checkProtocolVersion(kind solution.PluginKind, reported int32) (protocolVerdict, *ProtocolVersionError) {
	minimum := minProtocolVersion(kind)
	switch {
	case reported == 0:
		return protocolUnversioned, nil
	case reported < minimum:
		return protocolCurrent, &ProtocolVersionError{Kind: kind, Reported: reported, Min: minimum, Newest: newestProtocolVersion}
	case reported > newestProtocolVersion:
		return protocolNewer, nil
	default:
		return protocolCurrent, nil
	}
}

// minProtocolVersion returns the oldest application protocol version accepted
// from a plugin of the given kind. The two minimums are equal today but are
// separate contracts, so each kind has its own.
//
//nolint:unparam // both kinds share a minimum of 2 today; they are independent constants
func minProtocolVersion(kind solution.PluginKind) int32 {
	if kind == solution.PluginKindAuthHandler {
		return MinAuthHandlerProtocolVersion
	}
	return MinProviderProtocolVersion
}

// isProtocolRejection reports whether err says the host refused a plugin
// because of the protocol version it reported.
func isProtocolRejection(err error) bool {
	var perr *ProtocolVersionError
	return errors.As(err, &perr)
}

// onceSet remembers which warnings a process has already shown. The zero value
// is ready to use.
type onceSet struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

// first reports whether key is new, and records it.
func (s *onceSet) first(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.seen[key]; dup {
		return false
	}
	if s.seen == nil {
		s.seen = make(map[string]struct{})
	}
	s.seen[key] = struct{}{}
	return true
}

// processWarnings is the set of plugin warnings this process has shown. A
// plugin is warned about once per process, however many providers it exposes,
// however many times it is configured, and however often a pool starts it
// again. It is a deliberate exception to the rule against package-level mutable
// state, because the one-warning-per-plugin-per-process contract needs a record
// that outlives every client; tests inject their own set through
// pluginPeer.warned.
var processWarnings onceSet

// pluginPeer identifies the plugin process a gRPC client talks to, so the
// diagnostics the client produces can name it.
type pluginPeer struct {
	name string
	path string

	// warned is the set that remembers the warnings already shown for this
	// plugin. Nil means the process-wide set.
	warned *onceSet
}

// newPluginPeer returns the peer for the plugin binary at path.
func newPluginPeer(path string) pluginPeer {
	return pluginPeer{name: pluginNameFromPath(path), path: path}
}

func (p pluginPeer) warnings() *onceSet {
	if p.warned != nil {
		return p.warned
	}
	return &processWarnings
}

// verifyProtocol applies the protocol version contract to what a plugin of the
// given kind reported when it was configured. A nil result means the plugin may
// be used. Otherwise the result is a *ProtocolVersionError tagged StageHandshake
// and the plugin must not be used.
//
// A plugin that reported no version is accepted with one warning per plugin per
// process. A plugin that reported a newer version than this host implements is
// accepted and noted at debug level.
func (p pluginPeer) verifyProtocol(ctx context.Context, kind solution.PluginKind, reported int32) error {
	verdict, perr := checkProtocolVersion(kind, reported)
	if perr != nil {
		perr.Plugin, perr.Path = p.name, p.path
		return withStage(StageHandshake, perr)
	}
	switch verdict {
	case protocolUnversioned:
		p.warnUnversioned(ctx, kind)
	case protocolNewer:
		logger.FromContext(ctx).V(1).Info("plugin reports a newer protocol version than this application implements; continuing",
			"plugin", p.name, "path", p.path, "kind", string(kind), "reported", reported, "newest", newestProtocolVersion)
	case protocolCurrent:
	}
	return nil
}

func (p pluginPeer) warnUnversioned(ctx context.Context, kind solution.PluginKind) {
	if !p.warnings().first("unversioned\x00" + string(kind) + "\x00" + p.path + "\x00" + p.name) {
		return
	}
	warnUser(ctx,
		fmt.Sprintf("%s predates plugin protocol versioning (it did not report a protocol version); it still loads, but a future major release will reject it: rebuild it with a newer scafctl-plugin-sdk",
			pluginLabel(p.name, p.path)),
		"plugin", p.name, "path", p.path, "kind", string(kind))
}

// warnUser shows a warning meant for the person running the command. It goes to
// stderr through the writer in ctx when there is one, which keeps structured
// stdout parseable and honors --quiet, and is also logged at debug level. A
// caller without a writer, such as an API server or an embedder, gets it in the
// log at the default level instead, so it is never lost.
func warnUser(ctx context.Context, msg string, keysAndValues ...any) {
	lgr := logger.FromContext(ctx)
	if w := writer.FromContext(ctx); w != nil {
		w.Warningf("%s", msg)
		lgr.V(1).Info("WARNING: "+msg, keysAndValues...)
		return
	}
	lgr.V(0).Info("WARNING: "+msg, keysAndValues...)
}

// goPluginVersionMismatch matches the error go-plugin returns when the handshake
// version a plugin announces is not one the host accepts. go-plugin reports it
// only as text, so a go-plugin upgrade that rewords it is caught by the tests
// that start a real plugin with a mismatched handshake.
var goPluginVersionMismatch = regexp.MustCompile(`incompatible API version with plugin\. Plugin version: (\d+)`)

// connectError turns the error go-plugin returned while connecting to a plugin
// process into the error the host reports. A handshake version mismatch becomes
// a HandshakeVersionError tagged StageHandshake; anything else keeps its generic
// wording and is classified by the caller.
func connectError(pluginPath string, cfg pluginConfig, err error) error {
	if m := goPluginVersionMismatch.FindStringSubmatch(err.Error()); m != nil {
		if reported, parseErr := strconv.ParseUint(m[1], 10, 0); parseErr == nil {
			return withStage(StageHandshake, &HandshakeVersionError{
				Plugin:   pluginNameFromPath(pluginPath),
				Path:     pluginPath,
				Kind:     pluginKindOf(cfg.pluginName),
				Reported: uint(reported),
				Expected: cfg.handshake.ProtocolVersion,
			})
		}
	}
	return fmt.Errorf("failed to connect to plugin: %w", err)
}

// pluginKindOf returns the kind of plugin that is dispensed under pluginName.
func pluginKindOf(pluginName string) solution.PluginKind {
	if pluginName == AuthHandlerPluginName {
		return solution.PluginKindAuthHandler
	}
	return solution.PluginKindProvider
}

// kindLabel is how a plugin kind reads in a message.
func kindLabel(kind solution.PluginKind) string {
	if kind == solution.PluginKindAuthHandler {
		return "auth handler"
	}
	return "provider"
}

// pluginLabel names a plugin in a message from whatever is known of it.
func pluginLabel(name, path string) string {
	switch {
	case name != "" && path != "":
		return fmt.Sprintf("plugin %q (%s)", name, path)
	case name != "":
		return fmt.Sprintf("plugin %q", name)
	case path != "":
		return fmt.Sprintf("plugin (%s)", path)
	default:
		return "the plugin"
	}
}
