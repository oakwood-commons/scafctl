// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package errfmt formats Go error chains into concise human-facing CLI error
// messages with wrapper deduplication and actionable remediation hints.
package errfmt

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"oras.land/oras-go/v2/registry/remote/errcode"
)

// solutionPassThroughPrefixes are outer error-wrapping prefixes stripped when
// the inner clause already names the concrete solution operation or failure.
var solutionPassThroughPrefixes = []string{
	"loading solution: ",
	"failed to load solution: ",
	"resolving solution path: ",
}

// concreteSolutionClauses are inner message prefixes that already establish
// solution-loading context on their own, making an outer pass-through prefix
// redundant.
var concreteSolutionClauses = []string{
	"reading solution",
	"parsing solution",
	"fetching solution",
	`loading solution "`,
	"composing solution",
	`resolving solution path "`,
	"no solution",
	"multiple solution",
	"invalid solution reference",
}

// Format transforms err into a human-friendly message and optional remediation
// hints using binaryPrefix (defaulting to settings.CliBinaryName when empty).
// When debug is true, Message preserves err.Error() verbatim so the full Go %w
// wrap chain remains visible for troubleshooting.
func Format(err error, binaryPrefix string, debug bool) writer.FormattedError {
	return formatWithConfig(err, binaryPrefix, debug, nil, "", "")
}

// FormatterOption customizes context-aware error formatting in NewFormatter.
type FormatterOption func(*formatterOptions)

type formatterOptions struct {
	selectedCatalog string
	authProfile     string
}

// WithSelectedCatalog supplies the explicitly selected catalog name or URL
// (for example from --catalog) so auth remediation hints prefer that catalog's
// configured authProvider when multiple catalogs share the same registry host.
func WithSelectedCatalog(catalogName string) FormatterOption {
	return func(o *formatterOptions) {
		o.selectedCatalog = strings.TrimSpace(catalogName)
	}
}

// WithAuthProfile supplies the raw request-scoped auth profile override (for
// example from --auth-profile, <ENV_PREFIX>_AUTH_PROFILE, or
// catalog.RequestAuthProfileFromContext) so auth remediation hints match the
// effective profile used during token retrieval.
func WithAuthProfile(profile string) FormatterOption {
	return func(o *formatterOptions) {
		o.authProfile = strings.TrimSpace(profile)
	}
}

// NewFormatter returns a writer.ErrorFormatter that resolves registry auth
// hints against cfg (honoring WithSelectedCatalog, WithAuthProfile, OCI
// /v2/<repo> paths, unambiguous catalog authProvider entries, and
// Auth.CustomOAuth2 mappings) in addition to built-in host inference.
func NewFormatter(cfg *config.Config, opts ...FormatterOption) writer.ErrorFormatter {
	var fo formatterOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&fo)
		}
	}
	return func(err error, binaryPrefix string, debug bool) writer.FormattedError {
		return formatWithConfig(err, binaryPrefix, debug, cfg, fo.selectedCatalog, fo.authProfile)
	}
}

func formatWithConfig(err error, binaryPrefix string, debug bool, cfg *config.Config, selectedCatalog, authProfile string) writer.FormattedError {
	if isNilError(err) {
		return writer.FormattedError{}
	}

	explicitBin := strings.TrimSpace(binaryPrefix)
	bin := explicitBin
	if bin == "" {
		bin = settings.CliBinaryName
	}

	msg := err.Error()
	cleanErr := sanitizeErrorTree(err)
	var inlineHints []string
	if !debug {
		msg, inlineHints = extractInlineHints(msg, explicitBin)
		msg = deduplicateMessage(cleanErr, msg)
	}

	return writer.FormattedError{
		Message: msg,
		Hints:   collectHints(cleanErr, msg, bin, cfg, selectedCatalog, authProfile, inlineHints),
	}
}

func isNilError(err error) bool {
	if err == nil {
		return true
	}
	v := reflect.ValueOf(err)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

type multiUnwrapper interface {
	Unwrap() []error
}

// sanitizeErrorTree returns err unchanged when its unwrap graph contains no
// typed-nil error pointers (zero allocations on the normal path). When a
// wrapper embeds a typed-nil error pointer (such as (*auth.Error)(nil) or
// (*fs.PathError)(nil)), stdlib errors.Is/errors.As would call Unwrap() on the
// nil receiver and panic; sanitizeErrorTree flattens only the non-nil nodes so
// sentinel and typed matching remain safe.
func sanitizeErrorTree(err error) error {
	if !hasTypedNilInTree(err) {
		return err
	}
	var nodes []error
	var collect func(error)
	collect = func(cur error) {
		if isNilError(cur) {
			return
		}
		nodes = append(nodes, isolatedError{err: cur})
		if next := errors.Unwrap(cur); next != nil {
			collect(next)
			return
		}
		if mu, ok := any(cur).(multiUnwrapper); ok {
			for _, child := range mu.Unwrap() {
				collect(child)
			}
		}
	}
	collect(err)
	return errors.Join(nodes...)
}

func hasTypedNilInTree(err error) bool {
	if err == nil {
		return false
	}
	if isNilError(err) {
		return true
	}
	if next := errors.Unwrap(err); next != nil {
		return hasTypedNilInTree(next)
	}
	if mu, ok := any(err).(multiUnwrapper); ok {
		for _, child := range mu.Unwrap() {
			if hasTypedNilInTree(child) {
				return true
			}
		}
	}
	return false
}

type isolatedError struct {
	err error
}

func (i isolatedError) Error() string {
	return i.err.Error()
}

func (i isolatedError) Is(target error) bool {
	if i.err == target { //nolint:errorlint // isolated single-node comparison after flattening unwrap edges
		return true
	}
	if x, ok := any(i.err).(interface{ Is(error) bool }); ok {
		return x.Is(target)
	}
	return false
}

func (i isolatedError) As(target any) bool {
	if target == nil {
		return false
	}
	val := reflect.ValueOf(target)
	if val.Kind() != reflect.Pointer || val.IsNil() {
		return false
	}
	targetType := val.Type().Elem()
	errVal := reflect.ValueOf(i.err)
	if errVal.Type().AssignableTo(targetType) {
		val.Elem().Set(errVal)
		return true
	}
	if x, ok := any(i.err).(interface{ As(any) bool }); ok {
		return x.As(target)
	}
	return false
}

func deduplicateMessage(err error, msg string) string {
	pathErrs, linkErrs := collectOSErrors(err)

	for _, pe := range pathErrs {
		if pe == nil || isNilError(pe.Err) {
			continue
		}
		target := ": " + pe.Error()
		idx := strings.Index(msg, target)
		if idx <= 0 {
			continue
		}
		lineStart := strings.LastIndexByte(msg[:idx], '\n') + 1
		if idx <= lineStart {
			continue
		}
		if prefixMentionsPath(msg[lineStart:idx], pe.Path) {
			msg = msg[:idx] + ": " + pe.Err.Error() + msg[idx+len(target):]
		}
	}

	for _, le := range linkErrs {
		if le == nil || isNilError(le.Err) {
			continue
		}
		target := ": " + le.Error()
		idx := strings.Index(msg, target)
		if idx <= 0 {
			continue
		}
		lineStart := strings.LastIndexByte(msg[:idx], '\n') + 1
		if idx <= lineStart {
			continue
		}
		linePrefix := msg[lineStart:idx]
		if prefixMentionsPath(linePrefix, le.Old) && prefixMentionsPath(linePrefix, le.New) {
			msg = msg[:idx] + ": " + le.Err.Error() + msg[idx+len(target):]
		}
	}

	msg = stripActionProviderWrappers(msg)
	msg = stripSolutionPassThroughPrefixes(msg)
	msg = stripRedundantReferencePrefix(msg)
	msg = collapseAdjacentDuplicateClauses(msg)
	return msg
}

func collectOSErrors(err error) ([]*fs.PathError, []*os.LinkError) {
	var (
		pathErrs []*fs.PathError
		linkErrs []*os.LinkError
	)
	var walk func(error)
	walk = func(cur error) {
		if isNilError(cur) {
			return
		}
		if iso, ok := any(cur).(isolatedError); ok {
			cur = iso.err
		}
		if pe, ok := any(cur).(*fs.PathError); ok {
			pathErrs = append(pathErrs, pe)
		}
		if le, ok := any(cur).(*os.LinkError); ok {
			linkErrs = append(linkErrs, le)
		}
		if next := errors.Unwrap(cur); next != nil {
			walk(next)
			return
		}
		if mu, ok := any(cur).(multiUnwrapper); ok {
			for _, child := range mu.Unwrap() {
				walk(child)
			}
		}
	}
	walk(err)
	return pathErrs, linkErrs
}

func prefixMentionsPath(prefix, p string) bool {
	if p == "" || prefix == "" {
		return false
	}
	if strings.ContainsAny(p, `/\`) && strings.Contains(prefix, p) {
		return true
	}
	base := baseAnySlash(p)
	if !isMeaningfulBase(base) {
		return false
	}
	if strings.Contains(prefix, `"`+base+`"`) || strings.Contains(prefix, "'"+base+"'") {
		return true
	}
	if !strings.Contains(base, ".") {
		return false
	}
	return containsBoundedToken(prefix, base)
}

func baseAnySlash(p string) string {
	trimmed := strings.TrimRight(p, `/\`)
	if trimmed == "" {
		return ""
	}
	idx := strings.LastIndexAny(trimmed, `/\`)
	if idx == -1 {
		return trimmed
	}
	return trimmed[idx+1:]
}

func isMeaningfulBase(base string) bool {
	return base != "" && base != "." && base != ".." && base != "/" && base != `\`
}

// containsBoundedToken reports whether prefix contains token delimited on both
// sides by non-identifier characters so short basenames (such as "in") never
// false-match substrings inside words (such as "reading").
func containsBoundedToken(prefix, token string) bool {
	start := 0
	for start <= len(prefix)-len(token) {
		rel := strings.Index(prefix[start:], token)
		if rel < 0 {
			return false
		}
		pos := start + rel
		end := pos + len(token)
		leftOK := pos == 0 || !isIdentChar(prefix[pos-1])
		rightOK := end == len(prefix) || !isIdentChar(prefix[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
	return false
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// stripActionProviderWrappers strips leading internal action retry and provider
// execution wrapper prefixes ("action failed after N attempt(s): " and
// "provider execution failed: [<provider>: ]"), optionally following a single
// outer action-execution prefix (such as "action execution failed: "). Once
// inner error text begins, scanning stops so untrusted inner messages are never
// rewritten.
func stripActionProviderWrappers(msg string) string {
	var out strings.Builder
	remaining := msg
	changed := false
	seenOuterAction := false
	for {
		clause, rest, ok := cutUnquotedColonSpace(remaining)
		if !ok || rest == "" {
			if !changed {
				return msg
			}
			out.WriteString(remaining)
			return out.String()
		}
		if isActionRetryClause(clause) {
			remaining = rest
			changed = true
			continue
		}
		if clause == "provider execution failed" {
			remaining = rest
			changed = true
			if prov, afterProv, hasProv := cutUnquotedColonSpace(remaining); hasProv && afterProv != "" && isProviderNameToken(prov) {
				remaining = afterProv
			}
			continue
		}
		if !changed && !seenOuterAction && isOuterActionPrefix(clause) {
			seenOuterAction = true
			out.WriteString(clause)
			out.WriteString(": ")
			remaining = rest
			continue
		}
		if !changed {
			return msg
		}
		out.WriteString(remaining)
		return out.String()
	}
}

func isOuterActionPrefix(clause string) bool {
	if clause == "action execution failed" {
		return true
	}
	return strings.HasPrefix(clause, "action ") && strings.HasSuffix(clause, " failed")
}

func isActionRetryClause(s string) bool {
	rest, ok := strings.CutPrefix(s, "action failed after ")
	if !ok {
		return false
	}
	digits, ok := strings.CutSuffix(rest, " attempt(s)")
	if !ok || digits == "" {
		return false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return true
}

// isProviderNameToken reports whether s matches scafctl provider identifier
// syntax (lowercase ASCII letter followed by lowercase alphanumerics, hyphens,
// or underscores). It intentionally excludes dotted filenames (config.yaml),
// numeric status codes (403), and uppercase errno names (EACCES).
func isProviderNameToken(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		b := s[i]
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

func stripSolutionPassThroughPrefixes(msg string) string {
	candidate := msg
	stripped := false
	for {
		matched := false
		for _, pfx := range solutionPassThroughPrefixes {
			if after, ok := strings.CutPrefix(candidate, pfx); ok {
				candidate = after
				stripped = true
				matched = true
				break
			}
		}
		if !matched {
			break
		}
	}
	if stripped && hasAnyPrefix(candidate, concreteSolutionClauses) {
		return candidate
	}
	return msg
}

func stripRedundantReferencePrefix(msg string) string {
	for strings.HasPrefix(msg, "invalid reference: invalid reference ") {
		msg = strings.TrimPrefix(msg, "invalid reference: ")
	}
	return msg
}

func collapseAdjacentDuplicateClauses(msg string) string {
	for {
		clause, rest, ok := cutUnquotedColonSpace(msg)
		if !ok || clause == "" {
			return msg
		}
		if rest == clause || strings.HasPrefix(rest, clause+": ") {
			msg = rest
			continue
		}
		return msg
	}
}

func cutUnquotedColonSpace(s string) (string, string, bool) {
	inQuotes := false
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '"' && !isOddBackslashEscaped(s, i) {
			inQuotes = !inQuotes
			continue
		}
		if !inQuotes && s[i] == ':' && s[i+1] == ' ' {
			return s[:i], s[i+2:], true
		}
	}
	return "", "", false
}

func isOddBackslashEscaped(s string, idx int) bool {
	backslashes := 0
	for j := idx - 1; j >= 0 && s[j] == '\\'; j-- {
		backslashes++
	}
	return backslashes%2 == 1
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

const inlineHintPrefix = "(hint: "

func extractInlineHints(msg, explicitBin string) (string, []string) {
	if !strings.Contains(msg, inlineHintPrefix) {
		return msg, nil
	}
	var (
		b          strings.Builder
		hints      []string
		changed    bool
		copiedUpTo int
		searchFrom int
	)
	for searchFrom < len(msg) {
		rel := strings.Index(msg[searchFrom:], inlineHintPrefix)
		if rel < 0 {
			break
		}
		openIdx := searchFrom + rel
		bodyStart := openIdx + len(inlineHintPrefix)
		endRel := strings.IndexAny(msg[bodyStart:], ")\n")
		if endRel < 0 {
			break
		}
		if msg[bodyStart+endRel] != ')' {
			searchFrom = bodyStart + endRel + 1
			continue
		}
		closeIdx := bodyStart + endRel
		body := strings.TrimSpace(msg[bodyStart:closeIdx])
		normalized, ok := normalizeRecognizedInlineHint(body, explicitBin)
		if !ok {
			searchFrom = closeIdx + 1
			continue
		}
		if !changed {
			b.Grow(len(msg))
			changed = true
		}
		cutStart := openIdx
		if cutStart > copiedUpTo && msg[cutStart-1] == ' ' {
			cutStart--
		}
		b.WriteString(msg[copiedUpTo:cutStart])
		hints = append(hints, normalized)
		copiedUpTo = closeIdx + 1
		searchFrom = closeIdx + 1
	}
	if !changed {
		return msg, nil
	}
	b.WriteString(msg[copiedUpTo:])
	return strings.TrimSpace(b.String()), hints
}

func normalizeRecognizedInlineHint(body, explicitBin string) (string, bool) {
	if strings.Contains(body, "plugins install") && strings.Contains(body, "while online") {
		if explicitBin != "" && strings.HasPrefix(body, "run '") {
			if oldBin, _, ok := strings.Cut(body[len("run '"):], " plugins install"); ok && oldBin != "" {
				rewritten := strings.ReplaceAll(body, "'"+oldBin+" plugins install", "'"+explicitBin+" plugins install")
				rewritten = strings.ReplaceAll(rewritten, "'"+oldBin+" config'", "'"+explicitBin+" config'")
				return rewritten, true
			}
		}
		return body, true
	}
	if strings.HasPrefix(body, "registry returned 500 while using ") && strings.Contains(body, "try re-authenticating") {
		return body, true
	}
	return "", false
}

func hasHintContaining(hints []string, substr string) bool {
	for _, h := range hints {
		if strings.Contains(h, substr) {
			return true
		}
	}
	return false
}

func collectHints(err error, msg, bin string, cfg *config.Config, selectedCatalog, authProfile string, inlineHints []string) []string {
	var hints []string
	addHint := func(h string) {
		h = strings.TrimSpace(h)
		if h == "" {
			return
		}
		for _, existing := range hints {
			if existing == h {
				return
			}
		}
		hints = append(hints, h)
	}
	for _, h := range inlineHints {
		addHint(h)
	}

	if errors.Is(err, load.ErrNoSolutionFound) {
		if !strings.Contains(msg, "new solution") && !strings.Contains(msg, "--tests-path") {
			addHint(fmt.Sprintf(`pass -f <path> or run '%s new solution <name> --description "<description>" --output-file solution.yaml' to scaffold one.`, bin))
		}
	}

	if errors.Is(err, load.ErrAmbiguousSolution) {
		if !strings.Contains(msg, "; use -f/--file") && !strings.Contains(msg, "use -f ") {
			addHint("pass -f <file> to select one explicitly.")
		}
	}

	switch {
	case errors.Is(err, source.ErrInvalidRef):
		if !strings.Contains(msg, "my-app@1.2.0") {
			addHint("use '<name>@<version>' (e.g. 'my-app@1.2.0'), an OCI reference ('ghcr.io/org/my-app@1.2.0'), or '-f ./solution.yaml' for a local file.")
		}
	case errors.Is(err, catalog.ErrInvalidReference):
		if !hasInlineCatalogRefGuidance(msg) {
			addHint("use '<name>@<version>' (e.g. 'my-app@1.2.0') or a full OCI reference ('ghcr.io/org/solutions/my-app@1.2.0').")
		}
	}

	if h := resolveAuthHint(err, msg, bin, cfg, selectedCatalog, authProfile); h != "" {
		addHint(h)
	}

	switch {
	case errors.Is(err, prepare.ErrMissingLockFile):
		if !strings.Contains(msg, "build solution") && !strings.Contains(msg, "package solution") {
			addHint(fmt.Sprintf("run '%s build solution' to generate solution.lock.", bin))
		}
	case errors.Is(err, prepare.ErrInvalidLock) || errors.Is(err, bundler.ErrInvalidLockFile):
		if !strings.Contains(msg, "build solution") && !strings.Contains(msg, "package solution") {
			addHint(fmt.Sprintf("repair or restore solution.lock, or remove it and run '%s build solution' to regenerate it.", bin))
		}
	case errors.Is(err, plugin.ErrLockStale):
		if !strings.Contains(msg, "lock update") && !strings.Contains(msg, "build solution") && !strings.Contains(msg, "package solution") {
			addHint(fmt.Sprintf("run '%s lock update' or '%s build solution' to update solution.lock.", bin, bin))
		}
	}

	if errors.Is(err, catalog.ErrCatalogUnreachable) {
		_, hasPluginStage := plugin.ErrorStage(err)
		if hasPluginStage || strings.Contains(msg, "plugin ") {
			lowerMsg := strings.ToLower(msg)
			if !hasHintContaining(hints, "plugins install") && !strings.Contains(lowerMsg, "(hint:") && !strings.Contains(msg, "plugins install") {
				addHint(fmt.Sprintf("run '%s plugins install' while online or '%s plugins install --official --if-missing' to pre-fetch official plugins, configure an OCI mirror in '%s config' catalogs, or use a vendored solution bundle.", bin, bin, bin))
			}
		}
	}

	if errors.Is(err, secrets.ErrKeyringAccess) ||
		errors.Is(err, secrets.ErrKeyringUnavailable) ||
		errors.Is(err, secrets.ErrKeyringReadOnly) ||
		errors.Is(err, secrets.ErrCorrupted) ||
		errors.Is(err, secrets.ErrOrphanedSecrets) {
		if !strings.Contains(msg, " doctor") && !strings.Contains(msg, "auth diagnose") {
			addHint(fmt.Sprintf("run '%s doctor' or '%s auth diagnose' to inspect keyring and secrets setup.", bin, bin))
		}
	}

	if errors.Is(err, os.ErrExist) {
		lowerMsg := strings.ToLower(msg)
		if !strings.Contains(lowerMsg, "--force") && !strings.Contains(lowerMsg, "on-conflict") && !strings.Contains(lowerMsg, "onconflict") && !strings.Contains(lowerMsg, "already exists;") {
			if strings.Contains(lowerMsg, "mkdir") || strings.Contains(lowerMsg, "directory") {
				addHint("target directory already exists; remove it or choose a different path.")
			} else {
				addHint("target path already exists; remove it or choose a different path.")
			}
		}
	}

	return hints
}

func hasInlineCatalogRefGuidance(msg string) bool {
	for _, marker := range []string{
		"my-app@1.2.0",
		"e.g.",
		"must be ",
		"conflicts with",
		"cannot pull",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func resolveAuthHint(err error, msg, bin string, cfg *config.Config, selectedCatalog, authProfile string) string {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ""
	}
	if strings.Contains(msg, "auth login") || strings.Contains(msg, "catalog login") {
		return ""
	}

	var (
		matched  bool
		handler  string
		registry string
	)

	var degraded *catalog.AuthDegradedError
	switch {
	case errors.As(err, &degraded) && degraded != nil:
		matched = true
		registry = degraded.Registry
		handler = catalog.ResolveHintAuthProvider(cfg, registry, "", selectedCatalog, degraded.Handler, authProfile)
	case isAuthSentinel(err):
		matched = true
		var authErr *auth.Error
		if errors.As(err, &authErr) && authErr != nil {
			if strings.Contains(authErr.Handler, auth.ProfileSeparator) {
				handler = catalog.ApplyRequestAuthProfile(cfg, authErr.Handler, "")
			} else {
				handler = catalog.ApplyRequestAuthProfile(cfg, authErr.Handler, authProfile)
			}
		}
	case catalog.IsAuthError(err):
		matched = true
		var errResp *errcode.ErrorResponse
		if errors.As(err, &errResp) && errResp != nil && errResp.URL != nil {
			host := errResp.URL.Host
			if host != "" {
				handler = catalog.ResolveHintAuthProvider(cfg, host, errResp.URL.Path, selectedCatalog, "", authProfile)
				if errResp.URL.Path == "/v2" || strings.HasPrefix(errResp.URL.Path, "/v2/") {
					registry = host
				}
			}
		} else if selectedCatalog != "" {
			handler = catalog.ResolveHintAuthProvider(cfg, "", "", selectedCatalog, "", authProfile)
		}
	}

	if !matched {
		return ""
	}
	if loginCmd := catalog.FormatAuthLoginCommand(bin, handler); loginCmd != "" {
		return fmt.Sprintf("run '%s' to authenticate.", loginCmd)
	}
	if registry != "" {
		return fmt.Sprintf("run '%s catalog login %s' to authenticate.", bin, registry)
	}
	return fmt.Sprintf("run '%s auth login <handler>' or '%s catalog login <registry>' to authenticate.", bin, bin)
}

func isAuthSentinel(err error) bool {
	return errors.Is(err, auth.ErrNotAuthenticated) ||
		errors.Is(err, auth.ErrTokenExpired) ||
		errors.Is(err, auth.ErrGrantInvalid) ||
		errors.Is(err, auth.ErrConsentRequired) ||
		errors.Is(err, auth.ErrClaimsChallenge)
}
