// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// caller names the DAG and the root run in the token of a run.
type caller struct{ Sub, RootDAG, RootRunID string }

// callerOf returns the caller in a token of the root run for the step call, or
// of the run that children lead to: each names the DAG of a child run of the
// one before. The run's stores and record are those that its process signs
// with.
func (h namespacesHome) callerOf(t *testing.T, namespaceName string, root ir.DAGRunRef, children ...string) caller {
	t.Helper()
	ctx, err := NewContext(h.command(t, "start", namespaceName), nil)
	require.NoError(t, err)
	runs := ctx.namespaceStores.DAGRunRepository
	attempt, err := runs.FindAttempt(ctx, root)
	require.NoError(t, err)
	run := identity.Run{ID: root.ID}
	for _, child := range children {
		run = identity.Run{ID: subRunID(t, attempt, child), Root: root}
		attempt, err = runs.FindSubAttempt(ctx, root, run.ID)
		require.NoError(t, err)
	}
	run.AttemptID = attempt.ID()
	run.DAG, err = attempt.ReadDAG(ctx)
	require.NoError(t, err)
	token, err := ctx.runtimeStores().identitySource("local", run).Token(ctx, identity.TokenRequest{Provider: "oidc", Step: "call"})
	require.NoError(t, err)

	_, sub, ok := strings.Cut(token.Subject, ":namespace:")
	require.True(t, ok, token.Subject)
	claims := jwt.MapClaims{}
	_, _, err = jwt.NewParser().ParseUnverified(token.Value, claims)
	require.NoError(t, err)
	require.Equal(t, run.ID, claims["run_id"])
	require.Equal(t, run.AttemptID, claims["attempt_id"])
	return caller{Sub: sub, RootDAG: claims["root_dag"].(string), RootRunID: claims["root_run_id"].(string)}
}

// subRunID returns the ID of the run of the DAG called name that a step of the
// run of attempt started.
func subRunID(t *testing.T, attempt dagrun.Attempt, name string) string {
	t.Helper()
	status, err := attempt.ReadStatus(t.Context())
	require.NoError(t, err)
	for _, node := range status.Nodes {
		for _, sub := range node.SubRuns {
			if sub.DAGName == name {
				return sub.DAGRunID
			}
		}
	}
	require.Failf(t, "no child run", "%s of %s", name, status.Name)
	return ""
}

const identityStep = "steps:\n  - {id: call, run: echo ok, identity: {oidc: inventory}}\n"

// Each run's token names the file that its DAG came from: for a DAG found by
// its name or its path, one defined in another's file, and one that another
// DAG runs.
func TestIdentityOfRun(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	h.write(t, "etl/daily.yaml", `
steps:
  - {id: call, run: echo ok, identity: {oidc: inventory}}
  - {id: local, action: dag.run, with: {dag: deploy-prod}}
  - {id: file, action: dag.run, with: {dag: child}}
---
name: deploy-prod
`+identityStep)
	h.write(t, "child.yaml", identityStep)
	h.write(t, "deploy-prod.yaml", identityStep)
	start := func(runID, target string) {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--run-id="+runID, target)
		require.NoError(t, err, stderr)
	}

	start("by-path", filepath.Join(h.dags, "etl", "daily.yaml"))
	start("by-name", "child")
	root := ir.NewDAGRunRef("daily", "by-path")
	daily := caller{"default:dag:etl/daily", "dag:etl/daily", "by-path"}
	assert.Equal(t, daily, h.callerOf(t, "", root))
	assert.Equal(t, daily, h.callerOf(t, "", root, "deploy-prod"), "a DAG in the file of another")
	assert.Equal(t, caller{"default:dag:child", "dag:etl/daily", "by-path"}, h.callerOf(t, "", root, "child"))
	assert.Equal(t, caller{"default:dag:child", "dag:child", "by-name"}, h.callerOf(t, "", ir.NewDAGRunRef("child", "by-name")))
}

// The runs that a DAG file starts have the workspace of the file, unless they
// are of another DAG file: those of the DAGs that it defines, at any depth and
// in a queue, and those of an action, whose own label chooses nothing.
func TestIdentityOfFileWorkspace(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	h.write(t, "../notify/dagu-action.yaml", "apiVersion: v1alpha1\nname: notify\ndag: workflow.yaml\n")
	h.write(t, "../notify/workflow.yaml", "name: notify\n"+identityStep)
	h.write(t, "child.yaml", identityStep)
	h.write(t, "daily.yaml", `
labels: {workspace: ops}
working_dir: `+strconv.Quote(h.home)+`
steps:
  - {id: local, action: dag.run, with: {dag: local}}
  - {id: queue, action: dag.enqueue, with: {dag: nested}}
  - {id: file, action: dag.run, with: {dag: child}}
  - {id: act, action: "source:notify@local"}
---
name: local
`+identityStep+`  - {id: nested, action: dag.run, with: {dag: nested}}
---
name: nested
`+identityStep)
	_, stderr, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--run-id=run-1", "daily")
	require.NoError(t, err, stderr)

	root := ir.NewDAGRunRef("daily", "run-1")
	daily := caller{"ops:dag:daily", "dag:daily", "run-1"}
	assert.Equal(t, daily, h.callerOf(t, "", root, "local"))
	assert.Equal(t, daily, h.callerOf(t, "", root, "local", "nested"))
	assert.Equal(t, caller{"default:dag:child", "dag:daily", "run-1"}, h.callerOf(t, "", root, "child"))
	assert.Equal(t, caller{"ops:inline:notify", "dag:daily", "run-1"}, h.callerOf(t, "", root, "notify"))

	ctx, err := NewContext(h.command(t, "start", ""), nil)
	require.NoError(t, err)
	attempt, err := ctx.namespaceStores.DAGRunRepository.FindAttempt(ctx, root)
	require.NoError(t, err)
	id := subRunID(t, attempt, "nested")
	queued := caller{"ops:dag:daily", "dag:daily", id}
	assert.Equal(t, queued, h.callerOf(t, "", ir.NewDAGRunRef("nested", id)))
	_, stderr, err = h.runDagu(t, []*cobra.Command{Retry()}, "retry", "--run-id="+id, "nested")
	require.NoError(t, err, stderr)
	assert.Equal(t, queued, h.callerOf(t, "", ir.NewDAGRunRef("nested", id)))
}

// A retry keeps the file that the run recorded, after the file moved and
// another took its place.
func TestIdentityOfRetry(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false)
	path := h.write(t, "daily.yaml", identityStep)
	_, _, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--run-id=run-1", "daily")
	require.NoError(t, err)
	require.NoError(t, os.Rename(path, filepath.Join(h.dags, "deploy-prod.yaml")))
	h.write(t, "other.yaml", "name: daily\n"+identityStep)

	_, stderr, err := h.runDagu(t, []*cobra.Command{Retry()}, "retry", "--run-id=run-1", "daily")
	require.NoError(t, err, stderr)
	assert.Equal(t, caller{"default:dag:daily", "dag:daily", "run-1"}, h.callerOf(t, "", ir.NewDAGRunRef("daily", "run-1")))
}

// With namespaces on, the namespace of the run is in the subject, and the path
// is that in the namespace's DAG directory.
func TestIdentityOfNamespace(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, true)
	h.write(t, "namespaces/weather/forecast.yaml", identityStep)
	_, stderr, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--namespace=weather", "--run-id=run-1", "forecast")
	require.NoError(t, err, stderr)
	assert.Equal(t, caller{"weather:dag:forecast", "dag:forecast", "run-1"}, h.callerOf(t, "weather", ir.NewDAGRunRef("forecast", "run-1")))
}

// A run that can get no token of an identity fails before its first step, and
// says what to change.
func TestIdentityAdmission(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		settings, yaml string
		args           []string
		want           string
	}{
		"NotConnected":   {"", identityStep, nil, identity.ErrNotConnected.Error()},
		"ConnectionsOff": {"experimental_connections: false\n", "identity: warehouse\nsteps:\n  - run: echo ok\n", nil, "connections are not enabled"},
		"Missing":        {"experimental_connections: true\n", "identity: warehouse\nsteps:\n  - run: echo ok\n", nil, `connection "warehouse": connection not found`},
		"Workspace":      {"", identityStep, []string{"--labels=workspace=payments"}, "workspace"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newIdentityHome(t, false)
			if name == "NotConnected" {
				require.NoError(t, os.RemoveAll(filepath.Join(h.home, "data", "license")))
			}
			h.configure(t, tt.settings)
			h.write(t, "daily.yaml", tt.yaml)
			_, _, err := h.runDagu(t, []*cobra.Command{Start()}, append([]string{"start", "--run-id=run-1", "daily"}, tt.args...)...)
			require.ErrorContains(t, err, tt.want)

			ctx, err := NewContext(h.command(t, "start", ""), nil)
			require.NoError(t, err)
			attempt, err := ctx.namespaceStores.DAGRunRepository.FindAttempt(context.Background(), ir.NewDAGRunRef("daily", "run-1"))
			require.NoError(t, err)
			status, err := attempt.ReadStatus(context.Background())
			require.NoError(t, err)
			assert.Equal(t, ir.Failed, status.Status)
			assert.Contains(t, status.Error, tt.want)
			assert.Equal(t, ir.NodeNotStarted, status.Nodes[0].Status)
		})
	}
}

// identityCloud is Dagu Cloud where commands publish their server's keys. It
// counts the requests that it answers while it is not down.
type identityCloud struct {
	sent atomic.Int32
	down atomic.Bool
}

func (c *identityCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c.down.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var body struct {
		ServerID string        `json:"server_id"`
		JWKS     identity.JWKS `json:"jwks"`
	}
	if r.URL.Path != "/api/v1/servers/identity/keys" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.JWKS.Keys) != 1 {
		http.NotFound(w, r)
		return
	}
	c.sent.Add(1)
	_ = json.NewEncoder(w).Encode(cloudconn.IdentityIssuer{
		Issuer: "https://" + r.Host + "/oidc/servers/" + body.ServerID, JWKS: body.JWKS,
	})
}

// newCloudHome returns a home whose commands reach the returned Dagu Cloud. It
// replaces the default transport, so its test must not run in parallel.
func newCloudHome(t *testing.T) (namespacesHome, *identityCloud) {
	t.Helper()
	cloud := &identityCloud{}
	server := httptest.NewTLSServer(cloud)
	t.Cleanup(server.Close)
	transport := http.DefaultTransport
	// It leads example.com to the server.
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	return newConnectedHome(t, false, "https://example.com"), cloud
}

// A run sends the server's first key to Dagu Cloud, and no run sends it again.
func TestIdentityKeysReachDaguCloud(t *testing.T) {
	h, cloud := newCloudHome(t)
	h.write(t, "daily.yaml", identityStep)
	for range 2 {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "daily")
		require.NoError(t, err, stderr)
	}
	assert.Equal(t, int32(1), cloud.sent.Load())

	// The server finds what the command was answered.
	ctx, err := NewContext(h.command(t, "start", ""), nil)
	require.NoError(t, err)
	uploader, err := ctx.serverStores.IdentityUploader(ctx, nil)
	require.NoError(t, err)
	assert.False(t, uploader.Status(ctx).AcknowledgedAt.IsZero())
}

// The log of a failed step says that Dagu Cloud lacked the key of its token, as
// long as that is so. Whoever sees the run reads the log, so it does not say why.
func TestIdentityLogNamesMissingKey(t *testing.T) {
	h, cloud := newCloudHome(t)
	h.write(t, "daily.yaml", "steps:\n  - {id: call, run: exit 1, identity: {aws: 'arn:aws:iam::111122223333:role/etl'}}\n")
	for _, down := range []bool{true, false} {
		cloud.down.Store(down)
		runID := "run-" + strconv.FormatBool(down)
		_, _, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--run-id="+runID, "daily")
		require.Error(t, err)

		ctx, err := NewContext(h.command(t, "start", ""), nil)
		require.NoError(t, err)
		attempt, err := ctx.namespaceStores.DAGRunRepository.FindAttempt(ctx, ir.NewDAGRunRef("daily", runID))
		require.NoError(t, err)
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		log, err := os.ReadFile(status.Nodes[0].Stderr)
		require.NoError(t, err)
		assert.Contains(t, string(log), "got a token with iss=https://example.com/oidc/servers/")
		assert.Equal(t, down, strings.Contains(string(log), "Dagu Cloud did not have the key that signed this token"), string(log))
		assert.NotContains(t, string(log), "503")
	}
}
