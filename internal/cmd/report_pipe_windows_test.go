// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package cmd

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// A number that differs from the handle of an open pipe only in its tag
// bits names no open pipe, though the kernel would take it for that pipe.
func TestReportPipeTagBits(t *testing.T) {
	t.Parallel()
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
	})

	_, err = openReportPipe(writer.Fd() | handleTagBits)

	require.ErrorContains(t, err, "names no open pipe")
}
