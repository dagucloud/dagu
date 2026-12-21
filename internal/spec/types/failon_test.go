// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package types_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec/types"
	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailOnValue_UnmarshalYAML(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		input        string
		wantErr      string
		wantExitCode []int
		wantOutput   []string
		wantZero     bool
	}{
		{
			name:         "ExitCodeArray",
			input:        "exit_code: [0, 3]",
			wantExitCode: []int{0, 3},
		},
		{
			name:         "ExitCodeSingle",
			input:        "exit_code: 0",
			wantExitCode: []int{0},
		},
		{
			name:       "OutputString",
			input:      "output: FATAL",
			wantOutput: []string{"FATAL"},
		},
		{
			name:         "ExitCodeAndOutput",
			input:        "exit_code: [0]\noutput: [\"re:^ERROR\", \"FATAL\"]",
			wantExitCode: []int{0},
			wantOutput:   []string{"re:^ERROR", "FATAL"},
		},
		{
			name:     "Null",
			input:    "null",
			wantZero: true,
		},
		{
			name:    "String",
			input:   "failed",
			wantErr: "fail_on must be a map",
		},
		{
			name:    "UnknownKey",
			input:   "mark_success: true",
			wantErr: `unknown key "mark_success"`,
		},
		{
			name:    "InvalidExitCode",
			input:   "exit_code: abc",
			wantErr: "fail_on.exit_code",
		},
		{
			name:    "FractionalExitCode",
			input:   "exit_code: 0.5",
			wantErr: "fail_on.exit_code: expected an integer",
		},
		{
			name:    "FractionalExitCodeInArray",
			input:   "exit_code: [0, 1.5]",
			wantErr: "fail_on.exit_code: expected an integer",
		},
		{
			name:         "WholeFloatExitCode",
			input:        "exit_code: 1.0",
			wantExitCode: []int{1},
		},
		{
			name:    "InvalidOutput",
			input:   "output: [1]",
			wantErr: "fail_on.output",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var f types.FailOnValue
			err := yaml.Unmarshal([]byte(tt.input), &f)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantZero, f.IsZero())
			assert.Equal(t, tt.wantExitCode, f.ExitCode())
			assert.Equal(t, tt.wantOutput, f.Output())
		})
	}
}
