// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package guest_test

import (
	"context"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// TestSignal sends signals by their numbers in Linux, which differ from
// those of some hosts.
func TestSignal(t *testing.T) {
	t.Parallel()

	cmd, init := session(t, context.Background(), "sleep", "60")
	cmd.Terminal = &guest.TerminalSize{Rows: 24, Cols: 80}
	go init.start()
	require.NoError(t, cmd.Start())
	assert.Equal(t, wire.CloseStdin{}, init.read())

	go func() {
		assert.NoError(t, cmd.Signal(syscall.SIGUSR1))
		assert.NoError(t, cmd.Signal(syscall.SIGTERM))
		assert.NoError(t, cmd.Resize(guest.TerminalSize{Rows: 40, Cols: 100}))
	}()
	assert.Equal(t, wire.Signal{Number: 10}, init.read())
	assert.Equal(t, wire.Signal{Number: 15}, init.read())
	assert.Equal(t, wire.Resize{Rows: 40, Cols: 100}, init.read())
	init.send(wire.Exit{Signal: 15})

	err := cmd.Wait()
	var exitErr *guest.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, guest.ExitError{Code: -1, Signal: "SIGTERM"}, *exitErr)
	assert.ErrorIs(t, cmd.Signal(syscall.SIGTERM), os.ErrProcessDone)
}
