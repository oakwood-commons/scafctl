// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/oakwood-commons/scafctl/pkg/docsync"
)

const (
	defaultFilesDir = "examples/solutions/tutorials/files"
	defaultDocsDir  = "docs"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("docsync", flag.ContinueOnError)
	fs.SetOutput(stderr)

	filesDir := fs.String("files-dir", defaultFilesDir, "Path to canonical tutorial payload files directory")
	docsDir := fs.String("docs-dir", defaultDocsDir, "Path to tutorial markdown documentation directory")
	referenceDir := fs.String("reference-dir", "", "Path to generated reference markdown directory (defaults to <docs-dir>/reference when present)")
	checkOnly := fs.Bool("check", false, "Verify synchronization without modifying files")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected positional arguments: %v\n", fs.Args())
		return 2
	}

	effRefDir := resolveReferenceDir(*docsDir, *referenceDir)

	if *checkOnly {
		summary, err := docsync.CheckDir(*filesDir, *docsDir)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "docsync check failed: %v\n", err)
			return 1
		}
		var refChecked int
		if effRefDir != "" {
			refSummary, refErr := docsync.CheckReferenceDir(effRefDir)
			if refErr != nil {
				_, _ = fmt.Fprintf(stderr, "docsync reference check failed: %v\n", refErr)
				return 1
			}
			refChecked = refSummary.CheckedFiles
		}
		_, _ = fmt.Fprintf(stdout, "Verified %d tutorial doc(s) (%d marker(s) in sync) and %d reference doc(s)\n",
			summary.CheckedFiles, summary.SyncedMarkers, refChecked)
		return 0
	}

	summary, err := docsync.SyncDir(*filesDir, *docsDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "docsync failed: %v\n", err)
		return 1
	}
	var refUpdated int
	if effRefDir != "" {
		refSummary, refErr := docsync.SyncReferenceDir(effRefDir)
		if refErr != nil {
			_, _ = fmt.Fprintf(stderr, "docsync reference sync failed: %v\n", refErr)
			return 1
		}
		refUpdated = len(refSummary.UpdatedFiles)
	}
	_, _ = fmt.Fprintf(stdout, "Synced %d tutorial doc(s): %d updated (%d marker(s)); %d reference doc(s) updated\n",
		summary.CheckedFiles, len(summary.UpdatedFiles), summary.SyncedMarkers, refUpdated)
	return 0
}

func resolveReferenceDir(docsDir, explicit string) string {
	if explicit != "" {
		return explicit
	}
	candidate := filepath.Join(docsDir, "reference")
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		return candidate
	}
	return ""
}
