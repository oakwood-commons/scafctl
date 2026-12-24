// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/sign"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestVerifyFileSHA256(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	archiveName := "scafctl_1.2.0_Linux_x86_64.tar.gz"
	archivePath := filepath.Join(dir, archiveName)
	payload := []byte("verified-archive-bytes")
	require.NoError(t, os.WriteFile(archivePath, payload, 0o600))

	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])
	manifest := []byte(fmt.Sprintf("# comment\n%s  %s\n", sumHex, archiveName))

	gotDigest, err := VerifyFileSHA256(archivePath, archiveName, manifest)
	require.NoError(t, err)
	assert.Equal(t, sumHex, gotDigest)

	t.Run("rejects tampered archive", func(t *testing.T) {
		t.Parallel()
		badPath := filepath.Join(t.TempDir(), archiveName)
		require.NoError(t, os.WriteFile(badPath, []byte("tampered"), 0o600))
		_, err := VerifyFileSHA256(badPath, archiveName, manifest)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SHA-256 checksum mismatch")
	})

	t.Run("rejects missing asset entry", func(t *testing.T) {
		t.Parallel()
		_, err := VerifyFileSHA256(archivePath, "other.tar.gz", manifest)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found in SHA256SUMS")
	})

	t.Run("rejects malformed manifest", func(t *testing.T) {
		t.Parallel()
		_, err := ParseChecksums([]byte("not-hex  file.tar.gz\n"))
		require.Error(t, err)
	})
}

func TestVerifySigstoreBundle_ThreeModes(t *testing.T) {
	t.Parallel()

	checksums := []byte("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  scafctl_1.2.0_Darwin_arm64.tar.gz\n")

	t.Run("mode 3 checksum-only (Sigstore nil) succeeds without bundle", func(t *testing.T) {
		t.Parallel()
		mode, err := VerifySigstoreBundle(context.Background(), nil, "scafctl", "v1.2.0", "1.2.0", checksums, nil)
		require.NoError(t, err)
		assert.Equal(t, VerificationModeChecksum, mode)
	})

	t.Run("mode 2 offline PublicKeyPEM bundle (IgnoreTlog true) verifies and rejects wrong key or tampered artifact", func(t *testing.T) {
		t.Parallel()
		kp, err := sign.NewEphemeralKeypair(nil)
		require.NoError(t, err)
		pubPEM, err := kp.GetPublicKeyPem()
		require.NoError(t, err)

		pbBundle, err := sign.Bundle(&sign.PlainData{DataReader: bytes.NewReader(checksums)}, kp, sign.BundleOptions{})
		require.NoError(t, err)
		bundleJSON, err := protojson.Marshal(pbBundle)
		require.NoError(t, err)

		cfg := &SigstoreConfig{
			PublicKeyPEM: []byte(pubPEM),
			IgnoreTlog:   true,
		}
		mode, err := VerifySigstoreBundle(context.Background(), cfg, "mycli", "v1.2.0", "1.2.0", checksums, bundleJSON)
		require.NoError(t, err)
		assert.Equal(t, VerificationModeSigstoreKey, mode)

		// Tampered artifact must fail verification.
		_, err = VerifySigstoreBundle(context.Background(), cfg, "mycli", "v1.2.0", "1.2.0", []byte("tampered"), bundleJSON)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "public-key bundle verification failed")

		// Different public key must fail verification.
		otherKP, err := sign.NewEphemeralKeypair(nil)
		require.NoError(t, err)
		otherPEM, err := otherKP.GetPublicKeyPem()
		require.NoError(t, err)
		wrongCfg := &SigstoreConfig{
			PublicKeyPEM: []byte(otherPEM),
			IgnoreTlog:   true,
		}
		_, err = VerifySigstoreBundle(context.Background(), wrongCfg, "mycli", "v1.2.0", "1.2.0", checksums, bundleJSON)
		require.Error(t, err)
	})

	t.Run("mode 1 keyless OIDC + Rekor bundle verifies identity and rejects wrong SAN or issuer", func(t *testing.T) {
		t.Parallel()
		virtCA, err := ca.NewVirtualSigstore()
		require.NoError(t, err)

		expectedSAN := "https://github.com/oakwood-commons/scafctl/.github/workflows/release.yml@refs/tags/v1.2.0"
		expectedIssuer := DefaultGitHubOIDCIssuer
		bundleJSON := buildKeylessTestBundleJSON(t, virtCA, expectedSAN, expectedIssuer, checksums)

		cfg := &SigstoreConfig{
			OIDCIssuer:      expectedIssuer,
			IdentityPattern: DefaultScafctlIdentityPattern, // contains {tag}
			DisableSCT:      true,                          // VirtualSigstore leaf certs do not embed CTLog SCT extensions
			TrustedMaterial: virtCA,
		}

		mode, err := VerifySigstoreBundle(context.Background(), cfg, "scafctl", "v1.2.0", "1.2.0", checksums, bundleJSON)
		require.NoError(t, err)
		assert.Equal(t, VerificationModeSigstoreOIDC, mode)

		// Wrong release tag -> {tag} expands to v1.2.1 -> SAN mismatch!
		_, err = VerifySigstoreBundle(context.Background(), cfg, "scafctl", "v1.2.1", "1.2.1", checksums, bundleJSON)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keyless bundle verification failed")

		// Wrong OIDC issuer -> rejected!
		badIssuerCfg := &SigstoreConfig{
			OIDCIssuer:      "https://accounts.google.com",
			IdentityPattern: DefaultScafctlIdentityPattern,
			DisableSCT:      true,
			TrustedMaterial: virtCA,
		}
		_, err = VerifySigstoreBundle(context.Background(), badIssuerCfg, "scafctl", "v1.2.0", "1.2.0", checksums, bundleJSON)
		require.Error(t, err)

		// Tampered checksums -> rejected!
		_, err = VerifySigstoreBundle(context.Background(), cfg, "scafctl", "v1.2.0", "1.2.0", []byte("tampered"), bundleJSON)
		require.Error(t, err)

		// IdentityIsRegex quotes '+' and '.' in substituted tag/version values while keeping pattern regex syntax.
		plusTag := "v1.2.3+build.1"
		plusSAN := "https://github.com/oakwood-commons/scafctl/.github/workflows/release-prod.yml@refs/tags/" + plusTag
		plusBundle := buildKeylessTestBundleJSON(t, virtCA, plusSAN, expectedIssuer, checksums)
		regexCfg := &SigstoreConfig{
			OIDCIssuer:      expectedIssuer,
			IdentityPattern: `^https://github\.com/oakwood-commons/scafctl/\.github/workflows/release-[a-z]+\.yml@refs/tags/{tag}$`,
			IdentityIsRegex: true,
			DisableSCT:      true,
			TrustedMaterial: virtCA,
		}
		_, err = VerifySigstoreBundle(context.Background(), regexCfg, "scafctl", plusTag, "1.2.3+build.1", checksums, plusBundle)
		require.NoError(t, err, "expected build-metadata '+' in tag to be regex-escaped")

		dotSpoofSAN := "https://github.com/oakwood-commons/scafctl/.github/workflows/release-prod.yml@refs/tags/v1X2X3+build.1"
		spoofBundle := buildKeylessTestBundleJSON(t, virtCA, dotSpoofSAN, expectedIssuer, checksums)
		_, err = VerifySigstoreBundle(context.Background(), regexCfg, "scafctl", plusTag, "1.2.3+build.1", checksums, spoofBundle)
		require.Error(t, err, "expected '.' in substituted tag to match literal dot, not arbitrary character")
	})
}

// buildKeylessTestBundleJSON constructs a real Sigstore v0.3 protobuf-JSON
// bundle signed by VirtualSigstore's Fulcio CA, Timestamp Authority, and Rekor
// transparency log (including Merkle inclusion proof).
func buildKeylessTestBundleJSON(t *testing.T, virtCA *ca.VirtualSigstore, identity, issuer string, artifact []byte) []byte {
	t.Helper()

	entity, err := virtCA.Sign(identity, issuer, artifact)
	require.NoError(t, err)

	verContent, err := entity.VerificationContent()
	require.NoError(t, err)
	leafCert := verContent.Certificate()
	require.NotNil(t, leafCert)

	sigContent, err := entity.SignatureContent()
	require.NoError(t, err)
	msgSig := sigContent.MessageSignatureContent()
	require.NotNil(t, msgSig)

	timestamps, err := entity.Timestamps()
	require.NoError(t, err)
	require.NotEmpty(t, timestamps)

	tlogEntries, err := entity.TlogEntries()
	require.NoError(t, err)
	require.Len(t, tlogEntries, 1)
	tle := tlogEntries[0].TransparencyLogEntry()

	inclusionProof, err := virtCA.GetInclusionProof(tle.GetCanonicalizedBody())
	require.NoError(t, err)
	rootHashBytes, err := hex.DecodeString(*inclusionProof.RootHash)
	require.NoError(t, err)

	tle.InclusionProof = &protorekor.InclusionProof{
		LogIndex: *inclusionProof.LogIndex,
		RootHash: rootHashBytes,
		TreeSize: *inclusionProof.TreeSize,
		Checkpoint: &protorekor.Checkpoint{
			Envelope: *inclusionProof.Checkpoint,
		},
	}
	if tle.KindVersion == nil {
		tle.KindVersion = &protorekor.KindVersion{
			Kind:    "hashedrekord",
			Version: "0.0.1",
		}
	}

	pbBundle := &protobundle.Bundle{
		MediaType: "application/vnd.dev.sigstore.bundle.v0.3+json",
		VerificationMaterial: &protobundle.VerificationMaterial{
			Content: &protobundle.VerificationMaterial_Certificate{
				Certificate: &protocommon.X509Certificate{
					RawBytes: leafCert.Raw,
				},
			},
			TimestampVerificationData: &protobundle.TimestampVerificationData{
				Rfc3161Timestamps: []*protocommon.RFC3161SignedTimestamp{
					{SignedTimestamp: timestamps[0]},
				},
			},
			TlogEntries: []*protorekor.TransparencyLogEntry{tle},
		},
		Content: &protobundle.Bundle_MessageSignature{
			MessageSignature: &protocommon.MessageSignature{
				MessageDigest: &protocommon.HashOutput{
					Algorithm: protocommon.HashAlgorithm_SHA2_256,
					Digest:    msgSig.Digest(),
				},
				Signature: msgSig.Signature(),
			},
		},
	}

	raw, err := protojson.Marshal(pbBundle)
	require.NoError(t, err)
	return raw
}

func TestExtractBinary_SafetyGuardsAndFormats(t *testing.T) {
	t.Parallel()

	t.Run("extracts Unix binary from tar.gz", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		archPath := filepath.Join(dir, "scafctl_1.2.0_Darwin_arm64.tar.gz")
		writeTestTarGz(t, archPath, []tarSpec{
			{name: "README.md", body: []byte("readme"), typeflag: tar.TypeReg},
			{name: "bin/scafctl", body: []byte("#!/bin/sh\necho ok\n"), typeflag: tar.TypeReg},
		})

		got, err := ExtractBinary(archPath, filepath.Join(dir, "out"), ExtractOptions{
			BinaryNames: []string{"scafctl"},
			TargetOS:    "darwin",
		})
		require.NoError(t, err)
		data, err := os.ReadFile(got)
		require.NoError(t, err)
		assert.Equal(t, "#!/bin/sh\necho ok\n", string(data))
	})

	t.Run("extracts Windows .exe binary from zip", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		archPath := filepath.Join(dir, "scafctl_1.2.0_Windows_x86_64.zip")
		peBytes := buildMinimalPEBytes(pe.IMAGE_FILE_MACHINE_AMD64)
		writeTestZip(t, archPath, map[string][]byte{
			"LICENSE":     []byte("Apache-2.0"),
			"scafctl.exe": peBytes,
		})

		got, err := ExtractBinary(archPath, filepath.Join(dir, "out"), ExtractOptions{
			BinaryNames: []string{"scafctl"},
			TargetOS:    "windows",
		})
		require.NoError(t, err)
		assert.NoError(t, ValidatePEFile(got, "amd64"))
	})

	t.Run("rejects zip-slip traversal in tar.gz and zip", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tarSlip := filepath.Join(dir, "slip.tar.gz")
		writeTestTarGz(t, tarSlip, []tarSpec{
			{name: "../../escaped", body: []byte("bad"), typeflag: tar.TypeReg},
		})
		_, err := ExtractBinary(tarSlip, filepath.Join(dir, "out1"), ExtractOptions{BinaryNames: []string{"scafctl"}})
		require.ErrorIs(t, err, ErrUnsafeArchivePath)

		zipSlip := filepath.Join(dir, "slip.zip")
		writeTestZip(t, zipSlip, map[string][]byte{"../escaped.exe": []byte("bad")})
		_, err = ExtractBinary(zipSlip, filepath.Join(dir, "out2"), ExtractOptions{BinaryNames: []string{"scafctl"}, TargetOS: "windows"})
		require.ErrorIs(t, err, ErrUnsafeArchivePath)
	})

	t.Run("rejects symlink entries inside tar.gz", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tarLink := filepath.Join(dir, "symlink.tar.gz")
		writeTestTarGz(t, tarLink, []tarSpec{
			{name: "scafctl", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		})
		_, err := ExtractBinary(tarLink, filepath.Join(dir, "out"), ExtractOptions{BinaryNames: []string{"scafctl"}})
		require.ErrorIs(t, err, ErrUnsafeArchivePath)
	})

	t.Run("rejects decompression bomb and entry count limits", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		bombTar := filepath.Join(dir, "bomb.tar.gz")
		writeTestTarGz(t, bombTar, []tarSpec{
			{name: "scafctl", body: bytes.Repeat([]byte("A"), 4096), typeflag: tar.TypeReg},
		})
		_, err := ExtractBinary(bombTar, filepath.Join(dir, "out-bytes"), ExtractOptions{
			MaxBytes:    1024,
			MaxEntries:  10,
			BinaryNames: []string{"scafctl"},
		})
		require.ErrorIs(t, err, ErrDecompressionBomb)

		manyEntriesTar := filepath.Join(dir, "many.tar.gz")
		writeTestTarGz(t, manyEntriesTar, []tarSpec{
			{name: "a", body: []byte("1"), typeflag: tar.TypeReg},
			{name: "b", body: []byte("2"), typeflag: tar.TypeReg},
			{name: "c", body: []byte("3"), typeflag: tar.TypeReg},
		})
		_, err = ExtractBinary(manyEntriesTar, filepath.Join(dir, "out-entries"), ExtractOptions{
			MaxBytes:    1024 * 1024,
			MaxEntries:  2,
			BinaryNames: []string{"scafctl"},
		})
		require.ErrorIs(t, err, ErrDecompressionBomb)
	})
}

func TestValidatePEHeader_AndDefenderRetry(t *testing.T) {
	t.Parallel()

	amd64PE := buildMinimalPEBytes(pe.IMAGE_FILE_MACHINE_AMD64)
	arm64PE := buildMinimalPEBytes(pe.IMAGE_FILE_MACHINE_ARM64)

	require.NoError(t, ValidatePEHeader(bytes.NewReader(amd64PE), "amd64"))
	require.NoError(t, ValidatePEHeader(bytes.NewReader(arm64PE), "arm64"))

	err := ValidatePEHeader(bytes.NewReader(arm64PE), "amd64")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architecture mismatch")

	err = ValidatePEHeader(bytes.NewReader([]byte("\x7fELFnot-windows")), "amd64")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing MZ header")

	// Defender sharing-violation retry loop test.
	errLocked := errors.New("sharing violation")
	var attempts atomic.Int32
	err = RetryOnSharingViolation(context.Background(), func() error {
		if attempts.Add(1) < 3 {
			return errLocked
		}
		return nil
	}, func(e error) bool { return errors.Is(e, errLocked) })
	require.NoError(t, err)
	assert.EqualValues(t, 3, attempts.Load())

	// Non-retryable error returns immediately on attempt 1.
	var nonRetryAttempts atomic.Int32
	err = RetryOnSharingViolation(context.Background(), func() error {
		nonRetryAttempts.Add(1)
		return errors.New("fatal error")
	}, func(e error) bool { return errors.Is(e, errLocked) })
	require.Error(t, err)
	assert.EqualValues(t, 1, nonRetryAttempts.Load())

	// Context cancellation stops retry wait immediately.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = RetryOnSharingViolation(cancelCtx, func() error { return errLocked }, func(e error) bool { return errors.Is(e, errLocked) })
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestShouldSkipOldExeCleanup(t *testing.T) {
	t.Parallel()

	assert.True(t, ShouldSkipOldExeCleanup([]string{"docker-credential-scafctl", "get"}))
	assert.True(t, ShouldSkipOldExeCleanup([]string{`C:\bin\git-credential-scafctl.exe`, "get"}))
	assert.True(t, ShouldSkipOldExeCleanup([]string{"scafctl", "credential-helper", "get"}))
	assert.True(t, ShouldSkipOldExeCleanup([]string{"scafctl", "git-credential", "get"}))
	assert.True(t, ShouldSkipOldExeCleanup([]string{"scafctl", "--config", "cfg.yaml", "mcp", "serve"}))
	assert.True(t, ShouldSkipOldExeCleanup([]string{"scafctl", "lsp"}))
	assert.True(t, ShouldSkipOldExeCleanup([]string{"scafctl", "serve"}))
	assert.True(t, ShouldSkipOldExeCleanup([]string{"scafctl", "doctor", "--offline"}))
	assert.True(t, ShouldSkipOldExeCleanup([]string{"scafctl", "diagnose", "--offline"}))

	assert.False(t, ShouldSkipOldExeCleanup([]string{"scafctl", "version"}))
	assert.False(t, ShouldSkipOldExeCleanup([]string{"scafctl", "update"}))
	assert.False(t, ShouldSkipOldExeCleanup([]string{"scafctl", "run", "solution"}))
}

type tarSpec struct {
	name     string
	body     []byte
	typeflag byte
	linkname string
}

func writeTestTarGz(t *testing.T, path string, specs []tarSpec) {
	t.Helper()
	f, err := os.Create(path)
	require.NoError(t, err)
	defer f.Close()

	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, s := range specs {
		hdr := &tar.Header{
			Name:     s.name,
			Mode:     0o755,
			Size:     int64(len(s.body)),
			Typeflag: s.typeflag,
			Linkname: s.linkname,
		}
		require.NoError(t, tw.WriteHeader(hdr))
		if len(s.body) > 0 {
			_, err := tw.Write(s.body)
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
}

func writeTestZip(t *testing.T, path string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	require.NoError(t, err)
	defer f.Close()

	zw := zip.NewWriter(f)
	for name, body := range files {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write(body)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
}

// buildMinimalPEBytes synthesizes a valid minimal DOS MZ + PE/COFF header
// image accepted by Go's stdlib debug/pe.NewFile for the given machine constant.
func buildMinimalPEBytes(machine uint16) []byte {
	buf := make([]byte, 256)
	buf[0] = 'M'
	buf[1] = 'Z'
	const peOffset = 0x40
	binary.LittleEndian.PutUint32(buf[0x3c:], peOffset)
	copy(buf[peOffset:], []byte{'P', 'E', 0, 0})

	// COFF FileHeader (20 bytes starting at peOffset+4).
	coff := buf[peOffset+4:]
	binary.LittleEndian.PutUint16(coff[0:2], machine)
	binary.LittleEndian.PutUint16(coff[2:4], 0)   // NumberOfSections = 0
	binary.LittleEndian.PutUint16(coff[16:18], 0) // SizeOfOptionalHeader = 0
	binary.LittleEndian.PutUint16(coff[18:20], 0x0002)
	return buf
}
