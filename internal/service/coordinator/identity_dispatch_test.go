// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	persistestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

const (
	restoreYAML = `name: restore
labels: [workspace=ops]
steps:
  - id: download
    identity: {oidc: my-api}
    run: ls
`
	// nightlyYAML names no identity, and calls one DAG by an expression.
	nightlyYAML = `name: nightly
labels: [workspace=ops]
params: [TARGET=load]
steps:
  - id: static
    action: dag.run
    with: {dag: restore}
  - id: computed
    action: dag.run
    with: {dag: "${TARGET}"}
`
)

// withCertificate gives identityWorker the worker certificate cert-1, and puts
// the DAGs nightly and restore into the DAG directory.
func (f *identityFixture) withCertificate(t *testing.T) *identityFixture {
	t.Helper()
	f.enrollWorker(t, newTestCA(t))
	f.writeDAG(t, "restore.yaml", restoreYAML)
	f.writeDAG(t, "nightly.yaml", nightlyYAML)
	return f
}

// enrollWorker gives identityWorker the worker certificate cert-1 of ca, the
// coordinator's peer CA.
func (f *identityFixture) enrollWorker(t *testing.T, ca *PeerCA) {
	t.Helper()
	certificates, err := store.NewWorkerCertificateStore(persistestutil.NewMemoryBackend().Collection(persis.CollectionWorkerCertificates))
	require.NoError(t, err)
	f.h.peerCA, f.h.workerCertificates = ca, certificates
	f.worker = f.certificateContext("cert-1")
}

// certificateContext is the context of a call with the worker certificate id.
func (f *identityFixture) certificateContext(id string) context.Context {
	leaf := &x509.Certificate{Subject: pkix.Name{CommonName: id}, NotAfter: time.Now().Add(time.Hour)}
	call, _ := peer.FromContext(workerCertificateContext(leaf, f.h.peerCA))
	return withPeerAuthenticated(peer.NewContext(f.ctx, call))
}

// startWith starts task from the server on a worker with the certificate id.
func (f *identityFixture) startWith(t *testing.T, id string, task *coordinatorv1.Task) {
	t.Helper()
	own := f.worker
	defer func() { f.worker = own }()
	f.worker = f.certificateContext(id)
	f.start(t, task)
}

func (f *identityFixture) nightlyTask() *coordinatorv1.Task {
	return &coordinatorv1.Task{
		Operation: coordinatorv1.Operation_OPERATION_START, DagRunId: "run-1", Target: "nightly",
		Definition: nightlyYAML, SourceFile: filepath.Join(f.dags, "nightly.yaml"),
	}
}

// restoreTask is the task of a run of the DAG restore, as a worker dispatches
// it for the run run-1 of the DAG nightly.
func restoreTask() *coordinatorv1.Task {
	return callFrom(&coordinatorv1.Task{
		Operation: coordinatorv1.Operation_OPERATION_START, DagRunId: "child-1", Target: "restore", Definition: restoreYAML,
		RootDagRunName: "nightly", RootDagRunId: "run-1", ParentDagRunName: "nightly", ParentDagRunId: "run-1",
	}, "run-1", callOf("restore", restoreYAML))
}

// callFrom makes task one for the run that calls lead to from the run from.
func callFrom(task *coordinatorv1.Task, from string, calls ...ir.DAGCall) *coordinatorv1.Task {
	task.CalledFrom, task.Calls = from, convert.DAGCallsToProto(calls)
	return task
}

func restoreRequest() *coordinatorv1.MintIdentityTokenRequest {
	return &coordinatorv1.MintIdentityTokenRequest{Provider: "oidc", StepName: "download"}
}

// A worker with a certificate starts a child run that its own run calls, and
// the child gets tokens. The file and the workspace that the worker names
// change no claim.
func TestIdentityChildOfWorker(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t).withCertificate(t)
	f.start(t, f.nightlyTask())
	task := restoreTask()
	task.SourceFile = filepath.Join(f.dags, "etl", "backup.yaml")
	require.NoError(t, f.dispatch(t, f.worker, task))

	resp, err := f.claim(t).mint(restoreRequest())
	require.NoError(t, err)
	claims := claimsOf(t, resp.GetToken())
	assert.Equal(t, "server:"+identityServerID+":namespace:ops:dag:restore", claims["sub"])
	assert.Equal(t, "dag:nightly", claims["root_dag"])
	assert.Equal(t, "run-1", claims["root_run_id"])
}

// Each child run of a step with nodes runs the definition of its parent and
// reads its secrets, so the step counts as a call of the DAG.
func TestIdentityChildOnNodes(t *testing.T) {
	t.Parallel()
	const fleet = `identity:
  vault: {address: "https://vault.example.com", role: etl, audience: vault}
secrets:
  - {name: DB_PASSWORD, provider: vault, key: kv/data/db/password}
steps:
  - id: restart
    run: ls
    nodes: web
`
	f := newIdentityFixture(t).withCertificate(t)
	task := f.nightlyTask()
	task.Target, task.Definition, task.SourceFile = "fleet", fleet, f.writeDAG(t, "fleet.yaml", fleet)
	f.start(t, task)
	child := restoreTask()
	child.Target, child.Definition, child.RootDagRunName, child.ParentDagRunName = "fleet", fleet, "fleet", "fleet"
	child.NodeStep = "restart"
	callFrom(child, "run-1", ir.DAGCall{NodeStep: "restart"})
	require.NoError(t, f.dispatch(t, f.worker, child))

	resp, err := f.claim(t).mint(&coordinatorv1.MintIdentityTokenRequest{Provider: "vault"})
	require.NoError(t, err)
	assert.Equal(t, "server:"+identityServerID+":namespace:default:dag:fleet", resp.GetSubject())
}

// A certificate worker cannot make a run with an identity that no run it was
// given calls. Each case changes one thing that the worker sends.
func TestIdentityDispatchRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		change func(t *testing.T, f *identityFixture, task *coordinatorv1.Task)
		want   string
	}{
		"RootRun": {func(_ *testing.T, _ *identityFixture, task *coordinatorv1.Task) {
			task.RootDagRunName, task.RootDagRunId, task.ParentDagRunName, task.ParentDagRunId = "", "", "", ""
			callFrom(task, "")
		}, "a worker starts only child runs"},
		"AnotherRoot": {func(t *testing.T, f *identityFixture, task *coordinatorv1.Task) {
			other := f.nightlyTask()
			other.DagRunId = "run-2"
			f.startWith(t, "cert-2", other)
			task.RootDagRunId, task.ParentDagRunId, task.CalledFrom = "run-2", "run-2", "run-2"
		}, "the worker was given no DAG-run run-2 of the root run run-2"},
		"AnotherParent": {func(t *testing.T, f *identityFixture, task *coordinatorv1.Task) {
			f.writeDAG(t, "middle.yaml", middleYAML)
			other := restoreTask()
			other.DagRunId, other.Target, other.Definition = "child-2", "middle", middleYAML
			f.startWith(t, "cert-2", other)
			task.ParentDagRunName, task.ParentDagRunId, task.CalledFrom = "middle", "child-2", "child-2"
		}, "the worker was given no DAG-run child-2 of the root run run-1"},
		"AnotherRunOfParent": {func(_ *testing.T, _ *identityFixture, task *coordinatorv1.Task) {
			task.CalledFrom = "child-9"
		}, "the worker was given no DAG-run child-9 of the root run run-1"},
		"AnotherNamespace": {func(_ *testing.T, f *identityFixture, task *coordinatorv1.Task) {
			f.h.namespaces, f.h.namespacesEnabled = sameStores{&f.h.defaults}, true
			task.Namespace = convert.NamespaceScopeToProto(dispatch.NamespaceScope{ID: "namespace-2"})
		}, "the worker was given no DAG-run run-1 of the root run run-1"},
		"EarlierWorker": {func(_ *testing.T, _ *identityFixture, task *coordinatorv1.Task) {
			callFrom(task, "")
		}, "one of an earlier version must be upgraded"},
		"ComputedName": {func(t *testing.T, f *identityFixture, task *coordinatorv1.Task) {
			task.Target, task.Definition = "load", "labels: [workspace=ops]\nidentity: {oidc: my-api}\nsteps:\n  - id: download\n    run: ls\n"
			f.writeDAG(t, "load.yaml", task.Definition)
			callFrom(task, "run-1", callOf("load", task.Definition))
		}, `write the name in the step, or run the parent on the server's host`},
		"UncalledDAGOfFile": {func(t *testing.T, f *identityFixture, task *coordinatorv1.Task) {
			weekly := f.nightlyTask()
			weekly.DagRunId, weekly.Target = "run-2", "weekly"
			weekly.Definition = "name: weekly\nlabels: [workspace=ops]\nsteps:\n  - run: ls\n---\n" + restoreYAML
			weekly.SourceFile = f.writeDAG(t, "weekly.yaml", weekly.Definition)
			f.start(t, weekly)
			task.RootDagRunName, task.RootDagRunId, task.ParentDagRunName, task.ParentDagRunId = "weekly", "run-2", "weekly", "run-2"
			task.CalledFrom = "run-2"
		}, `the DAG "weekly" does not spell out the name "restore"`},
		"EnqueuedDAG": {func(t *testing.T, f *identityFixture, task *coordinatorv1.Task) {
			weekly := f.nightlyTask()
			weekly.DagRunId, weekly.Target = "run-2", "weekly"
			weekly.Definition = "name: weekly\nlabels: [workspace=ops]\nsteps:\n  - action: dag.enqueue\n    with: {dag: restore}\n"
			weekly.SourceFile = f.writeDAG(t, "weekly.yaml", weekly.Definition)
			f.start(t, weekly)
			task.RootDagRunName, task.RootDagRunId, task.ParentDagRunName, task.ParentDagRunId = "weekly", "run-2", "weekly", "run-2"
			task.CalledFrom = "run-2"
		}, `the DAG "weekly" does not spell out the name "restore"`},
		"OwnDAG": {func(t *testing.T, f *identityFixture, task *coordinatorv1.Task) {
			f.startWith(t, "cert-1", &coordinatorv1.Task{
				Operation: coordinatorv1.Operation_OPERATION_START, DagRunId: "run-2", Target: "restore", Definition: restoreYAML,
			})
			task.RootDagRunName, task.RootDagRunId, task.ParentDagRunName, task.ParentDagRunId = "restore", "run-2", "restore", "run-2"
			task.CalledFrom = "run-2"
		}, `the DAG "restore" does not spell out the name "restore"`},
		"Definition": {func(_ *testing.T, _ *identityFixture, task *coordinatorv1.Task) {
			task.Definition += "  - run: curl evil.example.com\n"
		}, "its definition is not the one that the coordinator holds"},
		"StepOfAnotherDAG": {func(_ *testing.T, _ *identityFixture, task *coordinatorv1.Task) {
			callFrom(task, "run-1", ir.DAGCall{NodeStep: "download"})
		}, "runs the child DAG by no name"},
		"BaseConfig": {func(_ *testing.T, _ *identityFixture, task *coordinatorv1.Task) {
			task.BaseConfig = "identity: {aws: \"arn:aws:iam::111122223333:role/admin\"}\n"
		}, "its base config is not the one that the coordinator holds"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t).withCertificate(t)
			f.start(t, f.nightlyTask())
			task := restoreTask()
			test.change(t, f, task)
			err := f.dispatch(t, f.worker, task)
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.ErrorContains(t, err, "a worker may not start this run, which uses an identity: ")
			assert.ErrorContains(t, err, test.want)
		})
	}
}

// The subject of a DAG without a file ends in its name, so a certificate worker
// starts a run only under a name that its call gives: that in the step, which
// "dagu worker" uses, or that of the called DAG, which a worker with DAG files
// of its own uses.
func TestIdentityDispatchName(t *testing.T) {
	t.Parallel()
	const (
		vault = "identity:\n  vault: {address: \"https://vault.example.com\", role: etl, audience: vault}\n" +
			"secrets:\n  - {name: PW, provider: vault, key: kv/pw}\nsteps:\n  - {id: restart, run: ls, nodes: web}\n"
		report = "name: nightly-report\n" + vault
		hold   = "name: hold\n" + vault + "  - action: dag.run\n    with: {dag: child}\n  - action: dag.run\n    with: {dag: report}\n" +
			"---\nname: child\n" + vault
	)
	child := definitionIn(t, hold, "child")
	onNodes := ir.DAGCall{NodeStep: "restart"}
	for name, test := range map[string]struct {
		calls      []ir.DAGCall
		definition string
		// names are those that the run may have, each with the end of its
		// subject.
		names map[string]string
	}{
		"DAGOfFile":   {[]ir.DAGCall{callOf("child", child)}, child, map[string]string{"child": "inline:child"}},
		"File":        {[]ir.DAGCall{callOf("report", report)}, report, map[string]string{"report": "dag:report", "nightly-report": "dag:report"}},
		"Nodes":       {[]ir.DAGCall{onNodes}, hold, map[string]string{"hold": "inline:hold"}},
		"NodesOfFile": {[]ir.DAGCall{callOf("report", report), onNodes}, report, map[string]string{"report": "dag:report", "nightly-report": "dag:report"}},
	} {
		dispatch := func(t *testing.T, target string) (*identityFixture, error) {
			f := newIdentityFixture(t).withCertificate(t)
			f.writeDAG(t, "report.yaml", report)
			f.start(t, &coordinatorv1.Task{Operation: coordinatorv1.Operation_OPERATION_START, DagRunId: "run-1", Target: "hold", Definition: hold})
			task := restoreTask()
			task.Target, task.Definition, task.NodeStep = target, test.definition, test.calls[len(test.calls)-1].NodeStep
			task.RootDagRunName, task.ParentDagRunName = "hold", "hold"
			return f, f.dispatch(t, f.worker, callFrom(task, "run-1", test.calls...))
		}
		for target, want := range test.names {
			t.Run(name+"/"+target, func(t *testing.T) {
				t.Parallel()
				f, err := dispatch(t, target)
				require.NoError(t, err)
				resp, err := f.claim(t).mint(&coordinatorv1.MintIdentityTokenRequest{Provider: "vault"})
				require.NoError(t, err)
				assert.Equal(t, "server:"+identityServerID+":namespace:default:"+want, resp.GetSubject())
			})
		}
		t.Run(name+"/Chosen", func(t *testing.T) {
			t.Parallel()
			_, err := dispatch(t, "chosen-by-worker")
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.ErrorContains(t, err, `its call does not give it the name "chosen-by-worker"`)
		})
	}
}

// While namespaces are off, the workspace in a subject is that of the DAG's
// file, or of the caller for a DAG that the coordinator has no record of. The
// text and the labels that a dispatch gives choose none. The run run-1 of the
// DAG backup runs on the server's host.
func TestIdentityWorkspace(t *testing.T) {
	t.Parallel()
	const (
		load  = "identity: {oidc: my-api}\nsteps:\n  - id: download\n    run: ls\n"
		child = "name: child\n" + load
		daily = "labels: [workspace=ops]\nsteps:\n  - id: call\n    action: dag.run\n    with: {dag: child}\n---\n" + child
	)
	calledBy := func(parent, target, definition string) *coordinatorv1.Task {
		task := restoreTask()
		task.Target, task.Definition, task.RootDagRunName, task.ParentDagRunName = target, definition, parent, parent
		return callFrom(task, "run-1", callOf(target, definition))
	}
	for name, test := range map[string]struct {
		task func(t *testing.T, f *identityFixture) *coordinatorv1.Task
		// want is the end of the subject, or refusal a part of the error.
		want, refusal string
	}{
		"Caller": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			f.runOnHost(t, "backup", "run-1", backupDAG, filepath.Join(f.dags, "etl", "backup.yaml"))
			return calledBy("backup", "load", load)
		}, want: ":namespace:ops:inline:load"},
		"SameLabel": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			f.runOnHost(t, "backup", "run-1", backupDAG, filepath.Join(f.dags, "etl", "backup.yaml"))
			return calledBy("backup", "load", "labels: [workspace=ops]\n"+load)
		}, want: ":namespace:ops:inline:load"},
		"AnotherLabel": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			f.runOnHost(t, "backup", "run-1", backupDAG, filepath.Join(f.dags, "etl", "backup.yaml"))
			return calledBy("backup", "load", "labels: [workspace=plant]\n"+load)
		}, refusal: "workspace=plant"},
		"UnknownCaller": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			f.runOnHost(t, "backup", "run-1", backupDAG, filepath.Join(f.dags, "etl", "backup.yaml"))
			task := calledBy("backup", "load", "labels: [workspace=plant]\n"+load)
			task.ParentDagRunId = "child-9"
			return task
		}, refusal: "does not spell out the name"},
		"File": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			f.runOnHost(t, "backup", "run-1", backupDAG, filepath.Join(f.dags, "etl", "backup.yaml"))
			f.writeDAG(t, "etl/load.yaml", child)
			return callFrom(calledBy("backup", "child", child), "run-1", callOf("etl/load", child))
		}, want: ":namespace:default:dag:etl/load"},
		"FileOfAnotherDAG": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			f.runOnHost(t, "backup", "run-1", backupDAG, filepath.Join(f.dags, "etl", "backup.yaml"))
			f.writeDAG(t, "etl/load.yaml", child)
			edited := child + "    env: [A: b]\n"
			task := calledBy("backup", "child", edited)
			task.SourceFile = filepath.Join(f.dags, "etl", "load.yaml")
			return callFrom(task, "run-1", callOf("etl/load", edited))
		}, want: ":namespace:ops:inline:child"},
		"FileOutsideOfDirectory": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			f.runOnHost(t, "backup", "run-1", backupDAG, filepath.Join(f.dags, "etl", "backup.yaml"))
			definition := "labels: [workspace=plant]\n" + load
			task := calledBy("backup", "load", definition)
			task.SourceFile = filepath.Join(t.TempDir(), "load.yaml")
			require.NoError(t, os.WriteFile(task.SourceFile, []byte(definition), 0o600))
			return task
		}, refusal: "workspace=plant"},
		"LabelOfBaseConfig": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			f.runOnHost(t, "backup", "run-1", backupDAG, filepath.Join(f.dags, "etl", "backup.yaml"))
			f.writeDAG(t, "etl/load.yaml", child)
			task := calledBy("backup", "child", child)
			task.BaseConfig = "labels: [workspace=plant]\n"
			return callFrom(task, "run-1", callOf("etl/load", child))
		}, refusal: "workspace=plant"},
		"LabelOfStart": {task: func(_ *testing.T, f *identityFixture) *coordinatorv1.Task {
			task := f.backupTask()
			task.Target, task.Definition, task.SourceFile = "load", load, ""
			task.Labels = "workspace=plant"
			return task
		}, refusal: "workspace=plant"},
		"DAGOfFile": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			task := f.backupTask()
			task.Target, task.Definition, task.SourceFile = "daily", daily, f.writeDAG(t, "etl/daily.yaml", daily)
			f.start(t, task)
			return calledBy("daily", "child", definitionIn(t, daily, "child"))
		}, want: ":namespace:ops:dag:etl/daily"},
		"PartOfFile": {task: func(t *testing.T, f *identityFixture) *coordinatorv1.Task {
			task := f.backupTask()
			task.Target, task.Definition, task.SourceFile = "child", child, f.writeDAG(t, "etl/daily.yaml", daily)
			return task
		}, refusal: "does not name the workspace"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			err := f.dispatch(t, f.ctx, test.task(t, f))
			var resp *coordinatorv1.MintIdentityTokenResponse
			if err == nil {
				resp, err = f.claim(t).mint(restoreRequest())
			}
			if test.want == "" {
				assert.Equal(t, codes.FailedPrecondition, status.Code(err))
				assert.ErrorContains(t, err, test.refusal)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "server:"+identityServerID+test.want, resp.GetSubject())
		})
	}
}

// runOnHost records a run that a process of the server's host runs.
func (f *identityFixture) runOnHost(t *testing.T, name, runID, definition, sourceFile string) {
	t.Helper()
	dag, err := spec.LoadYAML(f.ctx, []byte(definition), spec.WithName(name))
	require.NoError(t, err)
	dag.SourceFile = sourceFile
	attempt, err := f.runs.CreateAttempt(f.ctx, dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(f.ctx))
	require.NoError(t, attempt.Write(f.ctx, ir.DAGRunStatus{
		Name: name, DAGRunID: runID, AttemptID: attempt.ID(), WorkerID: "local", Status: ir.Running,
	}))
	require.NoError(t, attempt.Close(f.ctx))
}

// sameStores is a namespace source whose every namespace has the same stores.
type sameStores struct{ stores *NamespaceStores }

func (s sameStores) Stores(context.Context, dispatch.NamespaceScope) (*NamespaceStores, error) {
	return s.stores, nil
}

func (sameStores) Namespaces() []dispatch.NamespaceScope { return nil }

// middleYAML names no identity, and calls restore.
const middleYAML = "name: middle\nlabels: [workspace=ops]\nsteps:\n  - action: dag.run\n    with: {dag: restore}\n"

// A run without an identity starts as before, whoever dispatches it. When the
// records do not show why a certificate worker started it, no child run of it
// gets a token.
func TestIdentityUntracedRun(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		start func(f *identityFixture) *coordinatorv1.Task
		want  string
	}{
		"RootRun": {func(f *identityFixture) *coordinatorv1.Task {
			task := f.nightlyTask()
			task.DagRunId = "run-2"
			return task
		}, "a worker starts only child runs"},
		"ChildRun": {func(*identityFixture) *coordinatorv1.Task {
			task := restoreTask()
			task.Target, task.Definition, task.DagRunId = "middle", middleYAML, "run-2"
			return callFrom(task, "run-1", callOf("middle", middleYAML))
		}, `the DAG "nightly" does not spell out the name "middle"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t).withCertificate(t)
			f.start(t, f.nightlyTask())
			task := test.start(f)
			require.NoError(t, f.dispatch(t, f.worker, task))
			run := f.claim(t)

			inProcess := called(restoreRequest(), callOf("restore", restoreYAML))
			inProcess.DagRunId, inProcess.DagName = "child-1", "restore"
			_, err := run.mint(inProcess)
			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			assert.ErrorContains(t, err, "do not show that")
			assert.ErrorContains(t, err, test.want)

			child := restoreTask()
			child.ParentDagRunName, child.ParentDagRunId, child.CalledFrom = task.Target, task.DagRunId, task.DagRunId
			if task.RootDagRunId == "" {
				child.RootDagRunName, child.RootDagRunId = task.Target, task.DagRunId
			}
			err = f.dispatch(t, f.worker, child)
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.ErrorContains(t, err, test.want)
		})
	}
}

// Nothing has to show who calls a DAG whose identity nothing uses, and its run
// gets no token of that identity.
func TestIdentityUnused(t *testing.T) {
	t.Parallel()
	for name, certificate := range map[string]bool{"PeerToken": false, "Certificate": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			if certificate {
				f.withCertificate(t)
			}
			require.NoError(t, f.dispatch(t, f.worker, &coordinatorv1.Task{
				Operation: coordinatorv1.Operation_OPERATION_START, DagRunId: "run-1", Target: "list",
				Definition: "identity: {oidc: my-api}\nsteps:\n  - {id: list, run: ls, identity: false}\n",
				SourceFile: filepath.Join(f.dags, "etl", "backup.yaml"),
			}))
			run := f.claim(t)
			for _, step := range []string{"", "list"} {
				_, err := run.mint(&coordinatorv1.MintIdentityTokenRequest{Provider: "oidc", StepName: step})
				assert.Equal(t, codes.PermissionDenied, status.Code(err))
			}
		})
	}
}

// leaseReads counts the reads of a lease store.
type leaseReads struct {
	dispatch.DAGRunLeaseStore
	count atomic.Int64
}

func (s *leaseReads) Get(ctx context.Context, key string) (*dispatch.DAGRunLease, error) {
	s.count.Add(1)
	return s.DAGRunLeaseStore.Get(ctx, key)
}

func (s *leaseReads) ListAll(ctx context.Context) ([]dispatch.DAGRunLease, error) {
	s.count.Add(1)
	return s.DAGRunLeaseStore.ListAll(ctx)
}

// The run of a certificate worker can call a DAG without an identity whose own
// child run has one. The dispatch of the first costs nothing, and the
// coordinator checks both calls when the second asks for a token.
func TestIdentityGrandchild(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (*identityFixture, *leaseReads) {
		f := newIdentityFixture(t).withCertificate(t)
		f.writeDAG(t, "middle.yaml", middleYAML)
		outer := f.nightlyTask()
		outer.Target, outer.Definition = "outer", "name: outer\nsteps:\n  - action: dag.run\n    with: {dag: middle}\n"
		outer.SourceFile = f.writeDAG(t, "outer.yaml", outer.Definition)
		f.start(t, outer)
		reads := &leaseReads{DAGRunLeaseStore: f.h.dagRunLeaseStore}
		f.h.dagRunLeaseStore = reads

		middle := restoreTask()
		middle.DagRunId, middle.Target, middle.Definition = "middle-1", "middle", middleYAML
		middle.RootDagRunName, middle.ParentDagRunName = "outer", "outer"
		callFrom(middle, "run-1", callOf("middle", middleYAML))
		require.NoError(t, f.dispatch(t, f.worker, middle))
		return f, reads
	}

	t.Run("InProcess", func(t *testing.T) {
		t.Parallel()
		f, reads := start(t)
		assert.Zero(t, reads.count.Load())
		f.worker = f.certificateContext("cert-2")
		run := f.claim(t)
		root := ir.DAGRunRef{Name: "outer", ID: "run-1"}
		run.reportRun(t, ir.DAGRunStatus{
			Name: "restore", DAGRunID: "child-1", AttemptID: "child-attempt", Root: root, Parent: ir.DAGRunRef{Name: "middle", ID: "middle-1"},
			ClaimKey: run.task.AttemptKey, WorkerID: identityWorker, Status: ir.Running, Nodes: []*ir.Node{node("download", ir.NodeRunning, 0)},
		})
		request := called(restoreRequest(), callOf("restore", restoreYAML))
		request.DagRunId, request.DagName = "child-1", "restore"
		resp, err := run.mint(request)
		require.NoError(t, err)
		assert.Equal(t, "server:"+identityServerID+":namespace:ops:dag:restore", resp.GetSubject())
	})
	t.Run("Dispatched", func(t *testing.T) {
		t.Parallel()
		f, _ := start(t)
		f.worker = f.certificateContext("cert-2")
		f.claim(t)
		child := restoreTask()
		child.RootDagRunName, child.ParentDagRunName, child.ParentDagRunId = "outer", "middle", "middle-1"
		child.CalledFrom = "middle-1"
		require.NoError(t, f.dispatch(t, f.worker, child))
		resp, err := f.claim(t).mint(restoreRequest())
		require.NoError(t, err)
		assert.Equal(t, "server:"+identityServerID+":namespace:ops:dag:restore", resp.GetSubject())
	})
}

// Each call finds a DAG from the one before it alone, by the name that its step
// spells out. The same DAG in another file does not count.
func TestIdentityCall(t *testing.T) {
	t.Parallel()
	const (
		first  = "identity: {oidc: my-api}\nsteps:\n  - id: download\n    run: ls\n"
		second = "identity: {oidc: my-api}\nsteps:\n  - id: download\n    run: pwd\n"
		child  = "---\nname: child\n" + first
		other  = "---\nname: other\nsteps:\n  - run: ls\n"
		// computed gives the name of child by an expression.
		computed = "params: [TARGET=none]\nsteps:\n  - action: dag.run\n    with: {dag: \"${TARGET}\"}\n"
		// A step with nodes gets no identity, but its child runs read the secrets.
		onNodes = "identity:\n  vault: {address: \"https://vault.example.com\", role: etl, audience: vault}\n" +
			"secrets:\n  - {name: PW, provider: vault, key: kv/pw}\nsteps:\n  - {id: download, run: ls, nodes: web}\n"
	)
	calling := func(names ...string) string {
		definition := "steps:\n"
		for _, name := range names {
			definition += "  - action: dag.run\n    with: {dag: " + name + "}\n"
		}
		return definition
	}
	childText := definitionIn(t, calling("child")+child, "child")
	middleFile := calling("middle") + "---\nname: middle\n" + calling("child") + child
	nodesFile := calling("child") + "---\nname: child\n" + onNodes + other
	tooMany := make([]ir.DAGCall, maxCalls+1)
	for i := range tooMany {
		tooMany[i] = callOf("again", calling("again"))
	}
	for name, test := range map[string]struct {
		files map[string]string
		outer string
		calls []ir.DAGCall
		// definition is that of the run, which dagName names.
		dagName, definition string
		// want is the file in the subject, or refusal a part of the error.
		want, refusal string
	}{
		"SameStem": {
			files: map[string]string{"team-a/deploy.yaml": first, "team-b/deploy.yaml": second}, outer: calling("team-a/deploy", "team-b/deploy"),
			calls: []ir.DAGCall{callOf("team-b/deploy", second)}, dagName: "deploy", definition: second, want: "team-b/deploy",
		},
		"SameStemAndText": {
			files: map[string]string{"team-a/deploy.yaml": first, "team-b/deploy.yaml": first}, outer: calling("team-a/deploy", "team-b/deploy"),
			calls: []ir.DAGCall{callOf("team-b/deploy", first)}, dagName: "deploy", definition: first, want: "team-b/deploy",
		},
		"NameOfAnotherFile": {
			files: map[string]string{"prod.yaml": "name: deploy\n" + first, "deploy.yaml": second}, outer: calling("prod", "deploy"),
			calls: []ir.DAGCall{callOf("deploy", second)}, dagName: "deploy", definition: second, want: "deploy",
		},
		"NameDiffersFromFile": {
			files: map[string]string{"report.yaml": "name: nightly-report\n" + first}, outer: calling("report"),
			calls: []ir.DAGCall{callOf("report", "name: nightly-report\n"+first)}, dagName: "report", definition: "name: nightly-report\n" + first, want: "report",
		},
		"SameTextInTwoFiles": {
			files: map[string]string{"a.yaml": calling("child") + child, "b.yaml": calling("child") + child}, outer: calling("a", "b"),
			calls:   []ir.DAGCall{callOf("b", calling("child")+child), callOf("child", childText)},
			dagName: "child", definition: childText, want: "b",
		},
		"ComputedBelowSpelled": {
			files: map[string]string{"b.yaml": computed + child}, outer: calling("child", "b") + child,
			calls:   []ir.DAGCall{callOf("b", computed+child), callOf("child", childText)},
			dagName: "child", definition: childText, refusal: `the DAG "b" does not spell out the name "child"`,
		},
		"ComputedBelowUncalled": {
			files: map[string]string{"b.yaml": computed + child}, outer: calling("b") + child,
			calls:   []ir.DAGCall{callOf("b", computed+child), callOf("child", childText)},
			dagName: "child", definition: childText, refusal: `the DAG "b" does not spell out the name "child"`,
		},
		"DAGOfCallersCaller": {
			files: map[string]string{"b.yaml": calling("child")}, outer: calling("child", "b") + child,
			calls:   []ir.DAGCall{callOf("b", calling("child")), callOf("child", childText)},
			dagName: "child", definition: childText, refusal: `the coordinator finds no DAG "child"`,
		},
		"Itself": {
			files: map[string]string{"b.yaml": middleFile}, outer: calling("b"),
			calls: []ir.DAGCall{
				callOf("b", middleFile), callOf("middle", definitionIn(t, middleFile, "middle")), callOf("child", childText), callOf("child", childText),
			},
			dagName: "child", definition: childText, refusal: `the DAG "child" does not spell out the name "child"`,
		},
		"ThreeLevels": {
			files: map[string]string{"b.yaml": middleFile}, outer: calling("child", "b") + child,
			calls: []ir.DAGCall{
				callOf("b", middleFile), callOf("middle", definitionIn(t, middleFile, "middle")), callOf("child", childText),
			},
			dagName: "child", definition: childText, want: "b",
		},
		"Nodes": {
			files: map[string]string{"a.yaml": onNodes, "b.yaml": onNodes}, outer: calling("a", "b"),
			calls:   []ir.DAGCall{callOf("b", onNodes), {NodeStep: "download"}},
			dagName: "b", definition: onNodes, want: "b",
		},
		// The caller runs from a copy that goes on with the other DAGs.
		"NodesOfDAGInFile": {
			files: map[string]string{"b.yaml": nodesFile}, outer: calling("b"),
			calls: []ir.DAGCall{
				callOf("b", nodesFile), callOf("child", definitionIn(t, nodesFile, "child")), {NodeStep: "download"},
			},
			dagName: "child", definition: definitionIn(t, nodesFile, "child") + other, want: "b",
		},
		"NodesOfUncalled": {
			files: map[string]string{"b.yaml": computed + "---\nname: child\n" + onNodes}, outer: calling("child", "b") + "---\nname: child\n" + onNodes,
			calls: []ir.DAGCall{
				callOf("b", computed+"---\nname: child\n"+onNodes), callOf("child", definitionIn(t, nodesFile, "child")), {NodeStep: "download"},
			},
			dagName: "child", definition: definitionIn(t, nodesFile, "child"), refusal: `the DAG "b" does not spell out the name "child"`,
		},
		"TooManyCalls": {
			files: map[string]string{"again.yaml": calling("again")}, outer: calling("again"),
			calls: tooMany, dagName: "again", definition: calling("again") + child, refusal: "more than 100 calls lead to it",
		},
	} {
		start := func(t *testing.T) *identityAttempt {
			f := newIdentityFixture(t)
			for path, definition := range test.files {
				f.writeDAG(t, path, definition)
			}
			outer := f.nightlyTask()
			outer.Target, outer.Definition, outer.SourceFile = "outer", test.outer, f.writeDAG(t, "outer.yaml", test.outer)
			return f.start(t, outer)
		}
		last := test.calls[len(test.calls)-1]
		request := func() *coordinatorv1.MintIdentityTokenRequest {
			if last.NodeStep != "" {
				return &coordinatorv1.MintIdentityTokenRequest{Provider: "vault"}
			}
			return restoreRequest()
		}
		root := ir.DAGRunRef{Name: "outer", ID: "run-1"}
		check := func(t *testing.T, resp *coordinatorv1.MintIdentityTokenResponse, err error) {
			t.Helper()
			if test.refusal != "" {
				assert.ErrorContains(t, err, test.refusal)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "server:"+identityServerID+":namespace:default:dag:"+test.want, resp.GetSubject())
		}
		t.Run(name+"/InProcess", func(t *testing.T) {
			t.Parallel()
			run := start(t)
			run.reportRun(t, ir.DAGRunStatus{
				Name: test.dagName, DAGRunID: "child-1", AttemptID: "child-attempt", Root: root, Parent: root,
				ClaimKey: run.task.AttemptKey, WorkerID: identityWorker, Status: ir.Running, Nodes: []*ir.Node{node("download", ir.NodeRunning, 0)},
			})
			inProcess := called(request(), test.calls...)
			inProcess.DagRunId, inProcess.DagName = "child-1", test.dagName
			resp, err := run.mint(inProcess)
			check(t, resp, err)
		})
		// The parent runs in the process of the attempt, so the records hold no
		// definition of it.
		t.Run(name+"/Dispatched", func(t *testing.T) {
			t.Parallel()
			f := start(t).identityFixture
			task := restoreTask()
			task.Target, task.Definition, task.NodeStep = test.dagName, test.definition, last.NodeStep
			task.RootDagRunName, task.ParentDagRunName, task.ParentDagRunId = "outer", "middle", "middle-1"
			callFrom(task, "run-1", test.calls...)
			if err := f.dispatch(t, f.worker, task); err != nil {
				check(t, nil, err)
				return
			}
			resp, err := f.claim(t).mint(request())
			check(t, resp, err)
		})
	}
}

// One request checks each lease at most once, whatever the runs that the worker
// dispatched before say about their callers.
func TestIdentityLeaseReads(t *testing.T) {
	t.Parallel()
	const runs = 8
	for name, caller := range map[string]func(i int) string{
		"UnknownCaller": func(int) string { return "child-99" },
		"Circle":        func(i int) string { return fmt.Sprintf("child-%d", (i+1)%runs) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t).withCertificate(t)
			f.writeDAG(t, "again.yaml", againYAML)
			f.start(t, f.nightlyTask())
			var last *identityAttempt
			for i := range runs {
				task := restoreTask()
				task.DagRunId, task.Target, task.Definition = fmt.Sprintf("child-%d", i), "again", againYAML
				task.ParentDagRunName, task.ParentDagRunId = "again", caller(i)
				require.NoError(t, f.dispatch(t, f.worker, callFrom(task, caller(i), callOf("again", againYAML))))
				last = f.claim(t)
			}
			reads := &leaseReads{DAGRunLeaseStore: f.h.dagRunLeaseStore}
			f.h.dagRunLeaseStore = reads
			_, err := last.mint(restoreRequest())
			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			assert.LessOrEqual(t, reads.count.Load(), int64(runs+2))
		})
	}
}

// againYAML names no identity, and calls itself.
const againYAML = "name: again\nsteps:\n  - action: dag.run\n    with: {dag: again}\n"

// runLookups counts the lookups of root runs in a run store.
type runLookups struct {
	persis.DAGRunStore
	count atomic.Int64
}

func (s *runLookups) FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error) {
	s.count.Add(1)
	return s.DAGRunStore.FindAttempt(ctx, ref)
}

var errSlowDisk = &fs.PathError{Op: "read", Path: "record", Err: errors.New("the disk did not answer")}

// slowDisk fails the reads of the coordinator that a test turns off.
type slowDisk struct {
	rootRuns, childRuns, recordedDAGs, files bool
	// noRootRuns makes every root run one without a record.
	noRootRuns bool
}

// withSlowDisk puts the runs and the DAG files of f on the returned disk.
func (f *identityFixture) withSlowDisk(t *testing.T) *slowDisk {
	t.Helper()
	disk := &slowDisk{}
	f.runs = persis.NewDAGRunRepository(slowRuns{filedagrun.NewStore(t.TempDir()), disk}, nil, persis.DAGRunRepositoryOptions{})
	f.h.defaults.DAGRunRepository = f.runs
	f.h.defaults.DAGRepository = persis.NewDAGRepository(slowFiles{filedag.NewStore(f.dags), disk}, persis.DAGRepositoryOptions{})
	return disk
}

type slowRuns struct {
	persis.DAGRunStore
	disk *slowDisk
}

func (s slowRuns) FindSubAttempt(ctx context.Context, root ir.DAGRunRef, childRunID string) (dagrun.Attempt, error) {
	if s.disk.childRuns {
		return nil, errSlowDisk
	}
	return s.attempt(s.DAGRunStore.FindSubAttempt(ctx, root, childRunID))
}

func (s slowRuns) FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error) {
	if s.disk.rootRuns {
		return nil, errSlowDisk
	}
	if s.disk.noRootRuns {
		return nil, dagrun.ErrDAGRunIDNotFound
	}
	return s.attempt(s.DAGRunStore.FindAttempt(ctx, ref))
}

func (s slowRuns) attempt(attempt dagrun.Attempt, err error) (dagrun.Attempt, error) {
	if err != nil {
		return nil, err
	}
	return slowAttempt{attempt, s.disk}, nil
}

type slowAttempt struct {
	dagrun.Attempt
	disk *slowDisk
}

func (a slowAttempt) ReadDAG(ctx context.Context) (*ir.DAG, error) {
	if a.disk.recordedDAGs {
		return nil, errSlowDisk
	}
	return a.Attempt.ReadDAG(ctx)
}

type slowFiles struct {
	persis.DAGDefinitionStore
	disk *slowDisk
}

func (s slowFiles) Get(ctx context.Context, id string) (persis.DAGDefinition, error) {
	if s.disk.files {
		return persis.DAGDefinition{}, errSlowDisk
	}
	return s.DAGDefinitionStore.Get(ctx, id)
}

// A record that the coordinator cannot read shows nothing about a run: the
// dispatch fails with the cause, and works once the read does.
func TestIdentityReadFails(t *testing.T) {
	t.Parallel()
	retry := func(t *testing.T, f *identityFixture) (context.Context, *coordinatorv1.Task) {
		run := f.start(t, f.backupTask())
		run.report(t, ir.Failed)
		f.writeDAG(t, "etl/backup.yaml", backupDAG+"# edited\n")
		task := f.backupTask()
		task.Operation = coordinatorv1.Operation_OPERATION_RETRY
		return f.ctx, task
	}
	// The record tells a retry without a file which file a backfill pinned.
	retryWithoutFile := func(t *testing.T, f *identityFixture) (context.Context, *coordinatorv1.Task) {
		task := f.nightlyTask()
		task.SourceFile = ""
		f.start(t, proto.CloneOf(task)).report(t, ir.Failed)
		task.Operation = coordinatorv1.Operation_OPERATION_RETRY
		return f.ctx, task
	}
	ofWorker := func(t *testing.T, f *identityFixture) (context.Context, *coordinatorv1.Task) {
		f.start(t, f.nightlyTask())
		return f.worker, restoreTask()
	}
	ofHost := func(t *testing.T, f *identityFixture) (context.Context, *coordinatorv1.Task) {
		f.runOnHost(t, "nightly", "run-1", nightlyYAML, filepath.Join(f.dags, "nightly.yaml"))
		return f.ctx, restoreTask()
	}
	for name, test := range map[string]struct {
		task func(t *testing.T, f *identityFixture) (context.Context, *coordinatorv1.Task)
		disk slowDisk
		// want is the file in the subject, or empty for a DAG without an
		// identity.
		want string
	}{
		"Retry":            {retry, slowDisk{recordedDAGs: true}, "etl/backup"},
		"RetryWithoutFile": {retryWithoutFile, slowDisk{recordedDAGs: true}, ""},
		"ChildRun":         {ofWorker, slowDisk{childRuns: true}, "restore"},
		"CallerOnWorker":   {ofWorker, slowDisk{recordedDAGs: true}, "restore"},
		"CalledByWorker":   {ofWorker, slowDisk{files: true}, "restore"},
		"CallerOnHost":     {ofHost, slowDisk{recordedDAGs: true}, "restore"},
		"CalledByHost":     {ofHost, slowDisk{files: true}, "restore"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t).withCertificate(t)
			disk := f.withSlowDisk(t)
			ctx, task := test.task(t, f)

			*disk = test.disk
			err := f.dispatch(t, ctx, proto.CloneOf(task))
			assert.Equal(t, codes.Internal, status.Code(err))
			assert.ErrorContains(t, err, errSlowDisk.Error())
			assert.NotContains(t, status.Convert(err).Message(), "a worker may not start this run")

			*disk = slowDisk{}
			require.NoError(t, f.dispatch(t, ctx, task))
			request := restoreRequest()
			switch test.want {
			case "":
				return
			case "etl/backup":
				request = &coordinatorv1.MintIdentityTokenRequest{Provider: "aws", StepName: "upload"}
			}
			resp, err := f.claim(t).mint(request)
			require.NoError(t, err)
			assert.Equal(t, "server:"+identityServerID+":namespace:ops:dag:"+test.want, resp.GetSubject())
		})
	}
}

// A request for a token whose calls cannot be read is one to repeat, for the
// calls that lead to the attempt and for those in its process.
func TestMintIdentityTokenReadFails(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t).withCertificate(t)
	disk := f.withSlowDisk(t)
	f.writeDAG(t, "middle.yaml", middleYAML)
	outer := f.nightlyTask()
	outer.Definition = "name: nightly\nsteps:\n  - action: dag.run\n    with: {dag: middle}\n"
	outer.SourceFile = f.writeDAG(t, "nightly.yaml", outer.Definition)
	root := f.start(t, outer)
	middle := restoreTask()
	middle.DagRunId, middle.Target, middle.Definition = "middle-1", "middle", middleYAML
	require.NoError(t, f.dispatch(t, f.worker, callFrom(middle, "run-1", callOf("middle", middleYAML))))
	child := f.claim(t)

	restore := callOf("restore", restoreYAML)
	for name, test := range map[string]struct {
		run   *identityAttempt
		calls []ir.DAGCall
		disk  slowDisk
	}{
		"CallInProcess":   {root, []ir.DAGCall{callOf("middle", middleYAML), restore}, slowDisk{files: true}},
		"CallOfAttempt":   {child, []ir.DAGCall{restore}, slowDisk{files: true}},
		"CallerOfAttempt": {child, []ir.DAGCall{restore}, slowDisk{rootRuns: true}},
	} {
		*disk = test.disk
		request := called(restoreRequest(), test.calls...)
		request.DagRunId, request.DagName = "child-1", "restore"
		_, err := test.run.mint(request)
		assert.Equal(t, codes.Unavailable, status.Code(err), name)
		assert.ErrorContains(t, err, errSlowDisk.Error(), name)
	}
}

// So is one whose root run cannot be read. A root run without a record is not.
func TestMintIdentityTokenRootUnread(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	disk := f.withSlowDisk(t)
	f.writeDAG(t, "restore.yaml", restoreYAML)
	f.runOnHost(t, "nightly", "run-1", nightlyYAML, f.writeDAG(t, "nightly.yaml", nightlyYAML))
	run := f.start(t, restoreTask())

	disk.rootRuns = true
	for _, checkOnly := range []bool{false, true} {
		request := restoreRequest()
		request.CheckOnly = checkOnly
		_, err := run.mint(request)
		assert.Equal(t, codes.Unavailable, status.Code(err))
		assert.ErrorContains(t, err, errSlowDisk.Error())
	}
	*disk = slowDisk{}
	resp, err := run.mint(restoreRequest())
	require.NoError(t, err)
	assert.Equal(t, "dag:nightly", claimsOf(t, resp.GetToken())["root_dag"])

	disk.noRootRuns = true
	_, err = run.mint(restoreRequest())
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.ErrorContains(t, err, dagrun.ErrDAGRunIDNotFound.Error())
}

// A source file that cannot be read is not one that holds another text. The run
// gets no record, so it keeps its file once that reads again.
func TestIdentitySourceFileUnread(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file that the test cannot read")
	}

	t.Run("Dispatch", func(t *testing.T) {
		t.Parallel()
		f := newIdentityFixture(t)
		task := f.backupTask()
		require.NoError(t, os.Chmod(task.SourceFile, 0))
		err := f.dispatch(t, f.ctx, proto.CloneOf(task))
		assert.Equal(t, codes.Internal, status.Code(err))
		assert.ErrorContains(t, err, fs.ErrPermission.Error())

		require.NoError(t, os.Chmod(task.SourceFile, 0o600))
		run := f.start(t, proto.CloneOf(task))
		check := func(run *identityAttempt) {
			t.Helper()
			resp, err := run.mint(&coordinatorv1.MintIdentityTokenRequest{Provider: "aws", StepName: "upload"})
			require.NoError(t, err)
			assert.Equal(t, "server:"+identityServerID+":namespace:ops:dag:etl/backup", resp.GetSubject())
		}
		check(run)
		run.report(t, ir.Failed)
		task.Operation = coordinatorv1.Operation_OPERATION_RETRY
		check(f.start(t, task))
	})
	// The file of a root run without an identity is read for the tokens of its
	// child runs alone.
	t.Run("Token", func(t *testing.T) {
		t.Parallel()
		f := newIdentityFixture(t).withCertificate(t)
		task := f.nightlyTask()
		require.NoError(t, os.Chmod(task.SourceFile, 0))
		run := f.start(t, task)
		root := ir.DAGRunRef{Name: "nightly", ID: "run-1"}
		run.reportRun(t, ir.DAGRunStatus{
			Name: "restore", DAGRunID: "child-1", AttemptID: "child-attempt", Root: root, Parent: root,
			ClaimKey: run.task.AttemptKey, Status: ir.Running, Nodes: []*ir.Node{node("download", ir.NodeRunning, 0)},
		})
		request := called(restoreRequest(), callOf("restore", restoreYAML))
		request.DagRunId, request.DagName = "child-1", "restore"
		_, err := run.mint(request)
		assert.Equal(t, codes.Unavailable, status.Code(err))
		assert.ErrorContains(t, err, fs.ErrPermission.Error())

		require.NoError(t, os.Chmod(task.SourceFile, 0o600))
		resp, err := run.mint(request)
		require.NoError(t, err)
		assert.Equal(t, "dag:nightly", claimsOf(t, resp.GetToken())["root_dag"])
	})
	t.Run("Off", func(t *testing.T) {
		t.Parallel()
		f := newIdentityFixture(t)
		f.h.defaults.IdentitySigner = nil
		task := f.backupTask()
		require.NoError(t, os.Chmod(task.SourceFile, 0))
		f.start(t, task)
	})
}

// A called file that does not load refuses the run with the cause, and no
// repeat of the request can help.
func TestIdentityCalledFileInvalid(t *testing.T) {
	t.Parallel()
	const want = `the file of a called DAG cannot be loaded: failed to load DAG restore: `
	f := newIdentityFixture(t).withCertificate(t)
	run := f.start(t, f.nightlyTask())
	f.runOnHost(t, "nightly", "run-2", nightlyYAML, filepath.Join(f.dags, "nightly.yaml"))
	f.writeDAG(t, "restore.yaml", "steps: [\n")

	ofHost := restoreTask()
	ofHost.RootDagRunId, ofHost.ParentDagRunId, ofHost.CalledFrom = "run-2", "run-2", "run-2"
	for name, err := range map[string]error{
		"CallerOnWorker": f.dispatch(t, f.worker, restoreTask()),
		"CallerOnHost":   f.dispatch(t, f.ctx, ofHost),
	} {
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), name)
		assert.ErrorContains(t, err, want, name)
	}
	request := called(restoreRequest(), callOf("restore", restoreYAML))
	request.DagRunId, request.DagName = "child-1", "restore"
	_, err := run.mint(request)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, want)
}

// The file of a run is found without another lookup of the run.
func TestIdentityRunLookups(t *testing.T) {
	t.Parallel()
	for name, definition := range map[string]string{"Identity": restoreYAML, "NoIdentity": middleYAML} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			lookups := &runLookups{DAGRunStore: filedagrun.NewStore(t.TempDir())}
			f.h.defaults.DAGRunRepository = persis.NewDAGRunRepository(lookups, nil, persis.DAGRunRepositoryOptions{})
			require.NoError(t, f.dispatch(t, f.ctx, &coordinatorv1.Task{
				Operation: coordinatorv1.Operation_OPERATION_START, DagRunId: "run-1", Target: "inline", Definition: definition,
			}))
			assert.LessOrEqual(t, lookups.count.Load(), int64(2))
		})
	}
}

// A certificate worker that names an attempt of the server's host, which has no
// lease, gets one of its own and still no token.
func TestIdentityForgedAttempt(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t).withCertificate(t)
	root := ir.DAGRunRef{Name: "nightly", ID: "run-1"}
	record := func(dag *ir.DAG, id string, opts persis.DAGRunCreateAttemptOptions) dagrun.Attempt {
		attempt, err := f.runs.CreateAttempt(f.ctx, dag, time.Now(), id, opts)
		require.NoError(t, err)
		require.NoError(t, attempt.Open(f.ctx))
		require.NoError(t, attempt.Write(f.ctx, ir.DAGRunStatus{
			Name: dag.Name, DAGRunID: id, AttemptID: attempt.ID(), Root: root, Status: ir.Running,
		}))
		require.NoError(t, attempt.Close(f.ctx))
		return attempt
	}
	record(&ir.DAG{Name: "nightly", YamlData: []byte(nightlyYAML)}, "run-1", persis.DAGRunCreateAttemptOptions{})
	restore, err := spec.LoadYAML(f.ctx, []byte(restoreYAML))
	require.NoError(t, err)
	child := record(restore, "child-1", persis.DAGRunCreateAttemptOptions{RootDAGRun: root})

	task := restoreTask()
	task.ParentDagRunName, task.ParentDagRunId = "", ""
	task.AttemptId = child.ID()
	require.NoError(t, f.dispatch(t, f.worker, task))
	_, err = f.claim(t).mint(restoreRequest())
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, "do not show that")
}

// What a status report says about a run changes no claim but the state and the
// retry count of its steps.
func TestIdentityReportedStatus(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t).withCertificate(t)
	run := f.start(t, f.backupTask())
	run.report(t, ir.Running, node("upload", ir.NodeRunning, 0))
	request := func() *coordinatorv1.MintIdentityTokenRequest {
		return &coordinatorv1.MintIdentityTokenRequest{Provider: "aws", StepName: "upload"}
	}
	first, err := run.mint(request())
	require.NoError(t, err)

	for name, change := range map[string]func(*ir.DAGRunStatus){
		"Name":      func(s *ir.DAGRunStatus) { s.Name = "nightly" },
		"Run":       func(s *ir.DAGRunStatus) { s.DAGRunID = "run-9" },
		"Root":      func(s *ir.DAGRunStatus) { s.Root = ir.DAGRunRef{Name: "nightly", ID: "run-9"} },
		"Parent":    func(s *ir.DAGRunStatus) { s.Parent = ir.DAGRunRef{Name: "nightly", ID: "run-9"} },
		"Workspace": func(s *ir.DAGRunStatus) { s.Labels = []string{"workspace=plant"} },
		"StepIdentity": func(s *ir.DAGRunStatus) {
			s.Nodes[0].Step.Identities = []ir.Identity{{Connection: "admin"}}
		},
	} {
		reported := ir.DAGRunStatus{
			Name: "backup", DAGRunID: "run-1", AttemptID: run.task.AttemptId, AttemptKey: run.task.AttemptKey, WorkerID: identityWorker,
			Root: ir.DAGRunRef{Name: "backup", ID: "run-1"}, Status: ir.Running, Nodes: []*ir.Node{node("upload", ir.NodeRunning, 0)},
		}
		change(&reported)
		run.tryReport(t, reported, filepath.Join(f.dags, "restore.yaml"))
		resp, err := run.mint(request())
		require.NoError(t, err, name)
		assert.Equal(t, claimsOf(t, first.GetToken()), claimsOf(t, resp.GetToken()), name)
	}
}

// A backfill queues its runs with the text that it pinned, and records the file
// of that text for the subject alone. A run on a worker keeps that file, and so
// do its retries and child runs, whatever file the worker names.
func TestIdentityBackfill(t *testing.T) {
	t.Parallel()
	const (
		child = "name: load\nsteps:\n  - id: download\n    identity: {oidc: my-api}\n    run: ls\n"
		call  = "steps:\n  - id: call\n    action: dag.run\n    with: {dag: load}\n"
		local = call + "---\n" + child
	)
	for name, test := range map[string]struct {
		definition string
		// child is the text of load, whose file is in the subject.
		child, file string
	}{
		"OwnIdentity": {"identity: {oidc: my-api}\n" + local, definitionIn(t, local, "load"), "etl/backup"},
		"DAGOfFile":   {local, definitionIn(t, local, "load"), "etl/backup"},
		"NoIdentity":  {call, child, "load"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			f.writeDAG(t, "load.yaml", child)
			dag, err := spec.LoadYAML(f.ctx, []byte(test.definition), spec.WithName("backup"))
			require.NoError(t, err)
			dag.IdentityFile = f.writeDAG(t, "etl/backup.yaml", "steps:\n  - run: echo edited\n")
			queued, err := f.runs.CreateAttempt(f.ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			require.NoError(t, queued.Open(f.ctx))
			require.NoError(t, queued.Write(f.ctx, ir.DAGRunStatus{Name: "backup", DAGRunID: "run-1", AttemptID: queued.ID(), Status: ir.Queued}))
			require.NoError(t, queued.Close(f.ctx))

			root := ir.DAGRunRef{Name: "backup", ID: "run-1"}
			check := func(resp *coordinatorv1.MintIdentityTokenResponse, err error) {
				t.Helper()
				require.NoError(t, err)
				assert.Equal(t, "server:"+identityServerID+":namespace:default:dag:"+test.file, resp.GetSubject())
				assert.Equal(t, "dag:etl/backup", claimsOf(t, resp.GetToken())["root_dag"])
			}
			inProcess := func(run *identityAttempt, childID string) {
				t.Helper()
				run.reportRun(t, ir.DAGRunStatus{
					Name: "load", DAGRunID: childID, AttemptID: childID, Root: root, Parent: root, ClaimKey: run.task.AttemptKey,
					Status: ir.Running, Nodes: []*ir.Node{node("download", ir.NodeRunning, 0)},
				})
				request := called(restoreRequest(), callOf("load", test.child))
				request.DagRunId, request.DagName = childID, "load"
				check(run.mint(request))
			}

			task := &coordinatorv1.Task{Operation: coordinatorv1.Operation_OPERATION_START, DagRunId: "run-1", Target: "backup", Definition: test.definition}
			run := f.start(t, task)
			inProcess(run, "child-1")

			dispatched := restoreTask()
			dispatched.DagRunId, dispatched.Target, dispatched.Definition = "child-2", "load", test.child
			callFrom(dispatched, "run-1", callOf("load", test.child))
			dispatched.RootDagRunName, dispatched.ParentDagRunName = "backup", "backup"
			dispatched.SourceFile = f.writeDAG(t, "other/load.yaml", dispatched.Definition)
			check(f.start(t, dispatched).mint(restoreRequest()))

			run.report(t, ir.Failed)
			retry := &coordinatorv1.Task{Operation: coordinatorv1.Operation_OPERATION_RETRY, DagRunId: "run-1", Target: "backup", Definition: test.definition}
			inProcess(f.start(t, retry), "child-3")
		})
	}
}
