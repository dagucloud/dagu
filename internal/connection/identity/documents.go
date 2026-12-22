// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// The paths of an issuer's documents, relative to the issuer.
const (
	DiscoveryPath = "/.well-known/openid-configuration"
	JWKSPath      = "/jwks.json"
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

// PublicKeyPEMs returns the keys published at now, each as one PEM block of
// type PUBLIC KEY.
func (s KeySet) PublicKeyPEMs(now time.Time) ([]string, error) {
	published := s.Published(now)
	blocks := make([]string, len(published))
	for i, key := range published {
		der, err := x509.MarshalPKIXPublicKey(key.Public)
		if err != nil {
			return nil, fmt.Errorf("encode the identity key %s: %w", key.ID, err)
		}
		blocks[i] = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}
	return blocks, nil
}

// Discovery is the OpenID Connect discovery document of an issuer.
type Discovery struct {
	Issuer            string   `json:"issuer"`
	JWKSURI           string   `json:"jwks_uri"`
	SigningAlgorithms []string `json:"id_token_signing_alg_values_supported"`
	ResponseTypes     []string `json:"response_types_supported"`
	SubjectTypes      []string `json:"subject_types_supported"`
	Claims            []string `json:"claims_supported"`
}

// NewDiscovery returns the discovery document of issuer.
func NewDiscovery(issuer string) Discovery {
	return Discovery{
		Issuer:            issuer,
		JWKSURI:           issuer + JWKSPath,
		SigningAlgorithms: []string{jwt.SigningMethodRS256.Alg()},
		ResponseTypes:     []string{"id_token"},
		SubjectTypes:      []string{"public"},
		Claims:            supportedClaims(),
	}
}
