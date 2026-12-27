// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDurationFromSeconds(t *testing.T) {
	t.Parallel()

	// 9223372036 is math.MaxInt64 nanoseconds in whole seconds.
	tests := []struct {
		name    string
		seconds int64
		want    time.Duration
		wantErr bool
	}{
		{name: "Zero", seconds: 0, want: 0},
		{name: "Maximum", seconds: 9223372036, want: 9223372036 * time.Second},
		{name: "Minimum", seconds: -9223372036, want: -9223372036 * time.Second},
		{name: "AboveMaximum", seconds: 9223372037, wantErr: true},
		{name: "BelowMinimum", seconds: -9223372037, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := DurationFromSeconds(tt.seconds)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}
