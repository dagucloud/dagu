// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// CheckName refuses a name that is not a valid sandbox name: 1 to 63
// lowercase letters, digits, and hyphens, starting with a letter or a digit
// (Spec 117, "The Field sandbox").
func CheckName(name string) error {
	if namePattern.MatchString(name) {
		return nil
	}
	return fmt.Errorf("the sandbox name %q must have 1 to 63 lowercase letters, digits, and -, and start with a letter or a digit", name)
}

// Key returns a name for a folder or a file that stands for parts, which
// marshal to JSON. The processes of different releases of dagu on a host
// find what they share by it, so the name for given parts must not change.
func Key(parts ...any) string {
	data, err := json.Marshal(parts)
	if err != nil {
		// Strings and structs of them always marshal.
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}
