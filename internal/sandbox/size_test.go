// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

func TestSize(t *testing.T) {
	for text, bytes := range map[string]int64{"512MiB": 512 << 20, "4GiB": 4 << 30, "1536MiB": 1536 << 20} {
		got, err := sandbox.ParseSize(text)
		require.NoError(t, err, text)
		assert.Equal(t, bytes, got, text)
	}
	assert.Equal(t, "4GiB", sandbox.FormatSize(4<<30))
	assert.Equal(t, "1536MiB", sandbox.FormatSize(1536<<20))
	assert.Equal(t, "100.5MiB", sandbox.FormatSize(201<<19))
	assert.Equal(t, "1.5GiB", sandbox.FormatSize(1536<<20+1))
	assert.Equal(t, "48KiB", sandbox.FormatSize(48<<10))
	assert.Equal(t, "1KiB", sandbox.FormatSize(1))

	for _, text := range []string{"", "4GB", "0GiB", "04GiB", "4 GiB", "4294967297GiB"} {
		_, err := sandbox.ParseSize(text)
		assert.Error(t, err, text)
	}
}
