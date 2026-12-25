// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A command given a DAG that does not exist says so once, with the directory it
// looked in, and names the DAG that was meant when there is one.
func TestDAGNotFound(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	const steps = "steps:\n  - run: echo ok\n"
	th.CreateDAGFile(t, "backup.yaml", steps)
	th.CreateDAGFile(t, "nightly.yml", steps)
	invoice := th.CreateDAGFile(t, "invoice.yaml", "name: billing\n"+steps)
	dags := th.Config.Paths.DAGsDir
	const ls = ` Run "dagu ls" to list workflows`

	commands := map[string]func() *cobra.Command{
		"start": cmd.Start, "enqueue": cmd.Enqueue, "dry": cmd.Dry, "stop": cmd.Stop,
		"restart": cmd.Restart, "status": cmd.Status,
	}
	run := func(name, arg string) error {
		return th.RunCommandWithError(t, commands[name](), test.CmdTest{Args: []string{name, arg}})
	}
	for name := range commands {
		assert.EqualError(t, run(name, "unknown"), "no workflow named unknown exists in "+dags+"."+ls, name)
		assert.EqualError(t, run(name, "bakcup"), "no workflow named bakcup exists in "+dags+`. Did you mean "backup"?`+ls, name)
	}
	assert.EqualError(t, run("start", "nigtly"), "no workflow named nigtly exists in "+dags+`. Did you mean "nightly.yml"?`+ls,
		"a name finds only a .yaml file")
	assert.EqualError(t, run("start", "wf/unknown.yaml"),
		"workflow file wf/unknown.yaml exists neither in the current directory nor in "+dags+"."+ls)
	gone := filepath.Join(t.TempDir(), "gone.yaml")
	assert.EqualError(t, run("start", gone), "workflow file "+gone+" does not exist")

	// A name of the current directory comes before one of the DAGs directory, so
	// the hint gives the file in full. The directory of this test has chat.go.
	inFull := th.CreateDAGFile(t, "chat.go.yaml", steps)
	assert.EqualError(t, run("start", "chatt.go"),
		fmt.Sprintf("no workflow named chatt.go exists in %s. Did you mean %q, which defines chat.go?%s", dags, filepath.ToSlash(inFull), ls))

	// dagu ls lists a DAG by its name, which is not always its file's.
	assert.EqualError(t, run("start", "biling"), "no workflow named biling exists in "+dags+`. Did you mean "invoice", which defines billing?`+ls)
	assert.EqualError(t, run("start", "billing"), "workflow billing is defined in "+invoice+`; use "invoice" for this command`)

	stderr, err := runValidateCommand(t, th, "bakcup")
	require.Error(t, err)
	assert.Equal(t, "ERROR  bakcup: no workflow named bakcup exists in "+dags+`. Did you mean "backup"?`+ls+"\n", stderr)
}

// Listing the DAGs can load every file, so a command that goes on without the
// definition does not list them.
func TestRestartWithoutDefinitionListsNoDAGs(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	backup := th.CreateDAGFile(t, "backup.yaml", "steps:\n  - run: echo ok\n")
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "backup"}})
	require.NoError(t, os.Remove(backup))
	// A listing saves its index here.
	index := filepath.Join(th.NamespacePaths.OtherStateDir, "cache", "dag-index")
	require.NoError(t, os.RemoveAll(index))

	err := th.RunCommandWithError(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", "backup"}})
	require.ErrorContains(t, err, "is not running")
	assert.NoDirExists(t, index)

	err = th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", "backup"}})
	require.ErrorContains(t, err, "no workflow named backup exists")
	assert.DirExists(t, index, "the hint lists the DAGs")
}

// A DAG that exists but has no run is told from one that does not exist.
func TestStatusOfDAGWithoutRun(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	const steps = "steps:\n  - run: echo ok\n"
	th.CreateDAGFile(t, "backup.yaml", steps)
	invoice := th.CreateDAGFile(t, "invoice.yaml", "name: billing\n"+steps)

	for arg, want := range map[string]string{
		"backup":      "workflow backup has not run yet",
		"backup.yaml": "workflow backup has not run yet",
		"billing":     "workflow billing has not run yet",
		"invoice":     "the workflow in " + invoice + ` is named billing; use "billing" for this command`,
	} {
		err := th.RunCommandWithError(t, cmd.Status(), test.CmdTest{Args: []string{"status", arg}})
		assert.EqualError(t, err, want, arg)
	}

	// latest_status_today hides a run of an earlier day, which still ran.
	config, err := os.ReadFile(th.Config.Paths.ConfigFileUsed)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(th.Config.Paths.ConfigFileUsed, append(config, "\nlatest_status_today: true\n"...), 0o600))
	dag, err := th.DAGRepository.GetMetadata(th.Context, "backup")
	require.NoError(t, err)
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, time.Now().Add(-48*time.Hour), "earlier", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, ir.DAGRunStatus{Name: dag.Name, DAGRunID: "earlier", AttemptID: attempt.ID(), Status: ir.Succeeded}))
	require.NoError(t, attempt.Close(th.Context))
	err = th.RunCommandWithError(t, cmd.Status(), test.CmdTest{Args: []string{"status", "backup"}})
	assert.EqualError(t, err, "workflow backup has not run today")
}
