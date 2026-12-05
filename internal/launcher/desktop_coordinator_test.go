// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A command that the desktop service launched takes the coordinator address
// out of its environment, so its steps never see it, and passes it on to the
// commands it launches.
func TestKeepCoordinator(t *testing.T) {
	t.Cleanup(func() { coordinatorAddress.Store(nil) })
	t.Setenv(coordinatorVariable, "127.0.0.1:50055")

	KeepCoordinator()

	_, ok := os.LookupEnv(coordinatorVariable)
	assert.False(t, ok, "the process removes the variable")
	assert.Equal(t, "127.0.0.1:50055", Coordinator())
	cmd, _, err := newCommand(t.Context(), CmdSpec{Executable: "dagu", Env: []string{"KEY=value"}}, false)
	require.NoError(t, err)
	assert.Contains(t, cmd.Env, coordinatorVariable+"=127.0.0.1:50055")
}
