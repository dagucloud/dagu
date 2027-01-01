// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package output_test

import (
	"os"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/output"
	"github.com/dagucloud/dagu/v3/internal/runtime/agent"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestProgressConsole(t *testing.T) {
	const mode = windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_WRAP_AT_EOL_OUTPUT
	for _, tc := range []struct {
		name string
		mode uint32
		err  error
	}{
		{"already enabled", mode | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING, nil},
		{"enable processed output", windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING | windows.ENABLE_WRAP_AT_EOL_OUTPUT, nil},
		{"enable", mode, nil},
		{"unsupported", mode, windows.ERROR_INVALID_PARAMETER},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest, err := os.CreateTemp(t.TempDir(), "stderr")
			require.NoError(t, err)
			stderr := os.Stderr
			os.Stderr = dest
			t.Cleanup(func() {
				os.Stderr = stderr
				_ = dest.Close()
			})
			output.StubConsoleForTest(t, windows.Handle(dest.Fd()), tc.mode, tc.err)

			display := agent.NewSimpleProgressDisplay(nil)
			display.Start()
			display.Stop()

			data, err := os.ReadFile(dest.Name())
			require.NoError(t, err)
			require.Contains(t, string(data), "0/0 steps")
			if tc.err != nil {
				require.NotContains(t, string(data), "\x1b")
				require.NotContains(t, string(data), "\r")
			} else {
				require.Contains(t, string(data), "\x1b[38;5;245m")
				require.Contains(t, string(data), "\r")
			}
		})
	}
}
