// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package identityprovider

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

func BenchmarkParseJWTClaims(b *testing.B) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload, _ := json.Marshal(map[string]any{
		"iss":                "https://login.microsoftonline.com/tenant/v2.0",
		"sub":                "user-sub-123",
		"aud":                "client-id-456",
		"tid":                "tenant-id-789",
		"oid":                "object-id-abc",
		"email":              "user@example.com",
		"preferred_username": "user@example.com",
		"name":               "Test User",
		"iat":                1700000000,
		"exp":                1700003600,
	})
	payloadB64 := base64.RawURLEncoding.EncodeToString(payload)
	sig := base64.RawURLEncoding.EncodeToString([]byte("signature"))
	jwt := header + "." + payloadB64 + "." + sig

	b.ResetTimer()
	b.ReportAllocs()

	for b.Loop() {
		_, _ = ParseJWTClaims(jwt)
	}
}

func BenchmarkClaimsToMap(b *testing.B) {
	claims := &Claims{
		Issuer:    "issuer",
		Subject:   "subject",
		TenantID:  "tenant",
		ObjectID:  "object",
		ClientID:  "client",
		Email:     "user@example.com",
		Name:      "Test User",
		Username:  "testuser",
		IssuedAt:  time.Unix(1700000000, 0),
		ExpiresAt: time.Unix(1700003600, 0),
	}

	b.ResetTimer()
	b.ReportAllocs()

	for b.Loop() {
		_ = claimsToMap(claims)
	}
}

func BenchmarkDisplayIdentity(b *testing.B) {
	claims := &Claims{
		Name:  "Test User",
		Email: "user@example.com",
	}

	b.ResetTimer()
	b.ReportAllocs()

	for b.Loop() {
		_ = displayIdentity(claims)
	}
}

func BenchmarkIdentityTypeFromClaims(b *testing.B) {
	claims := &Claims{
		Name:     "Test User",
		ObjectID: "oid",
	}

	b.ResetTimer()
	b.ReportAllocs()

	for b.Loop() {
		_ = identityTypeFromClaims(claims)
	}
}

func BenchmarkNew(b *testing.B) {
	b.ReportAllocs()

	for b.Loop() {
		_ = New()
	}
}
