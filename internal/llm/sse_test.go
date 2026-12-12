// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package llm

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseSSEDataLine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		line     string
		wantData string
		wantOK   bool
	}{
		{
			name:     "with single space",
			line:     `data: {"choices":[]}`,
			wantData: `{"choices":[]}`,
			wantOK:   true,
		},
		{
			name:     "without space",
			line:     `data:{"choices":[]}`,
			wantData: `{"choices":[]}`,
			wantOK:   true,
		},
		{
			name:     "done marker without space",
			line:     `data:[DONE]`,
			wantData: `[DONE]`,
			wantOK:   true,
		},
		{
			name:     "only single leading space stripped",
			line:     `data:  indented`,
			wantData: ` indented`,
			wantOK:   true,
		},
		{
			name:     "empty data with space",
			line:     `data: `,
			wantData: ``,
			wantOK:   true,
		},
		{
			name:     "empty data without space",
			line:     `data:`,
			wantData: ``,
			wantOK:   true,
		},
		{
			name:     "non-data event line",
			line:     `event: message`,
			wantData: ``,
			wantOK:   false,
		},
		{
			name:     "comment line",
			line:     `: keepalive`,
			wantData: ``,
			wantOK:   false,
		},
		{
			name:     "other field starting with data",
			line:     `data-extra: value`,
			wantData: ``,
			wantOK:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := ParseSSEDataLine(tt.line)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantData, got)
		})
	}
}
