// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package stringutil_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/stretchr/testify/assert"
)

// A suggestion is the closest known string within two edits and a third
// of the length of the string, the first in lexicographic order on a tie.
func TestClosest(t *testing.T) {
	t.Parallel()

	known := []string{"depends", "deps", "description", "dir_name"}
	assert.Equal(t, "depends", stringutil.Closest("depnds", known))
	assert.Equal(t, "depends", stringutil.Closest("dpeends", known), "an adjacent transposition is one edit")
	assert.Equal(t, "deps", stringutil.Closest("dep", known), "one edit is a third of three letters")
	assert.Empty(t, stringutil.Closest("de", known), "two edits are more than a third of two letters")
	assert.Empty(t, stringutil.Closest("zzzzzz", known))
	assert.Equal(t, "ab", stringutil.Closest("abc", []string{"ac", "ab"}), "a tie goes to the first in order")
}
