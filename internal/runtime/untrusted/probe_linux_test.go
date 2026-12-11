// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package untrusted

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The probe reads each ID of the configuration, up to 4294967294 as the
// configuration allows, also where int has 32 bits, and refuses 0.
func TestParseProbeIDs(t *testing.T) {
	t.Parallel()

	uid, gid, err := parseProbeIDs("2147483648", "4294967294")
	require.NoError(t, err)
	assert.Equal(t, []uint32{2147483648, 4294967294}, []uint32{uid, gid})

	for _, ids := range [][2]string{{"0", "10001"}, {"10001", "0"}, {"4294967296", "10001"}, {"-1", "10001"}} {
		_, _, err := parseProbeIDs(ids[0], ids[1])
		assert.Error(t, err, ids)
	}
}
