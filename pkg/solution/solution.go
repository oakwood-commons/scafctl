// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"gopkg.in/yaml.v3"
)

const (
	// DefaultAPIVersion is the default API version for Solution resources
	DefaultAPIVersion = "scafctl.io/v1"

	// SolutionKind is the Kind identifier for Solution resources
	SolutionKind = "Solution"
)

// defaultVersion is the placeholder version applied when metadata.version is
// omitted from the solution file. The real version is assigned at build time
// via `scafctl build solution`.
var defaultVersion = semver.MustParse("0.0.0-dev")

// DefaultVersion returns a copy of the default placeholder version.
func DefaultVersion() *semver.Version {
	v := *defaultVersion
	return &v
}

// Solution represents a Kubernetes-style declarative unit of behavior in scafctl.
// It follows the apiVersion/kind pattern and separates concerns into metadata, spec, and catalog sections.
//
// A solution combines:
//   - resolvers (data resolution)
//   - templates (data to files or artifacts)
//   - actions (explicit side effects)
//
// The solution is a data model that scafctl executes deterministically, not a script or pipeline.
//
// Example:
//
//	apiVersion: scafctl.io/v1
//	kind: Solution
//	metadata:
//	  name: gcp-basic
//	  version: 1.0.1
//	  displayName: Basic GCP Solution
//	catalog:
//	  visibility: public
//	  beta: false
type Solution struct {
	// APIVersion defines the versioned schema of this representation of a Solution.
	// Default: "scafctl.io/v1"
	APIVersion string `json:"apiVersion" yaml:"apiVersion" doc:"The API version of the solution" example:"scafctl.io/v1" pattern:"^[a-z0-9]+\\.io/v[0-9]+(alpha[0-9]+|beta[0-9]+)?$"`

	// Kind is a string value representing the REST resource this object represents.
	// Must be "Solution".
	Kind string `json:"kind" yaml:"kind" doc:"The kind of resource" example:"Solution" pattern:"^Solution$"`

	// Metadata describes the solution as a product. It is immutable per version
	// and is indexed in the catalog. Metadata does not affect execution.
	Metadata Metadata `json:"metadata" yaml:"metadata" doc:"Metadata about the solution"`

	// Catalog controls distribution and visibility, not execution.
	// Published artifacts are JSON-only, and solutions are version-addressable (e.g., gcp-basic@1.0.1).
	Catalog Catalog `json:"catalog,omitempty" yaml:"catalog,omitempty" doc:"Catalog metadata for distribution" required:"false"`

	// Compose lists relative paths to partial YAML files merged into this solution at build/load time.
	// Each path must be relative to the directory containing this solution YAML file.
	Compose []string `json:"compose,omitempty" yaml:"compose,omitempty" doc:"Relative paths to partial YAML files merged into this solution" maxItems:"100"`

	// Bundle defines files and plugins to include when building a solution into a catalog artifact.
	// This section is build-time metadata only and does not affect execution.
	Bundle Bundle `json:"bundle,omitempty" yaml:"bundle,omitempty" doc:"Build-time bundling configuration"`

	// Spec defines the execution specification containing resolvers, templates, and actions.
	// This is where the actual work of the solution is defined.
	Spec Spec `json:"spec,omitempty" yaml:"spec,omitempty" doc:"Execution specification"`

	// State configures optional per-solution persistence of CLI parameters across executions.
	// When configured, the parameters (-r values) used on each run are saved to a backend
	// (the built-in file or http backends, or an external backend supplied by a plugin
	// provider such as github) and
	// automatically replayed on subsequent runs, so the
	// solution reproduces the same resolver values without re-supplying inputs. Resolvers
	// marked immutable: true additionally have their resolved value locked in state after the
	// first run. State is opt-in -- solutions without this field are stateless.
	State *state.Config `json:"state,omitempty" yaml:"state,omitempty" doc:"Optional state persistence configuration" required:"false"`

	// path is an internal field for the file path where the solution was loaded from
	path string `json:"-" yaml:"-"`

	// sourceMap maps logical YAML paths to source positions (line/column).
	// It is populated during FromYAML when the solution is loaded from YAML bytes.
	sourceMap *sourcepos.SourceMap `json:"-" yaml:"-"`

	// rawContent stores the original bytes used to parse this solution.
	// It preserves the original formatting for round-trip fidelity.
	rawContent []byte `json:"-" yaml:"-"`

	// composedParts stores source metadata for partial YAML files merged into
	// this solution via bundler.Compose, kept separate from rawContent and
	// sourceMap so primary-file byte-offset invariants remain intact.
	composedParts []ComposedPart `json:"-" yaml:"-"`
}

// ComposedPart records the file path, raw bytes, and source map of a partial
// YAML file merged into a Solution by bundler.Compose. Keeping composed
// fragments separate from the primary Solution's RawContent and SourceMap
// preserves byte-exact primary-file offsets for refindex and refactoring while
// enabling per-fragment schema validation, position lookup, and inline lint
// suppression directives.
type ComposedPart struct {
	Path       string
	RawContent []byte
	SourceMap  *sourcepos.SourceMap
}

// Metadata contains the descriptive information about a solution.
// Metadata is immutable per version and does not affect execution.
type Metadata struct {
	// Name is the unique identifier for the solution (e.g., "gcp-basic")
	Name string `json:"name" yaml:"name" doc:"The unique name of the solution" minLength:"3" maxLength:"60" example:"gcp-basic" pattern:"^[a-z0-9]([a-z0-9-]+[a-z0-9])?$"`

	// Version is the semantic version of the solution.
	// Optional for local development; required for catalog publishing (build/push).
	Version *semver.Version `json:"version,omitempty" yaml:"version,omitempty" doc:"The version of the solution" example:"1.0.0" pattern:"^(0|[1-9]\\d*)\\.(0|[1-9]\\d*)\\.(0|[1-9]\\d*)(?:-((?:0|[1-9]\\d*|\\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\\.(?:0|[1-9]\\d*|\\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\\+([0-9a-zA-Z-]+(?:\\.[0-9a-zA-Z-]+)*))?$" required:"false"`

	// DisplayName is the human-readable name of the solution
	DisplayName string `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"The display name of the solution" minLength:"3" maxLength:"80" example:"Basic GCP Solution" pattern:"^(.)+$" required:"false"`

	// Description provides details about the solution's purpose
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"The description of the solution" minLength:"3" maxLength:"5000" example:"This solution scaffolds terraform code to create a simple GCP bucket" pattern:"^(.|\\n|\\r)*" required:"false"`

	// Category classifies the solution (e.g., "application", "infrastructure")
	Category string `json:"category,omitempty" yaml:"category,omitempty" doc:"The category of the solution" minLength:"1" maxLength:"30" example:"application" pattern:"^[a-z0-9]([a-z0-9-]*[a-z0-9])?$" required:"false"`

	// Tags are searchable keywords associated with the solution
	Tags []string `json:"tags,omitempty" yaml:"tags,omitempty" maxItems:"100" doc:"A list of tags for the solution" required:"false"`

	// Maintainers lists the people or teams responsible for the solution
	Maintainers []Contact `json:"maintainers,omitempty" yaml:"maintainers,omitempty" doc:"The maintainers of the solution" minItems:"1" maxItems:"10" required:"false"`

	// Links provides references to related documentation or resources
	Links []Link `json:"links,omitempty" yaml:"links,omitempty" doc:"Links to content related to the solution" maxItems:"10" required:"false"`

	// Icon is a URL or path to an icon image for the solution
	Icon string `json:"icon,omitempty" yaml:"icon,omitempty" doc:"URL or path to the solution icon" maxLength:"500" pattern:"^((http|https|file):\\/\\/.+|[a-zA-Z0-9_-]+\\.(png|jpg|jpeg|svg|gif))$" required:"false"`

	// Banner is a URL or path to a banner image for the solution
	Banner string `json:"banner,omitempty" yaml:"banner,omitempty" doc:"URL or path to the solution banner" maxLength:"500" pattern:"^((http|https|file):\\/\\/.+|[a-zA-Z0-9_-]+\\.(png|jpg|jpeg|svg|gif))$" required:"false"`

	// Source is the URL to the solution's source code repository
	Source string `json:"source,omitempty" yaml:"source,omitempty" doc:"URL to the solution source repository" maxLength:"500" required:"false"`

	// Annotations is a free-form map of key-value metadata for tooling and humans.
	// Not interpreted by the engine. Follows the Kubernetes annotation pattern.
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty" doc:"Free-form key-value annotations" required:"false"`

	// Usage holds optional author-curated documentation for the user-facing
	// usage view (get solution --usage). When absent, the view is generated
	// from parameters and actions.
	Usage *spec.Usage `json:"usage,omitempty" yaml:"usage,omitempty" doc:"Optional user-facing usage documentation" required:"false"`
}

// Catalog controls distribution and visibility of the solution.
// Catalog metadata does not affect execution behavior.
type Catalog struct {
	// Visibility controls who can discover and use the solution.
	// Valid values: "public", "private", "internal"
	Visibility string `json:"visibility,omitempty" yaml:"visibility,omitempty" doc:"The visibility of the solution in the catalog" example:"public" pattern:"^(public|private|internal)$" required:"false"`

	// Beta indicates if the solution is in beta/preview status
	Beta bool `json:"beta,omitempty" yaml:"beta,omitempty" doc:"Indicates if the solution is in beta" required:"false"`

	// Disabled marks the solution as unavailable (but keeps it in the catalog)
	Disabled bool `json:"disabled,omitempty" yaml:"disabled,omitempty" doc:"Indicates if the solution is disabled" required:"false"`
}

// Contact represents the maintainer's contact information, including their name and email address.
// The Name field must be between 3 and 60 characters and can include letters, spaces, and certain punctuation.
// The Email field must be a valid email address between 5 and 100 characters.
type Contact struct {
	Name  string `json:"name,omitempty" yaml:"name,omitempty" doc:"The name of the maintainer" minLength:"3" maxLength:"60" example:"John Doe" pattern:"^[\\w \\-.'(),&]+$"`
	Email string `json:"email,omitempty" yaml:"email,omitempty" doc:"The email of the maintainer" minLength:"5" maxLength:"100" example:"john.doe@example.com" pattern:"[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\\.[a-zA-Z]{2,3}"`
}

// Bundle declares what a solution depends on: files and plugins bundled into
// the catalog artifact, and the sub-solutions the solution provider may run.
// Sub-solutions are referenced at run time by their declared alias.
type Bundle struct {
	// Include is a list of glob patterns or explicit file paths to bundle.
	// Paths are relative to the directory containing the solution YAML file.
	Include []string `json:"include,omitempty" yaml:"include,omitempty" doc:"Glob patterns or file paths to include in the bundle" maxItems:"1000"`

	// Plugins declares external plugins required by this solution.
	Plugins []PluginDependency `json:"plugins,omitempty" yaml:"plugins,omitempty" doc:"External plugins required by this solution" maxItems:"50"`

	// Solutions declares the sub-solutions this solution runs through the
	// solution provider. The provider's source input names an entry by alias.
	Solutions []SubSolution `json:"solutions,omitempty" yaml:"solutions,omitempty" doc:"Sub-solutions run through the solution provider, referenced by alias" maxItems:"1000"`
}

// IsEmpty returns true if the bundle has no includes, plugins, or solutions.
func (b Bundle) IsEmpty() bool {
	return len(b.Include) == 0 && len(b.Plugins) == 0 && len(b.Solutions) == 0
}

// SubSolution returns the bundle.solutions entry declared under alias.
func (b Bundle) SubSolution(alias string) (SubSolution, bool) {
	for _, d := range b.Solutions {
		if d.Name == alias {
			return d, true
		}
	}
	return SubSolution{}, false
}

// SubSolution declares a sub-solution. Name is the alias the solution
// provider's source input references. Source sets the origin: a remote
// registry, the locally built copy, or a local path bundled with the parent.
// Without a Source, Name is a short name resolved through the catalogs.
type SubSolution struct {
	// Name is the solution-local alias. For a short-name or built dependency it
	// is also the catalog artifact name.
	Name string `json:"name" yaml:"name" doc:"Alias referenced by the solution provider's source input; also the artifact name unless source.artifact is set" example:"greeter" maxLength:"128" pattern:"^[a-z]([a-z0-9-]*[a-z0-9])?$" patternDescription:"lowercase alphanumeric with hyphens, starting with a letter"`

	// Version is an exact version, semver constraint, or "latest". Empty or
	// "latest" selects the newest stable version. Not allowed with source.path.
	Version string `json:"version,omitempty" yaml:"version,omitempty" doc:"Exact version, semver constraint, or 'latest'; empty or 'latest' selects the newest stable version (not allowed with source.path)" example:"^1.0.0" maxLength:"50" pattern:"^([~^>=<]*[0-9]|latest$)" patternDescription:"semver version, constraint, or 'latest'"`

	// Source sets the origin. Nil means Name is a short name.
	Source *DependencySource `json:"source,omitempty" yaml:"source,omitempty" doc:"Origin of the sub-solution: exactly one of registry, built, or path; omit for a short name" required:"false"`
}

// HasRegistry reports whether the dependency is fetched from a named registry.
func (d SubSolution) HasRegistry() bool { return d.Source != nil && d.Source.Registry != "" }

// HasBuilt reports whether the dependency is the locally built copy.
func (d SubSolution) HasBuilt() bool { return d.Source != nil && d.Source.Built }

// HasPath reports whether the dependency is a local file bundled with the parent.
func (d SubSolution) HasPath() bool { return d.Source != nil && d.Source.Path != "" }

// ArtifactName returns the catalog artifact name: Source.Artifact when set,
// otherwise Name.
func (d SubSolution) ArtifactName() string {
	if d.Source != nil && d.Source.Artifact != "" {
		return d.Source.Artifact
	}
	return d.Name
}

// PluginDependency declares an external plugin required by a solution.
type PluginDependency struct {
	// Name is the solution-local identity (alias) for the plugin. It is a short
	// lowercase name (e.g. "exec"), never an inlined OCI reference. For a local
	// plugin it is also the catalog artifact name; for a sourced plugin the real
	// OCI coordinates live in Source (Source.Registry and Source.Artifact) and
	// Name is a free-form alias. LocalName() returns this value; ArtifactName()
	// and Registry() prefer Source; HasRegistry() reports whether a Source is set.
	Name string `json:"name" yaml:"name" doc:"Solution-local plugin alias (short lowercase name; OCI coordinates live in source)" example:"exec" maxLength:"100" pattern:"^[a-z0-9]([a-z0-9-]*[a-z0-9])?$" patternDescription:"lowercase alphanumeric with hyphens"`

	// Kind is the plugin type.
	Kind PluginKind `json:"kind" yaml:"kind" doc:"Plugin type" example:"provider"`

	// Version is a semver constraint (e.g., "^1.5.0", ">=2.0.0", "3.1.2") or "latest".
	Version string `json:"version" yaml:"version" doc:"Semver version constraint or 'latest'" example:"^1.5.0" maxLength:"50" pattern:"^([~^>=<]*[0-9]|latest$)" patternDescription:"semver constraint or 'latest'"`

	Catalog string `json:"-" yaml:"-"`
	// Defaults provides default values for plugin inputs.
	// These are shallow-merged beneath inline provider inputs (inline always wins).
	Defaults map[string]*spec.ValueRef `json:"defaults,omitempty" yaml:"defaults,omitempty" doc:"Default input values for this plugin (supports ValueRef)"`

	// Source records the resolved OCI origin (registry/artifact) for this plugin.
	Source *DependencySource `json:"source,omitempty" yaml:"source,omitempty" doc:"Resolved OCI source (registry and artifact) for this plugin" required:"false"`
}

// DependencySource is the origin of a declared dependency (bundle.plugins or
// bundle.solutions). Its presence marks the dependency as sourced rather than
// a short name resolved through the catalogs.
type DependencySource struct {
	// Registry is the OCI registry and namespace the dependency is fetched from.
	Registry string `json:"registry,omitempty" yaml:"registry,omitempty" doc:"OCI registry (and namespace) the dependency is fetched from" example:"ghcr.io/oakwood-commons" maxLength:"255" required:"false"`

	// Artifact is the OCI artifact (leaf) name within the registry.
	Artifact string `json:"artifact,omitempty" yaml:"artifact,omitempty" doc:"OCI artifact name (defaults to name when omitted)" example:"scafctl-exec-provider" maxLength:"100" required:"false"`

	// Built selects the locally built copy from the local catalog.
	Built bool `json:"built,omitempty" yaml:"built,omitempty" doc:"Resolve the locally built copy from the local catalog" required:"false"`

	// Path is a local solution file or directory bundled with the parent,
	// relative to the parent's bundle root: the solution file's directory, or
	// the base directory when one is set. Valid for bundle.solutions only.
	Path string `json:"path,omitempty" yaml:"path,omitempty" doc:"Local solution file or directory bundled with the parent, relative to the solution file's directory (or the base directory when set); bundle.solutions only" example:"./children/helper.yaml" maxLength:"4096" required:"false"`
}

// HasRegistry reports whether the dependency declares a remote OCI Source. When
// true the plugin is resolved from that remote registry; otherwise it is
// resolved from the local catalog by its Name.
func (p PluginDependency) HasRegistry() bool { return p.Source != nil && p.Source.Registry != "" }
func (p PluginDependency) HasBuilt() bool    { return p.Source != nil && p.Source.Built }

// LocalName returns the solution-local identity (alias) for the plugin. It is
// scoped to a single solution: use it only to match the plugin against that
// solution's own references (e.g. provider names in resolvers and actions).
// Never use it for anything shared across solutions -- caches, allowlists,
// pools, lock entries, or metrics; use ArtifactName (with the catalog) instead.
func (p PluginDependency) LocalName() string { return p.Name }

// ArtifactName returns the OCI artifact leaf used to fetch the plugin from its
// registry. For a sourced plugin that is Source.Artifact; for a local plugin it
// falls back to Name. Together with the catalog it is the plugin's global
// identity: use it for caches, allowlists, pools, lock entries, and metrics.
func (p PluginDependency) ArtifactName() string {
	if p.Source != nil && p.Source.Artifact != "" {
		return p.Source.Artifact
	}
	return p.Name
}

// Registry returns the OCI registry/namespace from Source, or "" when the plugin
// is a local (short-name) dependency with no Source.
func (p PluginDependency) Registry() string {
	if p.Source != nil {
		return p.Source.Registry
	}
	return ""
}

// ErrInvalidPluginSource is returned by ValidateSource for a declared Source
// that names both origins or neither.
var ErrInvalidPluginSource = errors.New("invalid plugin source")

// ValidateSource checks that a declared Source names exactly one origin:
// either a remote registry (source.registry) or the locally built copy
// (source.built). A nil Source is valid (short-name dependency).
func (p PluginDependency) ValidateSource() error {
	if p.Source == nil {
		return nil
	}
	hasRegistry := p.Source.Registry != ""
	switch {
	case p.Source.Path != "":
		return fmt.Errorf("plugin %q: source.path is only valid for bundle.solutions: %w", p.Name, ErrInvalidPluginSource)
	case hasRegistry && p.Source.Built:
		return fmt.Errorf("plugin %q: source.registry and source.built are mutually exclusive: %w", p.Name, ErrInvalidPluginSource)
	case !hasRegistry && !p.Source.Built:
		return fmt.Errorf("plugin %q: source.registry or source.built is required when source is set: %w", p.Name, ErrInvalidPluginSource)
	}
	return nil
}

// IsAliased reports whether the solution-local name (alias) differs from the
// OCI artifact leaf it resolves to. When true, callers that display or record
// the plugin should surface both LocalName() and ArtifactName().
func (p PluginDependency) IsAliased() bool {
	return p.Name != p.ArtifactName()
}

// DisplayName renders the plugin's identity for human-facing output. It returns
// the local name, annotated with the OCI artifact leaf as "local (artifact)"
// when the two differ (i.e. the dependency is aliased).
func (p PluginDependency) DisplayName() string {
	if p.IsAliased() {
		return fmt.Sprintf("%s (%s)", p.LocalName(), p.ArtifactName())
	}
	return p.LocalName()
}

func (p PluginDependency) CatalogName() string { return p.Catalog }

func (p PluginDependency) VersionConstraint() string { return p.Version }

func (p PluginDependency) PluginKind() PluginKind { return p.Kind }

// PluginKind is the type of plugin (provider, auth-handler).
type PluginKind string

const (
	// PluginKindProvider represents a provider plugin.
	PluginKindProvider PluginKind = "provider"

	// PluginKindAuthHandler represents an auth handler plugin.
	PluginKindAuthHandler PluginKind = "auth-handler"
)

// IsValid returns true if the plugin kind is a recognized value.
func (k PluginKind) IsValid() bool {
	switch k {
	case PluginKindProvider, PluginKindAuthHandler:
		return true
	default:
		return false
	}
}

// Link represents a named hyperlink with validation constraints on its fields.
// Name must be 3-30 characters and match the allowed pattern.
// URL must be a valid URI, 12-500 characters, and start with http or https.
type Link struct {
	Name string `json:"name,omitempty" yaml:"name,omitempty" doc:"The name of the link" minLength:"3" maxLength:"30" example:"Documentation" pattern:"^(\\w|\\-|\\_|\\ )+$"`
	URL  string `json:"url,omitempty" yaml:"url,omitempty" doc:"The URL of the link" minLength:"12" maxLength:"500" example:"https://google.com" format:"uri" pattern:"^(http|https):\\/\\/.+"`
}

// ToJSON serializes the Solution struct into JSON format.
// It returns the resulting JSON as a byte slice and any error encountered during marshaling.
func (s *Solution) ToJSON() ([]byte, error) {
	return json.Marshal(s)
}

// ToJSONPretty serializes the Solution struct into a pretty-printed JSON format.
// It returns the resulting JSON as a byte slice and any error encountered during marshaling.
func (s *Solution) ToJSONPretty() ([]byte, error) {
	return json.MarshalIndent(s, "", "  ")
}

// FromJSON unmarshals the provided JSON data into the Solution struct.
// It returns an error if the unmarshalling fails.
func (s *Solution) FromJSON(data []byte) error {
	if err := json.Unmarshal(data, s); err != nil {
		return err
	}
	s.rawContent = append([]byte(nil), data...)
	return nil
}

// ToYAML serializes the Solution struct into YAML format.
// It returns the resulting YAML as a byte slice, or an error if serialization fails.
func (s *Solution) ToYAML() ([]byte, error) {
	return yaml.Marshal(s)
}

// FromYAML unmarshals the provided YAML data into the Solution struct.
// It also builds a SourceMap that maps logical YAML paths to source positions.
// It returns an error if the unmarshalling process fails.
func (s *Solution) FromYAML(data []byte) error {
	if err := yaml.Unmarshal(data, s); err != nil {
		return err
	}

	s.rawContent = append([]byte(nil), data...)

	// Build source map for line/column tracking.
	// This is a best-effort operation; parsing errors are non-fatal since we
	// already successfully unmarshalled the data above.
	sm, err := sourcepos.BuildSourceMap(data, s.path)
	if err == nil {
		s.sourceMap = sm
	}

	return nil
}

// UnmarshalFromBytes attempts to unmarshal the provided byte slice into the Solution struct.
// It first tries to unmarshal using YAML format. If that fails and the content looks like JSON,
// it attempts to unmarshal using JSON format. Returns only the relevant error for clarity.
func (s *Solution) UnmarshalFromBytes(bytes []byte) error {
	if len(bytes) == 0 {
		return errors.New("no data provided to unmarshal solution")
	}
	yamlErr := s.FromYAML(bytes)
	if yamlErr == nil {
		return nil
	}
	// Only try JSON if the content looks like JSON (starts with { or [)
	trimmed := strings.TrimSpace(string(bytes))
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		if jsonErr := s.FromJSON(bytes); jsonErr == nil {
			return nil
		}
	}
	return yamlErr
}

// LoadFromBytes unmarshals the provided bytes, applies defaults, and validates the solution.
// It is a convenience helper to ensure envelope normalization happens consistently.
func (s *Solution) LoadFromBytes(bytes []byte) error {
	if s == nil {
		return errors.New("solution is nil")
	}

	if err := s.UnmarshalFromBytes(bytes); err != nil {
		return err
	}

	s.ApplyDefaults()
	return s.Validate()
}

// LoadFromBytesLenient unmarshals the provided bytes and applies defaults, but
// deliberately skips the fatal Validate() gate. It is used by advisory tooling
// (lint / validate) that must degrade gracefully: a structural problem such as
// an undefined dependsOn target should surface as a reported finding rather than
// aborting the load and hiding every other issue behind the first one. Parse
// errors (malformed YAML/JSON) are still returned, since without a parsed
// solution there is nothing to inspect. Callers that require a fully valid
// solution (run / build) must use LoadFromBytes instead.
func (s *Solution) LoadFromBytesLenient(bytes []byte) error {
	if s == nil {
		return errors.New("solution is nil")
	}

	if err := s.UnmarshalFromBytes(bytes); err != nil {
		return err
	}

	s.ApplyDefaults()
	return nil
}

// GetPath returns the file system path associated with the Solution.
func (s *Solution) GetPath() string {
	return s.path
}

// Provenance returns a human-meaningful origin string for the solution, used as
// the runtime SolutionMeta.source delivered to providers. It prefers the local
// file system path the solution was loaded from; when that is empty (e.g. a
// solution loaded from a catalog reference, bundle, or stdin) it falls back to
// the author-declared metadata.source (typically the source repository URL).
// Returns an empty string when neither is known.
func (s *Solution) Provenance() string {
	if s.path != "" {
		return s.path
	}
	return s.Metadata.Source
}

// RawContent returns a copy of the original bytes used to parse this solution.
// It preserves the original formatting for round-trip fidelity.
// Returns nil if the solution was not loaded from bytes.
func (s *Solution) RawContent() []byte {
	if s.rawContent == nil {
		return nil
	}
	out := make([]byte, len(s.rawContent))
	copy(out, s.rawContent)
	return out
}

// SetRawContent overrides the original bytes used to parse this solution.
//
// This is used by compose (deepCopySolution) to preserve the user's authored
// bytes across a struct round-trip. Marshaling the typed struct back to YAML
// materializes zero-value fields (e.g. an action's empty name) that were never
// present in the source file, which would otherwise poison schema-lint. Passing
// nil clears the stored content.
func (s *Solution) SetRawContent(data []byte) {
	if data == nil {
		s.rawContent = nil
		return
	}
	s.rawContent = append([]byte(nil), data...)
}

// SetPath sets the path for the Solution.
// It updates the internal path field with the provided value.
func (s *Solution) SetPath(path string) {
	s.path = path
}

// SourceMap returns the source map for this solution, if available.
// The source map is populated during FromYAML and maps logical YAML paths
// (e.g., "spec.resolvers.appName") to source positions (line, column, file).
// Returns nil if the solution was not loaded from YAML or if source map building failed.
func (s *Solution) SourceMap() *sourcepos.SourceMap {
	if s == nil {
		return nil
	}
	return s.sourceMap
}

// SetSourceMap sets the source map for this solution.
// This is useful when composing solutions from multiple files.
func (s *Solution) SetSourceMap(sm *sourcepos.SourceMap) {
	if s == nil {
		return
	}
	s.sourceMap = sm
}

// ComposedParts returns a defensive copy of the composed fragment records
// attached to this solution by bundler.Compose, or nil when the solution has
// no composed parts.
func (s *Solution) ComposedParts() []ComposedPart {
	if s == nil || len(s.composedParts) == 0 {
		return nil
	}
	out := make([]ComposedPart, len(s.composedParts))
	for i, p := range s.composedParts {
		var raw []byte
		if p.RawContent != nil {
			raw = append([]byte(nil), p.RawContent...)
		}
		out[i] = ComposedPart{
			Path:       p.Path,
			RawContent: raw,
			SourceMap:  p.SourceMap,
		}
	}
	return out
}

// SetComposedParts attaches composed fragment records to this solution, copying
// the slice and each part's RawContent bytes. Passing nil or an empty slice
// clears any stored composed parts.
func (s *Solution) SetComposedParts(parts []ComposedPart) {
	if s == nil {
		return
	}
	if len(parts) == 0 {
		s.composedParts = nil
		return
	}
	copied := make([]ComposedPart, len(parts))
	for i, p := range parts {
		var raw []byte
		if p.RawContent != nil {
			raw = append([]byte(nil), p.RawContent...)
		}
		copied[i] = ComposedPart{
			Path:       p.Path,
			RawContent: raw,
			SourceMap:  p.SourceMap,
		}
	}
	s.composedParts = copied
}

// ApplyDefaults populates default values for optional top-level fields.
// It is safe to call on a nil receiver.
func (s *Solution) ApplyDefaults() {
	if s == nil {
		return
	}
	if s.APIVersion == "" {
		s.APIVersion = DefaultAPIVersion
	}
	if s.Kind == "" {
		s.Kind = SolutionKind
	}
	if s.Metadata.Version == nil {
		v := *defaultVersion
		s.Metadata.Version = &v
	}
	if s.Catalog.Visibility == "" {
		s.Catalog.Visibility = "private"
	}

	// Default plugin kind to "provider" when omitted. This is the most common
	// kind and prevents plugins from being silently skipped during registration
	// (RegisterFetchedPlugins filters on Kind == PluginKindProvider).
	for i := range s.Bundle.Plugins {
		if s.Bundle.Plugins[i].Kind == "" {
			s.Bundle.Plugins[i].Kind = PluginKindProvider
		}
	}
}

// Validate performs lightweight runtime validation on the Solution envelope.
// It enforces apiVersion/kind, required metadata, and catalog enums.
func (s *Solution) Validate() error {
	if s == nil {
		return errors.New("solution is nil")
	}

	var problems []string

	if s.APIVersion != DefaultAPIVersion {
		problems = append(problems, fmt.Sprintf("apiVersion must be %s", DefaultAPIVersion))
	}
	if s.Kind != SolutionKind {
		problems = append(problems, fmt.Sprintf("kind must be %s", SolutionKind))
	}
	if s.Metadata.Name == "" {
		problems = append(problems, "metadata.name is required")
	}

	if vis := s.Catalog.Visibility; vis != "" {
		switch vis {
		case "public", "private", "internal":
		default:
			problems = append(problems, "catalog.visibility must be public, private, or internal when set")
		}
	}

	problems = append(problems, stateConfigProblems(s.State)...)

	if len(problems) > 0 {
		return fmt.Errorf("solution validation failed: %s", strings.Join(problems, "; "))
	}

	// Validate spec section (resolvers, templates, actions)
	if err := s.ValidateSpec(); err != nil {
		return err
	}

	return nil
}

// stateConfigProblems reports the structural state configuration problems
// that make a run impossible (a load block with no provider, or a save target
// with nothing to write to). Advisory problems -- for example a checkpoint on
// an intent-format target -- are left to lint.
func stateConfigProblems(cfg *state.Config) []string {
	if cfg == nil {
		return nil
	}

	var problems []string
	if cfg.Load != nil && cfg.Load.Provider == "" {
		problems = append(problems, "state.load.provider is required when state.load is configured")
	}
	for i, target := range cfg.Save {
		switch {
		case target.Extends == "" && target.Provider == "":
			problems = append(problems, fmt.Sprintf("state.save[%d].provider is required unless extends is set", i))
		case target.Extends == "":
			// A regular target naming its own provider.
		case target.Extends != state.ExtendsLoad:
			problems = append(problems, fmt.Sprintf("state.save[%d].extends must be %q", i, state.ExtendsLoad))
		case target.Provider != "":
			problems = append(problems, fmt.Sprintf("state.save[%d]: extends and provider are mutually exclusive", i))
		case cfg.Load == nil:
			problems = append(problems, fmt.Sprintf("state.save[%d].extends: %s requires a state.load block", i, state.ExtendsLoad))
		}
	}
	return problems
}

// ReferencedProviderNames returns the unique, sorted set of provider names
// referenced anywhere in the solution that must be registered before
// execution. It is the whole-solution superset of Spec.ReferencedProviderNames:
// every provider used by resolver phases, reusable calls, and workflow actions,
// plus the state providers (state.load.provider and each state.save target's
// provider) when state is configured.
//
// State providers are included because the state manager executes them
// (state_load / state_save) around a run, so they must be resolvable,
// fetchable, and declared just like any spec-referenced provider. An
// extends: load save target reuses the load provider, so it adds nothing.
// Prefer this over Spec.ReferencedProviderNames() when validating, fetching,
// or registering the providers a solution needs.
func (s *Solution) ReferencedProviderNames() []string {
	if s == nil {
		return nil
	}
	names := s.Spec.ReferencedProviderNames()
	if s.State == nil {
		return names
	}
	merged := slices.Clone(names)
	add := func(p string) {
		if p != "" && !slices.Contains(merged, p) {
			merged = append(merged, p)
		}
	}
	if s.State.Load != nil {
		add(s.State.Load.Provider)
	}
	for _, target := range s.State.Save {
		add(target.Provider)
	}
	if len(merged) == len(names) {
		return names
	}
	slices.Sort(merged)
	return merged
}

// ReferencedAuthHandlerNames returns the unique, sorted set of auth handler
// names statically referenced anywhere in the solution -- including
// Spec.ReferencedAuthHandlerNames() (identity provider literal "handler" inputs
// and tkn: ValueRefs across resolvers, workflow actions, finally actions, and
// spec.calls), state configuration (enabled, load.inputs, save[*].enabled,
// save[*].inputs), and bundle.plugins[*].defaults.
func (s *Solution) ReferencedAuthHandlerNames() []string {
	if s == nil {
		return nil
	}
	names := s.Spec.ReferencedAuthHandlerNames()
	merged := slices.Clone(names)
	add := func(h string) {
		if h != "" && !slices.Contains(merged, h) {
			merged = append(merged, h)
		}
	}
	addVR := func(vr *spec.ValueRef) {
		for _, h := range vr.ReferencedAuthHandlers() {
			add(h)
		}
	}
	addMap := func(m map[string]*spec.ValueRef) {
		for _, vr := range m {
			addVR(vr)
		}
	}

	if s.State != nil {
		addVR(s.State.Enabled)
		if s.State.Load != nil {
			addMap(s.State.Load.Inputs)
		}
		for _, target := range s.State.Save {
			addVR(target.Enabled)
			addMap(target.Inputs)
		}
	}

	for _, bp := range s.Bundle.Plugins {
		addMap(bp.Defaults)
	}

	if len(merged) == len(names) {
		return names
	}
	slices.Sort(merged)
	return merged
}
