// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build dagu_desktop_test

package license

import (
	"cmp"
	"os"
)

// A binary built with the dagu_desktop_test tag, as the conformance suite
// builds it, verifies licenses with the key in DAGU_TEST_LICENSE_PUBLIC_KEY,
// when that is set, so tests can connect a server to Dagu Cloud with a license
// of their own. The tag is named after the first test hook but covers this one
// too. Release builds leave this file out.
func init() {
	pubKeyB64 = cmp.Or(os.Getenv("DAGU_TEST_LICENSE_PUBLIC_KEY"), prodPubKeyB64)
}
