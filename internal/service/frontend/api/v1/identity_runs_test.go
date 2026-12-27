// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// A spec in a request never gets the subject of the DAG file whose name it
// takes, whether it is started, tried as a draft of the file, run in part, or
// an edit of a run of the file. The subject follows from what the run recorded.
// The runs fail, since their process does not trust the license of the test.
func TestIdentityOfRequestedSpec(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(withIdentity(t)))
	const (
		name     = "deploy-prod"
		spec     = "steps:\n  - {id: call, run: echo ok, identity: {oidc: inventory}}\n  - {id: rest, run: echo ok}\n"
		override = "name: " + name + "\n" + spec
	)
	server.CreateDAGFile(t, server.Config.Paths.DAGsDir, name, []byte(spec))
	signer := file.NewServerStores(server.Config).IdentitySigner(server.DAGRunRepository)
	subject := func(runID string) string {
		waitForStoredDAGRunStatus(t, server, name, runID, 20*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Failed
		})
		attempt, dag := test.WaitForAttemptSnapshotWithDAG(t, server, name, runID)
		token, err := signer.Source(identity.Run{DAG: dag, ID: runID, AttemptID: attempt.ID()}).
			Token(t.Context(), identity.TokenRequest{Provider: "oidc", Step: "call"})
		require.NoError(t, err)
		_, sub, _ := strings.Cut(token.Subject, ":namespace:")
		return sub
	}
	start := func(runID string, body api.ExecuteDAGRunFromSpecJSONRequestBody) string {
		body.DagRunId = &runID
		server.Client().Post("/api/v1/dag-runs", body).ExpectStatus(http.StatusOK).Send(t)
		return subject(runID)
	}

	server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: new("file")}).
		ExpectStatus(http.StatusOK).Send(t)
	assert.Equal(t, "default:dag:deploy-prod", subject("file"))

	const inline = "default:inline:deploy-prod"
	assert.Equal(t, inline, start("spec", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: override}))
	assert.Equal(t, inline, start("named", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: spec, Name: new(name)}))
	assert.Equal(t, inline, start("workdir", api.ExecuteDAGRunFromSpecJSONRequestBody{
		Spec: "working_dir: " + filepath.ToSlash(server.Config.Paths.DAGsDir) + "\n" + override}))
	assert.Equal(t, inline, start("draft", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: spec, Name: new(name), DraftOf: new(name)}))
	assert.Equal(t, inline, start("part", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: spec, Name: new(name), Steps: &[]string{"call"}}))

	server.Client().Post("/api/v1/dag-runs/"+name+"/file/edit-retry", api.EditRetryDAGRunJSONRequestBody{
		Spec: spec, DagName: new(name), DagRunId: new("edit"), SkipSteps: &[]string{},
	}).ExpectStatus(http.StatusOK).Send(t)
	assert.Equal(t, inline, subject("edit"))
}

// A run that is made from the record of another keeps the workspace of the file
// that the record is of, which the text in the record does not tell.
func TestIdentityOfRescheduledRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(withIdentity(t)))
	server.CreateDAGFile(t, server.Config.Paths.DAGsDir, "daily", []byte(`
labels: {workspace: ops}
steps:
  - {id: queue, action: dag.enqueue, with: {dag: child}}
---
name: child
steps:
  - {id: call, run: echo ok, identity: {oidc: inventory}}
`))
	server.Client().Post("/api/v1/dags/daily/start", api.ExecuteDAGJSONRequestBody{DagRunId: new("run-1")}).
		ExpectStatus(http.StatusOK).Send(t)
	var queued string
	waitForStoredDAGRunStatus(t, server, "daily", "run-1", 20*time.Second, func(status *ir.DAGRunStatus) bool {
		if status.Status != ir.Succeeded || len(status.Nodes[0].SubRuns) != 1 {
			return false
		}
		queued = status.Nodes[0].SubRuns[0].DAGRunID
		return true
	})

	reschedule := func(runID, newRunID string) *ir.DAG {
		server.Client().Post("/api/v1/dag-runs/child/"+runID+"/reschedule", api.RescheduleDAGRunJSONRequestBody{DagRunId: &newRunID}).
			ExpectStatus(http.StatusOK).Send(t)
		attempt, dag := test.WaitForAttemptSnapshotWithDAG(t, server, "child", newRunID)
		token, err := file.NewServerStores(server.Config).IdentitySigner(server.DAGRunRepository).
			Source(identity.Run{DAG: dag, ID: newRunID, AttemptID: attempt.ID()}).
			Token(t.Context(), identity.TokenRequest{Provider: "oidc", Step: "call"})
		require.NoError(t, err)
		assert.Contains(t, token.Subject, ":namespace:ops:dag:daily", newRunID)
		return dag
	}
	dag := reschedule(queued, "run-2")

	// A backfilled run names its file for its identities alone.
	dag.SourceFile, dag.IdentityFile = "", dag.SourceFile
	attempt, err := server.DAGRunRepository.CreateAttempt(t.Context(), dag, time.Now(), "run-3", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), ir.DAGRunStatus{Name: "child", DAGRunID: "run-3", AttemptID: attempt.ID(), Status: ir.Succeeded}))
	require.NoError(t, attempt.Close(t.Context()))
	reschedule("run-3", "run-4")
}

// A run that is made again from the current file of a DAG behind a link runs
// the file that the link leads to now. The file that it led to before, which
// others may edit since, never gets the subject of the DAG.
func TestIdentityOfMovedLink(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		withIdentity(t)(cfg)
		cfg.DAGDiscovery.Symlinks = true
	}))
	// A link leads to no file outside the DAG directory.
	targets := filepath.Join(server.Config.Paths.DAGsDir, "targets")
	write := func(owner string) string {
		path := filepath.Join(targets, owner, "job.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("name: linked\nsteps:\n  - {id: call, run: echo "+owner+", identity: {oidc: inventory}}\n"), 0o600))
		return path
	}
	entry := filepath.Join(server.Config.Paths.DAGsDir, "linked.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(entry), 0o750))
	if err := os.Symlink(write("alice"), entry); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	server.Client().Post("/api/v1/dags/linked/start", api.ExecuteDAGJSONRequestBody{DagRunId: new("started")}).
		ExpectStatus(http.StatusOK).Send(t)
	// The process of the run does not trust the license of the test.
	waitForStoredDAGRunStatus(t, server, "linked", "started", 20*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Failed
	})

	signer := file.NewServerStores(server.Config).IdentitySigner(server.DAGRunRepository)
	reschedule := func(runID string) (command, sub string) {
		t.Helper()
		server.Client().Post("/api/v1/dag-runs/linked/started/reschedule", api.RescheduleDAGRunJSONRequestBody{
			DagRunId: &runID, UseCurrentDagFile: new(true),
		}).ExpectStatus(http.StatusOK).Send(t)
		attempt, dag := test.WaitForAttemptSnapshotWithDAG(t, server, "linked", runID)
		token, err := signer.Source(identity.Run{DAG: dag, ID: runID, AttemptID: attempt.ID()}).
			Token(t.Context(), identity.TokenRequest{Provider: "oidc", Step: "call"})
		require.NoError(t, err)
		_, sub, _ = strings.Cut(token.Subject, ":namespace:default:")
		return dag.Steps[0].Commands[0].CmdWithArgs, sub
	}

	require.NoError(t, os.Remove(entry))
	require.NoError(t, os.Symlink(write("ops"), entry))
	command, sub := reschedule("moved")
	assert.Equal(t, "echo ops", command)
	assert.Equal(t, "dag:linked", sub)

	// The web UI offers the current file, also when only the link has one, as
	// after an update of a Kubernetes ConfigMap.
	alice := filepath.Join(targets, "alice", "job.yaml")
	require.NoError(t, os.Rename(alice, alice+".old"))
	assertRescheduleSpecSourceFlag(t, server, "linked", "started", true)
	require.NoError(t, os.Rename(alice+".old", alice))

	require.NoError(t, os.Remove(entry))
	assertRescheduleSpecSourceFlag(t, server, "linked", "started", true)
	command, sub = reschedule("removed")
	assert.Equal(t, "echo alice", command)
	assert.Equal(t, "dag:targets/alice/job", sub)
}

// A DAG file behind links has the subject of its entry in the DAG directory,
// however its run starts, and keeps it when the links lead elsewhere.
func TestIdentityOfLinkedFile(t *testing.T) {
	t.Parallel()
	// A mounted Kubernetes ConfigMap, in a DAG directory that is itself a link,
	// as git-sync makes it.
	const call = "steps:\n  - {id: call, run: echo ok, identity: {oidc: inventory}}\n"
	root := t.TempDir()
	dags := filepath.Join(root, "dags")
	link := func(target, path string) {
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		mount := filepath.Join(root, version)
		require.NoError(t, os.MkdirAll(filepath.Join(mount, "..data-"+version), 0o750))
		link("..data-"+version, filepath.Join(mount, "..data"))
		for name, spec := range map[string]string{
			"etl.yaml":    call,
			"parent.yaml": "steps:\n  - {id: child, action: dag.run, with: {dag: child}}\n",
			"child.yaml":  call,
		} {
			require.NoError(t, os.WriteFile(filepath.Join(mount, "..data", name), []byte(spec), 0o600))
			link(filepath.Join("..data", name), filepath.Join(mount, name))
		}
	}
	link("v1", dags)
	server := test.SetupServer(t, test.WithConfigMutator(withIdentity(t)), test.WithDAGsDir(dags))

	signer := file.NewServerStores(server.Config).IdentitySigner(server.DAGRunRepository)
	subject := func(attempt dagrun.Attempt, root ir.DAGRunRef, runID string) string {
		t.Helper()
		dag, err := attempt.ReadDAG(t.Context())
		require.NoError(t, err)
		token, err := signer.Source(identity.Run{DAG: dag, ID: runID, AttemptID: attempt.ID(), Root: root}).
			Token(t.Context(), identity.TokenRequest{Provider: "oidc", Step: "call"})
		require.NoError(t, err)
		_, sub, _ := strings.Cut(token.Subject, ":namespace:default:")
		return sub
	}
	check := func(runID string) {
		t.Helper()
		attempt, _ := test.WaitForAttemptSnapshotWithDAG(t, server, "etl", runID)
		assert.Equal(t, "dag:etl", subject(attempt, ir.NewDAGRunRef("etl", runID), runID), runID)
	}
	reschedule := func(runID string, currentFile bool) {
		t.Helper()
		server.Client().Post("/api/v1/dag-runs/etl/started/reschedule", api.RescheduleDAGRunJSONRequestBody{
			DagRunId: &runID, UseCurrentDagFile: &currentFile,
		}).ExpectStatus(http.StatusOK).Send(t)
		check(runID)
	}

	// The subject follows from what a run recorded. The runs with an identity
	// fail, since their process does not trust the license of the test.
	start := func(name string) *ir.DAGRunStatus {
		t.Helper()
		server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: new("started")}).
			ExpectStatus(http.StatusOK).Send(t)
		return waitForStoredDAGRunStatus(t, server, name, "started", 20*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Failed
		})
	}
	start("etl")
	parent, childID := ir.NewDAGRunRef("parent", "started"), start("parent").Nodes[0].SubRuns[0].DAGRunID
	child, err := server.DAGRunRepository.FindSubAttempt(t.Context(), parent, childID)
	require.NoError(t, err)
	server.Client().Post("/api/v1/dags/etl/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{DagRunId: new("queued")}).
		ExpectStatus(http.StatusOK).Send(t)

	for _, target := range []string{"v1", "v2"} {
		require.NoError(t, os.Remove(dags))
		link(target, dags)
		check("started")
		check("queued")
		assert.Equal(t, "dag:child", subject(child, parent, childID), target)
		reschedule("stored-"+target, false)
		reschedule("current-"+target, true)
	}

	// The text of an edited retry is of no file.
	server.Client().Post("/api/v1/dag-runs/etl/started/edit-retry", api.EditRetryDAGRunJSONRequestBody{
		Spec: call, DagName: new("etl"), DagRunId: new("edited"), SkipSteps: &[]string{},
	}).ExpectStatus(http.StatusOK).Send(t)
	edited, _ := test.WaitForAttemptSnapshotWithDAG(t, server, "etl", "edited")
	assert.Equal(t, "inline:etl", subject(edited, ir.NewDAGRunRef("etl", "edited"), "edited"))
}
