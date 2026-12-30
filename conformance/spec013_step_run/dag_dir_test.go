// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec013_step_run_test

import (
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/harness"
)

// besideDAGHint is the hint for scripts/load.sh, without the period that
// dagu validate ends its warnings with.
const besideDAGHint = "scripts/load.sh is not in the folder of the run. It is beside the DAG."

// newProjectWithScript returns a runner whose project holds scripts/load.sh
// beside its DAG files.
func newProjectWithScript(t *testing.T) *harness.Runner {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hint is for POSIX shells")
	}
	dagu := harness.NewRunner(t)
	dagu.WriteExecutable("scripts/load.sh", "#!/bin/sh\necho loaded\n")
	return dagu
}

// TestFileBesideDAGFailedStep proves "Files beside the DAG": a step that
// reads a script beside the DAG with a plain path still fails, and its error
// says what to write.
func TestFileBesideDAGFailedStep(t *testing.T) {
	t.Parallel()
	dagu := newProjectWithScript(t)
	dagu.WriteFile("load.yaml", "steps:\n  - id: load\n    run: ./scripts/load.sh --all\n")

	result := dagu.Run("start", "load.yaml")

	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(besideDAGHint, `Write "$DAG_DIR/scripts/load.sh"`)
}

// TestFileBesideDAGValidate proves that dagu validate gives the same hint as
// a warning, and none for a step with a working_dir.
func TestFileBesideDAGValidate(t *testing.T) {
	t.Parallel()
	dagu := newProjectWithScript(t)
	dagu.WriteFile("load.yaml", "steps:\n  - id: load\n    run: ./scripts/load.sh --all\n")
	dagu.WriteFile("load_here.yaml", "steps:\n  - id: load\n    working_dir: .\n    run: ./scripts/load.sh --all\n")

	warned := dagu.Run("validate", "load.yaml")
	warned.ExpectExitCode(0)
	warned.ExpectStderrContains(`load.yaml: Step "load": `+besideDAGHint, `Write "$DAG_DIR/scripts/load.sh".`)

	quiet := dagu.Run("validate", "load_here.yaml")
	quiet.ExpectExitCode(0)
	quiet.ExpectStderr("")
}
