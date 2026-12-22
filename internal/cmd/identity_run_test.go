// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const identityIssuer = "https://keys.example.com/dagu"

// newIdentityHome returns a home where workload identity is on, with settings
// added to its configuration.
func newIdentityHome(t *testing.T, namespaces bool, settings string) namespacesHome {
	t.Helper()
	h := newNamespacesHome(t, namespaces)
	config, err := os.ReadFile(h.config)
	require.NoError(t, err)
	settings = "experimental_workload_identity: true\n" + settings
	require.NoError(t, os.WriteFile(h.config, append(config, settings...), 0o600))
	return h
}

// caller names the DAG and the root run in the token of a run.
type caller struct{ Sub, RootDAG, RootRunID string }

// callerOf returns the caller in a token of the root run, or of its child of
// the DAG called child when that is set, for the step call. The run's stores
// and record are those that its process signs with.
func (h namespacesHome) callerOf(t *testing.T, namespaceName string, root ir.DAGRunRef, child string) caller {
	t.Helper()
	ctx, err := NewContext(h.command(t, "start", namespaceName), nil)
	require.NoError(t, err)
	runs := ctx.namespaceStores.DAGRunRepository
	attempt, err := runs.FindAttempt(ctx, root)
	require.NoError(t, err)
	run := identity.Run{ID: root.ID}
	if child != "" {
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		for _, node := range status.Nodes {
			for _, sub := range node.SubRuns {
				if sub.DAGName == child {
					run = identity.Run{ID: sub.DAGRunID, Root: root}
				}
			}
		}
		require.NotEqual(t, root.ID, run.ID, "%s has no child run of %s", root, child)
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

const identityStep = "steps:\n  - {id: call, run: echo ok, identity: {oidc: inventory}}\n"

// Each run's token names the file that its DAG came from: for a DAG found by
// its name or its path, one defined in another's file, and one that another
// DAG runs.
func TestIdentityOfRun(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false, "identity: {issuer: '"+identityIssuer+"'}\n")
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
	assert.Equal(t, daily, h.callerOf(t, "", root, ""))
	assert.Equal(t, daily, h.callerOf(t, "", root, "deploy-prod"), "a DAG in the file of another")
	assert.Equal(t, caller{"default:dag:child", "dag:etl/daily", "by-path"}, h.callerOf(t, "", root, "child"))
	assert.Equal(t, caller{"default:dag:child", "dag:child", "by-name"}, h.callerOf(t, "", ir.NewDAGRunRef("child", "by-name"), ""))
}

// A retry keeps the file that the run recorded, after the file moved and
// another took its place.
func TestIdentityOfRetry(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, false, "identity: {issuer: '"+identityIssuer+"'}\n")
	path := h.write(t, "daily.yaml", identityStep)
	_, _, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--run-id=run-1", "daily")
	require.NoError(t, err)
	require.NoError(t, os.Rename(path, filepath.Join(h.dags, "deploy-prod.yaml")))
	h.write(t, "other.yaml", "name: daily\n"+identityStep)

	_, stderr, err := h.runDagu(t, []*cobra.Command{Retry()}, "retry", "--run-id=run-1", "daily")
	require.NoError(t, err, stderr)
	assert.Equal(t, caller{"default:dag:daily", "dag:daily", "run-1"}, h.callerOf(t, "", ir.NewDAGRunRef("daily", "run-1"), ""))
}

// With namespaces on, the namespace of the run is in the subject, and the path
// is that in the namespace's DAG directory.
func TestIdentityOfNamespace(t *testing.T) {
	t.Parallel()
	h := newIdentityHome(t, true, "identity: {issuer: '"+identityIssuer+"'}\n")
	h.write(t, "namespaces/weather/forecast.yaml", identityStep)
	_, stderr, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--namespace=weather", "--run-id=run-1", "forecast")
	require.NoError(t, err, stderr)
	assert.Equal(t, caller{"weather:dag:forecast", "dag:forecast", "run-1"}, h.callerOf(t, "weather", ir.NewDAGRunRef("forecast", "run-1"), ""))
}

// A run that can get no token of an identity fails before its first step, and
// says what to change. It pins no issuer.
func TestIdentityAdmission(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		settings, yaml string
		args           []string
		want           string
	}{
		"NoIssuer":       {"", identityStep, nil, "no identity issuer"},
		"ConnectionsOff": {"experimental_connections: false\n", "identity: warehouse\nsteps:\n  - run: echo ok\n", nil, "connections are not enabled"},
		"Missing":        {"experimental_connections: true\n", "identity: warehouse\nsteps:\n  - run: echo ok\n", nil, `connection not found: "warehouse"`},
		"Workspace":      {"", identityStep, []string{"--labels=workspace=payments"}, "workspace"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := tt.settings
			if name != "NoIssuer" {
				settings += "identity: {issuer: '" + identityIssuer + "'}\n"
			}
			h := newIdentityHome(t, false, settings)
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
			pinned, err := ctx.serverStores.IdentityKeyStore().Issuer(context.Background())
			require.NoError(t, err)
			assert.Empty(t, pinned)
		})
	}
}
