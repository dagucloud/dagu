// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A stream is held back only from the first byte that could start a copy of
// a secret that the next bytes complete, never by more than the longest form
// less one byte.
func TestMaskHoldback(t *testing.T) {
	t.Parallel()
	m := newMasker([]string{"sk-secret"})
	tests := []struct {
		text string
		want int
	}{
		{"data: hello\n\n", len("data: hello\n\n")},
		{"data: sk-sec", len("data: ")},
		{`data: sk`, len("data: ")},
		{`data: \`, len("data: ")},
		{"data: sk-other", len("data: sk-other")},
	}
	for _, tc := range tests {
		buf := []byte(tc.text)
		assert.Equal(t, tc.want, m.mask(buf, true), tc.text)
		assert.Equal(t, len(buf), m.mask(buf, false), "the last bytes are final")
	}
}
