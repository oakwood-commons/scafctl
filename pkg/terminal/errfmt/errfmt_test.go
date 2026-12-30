// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package errfmt

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"syscall"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"oras.land/oras-go/v2/registry/remote/errcode"
)

func TestFormat_NilError(t *testing.T) {
	t.Parallel()

	got := Format(nil, "scafctl", false)
	assert.Empty(t, got.Message)
	assert.Empty(t, got.Hints)

	var typedNilAuth *auth.Error
	gotTypedNil := Format(typedNilAuth, "scafctl", false)
	assert.Empty(t, gotTypedNil.Message)
	assert.Empty(t, gotTypedNil.Hints)

	// Wrapping a typed-nil pointer inside fmt.Errorf("%w", ...) must never panic.
	var typedNilDegraded *catalog.AuthDegradedError
	var typedNilResp *errcode.ErrorResponse
	assert.NotPanics(t, func() {
		_ = Format(fmt.Errorf("wrapped nil auth: %w", typedNilAuth), "scafctl", false)
		_ = Format(fmt.Errorf("wrapped nil degraded: %w", typedNilDegraded), "scafctl", false)
		_ = Format(fmt.Errorf("wrapped nil resp: %w", typedNilResp), "scafctl", false)
	})
}

func TestFormat_DeduplicationAndDebugMode(t *testing.T) {
	t.Parallel()

	solPathErr := &fs.PathError{
		Op:   "open",
		Path: "/work/nonexistent.yaml",
		Err:  syscall.ENOENT,
	}
	multiWrappedSol := fmt.Errorf("loading solution: %w",
		fmt.Errorf("reading solution %q: %w", "/work/nonexistent.yaml", solPathErr),
	)

	schemaRelWrapped := fmt.Errorf("reading schema file %q: %w", "missing-schema.json", &fs.PathError{
		Op:   "open",
		Path: "/abs/dir/missing-schema.json",
		Err:  syscall.ENOENT,
	})

	windowsWrapped := fmt.Errorf(`reading solution "C:\repo\nonexistent.yaml": %w`, &fs.PathError{
		Op:   "open",
		Path: `C:\repo\nonexistent.yaml`,
		Err:  errors.New("The system cannot find the file specified."),
	})

	shortBasenameNoFalseMatch := fmt.Errorf("reading state: %w", &fs.PathError{
		Op:   "open",
		Path: "/var/data/in",
		Err:  syscall.EACCES,
	})

	unmentionedPathPreserved := fmt.Errorf("read state file: %w", &fs.PathError{
		Op:   "open",
		Path: "/var/data/state.json",
		Err:  syscall.EACCES,
	})

	linkBothMentioned := fmt.Errorf("renaming %q to %q: %w", "/a/src.tmp", "/a/dst.json", &os.LinkError{
		Op:  "rename",
		Old: "/a/src.tmp",
		New: "/a/dst.json",
		Err: syscall.EXDEV,
	})

	linkMissingDest := fmt.Errorf("renaming %q: %w", "/a/src.tmp", &os.LinkError{
		Op:  "rename",
		Old: "/a/src.tmp",
		New: "/a/dst.json",
		Err: syscall.EXDEV,
	})

	joinedPathErr := errors.Join(
		fmt.Errorf("reading data file %q: %w", "/work/data.yaml", &fs.PathError{
			Op:   "open",
			Path: "/work/data.yaml",
			Err:  syscall.ENOENT,
		}),
		errors.New("secondary error"),
	)

	tests := []struct {
		name      string
		err       error
		debug     bool
		wantMsg   string
		notInMsg  string
		checkOrig func(t *testing.T, err error)
	}{
		{
			name:     "collapses outer loading solution and duplicate PathError",
			err:      multiWrappedSol,
			debug:    false,
			wantMsg:  `reading solution "/work/nonexistent.yaml": ` + syscall.ENOENT.Error(),
			notInMsg: "open /work/nonexistent.yaml",
			checkOrig: func(t *testing.T, err error) {
				t.Helper()
				assert.ErrorIs(t, err, fs.ErrNotExist)
				assert.Equal(t, exitcode.FileNotFound, prepare.ErrorExitCode(err))
			},
		},
		{
			name:    "debug preserves full wrapped chain verbatim",
			err:     multiWrappedSol,
			debug:   true,
			wantMsg: multiWrappedSol.Error(),
		},
		{
			name:     "collapses PathError when outer wrapper names relative basename",
			err:      schemaRelWrapped,
			debug:    false,
			wantMsg:  `reading schema file "missing-schema.json": ` + syscall.ENOENT.Error(),
			notInMsg: "/abs/dir/missing-schema.json",
		},
		{
			name:     "collapses Windows backslash PathError",
			err:      windowsWrapped,
			debug:    false,
			wantMsg:  `reading solution "C:\repo\nonexistent.yaml": The system cannot find the file specified.`,
			notInMsg: `open C:\repo\nonexistent.yaml`,
		},
		{
			name:    "does not false-match short basename inside word reading",
			err:     shortBasenameNoFalseMatch,
			debug:   false,
			wantMsg: "reading state: open /var/data/in: " + syscall.EACCES.Error(),
		},
		{
			name:    "preserves PathError when outer prefix omits path",
			err:     unmentionedPathPreserved,
			debug:   false,
			wantMsg: "read state file: open /var/data/state.json: " + syscall.EACCES.Error(),
		},
		{
			name: "preserves extensionless PathError when basename matches English noun in prefix",
			err: fmt.Errorf("read state file: %w", &fs.PathError{
				Op:   "open",
				Path: "/var/data/state",
				Err:  syscall.EACCES,
			}),
			debug:   false,
			wantMsg: "read state file: open /var/data/state: " + syscall.EACCES.Error(),
		},
		{
			name: "scopes PathError deduplication to same line in errors.Join",
			err: errors.Join(
				errors.New(`first failure referencing "/var/data/shared.yaml"`),
				fmt.Errorf("second failure: %w", &fs.PathError{
					Op:   "open",
					Path: "/var/data/shared.yaml",
					Err:  syscall.ENOENT,
				}),
			),
			debug:   false,
			wantMsg: "first failure referencing \"/var/data/shared.yaml\"\nsecond failure: open /var/data/shared.yaml: " + syscall.ENOENT.Error(),
		},
		{
			name:    "collapses duplicate clause ending with escaped Windows root backslash",
			err:     errors.New(`invalid reference "C:\\": invalid reference "C:\\": bad path`),
			debug:   false,
			wantMsg: `invalid reference "C:\\": bad path`,
		},
		{
			name:     "collapses LinkError when both old and new paths appear in prefix",
			err:      linkBothMentioned,
			debug:    false,
			wantMsg:  `renaming "/a/src.tmp" to "/a/dst.json": ` + syscall.EXDEV.Error(),
			notInMsg: "rename /a/src.tmp /a/dst.json",
		},
		{
			name:    "preserves LinkError when destination path is absent from prefix",
			err:     linkMissingDest,
			debug:   false,
			wantMsg: linkMissingDest.Error(),
		},
		{
			name:     "handles errors.Join multi-unwrap tree",
			err:      joinedPathErr,
			debug:    false,
			wantMsg:  "reading data file \"/work/data.yaml\": " + syscall.ENOENT.Error() + "\nsecondary error",
			notInMsg: "open /work/data.yaml",
		},
		{
			name:    "preserves loading solution prefix when inner error has no solution noun",
			err:     fmt.Errorf("loading solution: %w", errors.New("yaml: line 4: mapping values are not allowed in this context")),
			debug:   false,
			wantMsg: "loading solution: yaml: line 4: mapping values are not allowed in this context",
		},
		{
			name:    "collapses stacked solution pass-through prefixes",
			err:     fmt.Errorf("failed to load solution: loading solution: %w", fmt.Errorf("parsing solution %q: bad yaml", "sol.yaml")),
			debug:   false,
			wantMsg: `parsing solution "sol.yaml": bad yaml`,
		},
		{
			name:    "collapses resolving solution path before invalid solution reference",
			err:     fmt.Errorf("resolving solution path: %w", fmt.Errorf("%w %q: empty version after '@'", source.ErrInvalidRef, "my-app@")),
			debug:   false,
			wantMsg: `invalid solution reference "my-app@": empty version after '@'`,
		},
		{
			name:    "collapses invalid reference: invalid reference prefix",
			err:     fmt.Errorf("invalid reference: %w", &catalog.InvalidReferenceError{Input: "my-app@", Message: "empty version"}),
			debug:   false,
			wantMsg: `invalid reference "my-app@": empty version`,
		},
		{
			name:    "collapses adjacent duplicate quoted clause with embedded scheme colon",
			err:     fmt.Errorf("invalid reference %q: %w", "oci://", &catalog.InvalidReferenceError{Input: "oci://", Message: "missing registry host"}),
			debug:   false,
			wantMsg: `invalid reference "oci://": missing registry host`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := Format(tc.err, "scafctl", tc.debug)
			assert.Equal(t, tc.wantMsg, got.Message)
			if tc.notInMsg != "" {
				assert.NotContains(t, got.Message, tc.notInMsg)
			}
			if tc.checkOrig != nil {
				tc.checkOrig(t, tc.err)
			}
		})
	}
}

func TestFormat_RemediationHints(t *testing.T) {
	t.Parallel()

	ghcrURL, err := url.Parse("https://ghcr.io/v2/org/solutions/app/manifests/1.0.0")
	require.NoError(t, err)
	customRegURL, err := url.Parse("https://registry.example.com/v2/org/solutions/app/manifests/1.0.0")
	require.NoError(t, err)

	tests := []struct {
		name       string
		err        error
		binPrefix  string
		wantHints  []string
		wantExit   int
		wantTarget error
	}{
		{
			name:       "no solution found default binary",
			err:        fmt.Errorf("loading solution: %w", load.ErrNoSolutionFound),
			binPrefix:  "",
			wantHints:  []string{`pass -f <path> or run 'scafctl new solution <name> --description "<description>" --output-file solution.yaml' to scaffold one.`},
			wantExit:   exitcode.FileNotFound,
			wantTarget: load.ErrNoSolutionFound,
		},
		{
			name:       "no solution found subcommand-mounted embedder",
			err:        load.ErrNoSolutionFound,
			binPrefix:  "acme platform",
			wantHints:  []string{`pass -f <path> or run 'acme platform new solution <name> --description "<description>" --output-file solution.yaml' to scaffold one.`},
			wantExit:   exitcode.FileNotFound,
			wantTarget: load.ErrNoSolutionFound,
		},
		{
			name:       "no solution found suppresses duplicate when --tests-path hint is inline",
			err:        fmt.Errorf("%w; use --file (-f) or --tests-path", load.ErrNoSolutionFound),
			binPrefix:  "scafctl",
			wantHints:  nil,
			wantExit:   exitcode.FileNotFound,
			wantTarget: load.ErrNoSolutionFound,
		},
		{
			name:       "ambiguous solution without inline hint emits -f hint",
			err:        fmt.Errorf("%w: solution.yaml, scafctl.yaml", load.ErrAmbiguousSolution),
			binPrefix:  "scafctl",
			wantHints:  []string{"pass -f <file> to select one explicitly."},
			wantExit:   exitcode.InvalidInput,
			wantTarget: load.ErrAmbiguousSolution,
		},
		{
			name:       "ambiguous solution with inline use -f/--file suppresses duplicate hint",
			err:        fmt.Errorf("%w: solution.yaml, scafctl.yaml; use -f/--file to specify which one", load.ErrAmbiguousSolution),
			binPrefix:  "scafctl",
			wantHints:  nil,
			wantExit:   exitcode.InvalidInput,
			wantTarget: load.ErrAmbiguousSolution,
		},
		{
			name:       "malformed solution reference",
			err:        fmt.Errorf("%w %q: empty version after '@'", source.ErrInvalidRef, "my-app@"),
			binPrefix:  "scafctl",
			wantHints:  []string{"use '<name>@<version>' (e.g. 'my-app@1.2.0'), an OCI reference ('ghcr.io/org/my-app@1.2.0'), or '-f ./solution.yaml' for a local file."},
			wantExit:   exitcode.InvalidInput,
			wantTarget: source.ErrInvalidRef,
		},
		{
			name:       "malformed catalog reference omits -f local file flag",
			err:        &catalog.InvalidReferenceError{Input: "@1.0.0", Message: "missing artifact name"},
			binPrefix:  "mycli",
			wantHints:  []string{"use '<name>@<version>' (e.g. 'my-app@1.2.0') or a full OCI reference ('ghcr.io/org/solutions/my-app@1.2.0')."},
			wantExit:   exitcode.InvalidInput,
			wantTarget: catalog.ErrInvalidReference,
		},
		{
			name:       "catalog InvalidReferenceError with inline option guidance suppresses generic syntax hint",
			err:        &catalog.InvalidReferenceError{Input: "my-app", Message: "kind must be 'solution', 'provider', or 'auth-handler'"},
			binPrefix:  "scafctl",
			wantHints:  nil,
			wantExit:   exitcode.InvalidInput,
			wantTarget: catalog.ErrInvalidReference,
		},
		{
			name:      "ORAS 401 on ghcr.io infers github auth handler",
			err:       fmt.Errorf("fetching manifest: %w", &errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: ghcrURL}),
			binPrefix: "mycli",
			wantHints: []string{"run 'mycli auth login github' to authenticate."},
		},
		{
			name:      "ORAS 403 on unknown /v2 registry suggests catalog login",
			err:       fmt.Errorf("pushing blob: %w", &errcode.ErrorResponse{StatusCode: http.StatusForbidden, URL: customRegURL}),
			binPrefix: "scafctl",
			wantHints: []string{"run 'scafctl catalog login registry.example.com' to authenticate."},
		},
		{
			name: "ORAS 401 on external token endpoint does not suggest catalog login to token host",
			err: &errcode.ErrorResponse{
				StatusCode: http.StatusUnauthorized,
				URL:        &url.URL{Scheme: "https", Host: "auth.docker.io", Path: "/token"},
			},
			binPrefix: "scafctl",
			wantHints: []string{"run 'scafctl auth login <handler>' or 'scafctl catalog login <registry>' to authenticate."},
		},
		{
			name:      "ORAS 401 without host suggests auth login or catalog login",
			err:       &errcode.ErrorResponse{StatusCode: http.StatusUnauthorized},
			binPrefix: "scafctl",
			wantHints: []string{"run 'scafctl auth login <handler>' or 'scafctl catalog login <registry>' to authenticate."},
		},
		{
			name:      "ORAS 404 does not emit auth hint",
			err:       &errcode.ErrorResponse{StatusCode: http.StatusNotFound, URL: ghcrURL},
			binPrefix: "scafctl",
			wantHints: nil,
		},
		{
			name:      "port 56403 in URL does not false-match 403 auth hint",
			err:       errors.New(`HEAD "https://127.0.0.1:56403/v2/p/manifests/1.0.0": response status code 404: Not Found`),
			binPrefix: "scafctl",
			wantHints: nil,
		},
		{
			name:      "port 40100 in URL does not false-match 401 auth hint",
			err:       errors.New(`HEAD "https://127.0.0.1:40100/v2/p/manifests/1.0.0": response status code 404: Not Found`),
			binPrefix: "scafctl",
			wantHints: nil,
		},
		{
			name:       "catalog ErrCredentialsRejected emits auth hint",
			err:        fmt.Errorf("resolving app: %w", catalog.ErrCredentialsRejected),
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl auth login <handler>' or 'scafctl catalog login <registry>' to authenticate."},
			wantExit:   exitcode.CatalogError,
			wantTarget: catalog.ErrCredentialsRejected,
		},
		{
			name:      "AuthDegradedError prefers recorded handler",
			err:       &catalog.AuthDegradedError{Registry: "registry.example.com", Handler: "sso"},
			binPrefix: "mycli",
			wantHints: []string{"run 'mycli auth login sso' to authenticate."},
		},
		{
			name:      "AuthDegradedError suppresses duplicate when inline login command exists",
			err:       fmt.Errorf("%w; run scafctl auth login github", &catalog.AuthDegradedError{Registry: "ghcr.io"}),
			binPrefix: "scafctl",
			wantHints: nil,
		},
		{
			name:       "auth.Error wrapping ErrTokenExpired names handler",
			err:        auth.NewError("entra", "get_token", auth.ErrTokenExpired),
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl auth login entra' to authenticate."},
			wantTarget: auth.ErrTokenExpired,
		},
		{
			name:       "profile-qualified auth.Error splits handler and --auth-profile flag",
			err:        auth.NewError("github@work", "get_token", auth.ErrTokenExpired),
			binPrefix:  "mycli",
			wantHints:  []string{"run 'mycli auth login github --auth-profile work' to authenticate."},
			wantTarget: auth.ErrTokenExpired,
		},
		{
			name:       "auth error wrapping context.DeadlineExceeded suppresses re-login hint",
			err:        fmt.Errorf("%w: %w", auth.ErrNotAuthenticated, context.DeadlineExceeded),
			binPrefix:  "scafctl",
			wantHints:  nil,
			wantTarget: context.DeadlineExceeded,
		},
		{
			name:       "auth error wrapping context.Canceled suppresses re-login hint",
			err:        fmt.Errorf("%w: %w", auth.ErrNotAuthenticated, context.Canceled),
			binPrefix:  "scafctl",
			wantHints:  nil,
			wantTarget: context.Canceled,
		},
		{
			name:       "bare auth.ErrNotAuthenticated emits generic login hint",
			err:        auth.ErrNotAuthenticated,
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl auth login <handler>' or 'scafctl catalog login <registry>' to authenticate."},
			wantTarget: auth.ErrNotAuthenticated,
		},
		{
			name:       "auth.ErrGrantInvalid emits login hint",
			err:        auth.NewError("github", "refresh", auth.ErrGrantInvalid),
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl auth login github' to authenticate."},
			wantTarget: auth.ErrGrantInvalid,
		},
		{
			name:       "auth.ErrConsentRequired emits login hint",
			err:        auth.ErrConsentRequired,
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl auth login <handler>' or 'scafctl catalog login <registry>' to authenticate."},
			wantTarget: auth.ErrConsentRequired,
		},
		{
			name:       "auth.ClaimsChallengeError emits login hint",
			err:        &auth.ClaimsChallengeError{Scope: "api://app/.default", Claims: "eyJ"},
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl auth login <handler>' or 'scafctl catalog login <registry>' to authenticate."},
			wantTarget: auth.ErrClaimsChallenge,
		},
		{
			name:       "plugin.ErrLockStale emits lock update and build solution hint",
			err:        fmt.Errorf("plugin http: %w", plugin.ErrLockStale),
			binPrefix:  "mycli",
			wantHints:  []string{"run 'mycli lock update' or 'mycli build solution' to update solution.lock."},
			wantExit:   exitcode.InvalidInput,
			wantTarget: plugin.ErrLockStale,
		},
		{
			name:       "plugin.ErrLockStale with inline build solution guidance suppresses duplicate hint",
			err:        fmt.Errorf("plugin http: lock constraint \"^1.0.0\" does not match current constraint \"^2.0.0\"; run 'scafctl build solution' to refresh the lock: %w", plugin.ErrLockStale),
			binPrefix:  "scafctl",
			wantHints:  nil,
			wantExit:   exitcode.InvalidInput,
			wantTarget: plugin.ErrLockStale,
		},
		{
			name:       "prepare.ErrMissingLockFile emits build solution hint",
			err:        prepare.ErrMissingLockFile,
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl build solution' to generate solution.lock."},
			wantExit:   exitcode.InvalidInput,
			wantTarget: prepare.ErrMissingLockFile,
		},
		{
			name:       "prepare.ErrInvalidLock emits repair or restore hint",
			err:        fmt.Errorf("%w: bad json", prepare.ErrInvalidLock),
			binPrefix:  "scafctl",
			wantHints:  []string{"repair or restore solution.lock, or remove it and run 'scafctl build solution' to regenerate it."},
			wantExit:   exitcode.InvalidInput,
			wantTarget: prepare.ErrInvalidLock,
		},
		{
			name:       "bundler.ErrInvalidLockFile emits repair or restore hint",
			err:        fmt.Errorf("loading lock: %w", bundler.ErrInvalidLockFile),
			binPrefix:  "mycli",
			wantHints:  []string{"repair or restore solution.lock, or remove it and run 'mycli build solution' to regenerate it."},
			wantExit:   exitcode.InvalidInput,
			wantTarget: bundler.ErrInvalidLockFile,
		},
		{
			name:      "plugin stage unreachable catalog emits plugins install hint",
			err:       &plugin.StageError{Stage: plugin.StageResolve, Err: &catalog.UnreachableError{Catalog: "official", Cause: errors.New("dial tcp: lookup ghcr.io: no such host")}},
			binPrefix: "mycli",
			wantHints: []string{"run 'mycli plugins install' while online or 'mycli plugins install --official --if-missing' to pre-fetch official plugins, configure an OCI mirror in 'mycli config' catalogs, or use a vendored solution bundle."},
			wantExit:  exitcode.CatalogError,
		},
		{
			name:      "plugin stage unreachable catalog moves wrapOfflineHint out of Message into Hints",
			err:       fmt.Errorf("%w (hint: run 'scafctl plugins install' while online or pre-populate the plugin cache for offline environments)", &plugin.StageError{Stage: plugin.StageResolve, Err: &catalog.UnreachableError{Catalog: "official", Cause: errors.New("no such host")}}),
			binPrefix: "scafctl",
			wantHints: []string{"run 'scafctl plugins install' while online or pre-populate the plugin cache for offline environments"},
			wantExit:  exitcode.CatalogError,
		},
		{
			name:      "non-plugin ErrCatalogUnreachable does not emit plugins install hint",
			err:       &catalog.UnreachableError{Catalog: "enterprise", Cause: errors.New("connection refused")},
			binPrefix: "scafctl",
			wantHints: nil,
			wantExit:  exitcode.CatalogError,
		},
		{
			name:       "secrets.KeyringError emits doctor and auth diagnose hint",
			err:        secrets.NewKeyringError("get", errors.New("dbus unavailable")),
			binPrefix:  "mycli",
			wantHints:  []string{"run 'mycli doctor' or 'mycli auth diagnose' to inspect keyring and secrets setup."},
			wantTarget: secrets.ErrKeyringAccess,
		},
		{
			name:       "secrets.CorruptedSecretError emits doctor and auth diagnose hint",
			err:        secrets.NewCorruptedSecretError("api-key", "invalid tag", nil),
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl doctor' or 'scafctl auth diagnose' to inspect keyring and secrets setup."},
			wantTarget: secrets.ErrCorrupted,
		},
		{
			name:       "secrets.ErrOrphanedSecrets emits doctor and auth diagnose hint",
			err:        secrets.ErrOrphanedSecrets,
			binPrefix:  "scafctl",
			wantHints:  []string{"run 'scafctl doctor' or 'scafctl auth diagnose' to inspect keyring and secrets setup."},
			wantTarget: secrets.ErrOrphanedSecrets,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := Format(tc.err, tc.binPrefix, false)
			assert.Equal(t, tc.wantHints, got.Hints)
			if tc.wantTarget != nil {
				assert.ErrorIs(t, tc.err, tc.wantTarget)
			}
			if tc.wantExit != 0 {
				assert.Equal(t, tc.wantExit, prepare.ErrorExitCode(tc.err))
			}
		})
	}
}

func TestFormat_InlineRemediationExtractionAndDebugPreservation(t *testing.T) {
	t.Parallel()

	stageErr := &plugin.StageError{
		Stage: plugin.StageResolve,
		Err:   &catalog.UnreachableError{Catalog: "official", Cause: errors.New("no such host")},
	}
	offlineErr := fmt.Errorf("%w (hint: run 'acme plugins install' while online or pre-populate the plugin cache for offline environments)", stageErr)

	normal := Format(offlineErr, "acme platform", false)
	assert.NotContains(t, normal.Message, "(hint:")
	assert.NotContains(t, normal.Message, "plugins install")
	assert.Equal(t, []string{"run 'acme platform plugins install' while online or pre-populate the plugin cache for offline environments"}, normal.Hints)

	debugFormatted := Format(offlineErr, "acme platform", true)
	assert.Equal(t, offlineErr.Error(), debugFormatted.Message, "debug mode must preserve original error string verbatim")
	assert.Empty(t, debugFormatted.Hints, "debug mode must not emit duplicate separate Hint when inline hint stays in Message")

	// Unrecognized parentheticals in user/provider errors remain untouched in Message,
	// while recognized inline remediation later in the same message is still extracted.
	mixedErr := fmt.Errorf("provider exec failed (hint: check script args): %w", offlineErr)
	mixed := Format(mixedErr, "scafctl", false)
	assert.Contains(t, mixed.Message, "(hint: check script args)")
	assert.NotContains(t, mixed.Message, "plugins install")
	assert.Equal(t, []string{"run 'scafctl plugins install' while online or pre-populate the plugin cache for offline environments"}, mixed.Hints)

	offlineNewErr := fmt.Errorf("%w (hint: run 'acme plugins install --official --if-missing' while online, configure an OCI mirror in 'acme config' catalogs, or use a vendored solution bundle)", stageErr)
	formattedNew := Format(offlineNewErr, "acme platform", false)
	assert.NotContains(t, formattedNew.Message, "(hint:")
	assert.Equal(t, []string{"run 'acme platform plugins install --official --if-missing' while online, configure an OCI mirror in 'acme platform config' catalogs, or use a vendored solution bundle"}, formattedNew.Hints)

	// Remote catalog 500 inline hint is also extracted cleanly.
	reg500Err := errors.New(`GET "https://registry.example.com/v2/": 500 Internal Server Error (hint: registry returned 500 while using "sso" credentials -- the token may be expired; try re-authenticating)`)
	reg500 := Format(reg500Err, "scafctl", false)
	assert.Equal(t, `GET "https://registry.example.com/v2/": 500 Internal Server Error`, reg500.Message)
	assert.Equal(t, []string{`registry returned 500 while using "sso" credentials -- the token may be expired; try re-authenticating`}, reg500.Hints)
}

func TestNewFormatter_CustomOAuth2AndCatalogAuthProvider(t *testing.T) {
	t.Parallel()

	customRegURL, err := url.Parse("https://registry.example.com/v2/org/solutions/app/manifests/1.0.0")
	require.NoError(t, err)
	catRegURL, err := url.Parse("https://artifacts.example.com/v2/team/solutions/app/manifests/1.0.0")
	require.NoError(t, err)

	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			CustomOAuth2: []config.CustomOAuth2Config{
				{Name: "custom-idp", Registry: "registry.example.com"},
			},
		},
		Catalogs: []config.CatalogConfig{
			{Name: "team-cat", URL: "oci://artifacts.example.com/team", AuthProvider: "entra"},
		},
	}

	formatter := NewFormatter(cfg)

	gotCustom := formatter(&errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: customRegURL}, "mycli", false)
	assert.Equal(t, []string{"run 'mycli auth login custom-idp' to authenticate."}, gotCustom.Hints)

	gotCatalog := formatter(&errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: catRegURL}, "mycli", false)
	assert.Equal(t, []string{"run 'mycli auth login entra' to authenticate."}, gotCatalog.Hints)

	// Shared-host catalogs with distinct auth profiles: --catalog team-b and
	// /v2/team-b/... URLs resolve team-b's profile rather than team-a's, and
	// ambiguous /v2/_catalog calls fall back to generic host inference instead
	// of guessing team-a.
	sharedHostCfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "team-a", URL: "oci://ghcr.io/team-a", AuthProvider: "github@team-a"},
			{Name: "team-b", URL: "oci://ghcr.io/team-b", AuthProvider: "github@team-b"},
		},
	}

	teamBManifestURL, err := url.Parse("https://ghcr.io/v2/team-b/solutions/app/manifests/1.0.0")
	require.NoError(t, err)
	catalogEndpointURL, err := url.Parse("https://ghcr.io/v2/_catalog")
	require.NoError(t, err)

	gotByRepoPath := NewFormatter(sharedHostCfg)(&errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: teamBManifestURL}, "mycli", false)
	assert.Equal(t, []string{"run 'mycli auth login github --auth-profile team-b' to authenticate."}, gotByRepoPath.Hints)

	gotBySelectedCatalog := NewFormatter(sharedHostCfg, WithSelectedCatalog("team-b"))(&errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: catalogEndpointURL}, "mycli", false)
	assert.Equal(t, []string{"run 'mycli auth login github --auth-profile team-b' to authenticate."}, gotBySelectedCatalog.Hints)

	gotAmbiguousHost := NewFormatter(sharedHostCfg)(&errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: catalogEndpointURL}, "mycli", false)
	assert.Equal(t, []string{"run 'mycli auth login github' to authenticate."}, gotAmbiguousHost.Hints)

	gotDegradedSelected := NewFormatter(sharedHostCfg, WithSelectedCatalog("team-b"))(&catalog.AuthDegradedError{Registry: "ghcr.io", Handler: "github"}, "mycli", false)
	assert.Equal(t, []string{"run 'mycli auth login github --auth-profile team-b' to authenticate."}, gotDegradedSelected.Hints)

	gotRequestOverride := NewFormatter(sharedHostCfg, WithSelectedCatalog("team-b"), WithAuthProfile("ci"))(&errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: catalogEndpointURL}, "mycli", false)
	assert.Equal(t, []string{"run 'mycli auth login github --auth-profile ci' to authenticate."}, gotRequestOverride.Hints)

	gotDefaultOverride := NewFormatter(sharedHostCfg, WithSelectedCatalog("team-b"), WithAuthProfile("default"))(&errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: catalogEndpointURL}, "mycli", false)
	assert.Equal(t, []string{"run 'mycli auth login github --auth-profile default' to authenticate."}, gotDefaultOverride.Hints)
}

func TestFormat_ActionProviderWrappersAndExistHintThroughRedactedError(t *testing.T) {
	t.Parallel()

	mkExistErr := &fs.PathError{
		Op:   "mkdir",
		Path: "/path/output/us-east-1",
		Err:  syscall.EEXIST,
	}
	dirErr := fmt.Errorf("action failed after 1 attempt(s): %w",
		fmt.Errorf("provider execution failed: %w",
			fmt.Errorf("directory: failed to create directory: %w", mkExistErr),
		),
	)

	t.Run("strips action retry and provider execution wrappers and emits directory ErrExist hint", func(t *testing.T) {
		t.Parallel()
		got := Format(dirErr, "scafctl", false)
		assert.Equal(t, "failed to create directory: mkdir /path/output/us-east-1: "+syscall.EEXIST.Error(), got.Message)
		require.Len(t, got.Hints, 1)
		assert.Contains(t, got.Hints[0], "target directory already exists")
		assert.Contains(t, got.Hints[0], "choose a different path")
	})

	t.Run("preserves full wrapper chain in debug mode while still emitting hint", func(t *testing.T) {
		t.Parallel()
		got := Format(dirErr, "scafctl", true)
		assert.Equal(t, dirErr.Error(), got.Message)
		require.Len(t, got.Hints, 1)
		assert.Contains(t, got.Hints[0], "target directory already exists")
	})

	t.Run("works through redact.RedactedError without exposing Unwrap", func(t *testing.T) {
		t.Parallel()
		tracker := redact.NewTracker()
		tracker.Track("super-secret-token")

		rawWithSecret := fmt.Errorf("action failed after 2 attempt(s): %w",
			fmt.Errorf("provider execution failed: %w",
				fmt.Errorf("directory: token=super-secret-token: %w", mkExistErr),
			),
		)
		redacted := tracker.RedactError(rawWithSecret)
		assert.Nil(t, errors.Unwrap(redacted), "RedactedError must not expose raw Unwrap")

		got := Format(redacted, "scafctl", false)
		assert.NotContains(t, got.Message, "super-secret-token")
		assert.Contains(t, got.Message, "[REDACTED]")
		assert.NotContains(t, got.Message, "action failed after")
		assert.NotContains(t, got.Message, "provider execution failed:")
		require.Len(t, got.Hints, 1)
		assert.Contains(t, got.Hints[0], "target directory already exists")
	})

	t.Run("preserves outer prefix, non-provider tokens, mid-message text, and suppresses duplicate hints", func(t *testing.T) {
		t.Parallel()
		execErr := fmt.Errorf("action execution failed: action failed after 3 attempt(s): provider execution failed: exec: command exited with code 1")
		got := Format(execErr, "scafctl", false)
		assert.Equal(t, "action execution failed: command exited with code 1", got.Message)

		transient := fmt.Errorf("provider execution failed: transient failure: connection reset")
		gotTransient := Format(transient, "scafctl", false)
		assert.Equal(t, "transient failure: connection reset", gotTransient.Message)

		// Dotted filenames, numeric codes, and uppercase errnos must not be stripped as provider names.
		dotted := fmt.Errorf("provider execution failed: config.yaml: invalid syntax")
		assert.Equal(t, "config.yaml: invalid syntax", Format(dotted, "scafctl", false).Message)
		numeric := fmt.Errorf("provider execution failed: 403: forbidden")
		assert.Equal(t, "403: forbidden", Format(numeric, "scafctl", false).Message)
		errno := fmt.Errorf("provider execution failed: EACCES: permission denied")
		assert.Equal(t, "EACCES: permission denied", Format(errno, "scafctl", false).Message)

		// Mid-message literal wrapper text inside untrusted output must not be rewritten.
		innerLiteral := fmt.Errorf("http response body: provider execution failed: exec: echo hi")
		assert.Equal(t, innerLiteral.Error(), Format(innerLiteral, "scafctl", false).Message)

		fileExist := fmt.Errorf("writing output file: %w", &fs.PathError{Op: "open", Path: "/out/config.yaml", Err: os.ErrExist})
		gotFile := Format(fileExist, "scafctl", false)
		require.Len(t, gotFile.Hints, 1)
		assert.Contains(t, gotFile.Hints[0], "target path already exists")

		// Duplicate hint suppression when message already mentions --force or on-conflict.
		alreadyHinted := fmt.Errorf("output exists (use --force to overwrite): %w", os.ErrExist)
		assert.Empty(t, Format(alreadyHinted, "scafctl", false).Hints)
	})
}
