// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run that start-all launches reaches start-all's coordinator on loopback,
// and its steps do not see the variable that says so.
func TestLocalCoordinatorPassedToRuns(t *testing.T) {
	t.Cleanup(func() { currentLocalCoordinator.Store(nil) })
	PassLocalCoordinator("coordinator.invalid:50055", "0.0.0.0:50055")
	cmd, _, err := newCommand(t.Context(), CmdSpec{Executable: "dagu", Env: []string{"KEY=value"}}, false)
	require.NoError(t, err)

	currentLocalCoordinator.Store(nil)
	for _, entry := range cmd.Env {
		if value, ok := strings.CutPrefix(entry, localCoordinatorVariable+"="); ok {
			t.Setenv(localCoordinatorVariable, value)
		}
	}
	KeepLocalCoordinator()

	assert.Equal(t, "127.0.0.1:50055", LocalCoordinatorAddress("coordinator.invalid:50055"))
	assert.Empty(t, LocalCoordinatorAddress("other.invalid:50055"))
	_, ok := os.LookupEnv(localCoordinatorVariable)
	assert.False(t, ok, "the process removes the variable")
}
