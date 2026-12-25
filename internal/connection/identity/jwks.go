// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// JWKS is the JSON Web Key Set that verifiers check tokens against. It holds
// no private key.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// JWK is one public key of a JWKS.
type JWK struct {
	Type      string `json:"kty"`
	Use       string `json:"use"`
	Algorithm string `json:"alg"`
	ID        string `json:"kid"`
	Modulus   string `json:"n"`
	Exponent  string `json:"e"`
}

// JWKS returns the keys published at now.
func (s KeySet) JWKS(now time.Time) JWKS {
	published := s.Published(now)
	jwks := JWKS{Keys: make([]JWK, len(published))}
	for i, key := range published {
		n, e := jwkNumbers(key.Public)
		jwks.Keys[i] = JWK{
			Type:      "RSA",
			Use:       "sig",
			Algorithm: jwt.SigningMethodRS256.Alg(),
			ID:        key.ID,
			Modulus:   n,
			Exponent:  e,
		}
	}
	return jwks
}
