// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/oakwood-commons/scafctl/pkg/docsync"
)

const (
	defaultFilesDir = "examples/solutions/tutorials/files"
	defaultDocsDir  = "docs/tutorials"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("docsync", flag.ContinueOnError)
	fs.SetOutput(stderr)

	filesDir := fs.String("files-dir", defaultFilesDir, "Path to canonical tutorial payload files directory")
	docsDir := fs.String("docs-dir", defaultDocsDir, "Path to tutorial markdown documentation directory")
	checkOnly := fs.Bool("check", false, "Verify synchronization without modifying files")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected positional arguments: %v\n", fs.Args())
		return 2
	}

	if *checkOnly {
		summary, err := docsync.CheckDir(*filesDir, *docsDir)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "docsync check failed: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "Verified %d tutorial doc(s) (%d marker(s) in sync)\n", summary.CheckedFiles, summary.SyncedMarkers)
		return 0
	}

	summary, err := docsync.SyncDir(*filesDir, *docsDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "docsync failed: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "Synced %d tutorial doc(s): %d updated (%d marker(s))\n", summary.CheckedFiles, len(summary.UpdatedFiles), summary.SyncedMarkers)
	return 0
}
