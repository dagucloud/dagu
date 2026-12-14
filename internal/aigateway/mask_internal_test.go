// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		{`data: \u0073k`, len("data: ")},
		{`data: \`, len("data: ")},
		{"data: sk-other", len("data: sk-other")},
	}
	for _, tc := range tests {
		final, _ := m.mask([]byte(tc.text), 0, true)
		assert.Equal(t, tc.want, final, tc.text)
		final, _ = m.mask([]byte(tc.text), 0, false)
		assert.Equal(t, len(tc.text), final, "the last bytes are final")
	}
}

// chunks returns its parts in separate reads.
type chunks struct {
	parts []string
}

func (r *chunks) Read(p []byte) (int, error) {
	if len(r.parts) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.parts[0])
	r.parts[0] = r.parts[0][n:]
	if r.parts[0] == "" {
		r.parts = r.parts[1:]
	}
	return n, nil
}

// Each answer masks to the same text whole and split into two reads at every
// byte.
func TestMaskForms(t *testing.T) {
	t.Parallel()
	stars := func(s string) string { return strings.Repeat("*", len(s)) }
	tests := map[string]struct {
		secrets    []string
		text, want string
	}{
		// A secret that starts a longer one does not hide the rest of it.
		"prefix secret": {
			[]string{"/proxy", "/proxy/tenant-token"},
			`go /proxy/tenant-token and /proxy/x`,
			`go ` + stars("/proxy/tenant-token") + ` and ` + stars("/proxy") + `/x`,
		},
		"prefix secret, longer first": {
			[]string{"/proxy/tenant-token", "/proxy"},
			`go /proxy/tenant-token and /proxy/x`,
			`go ` + stars("/proxy/tenant-token") + ` and ` + stars("/proxy") + `/x`,
		},
		// A key inside a secret path does not hide the rest of the path.
		"inner secret": {
			[]string{"sk-tenant", "/sk-tenant/private"},
			`at /sk-tenant/private, key sk-tenant`,
			`at ` + stars("/sk-tenant/private") + `, key ` + stars("sk-tenant"),
		},
		// The escaped form of a trailing backslash is masked whole, so the
		// JSON stays valid.
		"trailing backslash": {
			[]string{`sk-end\`},
			`{"text":"sk-end\\"}`,
			`{"text":"` + stars(`sk-end\\`) + `"}`,
		},
		// A character matches in any letter case and percent-encoded up to
		// three times, with hex digits in any case.
		"percent and letter case": {
			[]string{"/gw/tok"},
			`at %2fGW%252Ftok and %25252Fgw/tok`,
			`at ` + stars(`%2fGW%252Ftok`) + ` and ` + stars(`%25252Fgw/tok`),
		},
		// A control character matches its JSON short escape.
		"short escape": {
			[]string{"/proxy/tenant\tsecret"},
			`{"path":"/proxy/tenant\tsecret"}`,
			`{"path":"` + stars(`/proxy/tenant\tsecret`) + `"}`,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMasker(tc.secrets)
			for cut := 0; cut <= len(tc.text); cut++ {
				data, err := io.ReadAll(maskBody(&chunks{parts: []string{tc.text[:cut], tc.text[cut:]}}, m))
				require.NoError(t, err)
				assert.Equal(t, tc.want, string(data), "split at %d", cut)
			}
		})
	}
}
