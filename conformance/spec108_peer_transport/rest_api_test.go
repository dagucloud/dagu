// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec108_peer_transport_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// TestWorkersAPI checks the workers routes of the server on one start-all,
// whose coordinator uses a peer CA from dagu peer init.
func TestWorkersAPI(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	peer := newPeerFixture(t, dagu)
	services := startStartAll(t, dagu, append(peer.env, "DAGU_AUTH_MODE=none")...)
	defer services.process.Stop()

	// The invites run first: the removals create an invite of their own.
	t.Run("Invites", func(t *testing.T) { checkInvites(t, services) })
	t.Run("Removals", func(t *testing.T) { checkRemovals(t, dagu, peer, services) })
}

// checkInvites checks that the server creates, lists, and deletes invites,
// reports join readiness, and refuses removals it cannot pair. Only the
// create response contains the invite (Spec 108 §REST API, §Secrets in
// Output).
func checkInvites(t *testing.T, services startAll) {
	code, body := services.call(t, http.MethodPost, "/api/v1/workers/invites", `{"address": "192.168.1.20:50055"}`)
	require.Equal(t, http.StatusCreated, code, body)
	var created struct {
		ID        string `json:"id"`
		Invite    string `json:"invite"`
		ExpiresAt string `json:"expiresAt"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	assert.True(t, strings.HasPrefix(created.Invite, "dagu1."), created.Invite)
	assert.NotEmpty(t, created.ExpiresAt, "a single-use invite expires by default")

	code, body = services.call(t, http.MethodGet, "/api/v1/workers/invites", "")
	require.Equal(t, http.StatusOK, code, body)
	assert.Contains(t, body, `"id":"`+created.ID+`"`)
	assert.Contains(t, body, `"kind":"single_use"`)
	assert.NotContains(t, body, created.Invite)

	code, body = services.call(t, http.MethodGet, "/api/v1/workers/join-readiness", "")
	require.Equal(t, http.StatusOK, code, body)
	var readiness struct {
		Coordinators []struct {
			Report *struct {
				LoopbackOnly bool `json:"loopbackOnly"`
				BuiltinTLS   bool `json:"builtinTLS"`
				Ready        bool `json:"ready"`
			} `json:"report"`
		} `json:"coordinators"`
		LastInviteAddress string `json:"lastInviteAddress"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &readiness))
	require.Len(t, readiness.Coordinators, 1)
	report := readiness.Coordinators[0].Report
	require.NotNil(t, report, body)
	assert.True(t, report.BuiltinTLS)
	assert.True(t, report.LoopbackOnly, "the coordinator listens on 127.0.0.1")
	assert.False(t, report.Ready)
	assert.Equal(t, "192.168.1.20:50055", readiness.LastInviteAddress)
	assert.NotContains(t, body, created.Invite)

	code, body = services.call(t, http.MethodPost, "/api/v1/workers/invites", `{"expiresIn": "soon"}`)
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.Contains(t, body, "expiresIn")

	code, body = services.call(t, http.MethodDelete, "/api/v1/workers/invites/"+created.ID, "")
	assert.Equal(t, http.StatusNoContent, code, body)
	code, body = services.call(t, http.MethodDelete, "/api/v1/workers/invites/"+created.ID, "")
	assert.Equal(t, http.StatusNotFound, code, body)
	assert.NotContains(t, services.process.Output(), created.Invite)

	code, body = services.call(t, http.MethodPost, "/api/v1/workers/removals", `{"workerId": "unknown", "certificateId": "unknown", "runs": "stop"}`)
	assert.Equal(t, http.StatusNotFound, code, body)
	code, body = services.call(t, http.MethodPost, "/api/v1/workers/removals", `{"workerId": "unknown", "certificateId": "unknown", "runs": "later"}`)
	assert.Equal(t, http.StatusBadRequest, code, body)
	// The worker ID rides in the body, so the coordinator gets any ID, also
	// one a path could not carry, and knows no worker with it.
	for _, id := range []string{"invites", "join-readiness", "a/b", "a%2Fb", "literal%", "a/", ".", ".."} {
		request, err := json.Marshal(map[string]string{"workerId": id, "certificateId": "unknown"})
		require.NoError(t, err)
		code, body = services.call(t, http.MethodPost, "/api/v1/workers/removals", string(request))
		assert.Equal(t, http.StatusNotFound, code, "%s: %s", id, body)
	}
}

// call sends method to path on the server of s with the JSON body, and
// returns the status and the response body.
func (s startAll) call(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = bytes.NewBufferString(body)
	}
	req, err := http.NewRequestWithContext(callContext(t), method, "http://"+s.server+path, reader)
	require.NoError(t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(data)
}

// enrollWorker enrolls a new key as the worker id at the coordinator addr
// with invite, and returns a client on its certificate and the
// certificate's ID.
func (f peerFixture) enrollWorker(t *testing.T, addr, invite, id string) (coordinatorv1.CoordinatorServiceClient, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	require.NoError(t, err)
	admin := coordinatorv1.NewCoordinatorServiceClient(dialCoordinator(t, addr, f.builtinTLS()))
	enrolled, err := admin.Enroll(callContext(t), &coordinatorv1.EnrollRequest{
		Invite: invite, Csr: csr, WorkerId: id, Host: "host-" + id, KeepsCertificate: true,
	}, grpc.WaitForReady(true))
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(enrolled.Certificate)
	require.NoError(t, err)
	worker := coordinatorv1.NewCoordinatorServiceClient(dialCoordinator(t, addr, credentials.NewTLS(&tls.Config{
		RootCAs:      f.roots,
		ServerName:   coordinatorCertName,
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{enrolled.Certificate}, PrivateKey: key}},
	})))
	return worker, cert.Subject.CommonName
}

// checkRemovals checks that the server lists workers that joined with an
// invite with their certificate and invite, and removes them through its
// coordinator: a connected worker becomes removing, with finish or stop, and
// one that is not connected is removed at once. A removal that names
// another certificate is refused. A removing worker that holds no run is
// revoked once its removal is 30 seconds old and then leaves the list; one
// removed with stop that still holds its run is revoked when the 2-minute
// wait ends (Spec 108 §REST API, §Removal, §Workers List).
func checkRemovals(t *testing.T, dagu *harness.Runner, peer peerFixture, services startAll) {
	code, body := services.call(t, http.MethodPost, "/api/v1/workers/invites", `{"reusable": true}`)
	require.Equal(t, http.StatusCreated, code, body)
	var created struct {
		ID     string `json:"id"`
		Invite string `json:"invite"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))

	certs := map[string]string{}
	workers := map[string]coordinatorv1.CoordinatorServiceClient{}
	for _, id := range []string{"finish", "stop", "idle", "offline"} {
		workers[id], certs[id] = peer.enrollWorker(t, services.coordinator, created.Invite, id)
	}
	// The finish and stop workers each hold a run of their own.
	held := map[string]*coordinatorv1.RunningTask{}
	for _, id := range []string{"finish", "stop"} {
		held[id] = services.holdRun(t, dagu, workers[id], id)
	}
	// heartbeat reports the worker's held run, and renews the run's lease,
	// as a worker does.
	heartbeat := func(id string) (*coordinatorv1.HeartbeatResponse, error) {
		var running []*coordinatorv1.RunningTask
		if held[id] != nil {
			running = append(running, held[id])
		}
		resp, err := workers[id].Heartbeat(callContext(t), &coordinatorv1.HeartbeatRequest{
			WorkerId: id, Host: "host-" + id,
			Stats: &coordinatorv1.WorkerStats{TotalPollers: 1, BusyPollers: int32(len(running)), RunningTasks: running},
		})
		if err != nil || len(running) == 0 {
			return resp, err
		}
		_, err = workers[id].RunHeartbeat(callContext(t), &coordinatorv1.RunHeartbeatRequest{WorkerId: id, RunningTasks: running})
		return resp, err
	}
	cancelledRuns := func(id string) []*coordinatorv1.CancelledRun {
		resp, err := heartbeat(id)
		require.NoError(t, err, id)
		return resp.CancelledRuns
	}
	for _, id := range []string{"finish", "stop", "idle"} {
		assert.Empty(t, cancelledRuns(id), id)
	}
	for _, id := range []string{"finish", "stop", "idle"} {
		listed := services.waitForWorker(t, id)
		assert.Equal(t, "certificate", listed.Connection, id)
		assert.Equal(t, certs[id], listed.CertificateID, id)
		assert.Equal(t, created.ID, listed.InviteID, id)
		assert.False(t, listed.Removing, id)
	}

	remove := func(id, certID, runs string) (int, string) {
		request, err := json.Marshal(map[string]string{"workerId": id, "certificateId": certID, "runs": runs})
		require.NoError(t, err)
		return services.call(t, http.MethodPost, "/api/v1/workers/removals", string(request))
	}
	code, body = remove("finish", certs["stop"], "finish")
	assert.Equal(t, http.StatusConflict, code, body)
	// The times around each call bracket when its removal began, so a slow
	// reply does not move the deadlines checked below.
	calledAt, repliedAt := map[string]time.Time{}, map[string]time.Time{}
	for _, tt := range []struct{ id, runs, state string }{
		{"finish", "finish", "removing"},
		{"stop", "stop", "removing"},
		{"idle", "finish", "removing"},
		{"offline", "finish", "removed"},
	} {
		calledAt[tt.id] = time.Now()
		code, body = remove(tt.id, certs[tt.id], tt.runs)
		repliedAt[tt.id] = time.Now()
		require.Equal(t, http.StatusOK, code, body)
		assert.JSONEq(t, `{"state": "`+tt.state+`"}`, body, tt.id)
	}
	for _, id := range []string{"finish", "stop", "idle"} {
		assert.True(t, services.waitForWorker(t, id).Removing, id)
	}
	// A stop that pairs the finish worker's certificate with another worker
	// changes nothing.
	code, body = remove("stop", certs["finish"], "stop")
	assert.Equal(t, http.StatusConflict, code, body)
	// Only stop asks the worker to cancel the run it holds, which still
	// reports.
	assert.Empty(t, cancelledRuns("finish"))
	cancelled := cancelledRuns("stop")
	require.Len(t, cancelled, 1)
	assert.Equal(t, held["stop"].AttemptKey, cancelled[0].AttemptKey)
	_, err := workers["offline"].GetWorkers(callContext(t), &coordinatorv1.GetWorkersRequest{})
	assert.Equal(t, codes.Unauthenticated, status.Code(err), "%v", err)

	code, body = remove("offline", certs["offline"], "finish")
	assert.Equal(t, http.StatusOK, code, body)
	assert.JSONEq(t, `{"state": "removed"}`, body, "a retried removal answers removed")

	// A heartbeat each second keeps the idle and stop workers connected
	// while their removals wait. The idle worker holds no run: it is revoked
	// at a heartbeat once its removal is 30 seconds old, and the list shows
	// it until then.
	listed := func(id string) bool {
		var list struct {
			Workers []listedWorker `json:"workers"`
			Errors  []string       `json:"errors"`
		}
		require.NoError(t, services.get(callContext(t), "/api/v1/workers", &list))
		require.Empty(t, list.Errors)
		return slices.ContainsFunc(list.Workers, func(w listedWorker) bool { return w.ID == id })
	}
	idleDeadline := repliedAt["idle"].Add(removingMinimum + harness.WaitTimeout(t))
	for listed("idle") {
		_, _ = heartbeat("idle")
		_, err := heartbeat("stop")
		require.NoError(t, err, "the stop worker stays until its deadline")
		require.True(t, time.Now().Before(idleDeadline), "the workers list still lists the removed worker")
		time.Sleep(time.Second)
	}
	assert.GreaterOrEqual(t, time.Since(calledAt["idle"]), removingMinimum, "not revoked before 30 seconds in removing")
	_, err = heartbeat("idle")
	assert.Equal(t, codes.Unauthenticated, status.Code(err), "%v", err)
	assert.Equal(t, "this worker was removed from the coordinator", status.Convert(err).Message())
	if runtime.GOOS == "windows" {
		// The deadline is a timer of the coordinator, the same on every
		// system, so the 2-minute wait runs on the others only.
		return
	}

	// The deadline wakes the coordinator at once; a heartbeat each second
	// sees the revocation within a second of it.
	const margin = 3 * time.Second
	stopDeadline := repliedAt["stop"].Add(2*time.Minute + margin)
	for {
		_, err := heartbeat("stop")
		refusedAt := time.Now()
		if status.Code(err) == codes.Unauthenticated {
			assert.Equal(t, "this worker was removed from the coordinator", status.Convert(err).Message())
			assert.False(t, refusedAt.Before(calledAt["stop"].Add(2*time.Minute)), "held until the 2-minute wait ends")
			assert.True(t, refusedAt.Before(stopDeadline), "removed by the deadline")
			return
		}
		require.NoError(t, err)
		require.True(t, refusedAt.Before(stopDeadline), "not removed by the deadline")
		time.Sleep(time.Second)
	}
}

// holdRun enqueues a run of a DAG that only the worker id takes, has the
// worker poll and accept it as worker, and returns the running task its
// heartbeats report.
func (s startAll) holdRun(t *testing.T, dagu *harness.Runner, worker coordinatorv1.CoordinatorServiceClient, id string) *coordinatorv1.RunningTask {
	t.Helper()
	dag := "held_" + id + ".yaml"
	dagu.WriteFile(dag, "worker_selector:\n  holder: "+id+"\nsteps:\n  - id: wait\n    run: sleep 60\n")
	ctx := callContext(t)
	labels := map[string]string{"holder": id}
	// The queue dispatches only to a worker whose heartbeat matches.
	_, err := worker.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
		WorkerId: id, Host: "host-" + id, Labels: labels, Stats: &coordinatorv1.WorkerStats{TotalPollers: 1},
	})
	require.NoError(t, err)
	dagu.RunWithEnv([]string{"DAGU_HOME=" + s.home}, "enqueue", "--run-id=held-"+id, dag).ExpectExitCode(0)

	var task *coordinatorv1.Task
	for task == nil {
		resp, err := worker.Poll(ctx, &coordinatorv1.PollRequest{WorkerId: id, PollerId: id + "-poller", Labels: labels})
		require.NoError(t, err)
		task = resp.Task
	}
	ack, err := worker.AckTaskClaim(ctx, &coordinatorv1.AckTaskClaimRequest{WorkerId: id, ClaimToken: task.ClaimToken, AttemptKey: task.AttemptKey})
	require.NoError(t, err)
	require.True(t, ack.Accepted, id)
	return &coordinatorv1.RunningTask{DagName: "held_" + id, DagRunId: task.DagRunId, AttemptKey: task.AttemptKey}
}

// removingMinimum is how long a certificate stays removing at least.
const removingMinimum = 30 * time.Second
