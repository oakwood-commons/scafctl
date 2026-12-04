// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"gopkg.in/yaml.v3"
)

// TODO: lint should catch duplicate plugins in bundle ?
const (
	// LockFileVersion is the current lock file format version.
	LockFileVersion = 1

	// DefaultLockFileName is the default lock file name.
	DefaultLockFileName = "solution.lock"

	// MaxLockSolutions caps the total number of sub-solution entries in a
	// lock, counted recursively through nested dependency locks. It is
	// enforced when a lock is parsed.
	MaxLockSolutions = 1000
)

// LockFile represents the lock file that records vendored dependency state.
// It enables reproducible builds by replaying exact versions and digests.
type LockFile struct {
	// Version is the lock file format version.
	Version int `json:"version" yaml:"version" doc:"Lock file format version" example:"1"`

	// Plugins lists vendored plugin dependencies with their digests.
	Plugins []LockPlugin `json:"plugins,omitempty" yaml:"plugins,omitempty" doc:"Vendored plugin dependencies" maxItems:"100"`

	// Solutions maps each sub-solution alias to its pinned entry.
	Solutions map[string]LockSolution `json:"solutions,omitempty" yaml:"solutions,omitempty" doc:"Pinned sub-solutions, keyed by alias" maxProperties:"1000"`
}

// LockSolution pins one sub-solution dependency. It is keyed by alias in
// LockFile.Solutions and DependencyLock.Solutions.
type LockSolution struct {
	// Name is the catalog artifact name.
	Name string `json:"name,omitempty" yaml:"name,omitempty" doc:"Catalog artifact name" maxLength:"255" example:"deploy-to-k8s"`

	// Constraint is the requested version as declared: a semver constraint,
	// an exact version, or "latest". Empty means latest.
	Constraint string `json:"constraint,omitempty" yaml:"constraint,omitempty" doc:"Requested version constraint as declared (empty means latest)" maxLength:"100" example:"^1.5.0"`

	// Version is the exact resolved version.
	Version string `json:"version,omitempty" yaml:"version,omitempty" doc:"Exact resolved version" maxLength:"50" example:"1.5.2"`

	// Digest is the SHA-256 content digest of the vendored solution.
	Digest string `json:"digest" yaml:"digest" doc:"SHA-256 content digest" maxLength:"128" example:"sha256:abc123..."`

	// ResolvedFrom is the catalog alias the entry was fetched from at build
	// time. Informational: aliases are machine-specific.
	ResolvedFrom string `json:"resolvedFrom,omitempty" yaml:"resolvedFrom,omitempty" doc:"Source catalog name at build time" maxLength:"255" example:"company-catalog"`

	// ResolvedCanonical is the stable, machine-independent identity of the
	// source catalog. Empty when the entry was resolved from a catalog with
	// no portable identity (e.g. local).
	ResolvedCanonical string `json:"resolvedCanonical,omitempty" yaml:"resolvedCanonical,omitempty" doc:"Stable machine-independent source catalog identity" maxLength:"255" example:"ghcr.io/org/solutions"`

	// Source mirrors the declaration's source (registry, built, or path).
	// Nil for short-name entries.
	Source *solution.DependencySource `json:"source,omitempty" yaml:"source,omitempty" doc:"Declared source (registry, built, or path); omitted for short names"`

	// VendoredAt is the directory, relative to the bundle root, where the
	// solution and its bundle files are stored.
	VendoredAt string `json:"vendoredAt,omitempty" yaml:"vendoredAt,omitempty" doc:"Relative path to the vendored solution directory" maxLength:"500" example:".scafctl/vendor/deploy-to-k8s@2.0.0/"`

	// Lock is the sub-solution's scoped lock: for a catalog child, its own
	// published lock, copied from its artifact's lock layer when it was
	// vendored; for a source.path child, its plugins as pinned by the parent
	// build. Nil when there is nothing to pin.
	Lock *DependencyLock `json:"lock,omitempty" yaml:"lock,omitempty" doc:"The sub-solution's scoped lock: its published lock, or for a path child the plugins pinned by the parent build"`
}

// DependencyLock is a sub-solution's scoped lock. Paths inside it (such as a
// nested dependency's VendoredAt) are relative to the dependency's bundle
// root, not the parent's.
type DependencyLock struct {
	// Digest is the SHA-256 digest of the dependency's raw lock layer. Empty
	// for a source.path child, whose pins the parent lock covers directly.
	Digest string `json:"digest,omitempty" yaml:"digest,omitempty" doc:"SHA-256 digest of the dependency's lock layer (empty for path children)" maxLength:"128" example:"sha256:abc123..."`

	// Plugins lists the dependency's pinned plugins.
	Plugins []LockPlugin `json:"plugins,omitempty" yaml:"plugins,omitempty" doc:"The dependency's pinned plugins" maxItems:"100"`

	// Solutions maps the dependency's own sub-solution aliases to their
	// pinned entries.
	Solutions map[string]LockSolution `json:"solutions,omitempty" yaml:"solutions,omitempty" doc:"The dependency's own pinned sub-solutions, keyed by alias" maxProperties:"1000"`
}

// newDependencyLock parses a dependency's raw lock layer into a
// DependencyLock. It returns nil when the dependency published no lock.
func newDependencyLock(raw []byte) (*DependencyLock, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	lf, err := ParseLockJSON(raw)
	if err != nil {
		return nil, err
	}
	return &DependencyLock{
		Digest:    fmt.Sprintf("sha256:%x", sha256.Sum256(raw)),
		Plugins:   lf.Plugins,
		Solutions: lf.Solutions,
	}, nil
}

// LockFile returns the dependency's scoped lock as a LockFile, so a child
// solution resolves its own plugins and sub-solutions against it the same way
// the root resolves against solution.lock. The plugin slice and solutions map
// are copied, so changes to the result do not affect dl. It returns nil when
// dl is nil (the dependency published no lock).
func (dl *DependencyLock) LockFile() *LockFile {
	if dl == nil {
		return nil
	}
	return &LockFile{
		Version:   LockFileVersion,
		Plugins:   slices.Clone(dl.Plugins),
		Solutions: maps.Clone(dl.Solutions),
	}
}

// lockDigest returns the digest of a dependency lock, or "" when it is nil.
func lockDigest(dl *DependencyLock) string {
	if dl == nil {
		return ""
	}
	return dl.Digest
}

// LockPluginSource records where a sourced plugin entry was resolved from,
// mirroring solution.DependencySource: exactly one of Registry or Built is set.
// Unsourced (short-name) entries leave LockPlugin.Source nil, so registry,
// built, and short-name entries never collide on name and kind alone.
type LockPluginSource struct {
	// Registry is the origin as written in the spec's source.registry. Set for
	// registry-sourced entries; empty for built entries.
	Registry string `json:"registry,omitempty" yaml:"registry,omitempty" doc:"Source registry" maxLength:"255" example:"ghcr.io/org/plugins"`

	// Built marks an entry resolved from the local catalog (source.built).
	Built bool `json:"built,omitempty" yaml:"built,omitempty" doc:"Resolved from a locally built plugin"`
}

// LockPlugin records metadata about a vendored plugin dependency.
type LockPlugin struct {
	// Name is the plugin name.
	Name string `json:"name" yaml:"name" doc:"Plugin name" maxLength:"100" example:"azure-provider"`

	// Kind is the plugin kind (e.g., "provider", "auth-handler").
	Kind string `json:"kind" yaml:"kind" doc:"Plugin kind" maxLength:"50" example:"provider"`

	// Version is the resolved version string.
	Version string `json:"version" yaml:"version" doc:"Resolved version" maxLength:"50" example:"1.2.3"`

	// Constraint is the requested version as written in the solution: a semver
	// constraint (e.g. "^1.5.0", ">=2.0.0"), an exact version, or "latest".
	// Version records what was resolved from this constraint. It is refreshed
	// to the currently-requested value on every build, even when the pinned
	// Version is replayed from the lock.
	Constraint string `json:"constraint,omitempty" yaml:"constraint,omitempty" doc:"Requested version constraint" maxLength:"50" example:"^1.5.0"`

	// Digest is the SHA-256 content digest for the build platform.
	// When Digests is populated, this equals Digests[buildPlatform].
	Digest string `json:"digest" yaml:"digest" doc:"SHA-256 content digest" maxLength:"128" example:"sha256:abc123..."`

	// Digests maps each published platform (e.g. "linux/amd64") to its
	// content-layer SHA-256 digest. It is populated ONLY for genuine
	// multi-platform (OCI image index) plugins. For single-platform plugins it
	// is empty (nil): their sole digest lives in the primary Digest, which the
	// runtime verifies against on every os/arch. This "empty means
	// single-platform" invariant lets the fetcher distinguish a single-platform
	// binary from a platform genuinely absent from a multi-platform index.
	Digests map[string]string `json:"digests,omitempty" yaml:"digests,omitempty" doc:"Per-platform content digests (multi-platform plugins only)"`

	// ResolvedFrom is the source registry or catalog.
	ResolvedFrom string `json:"resolvedFrom" yaml:"resolvedFrom" doc:"Source registry or catalog" maxLength:"255" example:"plugins.example.com"`

	// ResolvedCanonical is the stable, machine-independent identity of the
	// source catalog (e.g. "ghcr.io/org/plugins"). Unlike ResolvedFrom, which
	// records the user-facing config alias, this survives catalog renames and
	// is portable across machines, so consumers can match the lock against a
	// catalog regardless of its local alias. Empty when the plugin was
	// resolved from a catalog with no portable identity (e.g. local).
	ResolvedCanonical string `json:"resolvedCanonical,omitempty" yaml:"resolvedCanonical,omitempty" doc:"Stable machine-independent source catalog identity" maxLength:"255" example:"ghcr.io/org/plugins"`

	// Signature holds Sigstore/cosign verification metadata captured at lock
	// time. Nil when the plugin was locked without signature verification.
	Signature *LockPluginSignature `json:"signature,omitempty" yaml:"signature,omitempty" doc:"Signature verification metadata"`

	Source *LockPluginSource `json:"source,omitempty" yaml:"source,omitempty" doc:"Resolved source (registry or built plugins only)"`
}

// IsBuilt reports whether the entry was locked from a locally built copy in
// the local catalog: either a source.built entry, or a short-name entry
// resolved from the local catalog with no portable origin (a pulled copy keeps
// its remote ResolvedCanonical).
func (lp *LockPlugin) IsBuilt() bool {
	if lp == nil {
		return false
	}
	if lp.Source != nil && lp.Source.Built {
		return true
	}
	return lp.ResolvedCanonical == "" && strings.EqualFold(lp.ResolvedFrom, catalog.LocalCatalogName)
}

// LockPluginSignature records cosign signature metadata captured during the
// lock (build) phase to allow verification auditing and drift detection.
type LockPluginSignature struct {
	// Issuer is the OIDC token issuer from the signing certificate
	// (e.g., "https://token.actions.githubusercontent.com").
	Issuer string `json:"issuer" yaml:"issuer" doc:"OIDC certificate issuer" example:"https://token.actions.githubusercontent.com" maxLength:"255"`

	// Identity is the certificate subject identity
	// (e.g., "https://github.com/oakwood-commons/scafctl-plugin-auth-entra/.github/workflows/release.yaml@refs/tags/v1.0.0").
	Identity string `json:"identity" yaml:"identity" doc:"Certificate subject identity" example:"https://github.com/oakwood-commons/scafctl-plugin-auth-entra/.github/workflows/release.yaml@refs/tags/v1.0.0" maxLength:"500"`

	// SignedAt is the signature timestamp in RFC 3339 format.
	SignedAt string `json:"signedAt" yaml:"signedAt" doc:"Signature timestamp (RFC 3339)" example:"2026-01-15T10:30:00Z" pattern:"^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(Z|[+-]\\d{2}:\\d{2})$" patternDescription:"RFC 3339 timestamp" maxLength:"30"`
}

// FindSolution returns the sub-solution entry for alias. It is nil-safe.
func (lf *LockFile) FindSolution(alias string) (LockSolution, bool) {
	if lf == nil {
		return LockSolution{}, false
	}
	entry, ok := lf.Solutions[alias]
	return entry, ok
}

// refName extracts the artifact name from a catalog ref string.
// For "deploy-to-k8s@2.0.0" or "deploy-to-k8s@^1.5.0", returns "deploy-to-k8s".
// For bare names like "deploy-to-k8s", returns the name unchanged.
func refName(ref string) string {
	if idx := strings.LastIndex(ref, "@"); idx > 0 {
		return ref[:idx]
	}
	return ref
}

// FindPlugin returns the lock entry for a plugin by name and kind, or nil if not found.
func (lf *LockFile) FindPlugin(name, kind string) *LockPlugin {
	if lf == nil {
		return nil
	}
	for i := range lf.Plugins {
		if lf.Plugins[i].Name == name && lf.Plugins[i].Kind == kind {
			return &lf.Plugins[i]
		}
	}
	return nil
}

// FindPluginByIdentity returns the lock entry matching the full plugin identity
// (canonical origin, name, kind), or nil if none. Unlike FindPlugin, which
// matches on (name, kind) only and so collapses distinct cross-registry plugins
// that share a name, this scopes the match to a single canonical origin. The
// identity is unique in the lock -- a given (canonical, name, kind) is pinned to
// exactly one entry -- so a single match is returned rather than a slice.
//
// A canonical of "" matches an entry with an empty ResolvedCanonical, i.e. a
// short-name/local plugin with no portable origin. The returned pointer aliases
// the receiver's slice; do not retain it across mutations of lf.Plugins.
func (lf *LockFile) FindPluginByIdentity(canonical, name, kind string) *LockPlugin {
	if lf == nil {
		return nil
	}
	for i := range lf.Plugins {
		if lf.Plugins[i].Name == name &&
			lf.Plugins[i].Kind == kind &&
			lf.Plugins[i].ResolvedCanonical == canonical {
			return &lf.Plugins[i]
		}
	}
	return nil
}

// ErrInvalidLockFile is returned when a lock file or embedded lock layer
// cannot be parsed, declares an unsupported format version, or is not a
// regular file.
var ErrInvalidLockFile = errors.New("invalid lock file")

type invalidLockFileError struct {
	msg   string
	cause error
}

func (e *invalidLockFileError) Error() string {
	return e.msg
}

func (e *invalidLockFileError) Unwrap() error {
	return e.cause
}

func (e *invalidLockFileError) Is(target error) bool {
	return target == ErrInvalidLockFile //nolint:errorlint // intentional sentinel identity check
}

// LoadLockFile reads and parses a lock file from the given path using an
// os.Root handle confined to filepath.Dir(path), rejecting symlinks and
// directories. Returns nil without error if the file does not exist.
func LoadLockFile(path string) (*LockFile, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)

	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading lock file: %w", err)
	}
	defer root.Close()

	info, err := root.Lstat(base)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading lock file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, &invalidLockFileError{msg: fmt.Sprintf("reading lock file: refusing to read symlinked %s", base)}
	}
	if info.IsDir() {
		return nil, &invalidLockFileError{msg: fmt.Sprintf("reading lock file: %s is a directory", base)}
	}
	if !info.Mode().IsRegular() {
		return nil, &invalidLockFileError{msg: fmt.Sprintf("reading lock file: %s is not a regular file", base)}
	}

	data, err := root.ReadFile(base)
	if err != nil {
		return nil, fmt.Errorf("reading lock file: %w", err)
	}

	return ParseLockYAML(data)
}

// ParseLockYAML parses a YAML-encoded lock file, as stored on disk, and
// validates its format version.
func ParseLockYAML(data []byte) (*LockFile, error) {
	var wire lockFileWire
	if err := yaml.Unmarshal(data, &wire); err != nil {
		return nil, &invalidLockFileError{msg: fmt.Sprintf("parsing lock file: %v", err), cause: err}
	}

	return wire.validate()
}

// lockFileWire is the decode shape of a lock file. It captures the removed
// top-level dependencies key so a lock written before bundle.solutions is
// rejected rather than silently read as having no sub-solutions.
type lockFileWire struct {
	LockFile     `yaml:",inline"`
	Dependencies any `json:"dependencies,omitempty" yaml:"dependencies,omitempty"`
}

func (w *lockFileWire) validate() (*LockFile, error) {
	if w.Version != LockFileVersion {
		return nil, &invalidLockFileError{msg: fmt.Sprintf("unsupported lock file version %d (expected %d)", w.Version, LockFileVersion)}
	}
	if w.Dependencies != nil {
		return nil, &invalidLockFileError{msg: "lock predates bundle.solutions (it has a dependencies section); rebuild it"}
	}
	if total := countLockSolutions(w.Solutions, 0); total > MaxLockSolutions {
		return nil, &invalidLockFileError{msg: fmt.Sprintf("lock has more than %d sub-solution entries (counted through nested locks)", MaxLockSolutions)}
	}
	lf := w.LockFile
	return &lf, nil
}

// countLockSolutions adds the entries in solutions and every nested
// dependency lock beneath it to count. It stops early once the total exceeds
// MaxLockSolutions, so the result is only exact up to that bound.
func countLockSolutions(solutions map[string]LockSolution, count int) int {
	count += len(solutions)
	for _, entry := range solutions {
		if count > MaxLockSolutions {
			return count
		}
		if entry.Lock != nil {
			count = countLockSolutions(entry.Lock.Solutions, count)
		}
	}
	return count
}

// WriteLockFile serializes and atomically writes the lock file to the given
// path via a confined os.Root handle, O_EXCL temp file (0o600), Sync, and Rename.
func WriteLockFile(path string, lf *LockFile) error {
	if lf == nil {
		return fmt.Errorf("lock file is nil")
	}

	lf.Version = LockFileVersion

	data, err := yaml.Marshal(lf)
	if err != nil {
		return fmt.Errorf("serializing lock file: %w", err)
	}

	payload := append([]byte("# This file is auto-generated by scafctl package. Do not edit.\n"), data...)

	dir := filepath.Dir(path)
	base := filepath.Base(path)

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("writing lock file: %w", err)
	}
	defer root.Close()

	if err := checkLockTargetNotSymlinkOrDir(root, base); err != nil {
		return fmt.Errorf("writing lock file: %w", err)
	}

	var randBytes [8]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return fmt.Errorf("writing lock file: generating temp name: %w", err)
	}
	tmpName := fmt.Sprintf(".%s.tmp.%s", base, hex.EncodeToString(randBytes[:]))

	f, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, vendorFilePerm)
	if err != nil {
		return fmt.Errorf("writing lock file: %w", err)
	}
	if chmodErr := f.Chmod(vendorFilePerm); chmodErr != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return fmt.Errorf("writing lock file: %w", chmodErr)
	}
	if _, writeErr := f.Write(payload); writeErr != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return fmt.Errorf("writing lock file: %w", writeErr)
	}
	if syncErr := f.Sync(); syncErr != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return fmt.Errorf("writing lock file: %w", syncErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = root.Remove(tmpName)
		return fmt.Errorf("writing lock file: %w", closeErr)
	}
	if err := checkLockTargetNotSymlinkOrDir(root, base); err != nil {
		_ = root.Remove(tmpName)
		return fmt.Errorf("writing lock file: %w", err)
	}
	if renameErr := root.Rename(tmpName, base); renameErr != nil {
		_ = root.Remove(tmpName)
		return fmt.Errorf("writing lock file: %w", renameErr)
	}

	return nil
}

func checkLockTargetNotSymlinkOrDir(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlinked %s", name)
	}
	if info.IsDir() {
		return fmt.Errorf("refusing to overwrite directory %s", name)
	}
	return nil
}

// MarshalLockJSON serializes a lock file to JSON for use as an OCI artifact
// layer. It stamps the current format version before marshaling. The on-disk
// solution.lock stays YAML; this is the wire encoding for the lock layer.
func MarshalLockJSON(lf *LockFile) ([]byte, error) {
	if lf == nil {
		return nil, fmt.Errorf("lock file is nil")
	}

	lf.Version = LockFileVersion

	data, err := json.Marshal(lf)
	if err != nil {
		return nil, fmt.Errorf("serializing lock file: %w", err)
	}

	return data, nil
}

// ParseLockJSON parses a JSON-encoded lock file, as read from an OCI artifact
// layer, and validates its format version.
func ParseLockJSON(data []byte) (*LockFile, error) {
	var wire lockFileWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, &invalidLockFileError{msg: fmt.Sprintf("parsing lock file: %v", err), cause: err}
	}

	return wire.validate()
}

type hasRegistry interface {
	HasRegistry() bool
	Registry() string
}
type hasBuilt interface {
	HasBuilt() bool
}
type hasArtifactName interface {
	ArtifactName() string
}
type pluginKind interface {
	PluginKind() solution.PluginKind
}

type pluginArtifact interface {
	hasRegistry
	hasBuilt
	hasArtifactName
	pluginKind
}

type versionPluginArtifact interface {
	VersionConstraint() string
	pluginArtifact
}

// FindPluginByDep resolves the lock entry for a solution dependency. It is the
// concrete boundary over the generic findPluginByDep core.
func (lf *LockFile) FindPluginByDep(dep solution.PluginDependency) *LockPlugin {
	return findPluginByDep(lf, dep)
}

// FindLockPluginByDep resolves the lock entry for any dependency-like value.
// It is the exported generic boundary over the findPluginByDep core, letting
// callers in other packages resolve a lock entry without narrowing to a
// concrete solution.PluginDependency.
func FindLockPluginByDep[T pluginArtifact](lf *LockFile, dep T) *LockPlugin {
	return findPluginByDep(lf, dep)
}

// findPluginByDep is the generic core, constrained to the minimal behavior it
// needs so any dependency-like value can be resolved against the lock.
func findPluginByDep[T pluginArtifact](lf *LockFile, dep T) *LockPlugin {
	if lf == nil {
		return nil
	}
	kind := string(dep.PluginKind())
	switch {
	case dep.HasRegistry():
		return lf.findByRegistry(dep.Registry(), dep.ArtifactName(), kind)
	case dep.HasBuilt():
		return lf.findBuilt(dep.ArtifactName(), kind)
	default:
		return lf.find(dep.ArtifactName(), kind)
	}
}

// findByRegistry: presence of Source is the guard; leaf+registry give drift safety.
func (lf *LockFile) findByRegistry(registry, name, kind string) *LockPlugin {
	for i := range lf.Plugins {
		e := &lf.Plugins[i]
		if e.Source != nil && e.Kind == kind &&
			e.Source.Registry == registry && e.Name == name {
			return e
		}
	}
	return nil
}

func (lf *LockFile) findBuilt(name, kind string) *LockPlugin {
	for i := range lf.Plugins {
		e := &lf.Plugins[i]
		if e.Source != nil && e.Source.Built && e.Name == name && e.Kind == kind {
			return e
		}
	}
	return nil
}

func (lf *LockFile) find(name, kind string) *LockPlugin {
	for i := range lf.Plugins {
		e := &lf.Plugins[i]
		if e.Source == nil && e.Name == name && e.Kind == kind {
			return e
		}
	}
	return nil
}

// FindPluginByVersionConstraint resolves the lock entry for a solution
// dependency, additionally matching on its version constraint. It is the
// concrete boundary over the generic findPluginByVersionConstraint core.
func (lf *LockFile) FindPluginByVersionConstraint(dep solution.PluginDependency) *LockPlugin {
	return findPluginByVersionConstraint(lf, dep)
}

// findPluginByVersionConstraint is the generic core, constrained to the minimal
// behavior it needs so any constraint-bearing dependency value can be resolved.
func findPluginByVersionConstraint[T versionPluginArtifact](lf *LockFile, dep T) *LockPlugin {
	if lf == nil {
		return nil
	}
	kind := string(dep.PluginKind())
	switch {
	case dep.HasRegistry():
		return lf.findByRegistryAndConstraint(dep.Registry(), dep.ArtifactName(), kind, dep.VersionConstraint())
	case dep.HasBuilt():
		return lf.findBuiltByConstraint(dep.ArtifactName(), kind, dep.VersionConstraint())
	default:
		return lf.findByConstraint(dep.ArtifactName(), kind, dep.VersionConstraint())
	}
}

func (lf *LockFile) findByRegistryAndConstraint(registry, name, kind, constraint string) *LockPlugin {
	for i := range lf.Plugins {
		e := &lf.Plugins[i]
		if e.Source != nil && e.Kind == kind &&
			e.Source.Registry == registry && e.Name == name &&
			e.Constraint == constraint {
			return e
		}
	}
	return nil
}

func (lf *LockFile) findBuiltByConstraint(name, kind, constraint string) *LockPlugin {
	for i := range lf.Plugins {
		e := &lf.Plugins[i]
		if e.Source != nil && e.Source.Built && e.Name == name && e.Kind == kind && e.Constraint == constraint {
			return e
		}
	}
	return nil
}

func (lf *LockFile) findByConstraint(name, kind, constraint string) *LockPlugin {
	for i := range lf.Plugins {
		e := &lf.Plugins[i]
		if e.Source == nil && e.Name == name && e.Kind == kind && e.Constraint == constraint {
			return e
		}
	}
	return nil
}
