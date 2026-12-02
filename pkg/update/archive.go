// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Sentinel errors returned during archive extraction.
var (
	// ErrDecompressionBomb indicates that uncompressed archive contents or entry
	// counts exceeded the configured extraction safety bounds.
	ErrDecompressionBomb = errors.New("archive exceeded extraction safety limits")

	// ErrUnsafeArchivePath indicates an archive entry attempted path traversal,
	// absolute paths, or contained a disallowed link/special file type.
	ErrUnsafeArchivePath = errors.New("unsafe archive entry")
)

// ExtractOptions configures safety limits and binary matching for ExtractBinary.
type ExtractOptions struct {
	// MaxBytes caps total uncompressed bytes written across the archive
	// (defaults to DefaultMaxExtractBytes = 200 MiB).
	MaxBytes int64

	// MaxEntries caps the number of entries inspected/extracted in the archive
	// (defaults to DefaultMaxArchiveEntries = 1000).
	MaxEntries int

	// BinaryNames lists candidate bare executable names (without .exe) to locate
	// inside the archive, in priority order.
	BinaryNames []string

	// TargetOS is the operating system for the archive ("windows", "darwin",
	// "linux"), controlling whether a ".exe" suffix is expected.
	TargetOS string
}

// ExtractBinary extracts archivePath (.tar.gz/.tgz or .zip) into destDir while
// enforcing decompression-bomb, entry-count, zip-slip, and symlink rejection
// guards, then returns the path to the extracted CLI binary inside destDir.
func ExtractBinary(archivePath, destDir string, opts ExtractOptions) (string, error) {
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultMaxExtractBytes
	}
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = DefaultMaxArchiveEntries
	}
	cleanDest, err := filepath.Abs(destDir)
	if err != nil {
		return "", fmt.Errorf("resolving extraction directory: %w", err)
	}
	if err := os.MkdirAll(cleanDest, 0o700); err != nil {
		return "", fmt.Errorf("creating extraction directory %s: %w", cleanDest, err)
	}

	lowerArchive := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lowerArchive, ".zip"):
		if err := extractZipSafe(archivePath, cleanDest, opts.MaxBytes, opts.MaxEntries); err != nil {
			return "", err
		}
	case strings.HasSuffix(lowerArchive, ".tar.gz"), strings.HasSuffix(lowerArchive, ".tgz"):
		if err := extractTarGzSafe(archivePath, cleanDest, opts.MaxBytes, opts.MaxEntries); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported release archive format %q (expected .tar.gz, .tgz, or .zip)", filepath.Base(archivePath))
	}

	return findExtractedBinary(cleanDest, opts.BinaryNames, opts.TargetOS)
}

func extractTarGzSafe(archivePath, destDir string, maxBytes int64, maxEntries int) error {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return fmt.Errorf("creating extraction directory: %w", err)
	}
	destRoot, err := os.OpenRoot(destDir)
	if err != nil {
		return fmt.Errorf("opening extraction root: %w", err)
	}
	defer func() { _ = destRoot.Close() }()

	archRoot, err := os.OpenRoot(filepath.Dir(archivePath))
	if err != nil {
		return fmt.Errorf("opening archive directory: %w", err)
	}
	defer func() { _ = archRoot.Close() }()

	f, err := archRoot.Open(filepath.Base(archivePath))
	if err != nil {
		return fmt.Errorf("opening tar.gz archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("opening gzip stream: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var totalBytes int64
	entries := 0

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("reading tar entry: %w", err)
		}

		entries++
		if entries > maxEntries {
			return fmt.Errorf("%w: archive contains more than %d entries", ErrDecompressionBomb, maxEntries)
		}

		relPath, err := safeRelArchiveEntry(destDir, hdr.Name)
		if err != nil {
			return err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if relPath != "." {
				if err := destRoot.MkdirAll(relPath, 0o700); err != nil {
					return fmt.Errorf("creating archive directory: %w", err)
				}
			}
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > maxBytes-totalBytes {
				return fmt.Errorf("%w: tar entry %q (%d bytes) exceeds %d MiB extraction limit", ErrDecompressionBomb, hdr.Name, hdr.Size, maxBytes/(1024*1024))
			}
			written, err := writeBoundedRegularFile(destRoot, relPath, tr, maxBytes-totalBytes)
			if err != nil {
				return err
			}
			totalBytes += written
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
			// Ignore PAX extended metadata records.
		default:
			return fmt.Errorf("%w: disallowed tar entry type %d for %q (links and special files are forbidden)", ErrUnsafeArchivePath, hdr.Typeflag, hdr.Name)
		}
	}

	return nil
}

func extractZipSafe(archivePath, destDir string, maxBytes int64, maxEntries int) error {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return fmt.Errorf("creating extraction directory: %w", err)
	}
	destRoot, err := os.OpenRoot(destDir)
	if err != nil {
		return fmt.Errorf("opening extraction root: %w", err)
	}
	defer func() { _ = destRoot.Close() }()

	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("opening zip archive: %w", err)
	}
	defer zr.Close()

	if len(zr.File) > maxEntries {
		return fmt.Errorf("%w: zip archive contains %d entries (limit %d)", ErrDecompressionBomb, len(zr.File), maxEntries)
	}

	var totalBytes int64
	for _, zf := range zr.File {
		relPath, err := safeRelArchiveEntry(destDir, zf.Name)
		if err != nil {
			return err
		}

		mode := zf.Mode()
		if mode&os.ModeSymlink != 0 || mode&os.ModeDevice != 0 || mode&os.ModeNamedPipe != 0 || mode&os.ModeSocket != 0 {
			return fmt.Errorf("%w: disallowed zip entry mode %v for %q", ErrUnsafeArchivePath, mode, zf.Name)
		}

		if zf.FileInfo().IsDir() {
			if relPath != "." {
				if err := destRoot.MkdirAll(relPath, 0o700); err != nil {
					return fmt.Errorf("creating zip directory: %w", err)
				}
			}
			continue
		}

		remaining := maxBytes - totalBytes
		if remaining <= 0 || zf.UncompressedSize64 > uint64(remaining) {
			return fmt.Errorf("%w: zip entry %q (%d bytes) exceeds %d MiB extraction limit", ErrDecompressionBomb, zf.Name, zf.UncompressedSize64, maxBytes/(1024*1024))
		}

		rc, err := zf.Open()
		if err != nil {
			return fmt.Errorf("opening zip entry %q: %w", zf.Name, err)
		}
		written, copyErr := writeBoundedRegularFile(destRoot, relPath, rc, remaining)
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		totalBytes += written
	}

	return nil
}

func safeRelArchiveEntry(destDir, rawName string) (string, error) {
	if rawName == "" || strings.ContainsRune(rawName, 0) {
		return "", fmt.Errorf("%w: invalid empty or NUL-containing entry name", ErrUnsafeArchivePath)
	}
	normalized := strings.ReplaceAll(rawName, `\`, `/`)
	if strings.HasPrefix(normalized, "/") || (len(normalized) >= 2 && normalized[1] == ':') {
		return "", fmt.Errorf("%w: absolute path %q is forbidden", ErrUnsafeArchivePath, rawName)
	}
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: path traversal segment in %q", ErrUnsafeArchivePath, rawName)
		}
	}

	joined := filepath.Join(destDir, filepath.FromSlash(normalized))
	rel, err := filepath.Rel(destDir, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: entry %q escapes destination directory", ErrUnsafeArchivePath, rawName)
	}
	return rel, nil
}

func writeBoundedRegularFile(destRoot *os.Root, relPath string, src io.Reader, remainingBytes int64) (int64, error) {
	if relPath == "" || relPath == "." {
		return 0, fmt.Errorf("%w: invalid regular file entry path %q", ErrUnsafeArchivePath, relPath)
	}
	parentDir := filepath.Dir(relPath)
	if parentDir != "." && parentDir != "" {
		if err := destRoot.MkdirAll(parentDir, 0o700); err != nil {
			return 0, fmt.Errorf("creating parent directory for %s: %w", filepath.Base(relPath), err)
		}
	}
	out, err := destRoot.OpenFile(relPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return 0, fmt.Errorf("creating extracted file %s: %w", filepath.Base(relPath), err)
	}

	written, copyErr := io.Copy(out, io.LimitReader(src, remainingBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = destRoot.Remove(relPath)
		return 0, fmt.Errorf("extracting %s: %w", filepath.Base(relPath), copyErr)
	}
	if closeErr != nil {
		_ = destRoot.Remove(relPath)
		return 0, fmt.Errorf("closing extracted file %s: %w", filepath.Base(relPath), closeErr)
	}
	if written > remainingBytes {
		_ = destRoot.Remove(relPath)
		return 0, fmt.Errorf("%w: extracted stream exceeded %d bytes remaining limit", ErrDecompressionBomb, remainingBytes)
	}
	return written, nil
}

func findExtractedBinary(destDir string, binaryNames []string, targetOS string) (string, error) {
	suffix := ""
	if strings.EqualFold(targetOS, "windows") {
		suffix = ".exe"
	}

	wantNames := make([]string, 0, len(binaryNames))
	for _, raw := range binaryNames {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		base := strings.TrimSuffix(trimmed, ".exe")
		wantNames = append(wantNames, strings.ToLower(base+suffix))
	}

	foundByLower := make(map[string]string)
	walkErr := filepath.WalkDir(destDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		lowerBase := strings.ToLower(d.Name())
		if _, exists := foundByLower[lowerBase]; !exists {
			foundByLower[lowerBase] = p
		}
		return nil
	})
	if walkErr != nil {
		return "", fmt.Errorf("scanning extracted archive: %w", walkErr)
	}

	for _, want := range wantNames {
		if match, ok := foundByLower[want]; ok {
			return match, nil
		}
	}

	return "", fmt.Errorf("expected binary (%s) not found inside extracted archive", strings.Join(wantNames, ", "))
}
