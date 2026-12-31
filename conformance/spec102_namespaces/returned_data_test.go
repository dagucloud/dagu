// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestCommandsLeaveReturnedDataAlone proves Spec 102 "Data that went back to
// v2". dagu migrate undo gave the data of a v2 install with workspace
// billing back to v2 on 2027-01-12. A command, the server, and the preview
// each exit 1 with the same message, and leave the install as it is.
func TestCommandsLeaveReturnedDataAlone(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	v3 := []string{"DAGU_HOME=" + home}
	invoices := writeDAGFile(t, filepath.Join(home, "dags", "invoices.yaml"),
		"labels:\n  - workspace: billing\nsteps:\n  - run: echo invoices\n")
	v2 := newV2Install(t, home)
	v2.workspace(t, "billing")
	v2.run(t, invoices)
	data := filepath.Join(home, "data")
	// Each command of v2 and v3 makes the folder of CLI contexts before it
	// reads the data, so data that went back to v2 has it.
	require.NoError(t, os.Mkdir(filepath.Join(data, "contexts"), 0o750))
	// dagu migrate undo writes the phase and its time last, when it is done.
	status := filepath.Join(data, "migration", "status.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(status), 0o750))
	undoneAt := time.Date(2027, time.January, 12, 15, 0, 0, 0, time.Local).UTC().Format(time.RFC3339)
	require.NoError(t, os.WriteFile(status, fmt.Appendf(nil, `{"phase": "undone", "undoneAt": %q}`, undoneAt), 0o600))

	before := fileTree(t, home)
	for _, args := range [][]string{
		{"history", "invoices"},
		// It refuses before it listens, so the port stays free.
		{"server", "--host=127.0.0.1", "--port=1"},
		{"migrate", "workspaces"},
	} {
		result := dagu.RunWithEnv(v3, args...)
		result.ExpectExitCode(1)
		result.ExpectStderrContains("The data in " + data + " went back to Dagu v2 on 2027-01-12, so this version leaves it alone.\n" +
			"Install the latest v2 release to use it. To update it to v3 again, run: dagu migrate redo")
	}
	require.Equal(t, before, fileTree(t, home), "a refused command changed the install")
}
