// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/auth"
	localapi "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The warning tells which files are beside the stored DAG, so a developer of
// another namespace, who sends a spec of its own under the same name, does
// not get it.
func TestEditorIssuesPathBesideDAG(t *testing.T) {
	t.Parallel()
	helper := test.Setup(t)
	dagsDir := helper.Config.Paths.DAGsDir
	const spec = "labels: [workspace=ops]\nshell: sh\nsteps:\n  - id: load\n    run: ./scripts/load.sh data.csv\n" +
		"  - id: box\n    sandbox: { name: dev }\n    run: ./scripts/load.sh\n"
	helper.CreateDAGFile(t, dagsDir, "etl", []byte(spec))
	require.NoError(t, os.Mkdir(filepath.Join(dagsDir, "scripts"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "scripts", "load.sh"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "data.csv"), nil, 0o600))
	apiImpl := newDAGPinAPIWithStore(helper, nil, localapi.WithAuthService(stubAuthService{}))
	validate := func(workspace, spec string) []api.ValidationIssue {
		ctx := auth.WithUser(context.Background(), &auth.User{
			Role:            auth.RoleDeveloper,
			WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: workspace, Role: auth.RoleDeveloper}}},
		})
		name := "etl"
		response, err := apiImpl.ValidateDAGSpec(ctx, api.ValidateDAGSpecRequestObject{
			Body: &api.ValidateDAGSpecJSONRequestBody{Name: &name, Spec: spec},
		})
		require.NoError(t, err)
		body, ok := response.(*api.ValidateDAGSpec200JSONResponse)
		require.True(t, ok)
		return hostIssues(*body)
	}

	issues := validate("ops", spec)
	require.Len(t, issues, 3)
	assert.Equal(t, api.ValidationIssue{
		Severity: api.ValidationIssueSeverityWarning,
		Source:   api.ValidationIssueSourceHost,
		Message: `step "load": scripts/load.sh is not in the folder of the run. It is beside the DAG.` + "\n" +
			`Write "$DAG_DIR/scripts/load.sh"`,
		StepName: new("load"),
		StepPath: new("steps[0]"),
		Fix:      &api.ValidationIssueFix{Find: "./scripts/load.sh", Replace: `"$DAG_DIR/scripts/load.sh"`},
	}, issues[0])
	// The second path of a step waits for the check of the fixed text.
	assert.Nil(t, issues[1].Fix)
	// In a sandbox, DAG_DIR also needs dependencies.
	assert.Contains(t, issues[2].Message, "dependencies: [scripts]")
	assert.Nil(t, issues[2].Fix)
	assert.Empty(t, validate("other", "labels: [workspace=other]\nsteps:\n  - id: load\n    run: ./scripts/load.sh --all\n"))
}
