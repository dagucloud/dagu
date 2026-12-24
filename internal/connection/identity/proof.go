// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"errors"
	"slices"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// proofType is the typ of a proof, and proofAudience what its aud has after
	// the issuer. No token has either, unless a DAG chooses that audience.
	proofType     = "dagu-identity-keys+jwt"
	proofAudience = "/keys"
	proofLifetime = 5 * time.Minute
)

// ErrKeysLost reports that a server has none of the private keys whose public
// keys Dagu Cloud has for it.
var ErrKeysLost = errors.New("this server does not have the keys that Dagu Cloud has for it")

// proofClaims is the payload of a proof. Its iss and sub are the server ID,
// which no cloud takes for an issuer.
type proofClaims struct {
	jwt.RegisteredClaims
	Audience string `json:"aud"`
	// Keys are the kids of the uploaded keys, in their order. A kid is the
	// thumbprint of its key.
	Keys []string `json:"keys"`
}

// ProveUpload returns a JWT that lets server replace the keys that Dagu Cloud
// has for it with upload, and is good for nothing else. A key of the set that is
// one of heldIDs, the keys that Dagu Cloud has, signs it. Without one, it fails
// with ErrKeysLost.
func (s KeySet) ProveUpload(server Server, heldIDs []string, upload JWKS, now time.Time) (string, error) {
	issuer, err := server.IssuerURL()
	if err != nil {
		return "", err
	}
	serverID, err := server.openID()
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(s, func(key Key) bool { return slices.Contains(heldIDs, key.ID) })
	if i < 0 {
		return "", ErrKeysLost
	}
	uploaded := make([]string, len(upload.Keys))
	for i, key := range upload.Keys {
		uploaded[i] = key.ID
	}
	return sign(s[i], proofType, proofClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    serverID,
			Subject:   serverID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(proofLifetime)),
		},
		Audience: issuer + proofAudience,
		Keys:     uploaded,
	})
}
