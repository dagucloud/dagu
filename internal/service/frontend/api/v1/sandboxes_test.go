// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	localapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/terminal"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeSandboxHost is a host with the sandboxes of sandboxes, of which the
// one called busy is in use. Like a file system that ignores case, as on
// macOS, a stop or a deletion finds a sandbox by any spelling of its names.
type fakeSandboxHost struct {
	sandboxes []owner.Info

	mu      sync.Mutex
	actions []string // "stop namespace/name" or "delete namespace/name"
}

func newFakeSandboxHost(sandboxes ...owner.Info) *fakeSandboxHost {
	return &fakeSandboxHost{sandboxes: sandboxes}
}

func (h *fakeSandboxHost) List(_ context.Context, namespace string) ([]owner.Info, error) {
	var list []owner.Info
	for _, s := range h.sandboxes {
		if namespace == "" || s.Namespace == namespace {
			list = append(list, s)
		}
	}
	return list, nil
}

func (h *fakeSandboxHost) Stop(_ context.Context, namespace, name string) error {
	return h.act("stop", namespace, name)
}

func (h *fakeSandboxHost) Delete(_ context.Context, namespace, name string) error {
	return h.act("delete", namespace, name)
}

func (h *fakeSandboxHost) act(action, namespace, name string) error {
	if !slices.ContainsFunc(h.sandboxes, func(s owner.Info) bool {
		return strings.EqualFold(s.Namespace, namespace) && strings.EqualFold(s.Name, name)
	}) {
		return owner.ErrNotFound
	}
	if name == "busy" {
		return fmt.Errorf("%w: a step of etl runs in it", owner.ErrInUse)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.actions = append(h.actions, action+" "+namespace+"/"+name)
	return nil
}

func (h *fakeSandboxHost) done() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.actions)
}

func (h *fakeSandboxHost) Check(context.Context) error {
	return &sandbox.HostError{Missing: []sandbox.Need{
		{What: "KVM", Fix: "sudo modprobe kvm"},
		{What: "the programs that run sandboxes"},
	}}
}

func (h *fakeSandboxHost) OpenShell(context.Context, string, string, string, io.Writer) (terminal.Sandbox, error) {
	return nil, errors.New("the test opens no shell")
}

func sandboxesOn(cfg *config.Config) { cfg.SandboxEnabled = true }

func listedSandboxes(t *testing.T, server test.Server, token string) []api.Sandbox {
	t.Helper()
	resp := server.Client().Get("/api/v1/sandboxes").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var list api.SandboxesResponse
	resp.Unmarshal(t, &list)
	return list.Sandboxes
}

// While experimental_sandbox is off, the server answers no sandbox endpoint,
// and its API document lists none.
func TestSandboxes_Off(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServerWith(t, test.WithServerOptions(frontend.WithSandboxHost(newFakeSandboxHost())))
	token := getAdminToken(t, server)

	server.Client().Get("/api/v1/sandboxes").WithBearerToken(token).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Post("/api/v1/sandboxes/default/dev/stop", nil).WithBearerToken(token).ExpectStatus(http.StatusNotFound).Send(t)

	resp := server.Client().Get("/api/v1/openapi.json").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var doc struct {
		Paths map[string]any `json:"paths"`
	}
	resp.Unmarshal(t, &doc)
	assert.NotContains(t, doc.Paths, "/sandboxes")
	assert.NotContains(t, doc.Paths, "/sandboxes/check")
}

// The list shows each sandbox, by name, the host check says what is missing
// and how to add it, a viewer may only look, an operator may stop, and only
// an admin may delete. A sandbox in use or missing refuses either, and no
// one stops a sandbox while the server does not let DAGs run. The audit log
// records each stop and deletion.
func TestSandboxes_Actions(t *testing.T) {
	t.Parallel()
	lastUsed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	host := newFakeSandboxHost(
		owner.Info{
			Namespace: "default", Name: "dev", State: owner.StateRunning, Image: "ubuntu:24.04", Digest: "sha256:abc",
			Size: 2048, LastUsed: lastUsed, Kept: true,
			Uses: []owner.Use{{DAG: "etl", Run: ir.DAGRunRef{Name: "etl", ID: "run-1"}, Step: "build"}},
		},
		owner.Info{Namespace: "default", Name: "busy", Image: "alpine", Digest: "sha256:def"},
	)
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			sandboxesOn(cfg)
			cfg.Server.Audit.Enabled = true
		}),
		test.WithServerOptions(frontend.WithSandboxHost(host)))
	admin := getAdminToken(t, server)
	viewer := createAPIKeyForRole(t, server, admin, "viewer", api.UserRoleViewer)
	operator := createAPIKeyForRole(t, server, admin, "operator", api.UserRoleOperator)

	assert.Equal(t, []api.Sandbox{
		{Namespace: "default", Name: "busy", State: api.SandboxStateStopped, Image: "alpine", Digest: "sha256:def", Uses: []api.SandboxUse{}},
		{
			Namespace: "default", Name: "dev", State: api.SandboxStateRunning, Image: "ubuntu:24.04", Digest: "sha256:abc",
			Size: 2048, LastUsed: &lastUsed, Kept: true,
			Uses: []api.SandboxUse{{DagName: "etl", DagRunName: "etl", DagRunId: "run-1", StepName: "build"}},
		},
	}, listedSandboxes(t, server, viewer))

	resp := server.Client().Get("/api/v1/sandboxes/check").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	var check api.SandboxHostCheck
	resp.Unmarshal(t, &check)
	fix := "sudo modprobe kvm"
	assert.Equal(t, []api.SandboxHostNeed{{What: "KVM", Fix: &fix}, {What: "the programs that run sandboxes"}}, check.Missing)

	server.Client().Post("/api/v1/sandboxes/default/dev/stop", nil).WithBearerToken(viewer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/sandboxes/default/dev/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Post("/api/v1/sandboxes/default/busy/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusConflict).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/dev").WithBearerToken(operator).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/gone").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/Bad_Name").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/dev").WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	// Every sandbox is in the default namespace while namespaces are off.
	server.Client().Delete("/api/v1/sandboxes/payments/dev").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Config.Server.Permissions[config.PermissionRunDAGs] = false
	server.Client().Post("/api/v1/sandboxes/default/dev/stop", nil).WithBearerToken(admin).ExpectStatus(http.StatusForbidden).Send(t)

	assert.Equal(t, []string{"stop default/dev", "delete default/dev"}, host.done())

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=sandbox").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	var audited []string
	for _, entry := range logs.Entries {
		var details struct {
			Sandbox string `json:"sandbox"`
		}
		require.NotNil(t, entry.Details)
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &details))
		audited = append(audited, entry.Action+" "+details.Sandbox)
	}
	assert.ElementsMatch(t, []string{"sandbox_stop dev", "sandbox_delete dev"}, audited)
}

// The host check fails, rather than lists a need, when it cannot tell what
// the host lacks.
func TestSandboxes_CheckFails(t *testing.T) {
	t.Parallel()
	host := &failingCheckHost{fakeSandboxHost: newFakeSandboxHost()}
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(sandboxesOn),
		test.WithServerOptions(frontend.WithSandboxHost(host)))

	resp := server.Client().Get("/api/v1/sandboxes/check").WithBearerToken(getAdminToken(t, server)).
		ExpectStatus(http.StatusInternalServerError).Send(t)
	assert.Contains(t, resp.Body, "probe: input/output error")
}

// failingCheckHost is a host whose check cannot run.
type failingCheckHost struct{ *fakeSandboxHost }

func (failingCheckHost) Check(context.Context) error {
	return errors.New("probe: input/output error")
}

// While namespaces are off, a caller whose access covers some workspaces
// sees only the steps of the runs of those workspaces, and of runs in none,
// among those that use a sandbox.
func TestSandboxes_Workspaces(t *testing.T) {
	t.Parallel()
	helper := test.Setup(t)
	ctx := context.Background()
	run := func(id string, labels ...string) ir.DAGRunRef {
		dag := &ir.DAG{Name: "etl-" + id}
		attempt, err := helper.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), id, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
			Name: dag.Name, DAGRunID: id, AttemptID: attempt.ID(), Status: ir.Running, Labels: labels,
		}))
		require.NoError(t, attempt.Close(ctx))
		return ir.DAGRunRef{Name: dag.Name, ID: id}
	}
	var uses []owner.Use
	for _, ref := range []ir.DAGRunRef{
		run("a", "workspace=teama"),
		run("b", "workspace=teamb"),
		run("c"),
		{Name: "etl-gone", ID: "gone"}, // a run removed since the host listed it
	} {
		uses = append(uses, owner.Use{DAG: ref.Name, Run: ref, Step: "build"})
	}
	host := newFakeSandboxHost(owner.Info{Namespace: "default", Name: "dev", Uses: uses})
	apiImpl := newDAGPinAPIWithStore(helper, nil, localapi.WithSandboxHost(host), localapi.WithAuthService(stubAuthService{}))
	runsOf := func(user *auth.User) []string {
		resp, err := apiImpl.ListSandboxes(auth.WithUser(ctx, user), api.ListSandboxesRequestObject{})
		require.NoError(t, err)
		list := resp.(api.ListSandboxes200JSONResponse).Sandboxes
		require.Len(t, list, 1)
		var ids []string
		for _, use := range list[0].Uses {
			ids = append(ids, use.DagRunId)
		}
		return ids
	}

	teamA := &auth.User{Role: auth.RoleViewer, WorkspaceAccess: &auth.WorkspaceAccess{
		Grants: []auth.WorkspaceGrant{{Workspace: "teama", Role: auth.RoleViewer}},
	}}
	assert.Equal(t, []string{"a", "c"}, runsOf(teamA))
	assert.Equal(t, []string{"a", "b", "c", "gone"}, runsOf(&auth.User{Role: auth.RoleViewer, WorkspaceAccess: auth.AllWorkspaceAccess()}))
}

// While namespaces are on, the list shows the sandboxes of the namespaces
// whose DAGs the caller can see, by namespace and name, the host check
// needs one such namespace, and a stop needs the right to run the DAGs of
// the namespace that it names. The sandboxes of a namespace that no longer
// exists take the role of a caller in every namespace, are hidden from one
// without such a role, and answer only the exact name of the namespace.
// The audit log names the namespace of each stop and deletion.
func TestSandboxes_Namespaces(t *testing.T) {
	t.Parallel()
	host := newFakeSandboxHost(
		owner.Info{Namespace: "default", Name: "dev"},
		owner.Info{Namespace: "payments", Name: "dev"},
		owner.Info{Namespace: "infra", Name: "build"},
		owner.Info{Namespace: "gone", Name: "old"},
	)
	server, admin := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		sandboxesOn(cfg)
		cfg.Server.Audit.Enabled = true
	}, test.WithServerOptions(frontend.WithSandboxHost(host)))
	viewer := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})).Key
	operator := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("payments-operator",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator})).Key
	everyOperator := createAPIKeyForRole(t, server, admin, "operator", api.UserRoleOperator)

	names := func(list []api.Sandbox) []string {
		var out []string
		for _, s := range list {
			out = append(out, s.Namespace+"/"+s.Name)
		}
		return out
	}
	assert.Equal(t, []string{"default/dev", "gone/old", "infra/build", "payments/dev"}, names(listedSandboxes(t, server, admin)))
	assert.Equal(t, []string{"payments/dev"}, names(listedSandboxes(t, server, viewer)))
	// Access to a workspace alone reaches no namespace.
	server.Client().Post("/api/v1/workspaces", api.CreateWorkspaceRequest{Name: "ops"}).
		WithBearerToken(admin).ExpectStatus(http.StatusCreated).Send(t)
	nobodyRequest := newCreateAPIKeyRequest("ops-only", api.UserRoleViewer)
	nobodyRequest.WorkspaceAccess = &api.WorkspaceAccess{Grants: []api.WorkspaceGrant{{Workspace: "ops", Role: api.UserRoleViewer}}}
	nobody := createAPIKey(t, server, admin, nobodyRequest).Key
	assert.Empty(t, listedSandboxes(t, server, nobody))
	server.Client().Get("/api/v1/sandboxes/check").WithBearerToken(nobody).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Get("/api/v1/sandboxes/check").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)

	server.Client().Post("/api/v1/sandboxes/payments/dev/stop", nil).WithBearerToken(viewer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/sandboxes/infra/build/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Post("/api/v1/sandboxes/Payments/dev/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusNoContent).Send(t)

	server.Client().Post("/api/v1/sandboxes/gone/old/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusNotFound).Send(t)
	// Only the exact name reaches a namespace that no longer exists, as a
	// policy of auth.external tells GONE from gone.
	server.Client().Delete("/api/v1/sandboxes/GONE/old").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Post("/api/v1/sandboxes/gone/old/stop", nil).WithBearerToken(everyOperator).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Delete("/api/v1/sandboxes/gone/old").WithBearerToken(everyOperator).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete("/api/v1/sandboxes/gone/old").WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	require.Equal(t, []string{"stop payments/dev", "stop gone/old", "delete gone/old"}, host.done())

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=sandbox").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	var audited []string
	for _, entry := range logs.Entries {
		line := entry.Action + " " + valueOf(entry.Namespace)
		if valueOf(entry.NamespaceId) != "" {
			line += " with its ID"
		}
		audited = append(audited, line)
	}
	assert.ElementsMatch(t, []string{"sandbox_stop payments with its ID", "sandbox_stop gone", "sandbox_delete gone"}, audited)
}
