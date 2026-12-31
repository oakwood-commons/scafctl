// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package ociprovider

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

type localTarget struct {
	absPath     string
	sandboxRoot string
	relPath     string
}

type rootReadCloser struct {
	file *os.File
	root *os.Root
}

func (r *rootReadCloser) Read(p []byte) (int, error) {
	return r.file.Read(p)
}

func (r *rootReadCloser) Close() error {
	fErr := r.file.Close()
	rErr := r.root.Close()
	if fErr != nil {
		return fErr
	}
	return rErr
}

func openTargetRoot(target localTarget) (*os.Root, string, error) {
	if target.sandboxRoot != "" {
		root, err := os.OpenRoot(target.sandboxRoot)
		if err != nil {
			return nil, "", err
		}
		return root, target.relPath, nil
	}
	resolved, err := filepath.EvalSymlinks(target.absPath)
	if err != nil {
		return nil, "", err
	}
	clean := filepath.Clean(resolved)
	root, err := os.OpenRoot(filepath.Dir(clean))
	if err != nil {
		return nil, "", err
	}
	return root, filepath.Base(clean), nil
}

func openReadTarget(target localTarget) (io.ReadCloser, error) {
	root, rel, err := openTargetRoot(target)
	if err != nil {
		return nil, err
	}
	f, err := root.Open(rel)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return &rootReadCloser{file: f, root: root}, nil
}

func openWriteTarget(target localTarget) (*os.File, func() error, error) {
	if target.sandboxRoot == "" {
		f, err := os.OpenFile(filepath.Clean(target.absPath), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // G304: path resolved by resolveLocalTarget; API mode uses os.Root
		if err != nil {
			return nil, nil, err
		}
		return f, f.Close, nil
	}
	root, rel, err := openTargetRoot(target)
	if err != nil {
		return nil, nil, err
	}
	if rel == "." || rel == "" {
		_ = root.Close()
		return nil, nil, fmt.Errorf("cannot write file at root %q", target.absPath)
	}
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		_ = root.Close()
		return nil, nil, err
	}
	return f, func() error {
		fErr := f.Close()
		rErr := root.Close()
		if fErr != nil {
			return fErr
		}
		return rErr
	}, nil
}

func statTarget(target localTarget) (os.FileInfo, error) {
	root, rel, err := openTargetRoot(target)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Stat(rel)
}

func readTargetBytes(target localTarget) ([]byte, error) {
	rc, err := openReadTarget(target)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}

// writeTarDirTarget writes the contents of a directory target as a tar archive to w.
// When layerRoot is non-empty, all paths are prefixed with it inside the tar.
// When mode is non-nil, it overrides the Unix permission bits on every regular
// file entry (directories keep their own permissions).
func writeTarDirTarget(w io.Writer, target localTarget, layerRoot string, mode *os.FileMode) error {
	var dirRoot *os.Root
	if target.sandboxRoot != "" {
		sbRoot, err := os.OpenRoot(target.sandboxRoot)
		if err != nil {
			return fmt.Errorf("opening sandbox root %q: %w", target.sandboxRoot, err)
		}
		if target.relPath == "." || target.relPath == "" {
			dirRoot = sbRoot
		} else {
			subRoot, subErr := sbRoot.OpenRoot(target.relPath)
			_ = sbRoot.Close()
			if subErr != nil {
				return fmt.Errorf("opening directory %q: %w", target.absPath, subErr)
			}
			dirRoot = subRoot
		}
	} else {
		realDir, err := filepath.EvalSymlinks(target.absPath)
		if err != nil {
			return fmt.Errorf("resolving directory path: %w", err)
		}
		r, err := os.OpenRoot(filepath.Clean(realDir))
		if err != nil {
			return fmt.Errorf("opening directory root %q: %w", realDir, err)
		}
		dirRoot = r
	}
	defer func() { _ = dirRoot.Close() }()

	return writeTarDirRoot(w, dirRoot, layerRoot, mode)
}

func writeTarDirRoot(w io.Writer, dirRoot *os.Root, layerRoot string, mode *os.FileMode) error {
	tw := tar.NewWriter(w)

	walkErr := fs.WalkDir(dirRoot.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Skip the root directory itself.
		if rel == "." {
			return nil
		}

		// Skip symlinks to avoid tar issues and path traversal.
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}

		// Skip non-regular files (FIFOs, device nodes, sockets, etc.).
		// Check before writing header to avoid orphaned entries in the tar.
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		name := rel
		if layerRoot != "" {
			name = strings.TrimLeft(path.Join(layerRoot, rel), "/")
		}
		header.Name = name
		if mode != nil && !d.IsDir() {
			header.Mode = int64(*mode & 0o7777)
		}

		if err := tw.WriteHeader(header); err != nil {
			return err
		}

		if d.IsDir() {
			return nil
		}

		return copyFileInRootToTar(tw, dirRoot, rel)
	})

	// Close the tar writer first so final padding is flushed.
	if closeErr := tw.Close(); closeErr != nil && walkErr == nil {
		return closeErr
	}
	return walkErr
}

// copyFileInRootToTar copies a file's contents from a root-confined handle into the tar writer.
func copyFileInRootToTar(tw *tar.Writer, root *os.Root, relPath string) error {
	f, err := root.Open(relPath)
	if err != nil {
		return err
	}

	_, copyErr := io.Copy(tw, f)

	if closeErr := f.Close(); closeErr != nil && copyErr == nil {
		return closeErr
	}
	return copyErr
}

// readFileInRoot reads name relative to dir using an os.Root handle so opens
// remain confined to dir and cannot follow escaping symlinks. When maxBytes > 0,
// reads exceeding maxBytes fail instead of buffering unbounded input.
func readFileInRoot(dir, name string, maxBytes int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	if maxBytes > 0 {
		data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > maxBytes {
			return nil, fmt.Errorf("file %q exceeds maximum size of %d bytes", name, maxBytes)
		}
		return data, nil
	}
	return io.ReadAll(f)
}

// isTarFile returns true if the file appears to be a tar or tar.gz archive
// based on its extension.
func isTarFile(filePath string) bool {
	lower := strings.ToLower(filePath)
	return strings.HasSuffix(lower, ".tar") ||
		strings.HasSuffix(lower, ".tar.gz") ||
		strings.HasSuffix(lower, ".tgz")
}

// writeSingleFileTarTarget writes a single file target as a tar entry with the
// given in-container destination name.
// When mode is non-nil, it overrides the Unix permission bits on the entry.
func writeSingleFileTarTarget(w io.Writer, target localTarget, destName string, fi os.FileInfo, mode *os.FileMode) error {
	tw := tar.NewWriter(w)

	fileMode := int64(fi.Mode().Perm())
	if mode != nil {
		fileMode = int64(*mode & 0o7777)
	}
	header := &tar.Header{
		Name: strings.TrimLeft(filepath.ToSlash(destName), "/"),
		Size: fi.Size(),
		Mode: fileMode,
	}

	if err := tw.WriteHeader(header); err != nil {
		return fmt.Errorf("writing tar header: %w", err)
	}

	root, rel, err := openTargetRoot(target)
	if err != nil {
		return fmt.Errorf("opening parent directory for %q: %w", target.absPath, err)
	}
	defer func() { _ = root.Close() }()

	if err := copyFileInRootToTar(tw, root, rel); err != nil {
		return fmt.Errorf("copying file to tar: %w", err)
	}

	return tw.Close()
}

const (
	// maxTarRewriteBytes bounds uncompressed payload bytes rewritten by
	// rewriteTarPrefix to guard against gzip/tar decompression bombs.
	maxTarRewriteBytes int64 = 512 << 20
	// maxTarRewriteEntries bounds total tar headers processed by rewriteTarPrefix.
	maxTarRewriteEntries = 10000
)

// rewriteTarPrefix reads a tar (or tar.gz) file and rewrites all entry paths
// by prepending layerRoot.
func rewriteTarPrefix(w io.Writer, srcPath, layerRoot string) error {
	return rewriteTarTargetWithLimits(w, localTarget{absPath: srcPath}, layerRoot, nil, maxTarRewriteBytes, maxTarRewriteEntries)
}

func rewriteTarTarget(w io.Writer, target localTarget, layerRoot string, mode *os.FileMode) error {
	return rewriteTarTargetWithLimits(w, target, layerRoot, mode, maxTarRewriteBytes, maxTarRewriteEntries)
}

func rewriteTarTargetWithLimits(w io.Writer, target localTarget, layerRoot string, mode *os.FileMode, maxBytes int64, maxEntries int) error {
	rc, err := openReadTarget(target)
	if err != nil {
		return fmt.Errorf("opening tar %q: %w", target.absPath, err)
	}
	defer func() { _ = rc.Close() }()

	var reader io.Reader = rc
	lower := strings.ToLower(target.absPath)
	if strings.HasSuffix(lower, ".gz") || strings.HasSuffix(lower, ".tgz") {
		gz, gzErr := gzip.NewReader(rc)
		if gzErr != nil {
			return fmt.Errorf("decompressing %q: %w", target.absPath, gzErr)
		}
		defer func() { _ = gz.Close() }()
		reader = io.LimitReader(gz, maxBytes+int64(maxEntries)*1024+1)
	}

	tr := tar.NewReader(reader)
	tw := tar.NewWriter(w)

	var totalBytes int64
	entries := 0
	for {
		header, readErr := tr.Next()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("reading tar entry: %w", readErr)
		}

		entries++
		if entries > maxEntries {
			return fmt.Errorf("tar archive %q exceeds maximum entry count (%d)", target.absPath, maxEntries)
		}

		// Sanitize the entry name: strip leading slashes and clean traversal segments
		// so all rewritten entries remain under layerRoot.
		cleanName := path.Clean(strings.TrimLeft(header.Name, "/"))
		if cleanName == "." || cleanName == ".." || strings.HasPrefix(cleanName, "../") {
			continue
		}
		rewrittenName := cleanName
		if layerRoot != "" {
			rewrittenName = strings.TrimLeft(path.Join(layerRoot, cleanName), "/")
		}
		header.Name = rewrittenName

		// Sanitize symlink/hardlink targets to prevent escaping layerRoot.
		if header.Typeflag == tar.TypeSymlink || header.Typeflag == tar.TypeLink {
			rewrittenLink, keep := rewriteTarLinkTarget(header.Typeflag, header.Linkname, cleanName, rewrittenName, layerRoot)
			if !keep {
				continue
			}
			header.Linkname = rewrittenLink
		}

		if mode != nil && (header.Typeflag == tar.TypeReg || header.Typeflag == 0) {
			header.Mode = int64(*mode & 0o7777)
		}

		if err := tw.WriteHeader(header); err != nil {
			return fmt.Errorf("writing rewritten header: %w", err)
		}

		if header.Typeflag == tar.TypeReg || header.Typeflag == 0 {
			if header.Size < 0 {
				return fmt.Errorf("invalid negative tar entry size %d for %q", header.Size, header.Name)
			}
			remaining := maxBytes - totalBytes
			if header.Size > remaining {
				return fmt.Errorf("tar entry %q (%d bytes) exceeds %d byte rewrite limit", header.Name, header.Size, maxBytes)
			}
			if err := copyBoundedTarEntry(tw, tr, header.Size, remaining); err != nil {
				return fmt.Errorf("copying tar entry: %w", err)
			}
			totalBytes += header.Size
		}
	}

	return tw.Close()
}

func rewriteTarLinkTarget(typeflag byte, linkname, cleanName, rewrittenName, layerRoot string) (string, bool) {
	if typeflag == tar.TypeLink {
		cleanLink := path.Clean(strings.TrimLeft(linkname, "/"))
		if cleanLink == "." || cleanLink == ".." || strings.HasPrefix(cleanLink, "../") {
			return "", false
		}
		if layerRoot != "" {
			return strings.TrimLeft(path.Join(layerRoot, cleanLink), "/"), true
		}
		return cleanLink, true
	}

	if strings.HasPrefix(linkname, "/") {
		cleanTarget := path.Clean(strings.TrimLeft(linkname, "/"))
		if cleanTarget == ".." || strings.HasPrefix(cleanTarget, "../") {
			return "", false
		}
		cleanRoot := strings.TrimLeft(path.Clean(layerRoot), "/")
		if layerRoot == "" || cleanRoot == "" || cleanRoot == "." {
			if cleanTarget == "." {
				return "/", true
			}
			return "/" + cleanTarget, true
		}
		absInArchive := strings.TrimLeft(path.Join(cleanRoot, cleanTarget), "/")
		linkDir := path.Dir(rewrittenName)
		rel, err := filepath.Rel(filepath.FromSlash(linkDir), filepath.FromSlash(absInArchive))
		if err != nil {
			return "", false
		}
		return filepath.ToSlash(rel), true
	}

	resolved := path.Clean(path.Join(path.Dir(cleanName), linkname))
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return "", false
	}
	return path.Clean(linkname), true
}

func copyBoundedTarEntry(tw *tar.Writer, src io.Reader, size, remaining int64) error {
	n, err := io.Copy(tw, io.LimitReader(src, min(size, remaining)))
	if err != nil {
		return err
	}
	if n != size {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// totalImageSize returns the total size of an image (config + all compressed layers).
func totalImageSize(img v1.Image) (int64, error) {
	cfgBytes, err := img.RawConfigFile()
	if err != nil {
		return 0, fmt.Errorf("reading config: %w", err)
	}
	total := int64(len(cfgBytes))

	layers, err := img.Layers()
	if err != nil {
		return 0, fmt.Errorf("reading layers: %w", err)
	}
	for _, l := range layers {
		size, sizeErr := l.Size()
		if sizeErr != nil {
			return 0, fmt.Errorf("reading layer size: %w", sizeErr)
		}
		total += size
	}
	return total, nil
}
