// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/vm"
)

// TestStartOtherPrograms checks that an owner starts no VM with programs
// that are not those of its release, as after an upgrade replaced those
// that the dagu that asked for the sandbox verified.
func TestStartOtherPrograms(t *testing.T) {
	programs := vm.Programs{Dir: filepath.Join(t.TempDir(), sandbox.ProgramsDir)}
	paths, err := programs.Paths()
	if err != nil {
		t.Skip("set the digests of the programs in the build of the test, as make sandbox-test does:", err)
	}
	require.NoError(t, os.Mkdir(programs.Dir, 0o700))
	for _, path := range paths {
		require.NoError(t, os.WriteFile(path, []byte("another release"), 0o700)) //nolint:gosec // a program of the test
	}
	k := vmKind{programs: programs}
	_, err = k.start(context.Background(), machineConfig{Programs: "the stamp of the programs that the dagu that asked verified"})
	require.ErrorContains(t, err, "dagu runs sandboxes only with the programs of its own release")
}
