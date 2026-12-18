// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package profile

import (
	"encoding/hex"
	"fmt"
)

// SecretRef returns the deterministic managed-secret reference for a profile entry.
// The format is "runtime-profiles/<profileName>/key-<hexEncodedKey>".
func SecretRef(profileName, key string) string {
	return fmt.Sprintf("runtime-profiles/%s/key-%s", profileName, hex.EncodeToString([]byte(key)))
}

// copiedSecretRef uses a namespace that profile names cannot address.
func copiedSecretRef(profileID, key string) string {
	return fmt.Sprintf("runtime-profile-copies/%s/key-%s", profileID, hex.EncodeToString([]byte(key)))
}
