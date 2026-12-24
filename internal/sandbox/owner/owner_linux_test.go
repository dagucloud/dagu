// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner_test

import (
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOwnerDir checks that the owner, which outlives the process of the
// step that started it, does not hold the working directory of that
// process.
func TestOwnerDir(t *testing.T) {
	requireHost(t)
	t.Chdir(t.TempDir())
	sb := open(t, named("owner-dir"))
	defer func() { _ = sb.Close() }()
	owned := owners(namedDir("owner-dir"))
	require.Len(t, owned, 1)
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(owned[0]) + "/cwd")
	require.NoError(t, err)
	assert.Equal(t, "/", cwd)
}
