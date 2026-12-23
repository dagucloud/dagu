// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/test"
)

type containerIdentity struct{ target ir.IdentityTarget }

func (s containerIdentity) Token(context.Context, identity.TokenRequest) (*identity.Token, error) {
	return &identity.Token{Value: "header.payload.signature", Lifetime: 15 * time.Minute, Target: s.target}, nil
}

// Spec 116, "Containers": the container of a DAG has no files of an identity
// when only a step outside of it has one. Such a mount can fail, as when Dagu
// itself runs in a container.
func TestIdentityNotInDAGContainer(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)
	t.Setenv("TMPDIR", t.TempDir())
	th := test.Setup(t, test.WithConfigMutator(func(cfg *config.Config) { cfg.WorkloadIdentityEnabled = true }))

	dag := th.DAG(t, `
container:
  image: alpine:3
steps:
  - id: shared
    run: sh -c 'grep dagu-identity /proc/mounts || echo none'
    output: SHARED
  - id: own
    container: {image: "alpine:3"}
    identity:
      azure: {tenant_id: contoso.example.com, client_id: 11111111-2222-3333-4444-555555555555}
    run: sh -c 'grep -q dagu-identity /proc/mounts && echo mounted'
    output: OWN
`)
	source := containerIdentity{target: *dag.Steps[1].Identities[0].Target}
	dag.Agent(test.WithAgentOptions(agent.Options{IdentitySource: source})).RunSuccess(t)

	dag.AssertOutputs(t, map[string]any{"SHARED": "none", "OWN": "mounted"})
}

// Spec 116, "Files and Variables": a container that Dagu starts reads the
// token but cannot change it, and the Azure CLI has a directory for its login.
// Neither outlives the step on the host or in the container of the DAG.
func TestIdentityInContainers(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)
	th := test.Setup(t, test.WithConfigMutator(func(cfg *config.Config) { cfg.WorkloadIdentityEnabled = true }))

	const script = `sh -c 'test -s $AZURE_FEDERATED_TOKEN_FILE && echo read;
      (echo x > $AZURE_FEDERATED_TOKEN_FILE) 2>/dev/null || echo readonly;
      mkdir $AZURE_CONFIG_DIR && touch $AZURE_CONFIG_DIR/login && ls $AZURE_CONFIG_DIR;
      ls $(dirname $AZURE_CONFIG_DIR) | wc -l;
      echo secret=$AZURE_CLIENT_SECRET'`
	dag := th.DAG(t, `
identity:
  azure: {tenant_id: contoso.example.com, client_id: 11111111-2222-3333-4444-555555555555}
container:
  image: alpine:3
  env: [AZURE_CLIENT_SECRET=other]
steps:
  - id: first
    run: `+script+`
    output: FIRST
  - id: second
    depends: first
    run: `+script+`
    output: SECOND
  - id: own
    container: {image: "alpine:3"}
    run: `+script+`
    output: OWN
`)
	source := containerIdentity{target: *dag.Identities[0].Target}
	dag.Agent(test.WithAgentOptions(agent.Options{IdentitySource: source})).RunSuccess(t)

	const want = "read\nreadonly\nlogin\n1\nsecret="
	dag.AssertOutputs(t, map[string]any{"FIRST": want, "SECOND": want, "OWN": want})
	left, err := filepath.Glob(filepath.Join(tempDir, "dagu-identity-*"))
	require.NoError(t, err)
	assert.Empty(t, left)
}
