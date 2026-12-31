// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package identityprovider

import "github.com/oakwood-commons/scafctl/pkg/auth"

// ErrOpaqueToken is returned when a token is not a decodable JWT.
var ErrOpaqueToken = auth.ErrOpaqueToken

// Claims represents normalized identity claims parsed from a JWT or auth session.
type Claims = auth.Claims

// ParseJWTClaims decodes a JWT token string (without signature verification)
// and extracts normalized identity claims.
//
// Returns ErrOpaqueToken if the token is not a decodable JWT.
func ParseJWTClaims(rawJWT string) (*Claims, error) {
	return auth.ParseJWTClaims(rawJWT)
}
