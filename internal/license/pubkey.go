// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
)

const prodPubKeyB64 = "yILP+havpFnWixwOYuXODueHTQ5CDD7DfRxVhc/A9/Q="

// pubKeyB64 is the key that licenses are verified with, which only test code
// changes.
var pubKeyB64 = prodPubKeyB64

// PublicKey returns the Ed25519 public key for license verification.
func PublicKey() (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(pubKeyB64)
	if err != nil {
		return nil, fmt.Errorf("invalid embedded license public key: %w", err)
	}
	return ed25519.PublicKey(raw), nil
}
