// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// identityAdmission answers Admit with err and records what it was asked.
type identityAdmission struct {
	err error

	mu       sync.Mutex
	attempts []string
}

func (a *identityAdmission) Admit(_ context.Context, attemptID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts = append(a.attempts, attemptID)
	return a.err
}

func (*identityAdmission) Token(context.Context, identity.TokenRequest) (*identity.Token, error) {
	return &identity.Token{Value: identityToken, Target: ir.IdentityTarget{Provider: ir.IdentityProviderOIDC}}, nil
}

func setupIdentities(t *testing.T) test.Helper {
	return test.Setup(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.WorkloadIdentityEnabled = true
	}))
}

// The admission names the attempt that the run then records.
func TestAgent_AdmitIdentities(t *testing.T) {
	t.Parallel()

	th := setupIdentities(t)
	dag := th.DAG(t, "steps:\n  - run: echo started\n    identity: {oidc: inventory}\n")
	admission := &identityAdmission{}
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{IdentitySource: admission}))
	dagAgent.RunSuccess(t)

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.NotEmpty(t, status.AttemptID)
	require.Equal(t, []string{status.AttemptID}, admission.attempts)
}

// A refused identity fails the run before its profile or a secret is read, or a
// step starts.
func TestAgent_RefusedIdentity(t *testing.T) {
	t.Parallel()

	th := setupIdentities(t)
	dag := th.DAG(t, `
secrets:
  - {name: TOKEN, provider: file, key: /nonexistent}
steps:
  - run: echo started
    identity: {oidc: inventory}
`)
	admission := &identityAdmission{err: errors.New(`connection "warehouse" not found`)}
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{IdentitySource: admission, ProfileName: "prod"}))
	err := dagAgent.Run(dagAgent.Context)
	require.ErrorContains(t, err, `connection "warehouse" not found`)
	require.NotContains(t, err.Error(), "TOKEN")
	require.NotContains(t, err.Error(), "profile")

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, status.Status)
	require.Equal(t, "prod", status.ProfileName)
	require.Contains(t, status.Error, `connection "warehouse" not found`)
	require.Equal(t, ir.NodeNotStarted, status.Nodes[0].Status)
}

// A run without an identity asks nothing, and neither does a workflow test
// case, which gets no token to act as the DAG with. A step of the test that
// needs one does not run without it.
func TestAgent_NoIdentityAdmission(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		identity string
		options  agent.Options
		want     string
	}{
		"NoIdentity": {},
		"TestCase": {"    identity: {oidc: inventory}\n", agent.Options{TestSideEffects: &agent.TestSideEffects{HasRealSteps: true}},
			"no signer is configured"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			th := setupIdentities(t)
			dag := th.DAG(t, "steps:\n  - run: echo started\n"+tt.identity)
			admission := &identityAdmission{err: errors.New("refused")}
			tt.options.IdentitySource = admission
			dagAgent := dag.Agent(test.WithAgentOptions(tt.options))
			if tt.want == "" {
				dagAgent.RunSuccess(t)
			} else {
				require.ErrorContains(t, dagAgent.Run(dagAgent.Context), tt.want)
			}
			require.Empty(t, admission.attempts)
		})
	}
}

// statusRecorder is the coordinator's record of a run on a worker.
type statusRecorder struct {
	mu     sync.Mutex
	status ir.DAGRunStatus
}

func (r *statusRecorder) Push(_ context.Context, status ir.DAGRunStatus) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = status
	return nil
}

// secretSource refuses each token, and keeps the status that the coordinator
// held when it was asked.
type secretSource struct {
	*statusRecorder
	held ir.DAGRunStatus
}

func (s *secretSource) Token(_ context.Context, _ identity.TokenRequest) (*identity.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = s.status
	return nil, errors.New("refused")
}

// A child run in the process of its parent tells the coordinator of itself
// before a secret asks for a token. The secrets of the parent, which its
// params may hold, are not in that status.
func TestAgent_ReportsRunBeforeSecretToken(t *testing.T) {
	t.Parallel()

	th := setupIdentities(t)
	dag := th.DAG(t, `
params: [PASSWORD=from-parent]
identity:
  vault: {address: "https://vault.example.com", role: etl, audience: vault}
secrets:
  - {name: TOKEN, provider: vault, key: kv/data/token}
steps:
  - run: echo started
`)
	source := &secretSource{statusRecorder: &statusRecorder{}}
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{IdentitySource: source, StatusPusher: source}))
	require.ErrorContains(t, dagAgent.Run(dagAgent.Context), "refused")

	require.Equal(t, ir.NotStarted, source.held.Status)
	require.NotEmpty(t, source.held.AttemptID)
	require.Equal(t, dag.Name, source.held.Name)
	require.Empty(t, source.held.Params)
	require.Equal(t, ir.Failed, source.status.Status)
	require.Equal(t, source.held.AttemptID, source.status.AttemptID)
}
