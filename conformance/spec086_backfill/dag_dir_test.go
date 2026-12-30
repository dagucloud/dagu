// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec086_backfill_test

import (
	"fmt"
	"runtime"
	"slices"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/harness"
)

// A backfill runs the text that it pinned, and its runs read the files beside
// the DAG file of that text through DAG_DIR.
func TestBackfillDAGDir(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell")
	}
	p := newProject(t)
	p.WriteFile("etl/scripts/load.sh", "echo loaded\n")
	p.WriteFile("etl/dated.yaml", `schedule: "0 2 * * *"
steps:
  - run: sh "$DAG_DIR/scripts/load.sh" > "$DAG_DIR/out.txt"
`)

	env := append(slices.Clone(p.env), fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t)))
	scheduler := p.StartWithEnv(env, "scheduler", "--dags="+p.ProjectPath("."))
	t.Cleanup(func() {
		scheduler.Stop()
		if t.Failed() {
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})

	id := p.submit(t, "etl/dated.yaml", "--from", "2025-10-01", "--to", "2025-10-01")
	p.WithCommandTimeout(harness.WaitTimeout(t))
	p.run("backfill", "status", id, "--watch", "--format", "json").ExpectExitCode(0)
	p.ExpectFileContent("etl/out.txt", "loaded\n")
}
