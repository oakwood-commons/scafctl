// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	sigbundle "github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"github.com/sigstore/sigstore/pkg/cryptoutils"
	"github.com/sigstore/sigstore/pkg/signature"
	tufmetadata "github.com/theupdateframework/go-tuf/v2/metadata"

	"github.com/oakwood-commons/scafctl/pkg/httpc"
)

// VerificationMode describes which cryptographic verification mode validated
// the downloaded release artifacts.
type VerificationMode string

const (
	// VerificationModeSigstoreOIDC indicates keyless Sigstore OIDC + Rekor
	// transparency log bundle verification in addition to SHA-256 checksum verification.
	VerificationModeSigstoreOIDC VerificationMode = "sigstore-oidc"

	// VerificationModeSigstoreKey indicates static public-key / KMS Sigstore
	// bundle verification in addition to SHA-256 checksum verification.
	VerificationModeSigstoreKey VerificationMode = "sigstore-key"

	// VerificationModeChecksum indicates SHA256SUMS verification over TLS without
	// a Sigstore bundle (Sigstore: nil).
	VerificationModeChecksum VerificationMode = "checksum"
)

// ParseChecksums parses a GoReleaser / sha256sum manifest (<64-hex>  <filename>
// or <64-hex> *<filename>) into a map keyed by base filename.
func ParseChecksums(data []byte) (map[string]string, error) {
	sums := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("malformed SHA256SUMS entry on line %d", lineNum)
		}
		digest := strings.ToLower(fields[0])
		if len(digest) != sha256.Size*2 {
			return nil, fmt.Errorf("invalid SHA-256 digest length on line %d", lineNum)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, fmt.Errorf("invalid SHA-256 hex digest on line %d: %w", lineNum, err)
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = filepath.Base(strings.ReplaceAll(name, `\`, `/`))
		sums[name] = digest
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading SHA256SUMS manifest: %w", err)
	}
	if len(sums) == 0 {
		return nil, errors.New("SHA256SUMS manifest contains no checksum entries")
	}
	return sums, nil
}

// VerifyFileSHA256 computes the SHA-256 digest of filePath on disk and verifies
// that it matches assetName's entry in checksumsData. Returns the verified hex
// digest on success.
func VerifyFileSHA256(filePath, assetName string, checksumsData []byte) (string, error) {
	sums, err := ParseChecksums(checksumsData)
	if err != nil {
		return "", err
	}

	lookupName := filepath.Base(assetName)
	expectedHex, ok := sums[lookupName]
	if !ok {
		return "", fmt.Errorf("asset %q not found in SHA256SUMS manifest", lookupName)
	}

	f, err := os.Open(filePath) //nolint:gosec // G304: filePath points to downloaded archive inside controlled session directory
	if err != nil {
		return "", fmt.Errorf("opening archive for SHA-256 verification: %w", err)
	}
	defer f.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return "", fmt.Errorf("hashing archive %s: %w", lookupName, err)
	}
	actualHex := hex.EncodeToString(hasher.Sum(nil))

	if subtle.ConstantTimeCompare([]byte(actualHex), []byte(expectedHex)) != 1 {
		return "", fmt.Errorf("SHA-256 checksum mismatch for %s: expected %s, got %s", lookupName, expectedHex, actualHex)
	}
	return actualHex, nil
}

// VerifySigstoreBundle verifies bundleBytes over checksumsBytes according to cfg:
//   - cfg == nil: returns VerificationModeChecksum without inspecting bundleBytes.
//   - len(cfg.PublicKeyPEM) > 0: verifies a static-key or KMS-signed Sigstore
//     bundle (completely offline when cfg.IgnoreTlog is true).
//   - otherwise: verifies a keyless OIDC + Rekor transparency-log Sigstore bundle.
func VerifySigstoreBundle(
	ctx context.Context,
	cfg *SigstoreConfig,
	binaryName string,
	releaseTag string,
	releaseVersion string,
	checksumsBytes []byte,
	bundleBytes []byte,
) (VerificationMode, error) {
	if cfg == nil {
		return VerificationModeChecksum, nil
	}
	if len(checksumsBytes) == 0 {
		return "", errors.New("cannot verify Sigstore bundle: SHA256SUMS content is empty")
	}
	if len(bundleBytes) == 0 {
		return "", errors.New("cannot verify Sigstore bundle: .bundle content is empty")
	}

	var b sigbundle.Bundle
	if err := b.UnmarshalJSON(bundleBytes); err != nil {
		return "", fmt.Errorf("parsing Sigstore bundle: %w", err)
	}

	if len(cfg.PublicKeyPEM) > 0 {
		if err := verifyPublicKeyBundle(ctx, cfg, binaryName, &b, checksumsBytes); err != nil {
			return "", err
		}
		return VerificationModeSigstoreKey, nil
	}

	if err := verifyKeylessOIDCBundle(ctx, cfg, binaryName, releaseTag, releaseVersion, &b, checksumsBytes); err != nil {
		return "", err
	}
	return VerificationModeSigstoreOIDC, nil
}

func verifyPublicKeyBundle(ctx context.Context, cfg *SigstoreConfig, binaryName string, b *sigbundle.Bundle, checksumsBytes []byte) error {
	pubKey, err := cryptoutils.UnmarshalPEMToPublicKey(cfg.PublicKeyPEM)
	if err != nil {
		return fmt.Errorf("parsing configured Sigstore PublicKeyPEM: %w", err)
	}
	sigVerifier, err := signature.LoadDefaultVerifier(pubKey)
	if err != nil {
		return fmt.Errorf("loading signature verifier for PublicKeyPEM: %w", err)
	}

	expKey := root.NewExpiringKey(sigVerifier, time.Time{}, time.Time{})
	keyMaterial := root.NewTrustedPublicKeyMaterial(func(_ string) (root.TimeConstrainedVerifier, error) {
		return expKey, nil
	})

	var trustedMaterial root.TrustedMaterial = keyMaterial
	switch {
	case cfg.TrustedMaterial != nil:
		trustedMaterial = root.TrustedMaterialCollection{keyMaterial, cfg.TrustedMaterial}
	case len(cfg.TrustedRootJSON) > 0:
		tr, trErr := root.NewTrustedRootFromJSON(cfg.TrustedRootJSON)
		if trErr != nil {
			return fmt.Errorf("parsing configured Sigstore TrustedRootJSON: %w", trErr)
		}
		trustedMaterial = root.TrustedMaterialCollection{keyMaterial, tr}
	case !cfg.IgnoreTlog:
		tufRoot, tufErr := resolveKeylessTrustedMaterial(ctx, cfg, binaryName)
		if tufErr != nil {
			return fmt.Errorf("loading Rekor trusted root for public-key verification: %w", tufErr)
		}
		trustedMaterial = root.TrustedMaterialCollection{keyMaterial, tufRoot}
	}

	verifierOpts := []verify.VerifierOption{verify.WithNoObserverTimestamps()}
	if !cfg.IgnoreTlog {
		verifierOpts = append(verifierOpts, verify.WithTransparencyLog(1))
	}

	sev, err := verify.NewVerifier(trustedMaterial, verifierOpts...)
	if err != nil {
		return fmt.Errorf("initializing Sigstore public-key verifier: %w", err)
	}

	policy := verify.NewPolicy(
		verify.WithArtifact(bytes.NewReader(checksumsBytes)),
		verify.WithKey(),
	)
	if _, err := sev.Verify(b, policy); err != nil {
		return fmt.Errorf("sigstore public-key bundle verification failed: %w", err)
	}
	return nil
}

func verifyKeylessOIDCBundle(
	ctx context.Context,
	cfg *SigstoreConfig,
	binaryName string,
	releaseTag string,
	releaseVersion string,
	b *sigbundle.Bundle,
	checksumsBytes []byte,
) error {
	trustedMaterial, err := resolveKeylessTrustedMaterial(ctx, cfg, binaryName)
	if err != nil {
		return err
	}

	expandedIdentity := expandIdentityPattern(cfg.IdentityPattern, releaseTag, releaseVersion, cfg.IdentityIsRegex)
	var sanValue, sanRegex string
	if cfg.IdentityIsRegex {
		sanRegex = expandedIdentity
	} else {
		sanValue = expandedIdentity
	}

	certID, err := verify.NewShortCertificateIdentity(cfg.OIDCIssuer, cfg.OIDCIssuerRegex, sanValue, sanRegex)
	if err != nil {
		return fmt.Errorf("building Sigstore certificate identity policy: %w", err)
	}

	verifierOpts := []verify.VerifierOption{
		verify.WithTransparencyLog(1),
		verify.WithObserverTimestamps(1),
	}
	if !cfg.DisableSCT && len(trustedMaterial.CTLogs()) > 0 {
		verifierOpts = append(verifierOpts, verify.WithSignedCertificateTimestamps(1))
	}

	sev, err := verify.NewVerifier(trustedMaterial, verifierOpts...)
	if err != nil {
		return fmt.Errorf("initializing Sigstore keyless verifier: %w", err)
	}

	policy := verify.NewPolicy(
		verify.WithArtifact(bytes.NewReader(checksumsBytes)),
		verify.WithCertificateIdentity(certID),
	)
	if _, err := sev.Verify(b, policy); err != nil {
		return fmt.Errorf("sigstore keyless bundle verification failed: %w", err)
	}
	return nil
}

func resolveKeylessTrustedMaterial(ctx context.Context, cfg *SigstoreConfig, binaryName string) (root.TrustedMaterial, error) {
	if cfg.TrustedMaterial != nil {
		return cfg.TrustedMaterial, nil
	}
	if len(cfg.TrustedRootJSON) > 0 {
		tr, err := root.NewTrustedRootFromJSON(cfg.TrustedRootJSON)
		if err != nil {
			return nil, fmt.Errorf("parsing configured Sigstore TrustedRootJSON: %w", err)
		}
		return tr, nil
	}

	cacheDir := SigstoreTUFDirFor(binaryName)
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating Sigstore TUF cache directory %s: %w", cacheDir, err)
	}

	tufOpts := tuf.DefaultOptions().
		WithCachePath(cacheDir).
		WithCacheValidity(1).
		WithFetcher(&httpcTUFFetcher{ctx: ctx})

	tr, err := root.FetchTrustedRootWithOptions(tufOpts)
	if err != nil {
		return nil, fmt.Errorf("fetching Sigstore TUF trusted root: %w", err)
	}
	return tr, nil
}

func expandIdentityPattern(pattern, releaseTag, releaseVersion string, quoteRegexMeta bool) string {
	normVer := NormalizeVersion(releaseVersion)
	tag := releaseTag
	if tag == "" && normVer != "" {
		tag = "v" + normVer
	}
	if quoteRegexMeta {
		tag = regexp.QuoteMeta(tag)
		normVer = regexp.QuoteMeta(normVer)
	}
	replacer := strings.NewReplacer(
		"{tag}", tag,
		"{{.Tag}}", tag,
		"{{ .Tag }}", tag,
		"{version}", normVer,
		"{{.Version}}", normVer,
		"{{ .Version }}", normVer,
	)
	return replacer.Replace(pattern)
}

// httpcTUFFetcher adapts pkg/httpc.FetchClient to go-tuf's fetcher.Fetcher so
// TUF root metadata refreshes honor context cancellation, IP egress policy, and
// trusted-proxy configuration.
type httpcTUFFetcher struct {
	ctx context.Context
}

func (f *httpcTUFFetcher) DownloadFile(urlPath string, maxLength int64, timeout time.Duration) ([]byte, error) {
	reqCtx := f.ctx
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(reqCtx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, urlPath, nil)
	if err != nil {
		return nil, err
	}
	fc := httpc.FetchClient(reqCtx)
	var resp *http.Response
	if rc := fc.RetryableClient(); rc != nil && rc.HTTPClient != nil {
		resp, err = rc.HTTPClient.Do(req) //nolint:gosec // TUF repository target URL over IPPolicy-guarded httpc transport
	} else {
		resp, err = fc.Do(req) //nolint:gosec // TUF repository target URL
	}
	if err != nil {
		return nil, httpc.ExplainRequestError(reqCtx, req, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, &tufmetadata.ErrDownloadHTTP{
			StatusCode: resp.StatusCode,
			URL:        urlPath,
		}
	}

	limit := maxLength
	if limit <= 0 || limit > DefaultMaxAssetBytes {
		limit = DefaultMaxAssetBytes
	}

	if header := strings.TrimSpace(resp.Header.Get("Content-Length")); header != "" {
		length, parseErr := strconv.ParseInt(header, 10, 64)
		if parseErr != nil {
			return nil, parseErr
		}
		if length > limit {
			return nil, &tufmetadata.ErrDownloadLengthMismatch{
				Msg: fmt.Sprintf("download failed for %s, length %d is larger than expected %d", urlPath, length, limit),
			}
		}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, &tufmetadata.ErrDownloadLengthMismatch{
			Msg: fmt.Sprintf("download failed for %s, length %d is larger than expected %d", urlPath, len(data), limit),
		}
	}
	return data, nil
}
