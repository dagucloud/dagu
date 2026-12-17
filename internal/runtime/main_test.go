// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	test.Main(m)
}

// writeExecutable writes script at path as an executable file, creating its
// folder. A child that a parallel test forks while the file is open for
// writing keeps that descriptor until its exec, and running the file then
// fails with "text file busy". Holding syscall.ForkLock for reading keeps
// every fork out while the file is open.
func writeExecutable(t *testing.T, path, script string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
}
