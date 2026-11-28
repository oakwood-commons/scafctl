// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArtifactOrigin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		info ArtifactInfo
		want string
	}{
		{
			name: "explicit AnnotationOrigin wins",
			info: ArtifactInfo{
				Catalog:     LocalCatalogName,
				Annotations: map[string]string{AnnotationOrigin: "auto-cached from official"},
			},
			want: "auto-cached from official",
		},
		{
			name: "canonical source derives pulled origin",
			info: ArtifactInfo{
				Catalog:     LocalCatalogName,
				Annotations: map[string]string{AnnotationSourceCanonical: "ghcr.io/org/plugins"},
			},
			want: "pulled from ghcr.io/org/plugins",
		},
		{
			name: "reference remote derives pulled origin",
			info: ArtifactInfo{
				Catalog:   LocalCatalogName,
				Reference: Reference{Remote: "ghcr.io/org/solutions"},
			},
			want: "pulled from ghcr.io/org/solutions",
		},
		{
			name: "local built reference derives built",
			info: ArtifactInfo{
				Catalog:   LocalCatalogName,
				Reference: Reference{Built: true},
			},
			want: "built",
		},
		{
			name: "merged local and remote catalog preserves local origin",
			info: ArtifactInfo{
				Catalog:   "local, official",
				Reference: Reference{Built: true},
			},
			want: "built",
		},
		{
			name: "remote catalog artifact with Reference.Remote still returns empty",
			info: ArtifactInfo{
				Catalog:     "official",
				Reference:   Reference{Remote: "ghcr.io/oakwood-commons"},
				Annotations: map[string]string{AnnotationSourceCanonical: "ghcr.io/oakwood-commons"},
			},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, ArtifactOrigin(tt.info))
		})
	}

	// Verify CanonicalTarget bridges named catalog targets to canonical remote IDs.
	f, err := ParseOriginFilter("pulled:team")
	require.NoError(t, err)
	f = f.WithCanonicalTarget("registry.example.com/team")
	assert.True(t, f.Matches(ArtifactInfo{
		Catalog:   LocalCatalogName,
		Reference: Reference{Remote: "registry.example.com/team"},
	}))
}

func TestParseOriginFilter_And_Matches(t *testing.T) {
	t.Parallel()

	builtInfo := ArtifactInfo{
		Catalog:     LocalCatalogName,
		Reference:   Reference{Built: true},
		Annotations: map[string]string{AnnotationOrigin: "built"},
	}
	pulledNamed := ArtifactInfo{
		Catalog: LocalCatalogName,
		Reference: Reference{
			Remote: "ghcr.io/oakwood-commons",
		},
		Annotations: map[string]string{
			AnnotationOrigin:          "pulled from official",
			AnnotationSourceCanonical: "ghcr.io/oakwood-commons",
		},
	}
	pulledCanonicalOnly := ArtifactInfo{
		Catalog: LocalCatalogName,
		Reference: Reference{
			Remote: "registry.example.com/team",
		},
		Annotations: map[string]string{
			AnnotationSourceCanonical: "registry.example.com/team",
		},
	}
	autoCachedOfficial := ArtifactInfo{
		Catalog: LocalCatalogName,
		Reference: Reference{
			Remote: "ghcr.io/oakwood-commons",
		},
		Annotations: map[string]string{
			AnnotationOrigin:          "auto-cached from official",
			AnnotationSourceCanonical: "ghcr.io/oakwood-commons",
		},
	}
	remoteItem := ArtifactInfo{
		Catalog: "official",
	}

	tests := []struct {
		name      string
		raw       string
		wantErr   bool
		localOnly bool
		matches   []ArtifactInfo
		rejects   []ArtifactInfo
	}{
		{
			name:      "empty matches all",
			raw:       "",
			localOnly: false,
			matches:   []ArtifactInfo{builtInfo, pulledNamed, pulledCanonicalOnly, autoCachedOfficial, remoteItem},
		},
		{
			name:      "built keyword",
			raw:       "built",
			localOnly: true,
			matches:   []ArtifactInfo{builtInfo},
			rejects:   []ArtifactInfo{pulledNamed, pulledCanonicalOnly, autoCachedOfficial, remoteItem},
		},
		{
			name:      "local alias for built",
			raw:       "local",
			localOnly: true,
			matches:   []ArtifactInfo{builtInfo},
			rejects:   []ArtifactInfo{pulledNamed, pulledCanonicalOnly, autoCachedOfficial, remoteItem},
		},
		{
			name:      "pulled matches any pulled",
			raw:       "pulled",
			localOnly: true,
			matches:   []ArtifactInfo{pulledNamed, pulledCanonicalOnly},
			rejects:   []ArtifactInfo{builtInfo, autoCachedOfficial, remoteItem},
		},
		{
			name:      "pulled prefix with catalog name",
			raw:       "pulled:official",
			localOnly: true,
			matches:   []ArtifactInfo{pulledNamed},
			rejects:   []ArtifactInfo{builtInfo, pulledCanonicalOnly, autoCachedOfficial, remoteItem},
		},
		{
			name:      "pulled prefix with canonical URL",
			raw:       "pulled:registry.example.com",
			localOnly: true,
			matches:   []ArtifactInfo{pulledCanonicalOnly},
			rejects:   []ArtifactInfo{builtInfo, pulledNamed, autoCachedOfficial, remoteItem},
		},
		{
			name:      "auto-cached matches all auto-cached",
			raw:       "auto-cached",
			localOnly: true,
			matches:   []ArtifactInfo{autoCachedOfficial},
			rejects:   []ArtifactInfo{builtInfo, pulledNamed, pulledCanonicalOnly, remoteItem},
		},
		{
			name:      "auto-cached prefix with catalog name",
			raw:       "auto-cached:official",
			localOnly: true,
			matches:   []ArtifactInfo{autoCachedOfficial},
			rejects:   []ArtifactInfo{builtInfo, pulledNamed, pulledCanonicalOnly, remoteItem},
		},
		{
			name:      "remote matches remote catalog entries",
			raw:       "remote",
			localOnly: false,
			matches:   []ArtifactInfo{remoteItem},
			rejects:   []ArtifactInfo{builtInfo, pulledNamed, pulledCanonicalOnly, autoCachedOfficial},
		},
		{
			name:      "registry URL matches pulled canonical prefix",
			raw:       "oci://registry.example.com/team/",
			localOnly: true,
			matches:   []ArtifactInfo{pulledCanonicalOnly},
			rejects:   []ArtifactInfo{builtInfo, pulledNamed, autoCachedOfficial, remoteItem},
		},
		{
			name:    "empty pulled prefix rejected",
			raw:     "pulled:",
			wantErr: true,
		},
		{
			name:    "empty auto-cached prefix rejected",
			raw:     "auto-cached:",
			wantErr: true,
		},
		{
			name:    "empty oci scheme rejected",
			raw:     "oci://",
			wantErr: true,
		},
		{
			name:    "unknown bare word rejected",
			raw:     "nonsense",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, err := ParseOriginFilter(tt.raw)
			if tt.wantErr {
				require.Error(t, err)
				assert.ErrorIs(t, err, ErrInvalidOriginFilter)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.localOnly, f.LocalOnly())
			for _, m := range tt.matches {
				assert.True(t, f.Matches(m), "expected %q to match %+v", tt.raw, m)
			}
			for _, r := range tt.rejects {
				assert.False(t, f.Matches(r), "expected %q to reject %+v", tt.raw, r)
			}
		})
	}
}

func BenchmarkOriginFilter_Matches(b *testing.B) {
	f, _ := ParseOriginFilter("pulled:official")
	info := ArtifactInfo{
		Catalog: LocalCatalogName,
		Annotations: map[string]string{
			AnnotationOrigin:          "pulled from official",
			AnnotationSourceCanonical: "ghcr.io/oakwood-commons",
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = f.Matches(info)
	}
}
