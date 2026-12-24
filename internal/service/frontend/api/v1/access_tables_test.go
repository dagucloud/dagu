// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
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
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Requests for a remote node and requests under an external policy are
// authorized from tables that repeat what each handler requires. Every
// operation of the API is sent to this server's own handlers, and what they
// refuse a caller holds the tables to it:
//
//   - The same request for a remote node is not forwarded.
//   - The policy is not asked for a mere read, when the operation submits
//     something and a viewer may not do it. A GET may read more than a viewer
//     does, such as a webhook's settings.
//
// A handler that answers 400 or 404 before it checks the caller proves
// nothing here.
func TestAccessTablesMatchHandlers(t *testing.T) {
	t.Parallel()
	spec, err := api.GetSpec()
	require.NoError(t, err)
	pathParams := strings.NewReplacer("{fileName}", "demo", "{name}", "demo", "{dagRunId}", "run-1", "{", "", "}", "")
	// These act on the caller's own sign-in.
	skipped := []string{"Login", "Setup", "ChangePassword"}
	// These read, though their method is POST.
	posted := []string{"WatchWorkerScreens"}

	for _, permitted := range []bool{true, false} {
		t.Run(fmt.Sprintf("permitted=%v", permitted), func(t *testing.T) {
			t.Parallel()
			var forwarded atomic.Bool
			edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				forwarded.Store(true)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(edge.Close)
			server := setupWebhookTestServer(t, func(cfg *config.Config) {
				cfg.Server.RemoteNodes = []config.RemoteNode{{Name: "edge", APIBaseURL: edge.URL + "/api/v1"}}
				cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: permitted, config.PermissionRunDAGs: permitted}
			})
			server.CreateDAGFile(t, server.Config.Paths.DAGsDir, "demo", []byte("steps:\n  - run: echo demo\n"))
			seedRun(t, server.Helper, "demo", "run-1", ir.Succeeded, ir.TriggerTypeManual)
			adminToken := getWebhookAdminToken(t, server)

			// A role that may change something comes after those that may not.
			for _, role := range []api.UserRole{api.UserRoleViewer, api.UserRoleOperator, api.UserRoleDeveloper, api.UserRoleManager} {
				key := createAPIKeyForRole(t, server, adminToken, string(role), role)
				send := func(method, target string) int {
					request, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader("{}"))
					require.NoError(t, err)
					request.Header.Set("Authorization", "Bearer "+key)
					request.Header.Set("Content-Type", "application/json")
					response, err := http.DefaultClient.Do(request)
					require.NoError(t, err)
					require.NoError(t, response.Body.Close())
					return response.StatusCode
				}
				for path, item := range spec.Paths.Map() {
					target := fmt.Sprintf("http://%s:%d/api/v1%s", server.Config.Server.Host, server.Config.Server.Port, pathParams.Replace(path))
					for method, operation := range item.Operations() {
						id := operation.OperationID
						if slices.Contains(skipped, id) || send(method, target) != http.StatusForbidden {
							continue
						}
						forwarded.Store(false)
						send(method, target+"?remoteNode=edge")
						assert.Falsef(t, forwarded.Load(), "%s is refused to a %s here and forwarded to a remote node", id, role)

						if role == api.UserRoleViewer && method != http.MethodGet && !slices.Contains(posted, id) {
							actions := apiv1.ExternalActionsForTest(spec, id)
							assert.Truef(t, slices.ContainsFunc(actions, changes), "%s is refused to a viewer here and asked as %v", id, actions)
						}
					}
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
