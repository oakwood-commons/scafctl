// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"bytes"
	"debug/pe"
	"testing"
	"time"
)

func BenchmarkParseChecksums(b *testing.B) {
	manifest := []byte(
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  scafctl_1.2.0_Darwin_arm64.tar.gz\n" +
			"2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae  scafctl_1.2.0_Darwin_x86_64.tar.gz\n" +
			"fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9  scafctl_1.2.0_Linux_arm64.tar.gz\n" +
			"baa5a0964d3320fbc0c6a922140453c8513ea24ab8fd0577034804a967248096  scafctl_1.2.0_Linux_x86_64.tar.gz\n" +
			"3bf5b1b590892c3fb06c8e0f5a755ce47eb4bc5eb163f2f3f027d0377d5f3e21  scafctl_1.2.0_Windows_x86_64.zip\n",
	)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = ParseChecksums(manifest)
	}
}

func BenchmarkFilterAndSortReleases(b *testing.B) {
	now := time.Now().UTC()
	releases := []Release{
		{Tag: "v1.0.0", Version: "1.0.0", PublishedAt: now},
		{Tag: "v1.1.0-alpha.1", Version: "1.1.0-alpha.1", Prerelease: true, PublishedAt: now},
		{Tag: "v1.1.0", Version: "1.1.0", PublishedAt: now},
		{Tag: "v1.2.0", Version: "1.2.0", PublishedAt: now},
		{Tag: "v2.0.0", Version: "2.0.0", PublishedAt: now},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = FilterAndSortReleases(releases, ">= 1.0.0 < 2.0.0", false)
	}
}

func BenchmarkInspectExecutablePath(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = InspectExecutablePath(
			"/opt/homebrew/bin/scafctl",
			"/opt/homebrew/Cellar/scafctl/1.2.0/bin/scafctl",
			"scafctl",
		)
	}
}

func BenchmarkValidatePEHeader(b *testing.B) {
	peBytes := buildMinimalPEBytes(pe.IMAGE_FILE_MACHINE_AMD64)
	reader := bytes.NewReader(peBytes)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = ValidatePEHeader(reader, "amd64")
	}
}
