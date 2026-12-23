// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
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
