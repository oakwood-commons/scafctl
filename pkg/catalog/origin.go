// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidOriginFilter is returned when a user-supplied --origin filter is malformed.
var ErrInvalidOriginFilter = errors.New("invalid origin filter")

// OriginFilterKind classifies how an OriginFilter matches artifacts.
type OriginFilterKind int

const (
	// OriginFilterAny matches artifacts from any origin.
	OriginFilterAny OriginFilterKind = iota
	// OriginFilterBuilt matches locally built artifacts ("built" or "local").
	OriginFilterBuilt
	// OriginFilterPulled matches locally pulled artifacts ("pulled" or "pulled:<catalog>").
	OriginFilterPulled
	// OriginFilterAutoCached matches auto-cached local artifacts ("auto-cached" or "auto-cached:<catalog>").
	OriginFilterAutoCached
	// OriginFilterRemote matches artifacts listed from remote catalogs ("remote").
	OriginFilterRemote
)

// OriginFilter selects artifacts by provenance in list and search views.
type OriginFilter struct {
	Kind            OriginFilterKind
	Target          string
	CanonicalTarget string
}

// WithCanonicalTarget returns a copy of f that also matches canonicalTarget
// (for example, the canonical registry/repository resolved from a named catalog).
func (f OriginFilter) WithCanonicalTarget(canonicalTarget string) OriginFilter {
	f.CanonicalTarget = strings.TrimSpace(canonicalTarget)
	return f
}

// catalogIncludesLocal reports whether catalogField is empty (untagged local
// struct) or includes the local catalog among comma-separated merged catalog names
// (such as "local" or "local, official").
func catalogIncludesLocal(catalogField string) bool {
	if strings.TrimSpace(catalogField) == "" {
		return true
	}
	for _, seg := range strings.Split(catalogField, ",") {
		if strings.EqualFold(strings.TrimSpace(seg), LocalCatalogName) {
			return true
		}
	}
	return false
}

// ArtifactOrigin returns a human-readable origin label for info.
// Locally stored artifacts return their explicit AnnotationOrigin ("built",
// "auto-cached from <catalog>", "pulled from <catalog>") or derive
// "pulled from <canonical>" / "built" from reference provenance. Remote
// catalog entries always return empty string so remote-only listings never
// imply a local pull occurred.
func ArtifactOrigin(info ArtifactInfo) string {
	if !catalogIncludesLocal(info.Catalog) {
		return ""
	}
	if orig := strings.TrimSpace(info.Annotations[AnnotationOrigin]); orig != "" {
		return orig
	}
	if src := strings.TrimSpace(info.Annotations[AnnotationSourceCanonical]); src != "" {
		return "pulled from " + src
	}
	if info.Reference.Remote != "" {
		return "pulled from " + info.Reference.Remote
	}
	if strings.TrimSpace(info.Catalog) != "" && info.Reference.Built {
		return originBuilt
	}
	return ""
}

// ParseOriginFilter parses a --origin filter string used by catalog list.
// Accepted forms:
//   - ""                           -> match all origins
//   - "built" | "local"            -> locally built artifacts
//   - "pulled" | "pulled:<cat>"    -> locally pulled artifacts (optionally scoped to <cat>)
//   - "auto-cached" | "auto-cached:<cat>" -> auto-cached local artifacts (optionally scoped to <cat>)
//   - "remote"                     -> remote catalog artifacts
//   - "<registry-url>"             -> locally pulled artifacts from that registry URL
func ParseOriginFilter(raw string) (OriginFilter, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return OriginFilter{Kind: OriginFilterAny}, nil
	}

	lower := strings.ToLower(trimmed)
	switch {
	case lower == SourceBuiltKeyword || lower == LocalCatalogName:
		return OriginFilter{Kind: OriginFilterBuilt}, nil
	case lower == "pulled":
		return OriginFilter{Kind: OriginFilterPulled}, nil
	case strings.HasPrefix(lower, "pulled:"):
		target := strings.TrimSpace(trimmed[len("pulled:"):])
		if target == "" {
			return OriginFilter{}, fmt.Errorf("%w %q: catalog name or URL required after 'pulled:'", ErrInvalidOriginFilter, raw)
		}
		return OriginFilter{Kind: OriginFilterPulled, Target: normalizeOriginTarget(target)}, nil
	case lower == "auto-cached":
		return OriginFilter{Kind: OriginFilterAutoCached}, nil
	case strings.HasPrefix(lower, "auto-cached:"):
		target := strings.TrimSpace(trimmed[len("auto-cached:"):])
		if target == "" {
			return OriginFilter{}, fmt.Errorf("%w %q: catalog name or URL required after 'auto-cached:'", ErrInvalidOriginFilter, raw)
		}
		return OriginFilter{Kind: OriginFilterAutoCached, Target: normalizeOriginTarget(target)}, nil
	case lower == "remote":
		return OriginFilter{Kind: OriginFilterRemote}, nil
	case LooksLikeCatalogURL(trimmed):
		registry, repository := ParseCatalogURL(trimmed)
		if registry == "" {
			return OriginFilter{}, fmt.Errorf("%w %q: empty registry in URL", ErrInvalidOriginFilter, raw)
		}
		return OriginFilter{Kind: OriginFilterPulled, Target: CanonicalRemoteCatalogID(registry, repository)}, nil
	default:
		return OriginFilter{}, fmt.Errorf(
			"%w %q: must be 'built' ('local'), 'pulled[:<catalog>]', 'auto-cached[:<catalog>]', 'remote', or a registry URL",
			ErrInvalidOriginFilter, raw,
		)
	}
}

func normalizeOriginTarget(target string) string {
	if LooksLikeCatalogURL(target) {
		registry, repository := ParseCatalogURL(target)
		if registry != "" {
			return CanonicalRemoteCatalogID(registry, repository)
		}
	}
	return target
}

// LocalOnly reports whether the filter can only match artifacts stored in the
// local catalog, allowing callers to skip remote catalog queries.
func (f OriginFilter) LocalOnly() bool {
	switch f.Kind {
	case OriginFilterBuilt, OriginFilterPulled, OriginFilterAutoCached:
		return true
	case OriginFilterAny, OriginFilterRemote:
		return false
	default:
		return false
	}
}

// Matches reports whether info satisfies the origin filter.
func (f OriginFilter) Matches(info ArtifactInfo) bool {
	switch f.Kind {
	case OriginFilterAny:
		return true
	case OriginFilterRemote:
		return info.Catalog != "" && !catalogIncludesLocal(info.Catalog)
	case OriginFilterBuilt, OriginFilterPulled, OriginFilterAutoCached:
		if !catalogIncludesLocal(info.Catalog) {
			return false
		}
	}

	orig := strings.ToLower(ArtifactOrigin(info))
	canon := strings.ToLower(strings.TrimSpace(info.Annotations[AnnotationSourceCanonical]))
	rem := strings.ToLower(strings.TrimSpace(info.Reference.Remote))

	switch f.Kind {
	case OriginFilterBuilt:
		return orig == originBuilt || (orig == "" && info.Reference.Built && canon == "" && rem == "")
	case OriginFilterAutoCached:
		if !strings.HasPrefix(orig, "auto-cached") {
			return false
		}
		if f.Target == "" && f.CanonicalTarget == "" {
			return true
		}
		src := extractOriginSource(orig, "auto-cached")
		return f.matchesTargets(src, canon, rem)
	case OriginFilterPulled:
		isPulled := strings.HasPrefix(orig, "pulled") || (!strings.HasPrefix(orig, "auto-cached") && (canon != "" || rem != ""))
		if !isPulled {
			return false
		}
		if f.Target == "" && f.CanonicalTarget == "" {
			return true
		}
		src := extractOriginSource(orig, "pulled")
		return f.matchesTargets(src, canon, rem)
	case OriginFilterAny, OriginFilterRemote:
		return false
	default:
		return false
	}
}

func extractOriginSource(origLower, prefix string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(origLower, prefix))
	rest = strings.TrimSpace(strings.TrimPrefix(rest, "from "))
	rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
	return rest
}

func (f OriginFilter) matchesTargets(candidates ...string) bool {
	if f.Target != "" && matchesOriginTarget(strings.ToLower(f.Target), candidates...) {
		return true
	}
	if f.CanonicalTarget != "" && matchesOriginTarget(strings.ToLower(f.CanonicalTarget), candidates...) {
		return true
	}
	return false
}

func matchesOriginTarget(targetLower string, candidates ...string) bool {
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if c == targetLower || strings.HasPrefix(c, targetLower+"/") || strings.HasPrefix(c, targetLower+":") {
			return true
		}
	}
	return false
}
