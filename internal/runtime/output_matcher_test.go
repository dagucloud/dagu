// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutputMatcher(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		patterns []string
		maxLine  int
		stdout   []string
		stderr   []string
		want     bool
		wantErr  string
	}{
		{name: "LineAcrossWrites", patterns: []string{"FATAL"}, stdout: []string{"FA", "TAL\n"}, want: true},
		{name: "NotAcrossLines", patterns: []string{"FATAL"}, stdout: []string{"FA\nTAL\n"}},
		{name: "Stderr", patterns: []string{"FATAL"}, stderr: []string{"FATAL\n"}, want: true},
		// Lines that stdout and stderr have not ended do not join.
		{name: "NotAcrossStreams", patterns: []string{"FATAL"}, stdout: []string{"FA"}, stderr: []string{"TAL\n"}},
		{name: "RegexPerLine", patterns: []string{"re:^ERROR"}, stdout: []string{"ok ERROR\nERROR x\n"}, want: true},
		{name: "CRLF", patterns: []string{"re:^done$"}, stdout: []string{"done\r\n"}, want: true},
		{name: "UnendedLine", patterns: []string{"re:^done$"}, stdout: []string{"ok\ndone"}, want: true},
		{name: "NoOutputEmptyPattern", patterns: []string{"re:^$"}, want: true},
		{name: "NoOutput", patterns: []string{"FATAL"}},
		{name: "LineTooLong", patterns: []string{"FATAL"}, maxLine: 8, stdout: []string{"0123", "45678", "\nok\n"}, wantErr: "longer than max_output_size (8 bytes)"},
		{name: "MatchAfterLineTooLong", patterns: []string{"FATAL"}, maxLine: 8, stdout: []string{"012345678\nFATAL\n"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			maxLine := tc.maxLine
			if maxLine == 0 {
				maxLine = defaultMaxOutputSizeBytes
			}
			matcher, err := newOutputMatcher(tc.patterns, maxLine)
			require.NoError(t, err)
			stdout, stderr := matcher.stream(), matcher.stream()
			for _, text := range tc.stdout {
				_, err := stdout.Write([]byte(text))
				require.NoError(t, err)
			}
			for _, text := range tc.stderr {
				_, err := stderr.Write([]byte(text))
				require.NoError(t, err)
			}

			matched, err := matcher.result()

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, matched)
		})
	}
}

func TestOutputMatcherInvalidPattern(t *testing.T) {
	t.Parallel()

	_, err := newOutputMatcher([]string{"re:("}, defaultMaxOutputSizeBytes)
	require.ErrorContains(t, err, `"re:("`)
}
