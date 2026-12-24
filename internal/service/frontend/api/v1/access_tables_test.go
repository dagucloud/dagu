// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// apiOperation is one operation of the OpenAPI document.
type apiOperation struct {
	id, method, path, body string
}

// apiOperations returns every operation, those that delete something last, so
// that the others find what they name.
func apiOperations(spec *openapi3.T) []apiOperation {
	var operations []apiOperation
	for path, item := range spec.Paths.Map() {
		for method, operation := range item.Operations() {
			operations = append(operations, apiOperation{operation.OperationID, method, path, requestBody(operation)})
		}
	}
	slices.SortFunc(operations, func(a, b apiOperation) int {
		deletes := func(o apiOperation) int {
			if o.method == http.MethodDelete {
				return 1
			}
			return 0
		}
		return cmp.Or(cmp.Compare(deletes(a), deletes(b)), cmp.Compare(a.path, b.path), cmp.Compare(a.method, b.method))
	})
	return operations
}

// anyQuery holds the query parameters that operations require.
const anyQuery = "?name=demo&path=demo&session=demo&version=1"

// requestBody returns a body for operation with those of its fields that
// handlers check before they check the caller. The step in it is not one of
// the seeded run, so a retry starts nothing.
func requestBody(operation *openapi3.Operation) string {
	values := map[string]any{
		"content": "demo", "failureId": "demo", "files": []any{map[string]any{"path": "demo", "content": "demo"}},
		"intervalDays": 1, "name": "demo", "names": []string{"demo"}, "paths": []string{"demo"}, "provider": "google",
		"spec": "demo", "stepName": "none", "steps": []string{"none"},
	}
	body := map[string]any{}
	if operation.RequestBody != nil {
		if media := operation.RequestBody.Value.Content.Get("application/json"); media != nil && media.Schema != nil {
			for name := range media.Schema.Value.Properties {
				if value, ok := values[name]; ok {
					body[name] = value
				}
			}
		}
	}
	data, _ := json.Marshal(body)
	return string(data)
}

// answeredFirst holds the operations other than a GET that answer a viewer's
// request in the test with another error than a refusal, though both DAG
// permissions are granted. The test proves nothing about the role that they
// need, so that is to be checked by hand.
var answeredFirst = []string{
	// The server has no namespaces.
	"CreateNamespace", "DeleteNamespace", "DeleteUnattachedStateDirs", "RestoreUnattachedNamespace",
	"UpdateNamespace",
	// What they name does not exist.
	"ApproveSubDAGRunStep", "CancelBackfill", "DeleteSecret", "DeleteView", "DisableSecret", "DismissBackfill",
	"DownloadSkills", "EnableSecret", "EndSubDAGRunStepChat", "GetIdentitySetup", "PushBackSubDAGRunStep",
	"RejectSubDAGRunStep", "RespondSubDAGRunStepAgentInteraction", "RestartSubDAGRunStepAgentSession",
	"ResumeBackfill", "SendSubDAGRunStepMessage", "TestIdentity", "UpdateSecret", "UpdateSubDAGRunStepStatus",
	"UpdateView",
	"UpdateWorkspaceBaseConfig", "WriteSecretVersion",
	// They need a body that requestBody does not make.
	"CreateConnection", "DownloadDAGRunStepLogsForm", "DownloadSubDAGRunStepLogsForm", "ImportInventories",
	"PreviewCalendar", "PutSkillFile",
	// They check another credential than the API key.
	"ChangePassword", "DesktopBind", "DesktopSetup", "Login", "TriggerNamespaceWebhook", "TriggerWebhook",
}

// Requests for a remote node and requests under an external policy are
// authorized from tables that repeat what each handler requires. Every
// operation of the API is sent to this server's own handlers, and what they
// refuse a caller holds the tables to it:
//
//   - The same request for a remote node is not forwarded.
//   - The policy is not asked for a mere read, when the operation submits
//     something and a viewer may not do it. A GET may read more than a viewer
//     does, such as a webhook's settings.
func TestAccessTablesMatchHandlers(t *testing.T) {
	t.Parallel()
	spec, err := api.GetSpec()
	require.NoError(t, err)
	operations := apiOperations(spec)
	pathParams := strings.NewReplacer("{fileName}", "demo", "{name}", "demo", "{dagRunId}", "run-1", "{", "", "}", "")
	// These read, though their method is POST.
	posted := []string{"WatchWorkerScreens"}

	for _, granted := range [][]config.Permission{
		{config.PermissionWriteDAGs, config.PermissionRunDAGs},
		{config.PermissionWriteDAGs},
		{config.PermissionRunDAGs},
		{},
	} {
		t.Run(fmt.Sprintf("granted=%v", granted), func(t *testing.T) {
			t.Parallel()
			var forwarded atomic.Bool
			edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				forwarded.Store(true)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(edge.Close)
			// experimental_sandbox is on, so that the server serves the
			// sandbox endpoints.
			server := setupBuiltinAuthServerWith(t,
				test.WithConfigMutator(func(cfg *config.Config) {
					sandboxesOn(cfg)
					cfg.Server.RemoteNodes = []config.RemoteNode{{Name: "edge", APIBaseURL: edge.URL + "/api/v1"}}
					cfg.Server.Permissions = map[config.Permission]bool{
						config.PermissionWriteDAGs: slices.Contains(granted, config.PermissionWriteDAGs),
						config.PermissionRunDAGs:   slices.Contains(granted, config.PermissionRunDAGs),
					}
				}),
				test.WithServerOptions(frontend.WithSandboxHost(newFakeSandboxHost())))
			server.CreateDAGFile(t, server.Config.Paths.DAGsDir, "demo", []byte("steps:\n  - run: echo demo\n"))
			seedRun(t, server.Helper, "demo", "run-1", ir.Succeeded, ir.TriggerTypeManual)
			adminToken := getWebhookAdminToken(t, server)

			// A role that may change something comes after those that may not.
			for _, role := range []api.UserRole{api.UserRoleViewer, api.UserRoleOperator, api.UserRoleDeveloper, api.UserRoleManager} {
				key := createAPIKeyForRole(t, server, adminToken, string(role), role)
				send := func(method, target, body string) int {
					request, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
					require.NoError(t, err)
					request.Header.Set("Authorization", "Bearer "+key)
					request.Header.Set("Content-Type", "application/json")
					response, err := http.DefaultClient.Do(request)
					require.NoError(t, err)
					require.NoError(t, response.Body.Close())
					return response.StatusCode
				}
				var unjudged []string
				for _, op := range operations {
					target := fmt.Sprintf("http://%s:%d/api/v1%s%s", server.Config.Server.Host, server.Config.Server.Port, pathParams.Replace(op.path), anyQuery)
					if code := send(op.method, target, op.body); code != http.StatusForbidden {
						if op.method != http.MethodGet && code >= http.StatusBadRequest {
							unjudged = append(unjudged, op.id)
						}
						continue
					}
					forwarded.Store(false)
					send(op.method, target+"&remoteNode=edge", op.body)
					assert.Falsef(t, forwarded.Load(), "%s is refused to a %s here and forwarded to a remote node", op.id, role)

					if role == api.UserRoleViewer && op.method != http.MethodGet && !slices.Contains(posted, op.id) {
						actions := apiv1.ExternalActionsForTest(spec, op.id)
						assert.Truef(t, slices.ContainsFunc(actions, changes), "%s is refused to a viewer here and asked as %v", op.id, actions)
					}
				}
				// Without a permission, the refusal says nothing about the role.
				if role == api.UserRoleViewer && len(granted) == 2 {
					assert.ElementsMatch(t, answeredFirst, unjudged, "operations that answer a viewer with another error than 403")
				}
			}
		})
	}
}

// changes reports whether action lets its subject do more than read.
func changes(action extauthz.Action) bool {
	_, verb, _ := strings.Cut(string(action), ".")
	return !slices.Contains([]string{"read", "list", "search"}, verb)
}
