// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

const (
	// signingAlgorithm is the one algorithm of Dagu's tokens.
	signingAlgorithm = "RS256"
	// publicExponent is the exponent of every key that Dagu makes, and
	// publicExponentJWK is its form in a key set.
	publicExponent    = 65537
	publicExponentJWK = "AQAB"
)

// jwkSet is a JSON Web Key Set of public RSA keys, with the fields that
// Google accepts. No field takes the private part of a key.
type jwkSet struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	KeyType   string `json:"kty"`
	Algorithm string `json:"alg"`
	Use       string `json:"use"`
	KeyID     string `json:"kid"`
	Modulus   string `json:"n"`
	Exponent  string `json:"e"`
}

// parseJWKS returns the keys of a JSON Web Key Set, which must all be ones
// that Dagu signs with, and each of them in PEM.
func parseJWKS(data []byte) (jwkSet, []string, error) {
	var set jwkSet
	if err := json.Unmarshal(data, &set); err != nil {
		return jwkSet{}, nil, fmt.Errorf("public keys: %w", err)
	}
	if len(set.Keys) == 0 {
		return jwkSet{}, nil, errors.New("public keys: the key set is empty")
	}
	pems := make([]string, len(set.Keys))
	for i, key := range set.Keys {
		if key.KeyType != "RSA" || key.Algorithm != signingAlgorithm || key.Use != "sig" ||
			key.Exponent != publicExponentJWK || key.KeyID == "" {
			return jwkSet{}, nil, fmt.Errorf("public keys: key %q is not an %s signature key with an ID",
				key.KeyID, signingAlgorithm)
		}
		var err error
		if pems[i], err = key.pem(); err != nil {
			return jwkSet{}, nil, fmt.Errorf("public keys: key %q: %w", key.KeyID, err)
		}
	}
	return set, pems, nil
}

// pem returns the key in PEM without a final newline, as Vault stores it.
// Terraform would otherwise see a change on each plan.
func (k jwk) pem() (string, error) {
	modulus, err := base64.RawURLEncoding.DecodeString(k.Modulus)
	if err != nil {
		return "", fmt.Errorf("modulus: %w", err)
	}
	if len(modulus) == 0 {
		return "", errors.New("modulus: empty")
	}
	der, err := x509.MarshalPKIXPublicKey(&rsa.PublicKey{N: new(big.Int).SetBytes(modulus), E: publicExponent})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))), nil
}
