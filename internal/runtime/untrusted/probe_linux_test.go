// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package untrusted

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The probe, the start helper and the kill helper read each ID that
// helperIDArgs writes, up to 4294967294 as the configuration allows, also
// where int has 32 bits, and refuse 0.
func TestParseHelperIDs(t *testing.T) {
	t.Parallel()

	args := helperIDArgs(2147483648, 4294967294)
	uid, gid, err := parseHelperIDs(args[0], args[1])
	require.NoError(t, err)
	assert.Equal(t, []uint32{2147483648, 4294967294}, []uint32{idBits(uid), idBits(gid)})

	for _, ids := range [][2]string{{"0", "10001"}, {"10001", "0"}, {"4294967296", "10001"}, {"-1", "10001"}} {
		_, _, err := parseHelperIDs(ids[0], ids[1])
		assert.Error(t, err, ids)
	}
}
