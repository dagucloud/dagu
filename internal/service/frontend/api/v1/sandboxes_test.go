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
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/service/frontend"
	localapi "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/terminal"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeSandboxHost is a host with the sandboxes of sandboxes, of which the
// one called busy is in use, and the one called slow agrees to a stop or a
// deletion that ends with slow. Like a file system that ignores case, as on
// macOS, a stop or a deletion finds a sandbox by any spelling of its name.
// Its agent CLIs are claude and codex, which have a sign-in for
// the namespaces that signedIn gives, by the key of namespaceKey. It keeps
// the images and the agent CLIs of cache, and refuses to delete one that a
// sandbox needs.
type fakeSandboxHost struct {
	sandboxes []storage.Info
	slow      *heldEnding
	limits    storage.Limits
	defaults  storage.Defaults

	mu sync.Mutex
	// actions has "stop namespace/name", "delete namespace/name", "sign
	// out namespace/cli", with "@ID" after the name of a namespace other
	// than the default one, "delete cache ID", or "delete unused cache".
	actions  []string
	signedIn map[string][]string
	// settings are the settings of the host, and sets what each
	// SetSettings set.
	settings storage.SettingsReport
	sets     []storage.HostSettings
	cache    []storage.CacheItem
}

func newFakeSandboxHost(sandboxes ...storage.Info) *fakeSandboxHost {
	return &fakeSandboxHost{
		sandboxes: sandboxes, slow: newHeldEnding(), limits: storage.Limits{MaxMemory: 8 << 30},
		defaults: storage.Defaults{Image: sandbox.DefaultImage, CPUs: sandbox.DefaultCPUs, Memory: sandbox.DefaultMemory, Disk: sandbox.DefaultDisk},
	}
}

// serverHostID is the ID of the folder of the sandboxes of the server.
const serverHostID = "host-of-the-server"

func (h *fakeSandboxHost) ID() (string, error) { return serverHostID, nil }

func (h *fakeSandboxHost) Limits() (storage.Limits, error) { return h.limits, nil }

func (h *fakeSandboxHost) Defaults() (storage.Defaults, error) { return h.defaults, nil }

func (h *fakeSandboxHost) List(context.Context) ([]storage.Info, error) {
	return slices.Clone(h.sandboxes), nil
}

func (h *fakeSandboxHost) Stop(_ context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	return h.act("stop", ns, name)
}

func (h *fakeSandboxHost) Delete(_ context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	return h.act("delete", ns, name)
}

func (h *fakeSandboxHost) act(action string, ns storage.Namespace, name string) (client.Ending, error) {
	if !slices.ContainsFunc(h.sandboxes, func(s storage.Info) bool {
		return s.Namespace == ns && strings.EqualFold(s.Name, name)
	}) {
		return nil, storage.ErrNotFound
	}
	if name == "busy" {
		return nil, fmt.Errorf("%w: a step of etl runs in it", client.ErrInUse)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.actions = append(h.actions, action+" "+namespaceKey(ns)+"/"+name)
	if name == "slow" {
		return h.slow, nil
	}
	return completedEnding{}, nil
}

// The host finished before it returned. The test deadline may expire while
// the server audits the action, before it calls Wait.
type completedEnding struct{}

func (completedEnding) Wait(context.Context) error { return nil }

// heldEnding is an end of a sandbox that comes once end is called.
type heldEnding struct {
	done chan struct{}
	err  error
}

func newHeldEnding() *heldEnding {
	return &heldEnding{done: make(chan struct{})}
}

// end ends it with err.
func (e *heldEnding) end(err error) {
	e.err = err
	close(e.done)
}

func (e *heldEnding) Wait(ctx context.Context) error {
	select {
	case <-e.done:
		return e.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// namespaceKey names ns as actions of fakeSandboxHost do.
func namespaceKey(ns storage.Namespace) string {
	if ns.ID == "" {
		return ns.Name
	}
	return ns.Name + "@" + ns.ID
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

func (h *fakeSandboxHost) OpenShell(context.Context, namespace.Namespace, string, string, io.Writer) (terminal.Sandbox, error) {
	return nil, errors.New("the test opens no shell")
}

func (h *fakeSandboxHost) OpenSignIn(context.Context, namespace.Namespace, string, io.Writer) (terminal.Sandbox, error) {
	return nil, errors.New("the test opens no sign-in")
}

func (h *fakeSandboxHost) SignIns(_ context.Context, ns storage.Namespace) ([]storage.SignIn, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var list []storage.SignIn
	for _, cli := range []string{"claude", "codex"} {
		list = append(list, storage.SignIn{CLI: cli, SignedIn: slices.Contains(h.signedIn[namespaceKey(ns)], cli)})
	}
	return list, nil
}

func (h *fakeSandboxHost) SignOut(_ context.Context, ns storage.Namespace, cli string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := namespaceKey(ns)
	i := slices.Index(h.signedIn[key], cli)
	if i < 0 {
		return fmt.Errorf("%w: %s has no sign-in", storage.ErrNotFound, cli)
	}
	h.signedIn[key] = slices.Delete(h.signedIn[key], i, i+1)
	h.actions = append(h.actions, "sign out "+key+"/"+cli)
	return nil
}

func (h *fakeSandboxHost) Unsupported() error { return nil }

func (h *fakeSandboxHost) Settings(context.Context) (storage.SettingsReport, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settings, nil
}

// SetSettings sets what set gives and returns the rest to its built-in
// value, as a host does.
func (h *fakeSandboxHost) SetSettings(_ context.Context, set storage.HostSettings) (storage.SettingsReport, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sets = append(h.sets, set)
	r := &h.settings
	r.MaxMemory.Setting = setInUI(set.MaxMemory, r.MaxMemory.Setting)
	r.MaxCPUs.Setting = setInUI(set.MaxCPUs, r.MaxCPUs.Setting)
	r.MaxDisk.Setting = setInUI(set.MaxDisk, r.MaxDisk.Setting)
	r.KeepUnused = setInUI(set.KeepUnused, r.KeepUnused)
	r.DefaultImage = setInUI(set.DefaultImage, r.DefaultImage)
	r.DefaultCPUs = setInUI(set.DefaultCPUs, r.DefaultCPUs)
	r.DefaultMemory = setInUI(set.DefaultMemory, r.DefaultMemory)
	r.DefaultDisk = setInUI(set.DefaultDisk, r.DefaultDisk)
	return h.settings, nil
}

// setInUI returns s with the value v that a person set, or with its
// built-in value when v is nil. A value of the configuration stays.
func setInUI[T any](v *T, s storage.Setting[T]) storage.Setting[T] {
	switch {
	case s.Source.Kind == storage.SourceEnv || s.Source.Kind == storage.SourceFile:
		return s
	case v == nil:
		return storage.Setting[T]{Value: s.BuiltIn, BuiltIn: s.BuiltIn, Source: storage.SettingSource{Kind: storage.SourceDefault}}
	}
	return storage.Setting[T]{Value: *v, BuiltIn: s.BuiltIn, Source: storage.SettingSource{Kind: storage.SourceUI}}
}

func (h *fakeSandboxHost) ListCache(context.Context) ([]storage.CacheItem, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.cache), nil
}

func (h *fakeSandboxHost) DeleteCache(_ context.Context, id string) (storage.CacheItem, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.cache, func(item storage.CacheItem) bool { return item.ID == id })
	switch {
	case i < 0:
		return storage.CacheItem{}, fmt.Errorf("%w: no image or agent CLI has the ID %s", storage.ErrNotFound, id)
	case len(h.cache[i].NeededBy) > 0:
		return storage.CacheItem{}, fmt.Errorf("%w by the sandbox dev of namespace default", storage.ErrCacheInUse)
	}
	item := h.cache[i]
	h.cache = slices.Delete(h.cache, i, i+1)
	h.actions = append(h.actions, "delete cache "+id)
	return item, nil
}

func (h *fakeSandboxHost) DeleteUnusedCache(context.Context) ([]storage.CacheItem, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var deleted []storage.CacheItem
	h.cache = slices.DeleteFunc(h.cache, func(item storage.CacheItem) bool {
		if len(item.NeededBy) > 0 {
			return false
		}
		deleted = append(deleted, item)
		return true
	})
	h.actions = append(h.actions, "delete unused cache")
	return deleted, nil
}

func listedSandboxes(t *testing.T, server test.Server, token string) []api.Sandbox {
	t.Helper()
	resp := server.Client().Get("/api/v1/sandboxes").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var list api.SandboxesResponse
	resp.Unmarshal(t, &list)
	return list.Sandboxes
}

// A server without a sandbox host answers no sandbox endpoint, and its API
// document lists none.
func TestSandboxes_NoHost(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServerWith(t)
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
// one stops a sandbox while the server does not let DAGs run. A stop or a
// deletion answers 204 once it ended, and 202 while it goes on past the
// wait. The audit log records each stop and deletion that the sandbox
// agreed to.
func TestSandboxes_Actions(t *testing.T) {
	t.Parallel()
	lastUsed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	unsaved := "save the files of the sandbox: no space left on device"
	host := newFakeSandboxHost(
		storage.Info{
			Namespace: storage.Namespace{Name: "default"}, Name: "dev", State: storage.StateRunning, Image: "ubuntu:24.04", Digest: "sha256:abc",
			Size: 2048, LastUsed: lastUsed, CPUs: 2, Memory: 4 << 30, Disk: 20 << 30,
			Uses: []storage.Use{{DAG: "etl", Run: ir.DAGRunRef{Name: "etl", ID: "run-1"}, Step: "build"}},
		},
		storage.Info{Namespace: storage.Namespace{Name: "default"}, Name: "busy", State: storage.StateStopped, Image: "alpine", Digest: "sha256:def", Unsaved: unsaved},
		storage.Info{Namespace: storage.Namespace{Name: "default"}, Name: "slow", State: storage.StateStopping, Image: "alpine", Digest: "sha256:def"},
	)
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(func(cfg *config.Config) { cfg.Server.Audit.Enabled = true }),
		test.WithServerOptions(frontend.WithSandboxHost(host), frontend.WithAPIOption(localapi.WithSandboxEndWaitForTest(50*time.Millisecond))))
	admin := getAdminToken(t, server)
	viewer := createAPIKeyForRole(t, server, admin, "viewer", api.UserRoleViewer)
	operator := createAPIKeyForRole(t, server, admin, "operator", api.UserRoleOperator)

	assert.Equal(t, []api.Sandbox{
		{Namespace: "default", Name: "busy", State: api.SandboxStateStopped, Image: "alpine", Digest: "sha256:def", Uses: []api.SandboxUse{}, Unsaved: &unsaved},
		{
			Namespace: "default", Name: "dev", State: api.SandboxStateRunning, Image: "ubuntu:24.04", Digest: "sha256:abc",
			Size: 2048, LastUsed: &lastUsed, Cpus: new(2), Memory: new(int64(4 << 30)), Disk: new(int64(20 << 30)),
			Uses: []api.SandboxUse{{DagName: "etl", DagRunName: "etl", DagRunId: "run-1", StepName: "build"}},
		},
		{Namespace: "default", Name: "slow", State: api.SandboxStateStopping, Image: "alpine", Digest: "sha256:def", Uses: []api.SandboxUse{}},
	}, listedSandboxes(t, server, viewer))

	resp := server.Client().Get("/api/v1/sandboxes/check").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	var check api.SandboxHostCheck
	resp.Unmarshal(t, &check)
	fix := "sudo modprobe kvm"
	assert.True(t, check.Supported)
	assert.Equal(t, []api.SandboxHostNeed{{What: "KVM", Fix: &fix}, {What: "the programs that run sandboxes"}}, check.Missing)

	server.Client().Post("/api/v1/sandboxes/default/dev/stop", nil).WithBearerToken(viewer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/sandboxes/default/dev/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Post("/api/v1/sandboxes/default/busy/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusConflict).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/dev").WithBearerToken(operator).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/gone").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/Bad_Name").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/dev").WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Post("/api/v1/sandboxes/default/slow/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusAccepted).Send(t)
	server.Client().Delete("/api/v1/sandboxes/default/slow").WithBearerToken(admin).ExpectStatus(http.StatusAccepted).Send(t)
	host.slow.end(nil)
	server.Client().Delete("/api/v1/sandboxes/payments/dev").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Config.Server.Permissions[config.PermissionRunDAGs] = false
	server.Client().Post("/api/v1/sandboxes/default/dev/stop", nil).WithBearerToken(admin).ExpectStatus(http.StatusForbidden).Send(t)

	assert.Equal(t, []string{"stop default/dev", "delete default/dev", "stop default/slow", "delete default/slow"}, host.done())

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
	assert.ElementsMatch(t, []string{"sandbox_stop dev", "sandbox_delete dev", "sandbox_stop slow", "sandbox_delete slow"}, audited)
}

// A deletion goes on after its answer 202, and the log of the server has
// the error of an end that fails then, which no caller hears.
func TestSandboxes_EndAfterAnswer(t *testing.T) {
	t.Parallel()
	host := newFakeSandboxHost(storage.Info{Namespace: storage.Namespace{Name: "default"}, Name: "slow", State: storage.StateStopped})
	server := setupBuiltinAuthServerWith(t, test.WithCaptureLoggingOutput(),
		test.WithServerOptions(frontend.WithSandboxHost(host), frontend.WithAPIOption(localapi.WithSandboxEndWaitForTest(50*time.Millisecond))))
	admin := getAdminToken(t, server)

	server.Client().Delete("/api/v1/sandboxes/default/slow").WithBearerToken(admin).ExpectStatus(http.StatusAccepted).Send(t)
	host.slow.end(errors.New("remove the files of the deleted sandbox: permission denied"))

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var failed []string
		for line := range strings.Lines(server.LoggingOutput.String()) {
			if strings.Contains(line, "level=ERROR") {
				failed = append(failed, line)
			}
		}
		if assert.Len(c, failed, 1) {
			assert.Contains(c, failed[0], `msg="A stop or a deletion of a sandbox failed after its caller stopped waiting" operation=sandbox_delete namespace=default name=slow err="remove the files of the deleted sandbox: permission denied"`)
		}
	}, 5*time.Second, 20*time.Millisecond)
}

// heldHost is a host whose sandboxes agree to a stop once release closes,
// and that closes held when a stop waits for it.
type heldHost struct {
	*fakeSandboxHost
	held, release chan struct{}
}

func (h heldHost) Stop(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	close(h.held)
	<-h.release
	return h.fakeSandboxHost.Stop(ctx, ns, name)
}

// A stop that the sandbox agrees to after its caller left happens, and the
// audit log has it.
func TestSandboxes_CallerLeft(t *testing.T) {
	t.Parallel()
	host := heldHost{
		fakeSandboxHost: newFakeSandboxHost(storage.Info{Namespace: storage.Namespace{Name: "default"}, Name: "dev", State: storage.StateRunning}),
		held:            make(chan struct{}),
		release:         make(chan struct{}),
	}
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(func(cfg *config.Config) { cfg.Server.Audit.Enabled = true }),
		test.WithServerOptions(frontend.WithSandboxHost(host)))
	admin := getAdminToken(t, server)

	ctx, cancel := context.WithCancel(t.Context())
	url := fmt.Sprintf("http://%s:%d/api/v1/sandboxes/default/dev/stop", server.Config.Server.Host, server.Config.Server.Port)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+admin)
	left := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		left <- err
	}()
	<-host.held
	cancel()
	require.ErrorIs(t, <-left, context.Canceled)
	close(host.release)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var logs api.AuditLogsResponse
		server.Client().Get("/api/v1/audit?category=sandbox").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
		var actions []string
		for _, entry := range logs.Entries {
			actions = append(actions, entry.Action)
		}
		assert.Equal(c, []string{"sandbox_stop"}, actions)
	}, 5*time.Second, 20*time.Millisecond)
	assert.Equal(t, []string{"stop default/dev"}, host.done())
}

// The host check fails, rather than lists a need, when it cannot tell what
// the host lacks.
func TestSandboxes_CheckFails(t *testing.T) {
	t.Parallel()
	host := &failingCheckHost{fakeSandboxHost: newFakeSandboxHost()}
	server := setupBuiltinAuthServerWith(t, test.WithServerOptions(frontend.WithSandboxHost(host)))

	resp := server.Client().Get("/api/v1/sandboxes/check").WithBearerToken(getAdminToken(t, server)).
		ExpectStatus(http.StatusInternalServerError).Send(t)
	assert.Contains(t, resp.Body, "probe: input/output error")
}

// failingCheckHost is a host whose check cannot run.
type failingCheckHost struct{ *fakeSandboxHost }

func (failingCheckHost) Check(context.Context) error {
	return errors.New("probe: input/output error")
}

// The host check tells a host where this Dagu never starts a sandbox, and
// why, from one that lacks something that it can add.
func TestSandboxes_Unsupported(t *testing.T) {
	t.Parallel()
	host := &unsupportedHost{fakeSandboxHost: newFakeSandboxHost()}
	apiImpl := newDAGPinAPIWithStore(test.Setup(t), nil, localapi.WithSandboxHost(host), localapi.WithAuthService(stubAuthService{}), localapi.WithNamespacesForTest(t))

	ctx := auth.WithUser(context.Background(), &auth.User{Role: auth.RoleViewer, WorkspaceAccess: auth.AllWorkspaceAccess()})
	resp, err := apiImpl.CheckSandboxHost(ctx, api.CheckSandboxHostRequestObject{})
	require.NoError(t, err)
	fix := "Run the sandboxed steps on Linux, or on a Mac with Apple silicon."
	assert.Equal(t, api.CheckSandboxHost200JSONResponse{
		Supported: false,
		Missing:   []api.SandboxHostNeed{{What: "Sandboxes do not run on windows.", Fix: &fix}},
	}, resp)
}

// unsupportedHost is a host where this Dagu never starts a sandbox.
type unsupportedHost struct{ *fakeSandboxHost }

// errUnsupportedHost is what an unsupportedHost says.
var errUnsupportedHost = &sandbox.HostError{Unsupported: true, Missing: []sandbox.Need{{
	What: "Sandboxes do not run on windows.",
	Fix:  "Run the sandboxed steps on Linux, or on a Mac with Apple silicon.",
}}}

func (unsupportedHost) Check(context.Context) error { return errUnsupportedHost }

func (unsupportedHost) Unsupported() error { return errUnsupportedHost }

// The page tells the UI whether Dagu starts a sandbox on the host of the
// server, where the terminal of a sandbox opens.
func TestSandboxes_SupportInPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		host frontend.SandboxHost
		want string
	}{
		{"Supported", newFakeSandboxHost(), `sandboxSupported: "true" === "true"`},
		{"Unsupported", &unsupportedHost{fakeSandboxHost: newFakeSandboxHost()}, `sandboxSupported: "false" === "true"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := setupBuiltinAuthServerWith(t, test.WithServerOptions(frontend.WithSandboxHost(tc.host)))
			resp := server.Client().Get("/").ExpectStatus(http.StatusOK).Send(t)
			assert.Contains(t, resp.Body, tc.want)
		})
	}
}

// The list shows the sandboxes of the namespaces whose DAGs the caller can
// see, by namespace and name, and a stop needs the right to run the DAGs of
// the namespace that it names. The sandboxes of a namespace that no longer
// exists, here one deleted before payments was created again under its
// name, take the role of a caller in every namespace and are hidden from
// one without such a role. The list gives the ID of that namespace, which
// a stop and a deletion take in place of its name, and the ID of a
// namespace that exists reaches none. The audit log names the namespace of
// each stop and deletion, with its ID.
func TestSandboxes_Namespaces(t *testing.T) {
	t.Parallel()
	host := newFakeSandboxHost()
	server, admin := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Server.Audit.Enabled = true
	}, test.WithServerOptions(frontend.WithSandboxHost(host)))
	registered := func(name string) storage.Namespace {
		p, err := namespaceregistry.New(server.Config.Paths.DataDir).Get(server.Context, name)
		require.NoError(t, err)
		return storage.Namespace{ID: p.ID, Name: p.Name}
	}
	payments, infra := registered("payments"), registered("infra")
	deleted := storage.Namespace{ID: uuid.NewString(), Name: "payments"}
	// The server lists the sandboxes only once a request asks.
	host.sandboxes = []storage.Info{
		{Namespace: storage.Namespace{Name: "default"}, Name: "dev"},
		{Namespace: payments, Name: "dev"},
		{Namespace: infra, Name: "build"},
		{Namespace: deleted, Name: "dev"},
	}
	viewer := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})).Key
	operator := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("payments-operator",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator})).Key
	everyOperator := createAPIKeyForRole(t, server, admin, "operator", api.UserRoleOperator)

	names := func(list []api.Sandbox) []string {
		var out []string
		for _, s := range list {
			name := s.Namespace + "/" + s.Name
			if s.DeletedNamespaceId != nil {
				name += " of the deleted namespace " + *s.DeletedNamespaceId
			}
			out = append(out, name)
		}
		return out
	}
	all := []string{"default/dev", "infra/build", "payments/dev", "payments/dev of the deleted namespace " + deleted.ID}
	assert.Equal(t, all, names(listedSandboxes(t, server, admin)))
	assert.Equal(t, all, names(listedSandboxes(t, server, everyOperator)))
	assert.Equal(t, []string{"payments/dev"}, names(listedSandboxes(t, server, viewer)))
	server.Client().Get("/api/v1/sandboxes/check").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)

	server.Client().Post("/api/v1/sandboxes/payments/dev/stop", nil).WithBearerToken(viewer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/sandboxes/infra/build/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Post("/api/v1/sandboxes/Payments/dev/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusNoContent).Send(t)

	server.Client().Post("/api/v1/sandboxes/"+deleted.ID+"/dev/stop", nil).WithBearerToken(operator).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete("/api/v1/sandboxes/" + payments.ID + "/dev").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete("/api/v1/sandboxes/" + uuid.NewString() + "/dev").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Post("/api/v1/sandboxes/"+deleted.ID+"/dev/stop", nil).WithBearerToken(everyOperator).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Delete("/api/v1/sandboxes/" + deleted.ID + "/dev").WithBearerToken(everyOperator).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete("/api/v1/sandboxes/" + deleted.ID + "/dev").WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	require.Equal(t, []string{
		"stop " + namespaceKey(payments) + "/dev",
		"stop " + namespaceKey(deleted) + "/dev",
		"delete " + namespaceKey(deleted) + "/dev",
	}, host.done())

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=sandbox").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	var audited []string
	for _, entry := range logs.Entries {
		audited = append(audited, entry.Action+" "+namespaceKey(storage.Namespace{ID: valueOf(entry.NamespaceId), Name: valueOf(entry.Namespace)}))
	}
	assert.ElementsMatch(t, []string{
		"sandbox_stop " + namespaceKey(payments),
		"sandbox_stop " + namespaceKey(deleted),
		"sandbox_delete " + namespaceKey(deleted),
	}, audited)
}

// The sign-ins of a namespace show to a caller who sees its DAGs, with the
// default namespace when the request names none, and say which CLI needs
// an image that has it, and on the host of a worker the ID of the
// namespace. A sign-out needs the role admin, fails for a CLI without a
// sign-in, and the audit log records it with the CLI and the namespace.
func TestSandboxes_SignIns(t *testing.T) {
	t.Parallel()
	host := newFakeSandboxHost()
	workers := fakeWorkerSandboxes{
		hosts: []localapi.WorkerSandboxHost{{ID: "gpu", Name: "gpu-1", Ready: true, Connected: true, Workers: []string{"gpu-1"}}},
		host:  map[string]localapi.SandboxHost{"gpu": newFakeSandboxHost()},
	}
	server, admin := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Server.Audit.Enabled = true
	}, test.WithServerOptions(frontend.WithSandboxHost(host), frontend.WithAPIOption(localapi.WithWorkerSandboxes(workers))))
	p, err := namespaceregistry.New(server.Config.Paths.DataDir).Get(server.Context, "payments")
	require.NoError(t, err)
	payments := storage.Namespace{ID: p.ID, Name: p.Name}
	host.signedIn = map[string][]string{namespaceKey(payments): {"claude"}, "default": {"codex"}}
	viewer := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})).Key
	operator := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("payments-operator",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator})).Key

	read := func(token, query string) api.SandboxSignInsResponse {
		var list api.SandboxSignInsResponse
		server.Client().Get("/api/v1/sandboxes/sign-ins"+query).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &list)
		return list
	}
	signIns := func(token, query string) []api.SandboxSignIn { return read(token, query).SignIns }
	assert.Equal(t, api.SandboxSignInsResponse{SignIns: []api.SandboxSignIn{
		{Cli: "claude", SignedIn: true},
		{Cli: "codex"},
	}}, read(viewer, "?namespace=payments"))
	// A command on the host of a worker names the namespace by its ID.
	assert.Equal(t, payments.ID, valueOf(read(viewer, "?namespace=payments&host=gpu").NamespaceId))
	assert.Equal(t, []api.SandboxSignIn{
		{Cli: "claude"},
		{Cli: "codex", SignedIn: true},
	}, signIns(admin, ""))
	server.Client().Get("/api/v1/sandboxes/sign-ins?namespace=infra").WithBearerToken(viewer).ExpectStatus(http.StatusNotFound).Send(t)

	server.Client().Delete("/api/v1/sandboxes/sign-ins?namespace=payments&cli=claude").WithBearerToken(operator).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete("/api/v1/sandboxes/sign-ins?cli=codex").WithBearerToken(operator).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete("/api/v1/sandboxes/sign-ins?namespace=payments&cli=codex").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete("/api/v1/sandboxes/sign-ins?namespace=payments&cli=claude").WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	assert.False(t, signIns(viewer, "?namespace=payments")[0].SignedIn)
	assert.Equal(t, []string{"sign out " + namespaceKey(payments) + "/claude"}, host.done())

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=sandbox").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	require.Len(t, logs.Entries, 1)
	entry := logs.Entries[0]
	assert.Equal(t, "sandbox_sign_out", entry.Action)
	assert.Equal(t, "payments", valueOf(entry.Namespace))
	assert.Equal(t, payments.ID, valueOf(entry.NamespaceId))
	var details struct {
		CLI string `json:"cli"`
	}
	require.NotNil(t, entry.Details)
	require.NoError(t, json.Unmarshal([]byte(*entry.Details), &details))
	assert.Equal(t, "claude", details.CLI)
}

// hostSettings are settings of a host of 16 GiB and 8 CPUs whose
// configuration sets max_memory by a variable, and which sets nothing else.
func hostSettings() storage.SettingsReport {
	builtIn := storage.SettingSource{Kind: storage.SourceDefault}
	return storage.SettingsReport{
		MaxMemory: storage.Limit[int64]{
			Setting: storage.Setting[int64]{Value: 12 << 30, BuiltIn: 8 << 30, Source: storage.SettingSource{Kind: storage.SourceEnv, Name: "DAGU_SANDBOX_MAX_MEMORY"}},
			Used:    4 << 30, Total: 16 << 30,
		},
		MaxCPUs:       storage.Limit[int]{Setting: storage.Setting[int]{Source: builtIn}, Used: 2, Total: 8},
		MaxDisk:       storage.Limit[int64]{Setting: storage.Setting[int64]{Value: 60 << 30, BuiltIn: 60 << 30, Source: builtIn}, Used: 12 << 30, Total: 500 << 30},
		KeepUnused:    storage.Setting[time.Duration]{Source: builtIn},
		DefaultImage:  storage.Setting[string]{Value: "node:26", BuiltIn: "node:26", Source: builtIn},
		DefaultCPUs:   storage.Setting[int]{Value: 2, BuiltIn: 2, Source: builtIn},
		DefaultMemory: storage.Setting[int64]{Value: 4 << 30, BuiltIn: 4 << 30, Source: builtIn},
		DefaultDisk:   storage.Setting[int64]{Value: 20 << 30, BuiltIn: 20 << 30, Source: builtIn},
	}
}

// Anyone who sees the sandboxes reads the settings of a host, with where
// each comes from and, for a limit, what the sandboxes use and what the
// host has; none limits the CPUs or deletes an unused sandbox here. Only an
// admin sets them. A value that the configuration sets is refused with its
// variable, and changes nothing. A save sets every value of the UI at
// once, and the audit log has the values before and after. A save on the
// host of a worker goes to that host, and one whose answer was lost is
// audited as of an unknown outcome.
func TestSandboxes_Settings(t *testing.T) {
	t.Parallel()
	host := newFakeSandboxHost()
	host.settings = hostSettings()
	gpu := newFakeSandboxHost()
	gpu.settings = hostSettings()
	workers := fakeWorkerSandboxes{
		hosts: []localapi.WorkerSandboxHost{{ID: "gpu", Name: "gpu-1", Ready: true, Connected: true, Workers: []string{"gpu-1"}}},
		host:  map[string]localapi.SandboxHost{"gpu": gpu, "lost": lostAnswerHost{newFakeSandboxHost()}},
	}
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(func(cfg *config.Config) { cfg.Server.Audit.Enabled = true }),
		test.WithServerOptions(frontend.WithSandboxHost(host), frontend.WithAPIOption(localapi.WithWorkerSandboxes(workers))))
	admin := getAdminToken(t, server)
	viewer := createAPIKeyForRole(t, server, admin, "viewer", api.UserRoleViewer)

	builtIn := api.SandboxHostSettingSource{Kind: api.SandboxHostSettingSourceKindDefault}
	var settings api.SandboxHostSettings
	server.Client().Get("/api/v1/sandboxes/settings").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &settings)
	assert.Equal(t, api.SandboxHostSettings{
		MaxMemory: api.SandboxHostLimit{
			Value: new(int64(12 << 30)), Default: new(int64(8 << 30)),
			Source: api.SandboxHostSettingSource{Kind: api.SandboxHostSettingSourceKindEnv, Name: new("DAGU_SANDBOX_MAX_MEMORY")},
			Used:   4 << 30, Total: 16 << 30,
		},
		MaxCpus:       api.SandboxHostLimit{Source: builtIn, Used: 2, Total: 8},
		MaxDisk:       api.SandboxHostLimit{Value: new(int64(60 << 30)), Default: new(int64(60 << 30)), Source: builtIn, Used: 12 << 30, Total: 500 << 30},
		KeepUnused:    api.SandboxHostKeepUnused{Source: builtIn},
		DefaultImage:  api.SandboxHostDefaultImage{Value: "node:26", Default: "node:26", Source: builtIn},
		DefaultCpus:   api.SandboxHostDefault{Value: 2, Default: 2, Source: builtIn},
		DefaultMemory: api.SandboxHostDefault{Value: 4 << 30, Default: 4 << 30, Source: builtIn},
		DefaultDisk:   api.SandboxHostDefault{Value: 20 << 30, Default: 20 << 30, Source: builtIn},
	}, settings)

	put := func(token, query string, body api.SandboxHostSettingValues, status int) string {
		return server.Client().Put("/api/v1/sandboxes/settings"+query, body).WithBearerToken(token).ExpectStatus(status).Send(t).Body
	}
	fortnight := int64(14 * 24 * 60 * 60)
	put(viewer, "", api.SandboxHostSettingValues{MaxCpus: new(int64(4))}, http.StatusForbidden)
	assert.Contains(t, put(admin, "", api.SandboxHostSettingValues{MaxCpus: new(int64(4)), MaxMemory: new(int64(8 << 30))}, http.StatusConflict),
		"sandbox.max_memory is set by the variable DAGU_SANDBOX_MAX_MEMORY")
	assert.Contains(t, put(admin, "", api.SandboxHostSettingValues{MaxCpus: new(int64(1 << 40))}, http.StatusBadRequest), "sandbox.max_cpus")
	assert.Contains(t, put(admin, "", api.SandboxHostSettingValues{KeepUnused: new(int64(-1))}, http.StatusBadRequest),
		"sandbox.keep_unused must be 0, for never, or more, got -1 seconds")
	// A misspelled setting returns no other to its default.
	server.Client().Put("/api/v1/sandboxes/settings", map[string]int{"maxCpu": 4}).WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)
	assert.Empty(t, host.sets)

	saved := api.SandboxHostSettingValues{MaxCpus: new(int64(4)), KeepUnused: &fortnight, DefaultImage: new("python:3.13")}
	require.NoError(t, json.Unmarshal([]byte(put(admin, "", saved, http.StatusOK)), &settings))
	ui := api.SandboxHostSettingSource{Kind: api.SandboxHostSettingSourceKindUi}
	assert.Equal(t, api.SandboxHostLimit{Value: new(int64(4)), Source: ui, Used: 2, Total: 8}, settings.MaxCpus)
	assert.Equal(t, api.SandboxHostKeepUnused{Value: &fortnight, Source: ui}, settings.KeepUnused)
	assert.Equal(t, api.SandboxHostDefaultImage{Value: "python:3.13", Default: "node:26", Source: ui}, settings.DefaultImage)
	// A save leaves out a value that it does not set, which returns it to
	// its default.
	put(admin, "", api.SandboxHostSettingValues{MaxCpus: new(int64(8))}, http.StatusOK)
	assert.Equal(t, []storage.HostSettings{
		{MaxCPUs: new(4), KeepUnused: new(14 * 24 * time.Hour), DefaultImage: new("python:3.13")},
		{MaxCPUs: new(8)},
	}, host.sets)

	put(admin, "?host=gpu", api.SandboxHostSettingValues{DefaultCpus: new(int64(4))}, http.StatusOK)
	assert.Equal(t, []storage.HostSettings{{DefaultCPUs: new(4)}}, gpu.sets)
	put(admin, "?host=lost", api.SandboxHostSettingValues{}, http.StatusBadGateway)

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=sandbox").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	type details struct {
		Settings         api.SandboxHostSettingValues `json:"settings"`
		PreviousSettings api.SandboxHostSettingValues `json:"previous_settings"`
		Host, Worker     string
		Outcome          string
	}
	var audited []details
	for _, entry := range logs.Entries {
		require.Equal(t, "sandbox_settings_update", entry.Action)
		var d details
		require.NotNil(t, entry.Details)
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &d))
		audited = append(audited, d)
	}
	assert.ElementsMatch(t, []details{
		{Settings: saved},
		{Settings: api.SandboxHostSettingValues{MaxCpus: new(int64(8))}, PreviousSettings: saved},
		{Settings: api.SandboxHostSettingValues{DefaultCpus: new(int64(4))}, Host: "gpu", Worker: "worker-of-gpu"},
		{Host: "lost", Worker: "worker-of-lost", Outcome: "unknown"},
	}, audited)
}

// fakeWorkerSandboxes has the hosts of hosts, which it lists with the
// error unread, each with the sandboxes of host by its ID, and with the
// worker worker-of-<ID>. A call to the host of the ID silent fails as one
// that no worker takes, and to that of offline as one whose workers are not
// connected.
type fakeWorkerSandboxes struct {
	hosts  []localapi.WorkerSandboxHost
	unread error
	host   map[string]localapi.SandboxHost
}

func (w fakeWorkerSandboxes) Hosts(context.Context) ([]localapi.WorkerSandboxHost, error) {
	return w.hosts, w.unread
}

func (w fakeWorkerSandboxes) Host(_ context.Context, id string) (localapi.SandboxHost, string, error) {
	switch id {
	case "silent":
		return nil, "", fmt.Errorf("the worker worker-of-silent: %w", coordinator.ErrSandboxCallNotTaken)
	case "offline":
		return nil, "", fmt.Errorf("%w: offline-1", localapi.ErrSandboxHostOffline)
	}
	host, ok := w.host[id]
	if !ok {
		return nil, "", fmt.Errorf("%w %q", localapi.ErrSandboxHostNotFound, id)
	}
	return host, "worker-of-" + id, nil
}

// lostAnswerHost is a host whose answer to a deletion of a sandbox or of
// an image and to a change of its settings is lost, and whose answer of how
// a stop ended is lost after the sandbox agreed.
type lostAnswerHost struct{ *fakeSandboxHost }

var errAnswerLost = fmt.Errorf("%w worker-of-lost: connection reset", localapi.ErrSandboxAnswerLost)

func (lostAnswerHost) Stop(context.Context, storage.Namespace, string) (client.Ending, error) {
	return lostEnding{}, nil
}

func (lostAnswerHost) Delete(context.Context, storage.Namespace, string) (client.Ending, error) {
	return nil, errAnswerLost
}

func (lostAnswerHost) SetSettings(context.Context, storage.HostSettings) (storage.SettingsReport, error) {
	return storage.SettingsReport{}, errAnswerLost
}

func (lostAnswerHost) DeleteCache(context.Context, string) (storage.CacheItem, error) {
	return storage.CacheItem{}, errAnswerLost
}

// lostEnding is an end whose answer is lost.
type lostEnding struct{}

func (lostEnding) Wait(context.Context) error { return errAnswerLost }

// outdatedHost is the host of a worker of an older release than the
// server, which knows no call of the images and the agent CLIs.
type outdatedHost struct{ *fakeSandboxHost }

func (outdatedHost) ListCache(context.Context) ([]storage.CacheItem, error) {
	return nil, fmt.Errorf("%w worker-of-old, which is of an older release than the server", localapi.ErrSandboxWorkerOutdated)
}

// partialHost is a host that deletes the unused items of its cache, and
// fails on one of them.
type partialHost struct{ *fakeSandboxHost }

func (h partialHost) DeleteUnusedCache(ctx context.Context) ([]storage.CacheItem, error) {
	deleted, _ := h.fakeSandboxHost.DeleteUnusedCache(ctx)
	return deleted, errors.New("delete the image alpine: permission denied")
}

// Only an admin sees the images and the agent CLIs of a host, with the
// sandboxes that need each image, and deletes them. A deletion takes the ID
// of one item, or unused=true, and deletes nothing for a request with both,
// neither, or unused=false. An unknown ID is not found, and an image that a
// sandbox needs is refused with the sandbox. The audit log has each deletion
// with what it deleted, as partial when others failed to go, and with the
// request alone when the answer of the worker was lost. A worker of an older
// release asks for an upgrade.
func TestSandboxes_Cache(t *testing.T) {
	t.Parallel()
	lastUsed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	claude := storage.CacheItem{ID: "sha256:ccc", Kind: storage.CacheCLI, Names: []string{"claude 2.1.0"}, Size: 200 << 20, LastUsed: lastUsed}
	host := newFakeSandboxHost()
	host.cache = []storage.CacheItem{
		{
			ID: "sha256:aaa", Kind: storage.CacheImage, Names: []string{"node:26"}, Size: 300 << 20, LastUsed: lastUsed,
			NeededBy: []storage.CacheNeed{{Namespace: storage.Namespace{Name: "default"}}, {Namespace: storage.Namespace{Name: "default"}, Name: "dev"}},
		},
		{ID: "sha256:bbb", Kind: storage.CacheImage, Size: 8 << 20, LastUsed: lastUsed},
		claude,
	}
	gpu := newFakeSandboxHost()
	gpu.cache = []storage.CacheItem{claude}
	partial := partialHost{newFakeSandboxHost()}
	partial.cache = []storage.CacheItem{claude}
	workers := fakeWorkerSandboxes{host: map[string]localapi.SandboxHost{
		"gpu": gpu, "partial": partial, "lost": lostAnswerHost{newFakeSandboxHost()}, "old": outdatedHost{newFakeSandboxHost()},
	}}
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(func(cfg *config.Config) { cfg.Server.Audit.Enabled = true }),
		test.WithServerOptions(frontend.WithSandboxHost(host), frontend.WithAPIOption(localapi.WithWorkerSandboxes(workers))))
	admin := getAdminToken(t, server)
	manager := createAPIKeyForRole(t, server, admin, "manager", api.UserRoleManager)

	server.Client().Get("/api/v1/sandboxes/cache").WithBearerToken(manager).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete("/api/v1/sandboxes/cache?unused=true").WithBearerToken(manager).ExpectStatus(http.StatusForbidden).Send(t)

	var list api.SandboxCacheResponse
	server.Client().Get("/api/v1/sandboxes/cache").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &list)
	none := []api.SandboxCacheNeed{}
	assert.Equal(t, []api.SandboxCacheItem{
		{
			Id: "sha256:aaa", Kind: api.SandboxCacheKindImage, Names: []string{"node:26"}, Size: 300 << 20, LastUsed: lastUsed,
			NeededBy: []api.SandboxCacheNeed{{Namespace: "default"}, {Namespace: "default", Name: new("dev")}},
		},
		{Id: "sha256:bbb", Kind: api.SandboxCacheKindImage, Names: []string{}, Size: 8 << 20, LastUsed: lastUsed, NeededBy: none},
		{Id: "sha256:ccc", Kind: api.SandboxCacheKindCli, Names: []string{"claude 2.1.0"}, Size: 200 << 20, LastUsed: lastUsed, NeededBy: none},
	}, list.Items)

	deleteCache := func(query string, status int) string {
		return server.Client().Delete("/api/v1/sandboxes/cache" + query).WithBearerToken(admin).ExpectStatus(status).Send(t).Body
	}
	for _, query := range []string{"", "?id=sha256:bbb&unused=true", "?unused=false", "?id=sha256:bbb&unused=false"} {
		deleteCache(query, http.StatusBadRequest)
	}
	assert.Contains(t, deleteCache("?id=sha256:ddd", http.StatusNotFound), "no image or agent CLI has the ID sha256:ddd")
	assert.Contains(t, deleteCache("?id=sha256:aaa", http.StatusConflict), "in use by the sandbox dev of namespace default")
	assert.Empty(t, host.done())

	var deleted api.SandboxCacheDeleteResponse
	require.NoError(t, json.Unmarshal([]byte(deleteCache("?id=sha256:bbb", http.StatusOK)), &deleted))
	assert.Equal(t, list.Items[1:2], deleted.Deleted)
	require.NoError(t, json.Unmarshal([]byte(deleteCache("?unused=true", http.StatusOK)), &deleted))
	assert.Equal(t, list.Items[2:], deleted.Deleted)
	assert.Equal(t, []string{"delete cache sha256:bbb", "delete unused cache"}, host.done())

	deleteCache("?unused=true&host=gpu", http.StatusOK)
	assert.Equal(t, []string{"delete unused cache"}, gpu.done())
	assert.Contains(t, deleteCache("?unused=true&host=partial", http.StatusInternalServerError),
		"Dagu deleted 1 of the unused items, and failed to delete the others: delete the image alpine: permission denied")
	deleteCache("?id=sha256:aaa&host=lost", http.StatusBadGateway)
	resp := server.Client().Get("/api/v1/sandboxes/cache?host=old").WithBearerToken(admin).ExpectStatus(http.StatusNotImplemented).Send(t)
	assert.Contains(t, resp.Body, "upgrade the worker worker-of-old, which is of an older release than the server")

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=sandbox").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	type details struct {
		ID                    string
		Unused                bool
		Deleted               []api.SandboxCacheItem
		Host, Worker, Outcome string
	}
	var audited []details
	for _, entry := range logs.Entries {
		require.Equal(t, "sandbox_cache_delete", entry.Action)
		var d details
		require.NotNil(t, entry.Details)
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &d))
		audited = append(audited, d)
	}
	assert.ElementsMatch(t, []details{
		{ID: "sha256:bbb", Deleted: list.Items[1:2]},
		{Unused: true, Deleted: list.Items[2:]},
		{Unused: true, Deleted: list.Items[2:], Host: "gpu", Worker: "worker-of-gpu"},
		{Unused: true, Deleted: list.Items[2:], Host: "partial", Worker: "worker-of-partial", Outcome: "partial"},
		{ID: "sha256:aaa", Host: "lost", Worker: "worker-of-lost", Outcome: "unknown"},
	}, audited)
}

// The hosts list the host of the server first, then those of workers, and
// a host of workers that share the folder of the server is the server's.
// The sandboxes of a worker take the namespaces of the server: one deleted
// there shows as deleted, and one that only the registry of the host of the
// worker holds shows by its ID, only to a caller who sees every namespace,
// and is never called deleted. Stops and deletions on a worker keep the
// error of the worker, and the audit log names the host and the worker. A
// worker that does not answer, a host whose workers are not connected, an
// answer that is lost, and a host that no worker reports each fail as
// such. The audit log has a deletion whose answer was lost, whose outcome
// is unknown. A stop that the sandbox agreed to answers 202 when the answer
// of its end is lost or does not come within the wait.
func TestSandboxes_Workers(t *testing.T) {
	t.Parallel()
	server := newFakeSandboxHost()
	worker := newFakeSandboxHost()
	workers := fakeWorkerSandboxes{
		hosts: []localapi.WorkerSandboxHost{
			{ID: serverHostID, Name: "server", Ready: true, Connected: true, Workers: []string{"local-1"}},
			{ID: "gpu", Name: "gpu-1", Ready: true, Connected: true, Workers: []string{"gpu-1@100", "gpu-1@101"}},
			{ID: "silent", Name: "silent-1", Workers: []string{"silent-1"}},
		},
		host: map[string]localapi.SandboxHost{"gpu": worker, "lost": lostAnswerHost{newFakeSandboxHost(
			storage.Info{Namespace: storage.Namespace{Name: "default"}, Name: "dev"},
		)}},
	}
	srv, admin := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Server.Audit.Enabled = true
	}, test.WithServerOptions(frontend.WithSandboxHost(server), frontend.WithAPIOption(localapi.WithWorkerSandboxes(workers)),
		frontend.WithAPIOption(localapi.WithSandboxEndWaitForTest(50*time.Millisecond))))
	registered, err := namespaceregistry.New(srv.Config.Paths.DataDir).Get(srv.Context, "payments")
	require.NoError(t, err)
	payments := storage.Namespace{ID: registered.ID, Name: registered.Name}
	deleted := storage.Namespace{ID: uuid.NewString(), Name: "ops", Remote: true}
	hostOnly := storage.Namespace{ID: uuid.NewString(), Name: "lab"}
	worker.sandboxes = []storage.Info{
		{Namespace: payments, Name: "dev"},
		{Namespace: payments, Name: "busy"},
		{Namespace: payments, Name: "slow"},
		{Namespace: deleted, Name: "dev"},
		{Namespace: hostOnly, Name: "dev"},
	}
	viewer := createAPIKey(t, srv, admin, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})).Key
	operator := createAPIKey(t, srv, admin, newNamespaceAPIKeyRequest("payments-operator",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator})).Key

	var hosts api.SandboxHostsResponse
	srv.Client().Get("/api/v1/sandboxes/hosts").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &hosts)
	name, err := os.Hostname()
	require.NoError(t, err)
	ready, silent := true, false
	assert.Equal(t, []api.SandboxHost{
		{Id: serverHostID, Name: name, Server: true, Connected: true, Workers: []string{"local-1"}},
		{Id: "gpu", Name: "gpu-1", Ready: &ready, Connected: true, Workers: []string{"gpu-1@100", "gpu-1@101"}},
		{Id: "silent", Name: "silent-1", Ready: &silent, Workers: []string{"silent-1"}},
	}, hosts.Hosts)

	list := func(token string) []string {
		var resp api.SandboxesResponse
		srv.Client().Get("/api/v1/sandboxes?host=gpu").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &resp)
		var out []string
		for _, s := range resp.Sandboxes {
			name := s.Namespace + "/" + s.Name
			switch {
			case s.DeletedNamespaceId != nil:
				name += " of the deleted namespace " + *s.DeletedNamespaceId
			case s.HostNamespaceId != nil:
				name += " of the namespace of the host " + *s.HostNamespaceId
			}
			out = append(out, name)
		}
		return out
	}
	assert.Equal(t, []string{
		"lab/dev of the namespace of the host " + hostOnly.ID,
		"ops/dev of the deleted namespace " + deleted.ID,
		"payments/busy",
		"payments/dev",
		"payments/slow",
	}, list(admin))
	assert.Equal(t, []string{"payments/busy", "payments/dev", "payments/slow"}, list(viewer))

	resp := srv.Client().Post("/api/v1/sandboxes/payments/busy/stop?host=gpu", nil).WithBearerToken(operator).ExpectStatus(http.StatusConflict).Send(t)
	assert.Contains(t, resp.Body, "a step of etl runs in it")
	srv.Client().Post("/api/v1/sandboxes/payments/dev/stop?host=gpu", nil).WithBearerToken(operator).ExpectStatus(http.StatusNoContent).Send(t)
	srv.Client().Post("/api/v1/sandboxes/"+hostOnly.ID+"/dev/stop?host=gpu", nil).WithBearerToken(operator).ExpectStatus(http.StatusNotFound).Send(t)
	srv.Client().Delete("/api/v1/sandboxes/" + hostOnly.ID + "/dev?host=gpu").WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	srv.Client().Post("/api/v1/sandboxes/payments/slow/stop?host=gpu", nil).WithBearerToken(operator).ExpectStatus(http.StatusAccepted).Send(t)
	assert.Equal(t, []string{
		"stop " + namespaceKey(payments) + "/dev", "delete " + namespaceKey(hostOnly) + "/dev", "stop " + namespaceKey(payments) + "/slow",
	}, worker.done())
	assert.Empty(t, server.done())

	srv.Client().Get("/api/v1/sandboxes?host=silent").WithBearerToken(admin).ExpectStatus(http.StatusGatewayTimeout).Send(t)
	srv.Client().Get("/api/v1/sandboxes/check?host=silent").WithBearerToken(admin).ExpectStatus(http.StatusGatewayTimeout).Send(t)
	srv.Client().Get("/api/v1/sandboxes?host=offline").WithBearerToken(admin).ExpectStatus(http.StatusServiceUnavailable).Send(t)
	srv.Client().Delete("/api/v1/sandboxes/default/dev?host=lost").WithBearerToken(admin).ExpectStatus(http.StatusBadGateway).Send(t)
	srv.Client().Post("/api/v1/sandboxes/default/dev/stop?host=lost", nil).WithBearerToken(admin).ExpectStatus(http.StatusAccepted).Send(t)
	srv.Client().Get("/api/v1/sandboxes?host=gone").WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)

	var logs api.AuditLogsResponse
	srv.Client().Get("/api/v1/audit?category=sandbox").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	var audited []string
	for _, entry := range logs.Entries {
		var details struct {
			Sandbox, Host, Worker, Outcome string
		}
		require.NotNil(t, entry.Details)
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &details))
		audited = append(audited, strings.TrimSpace(entry.Action+" "+details.Sandbox+" on "+details.Host+" by "+details.Worker+" "+details.Outcome))
	}
	assert.ElementsMatch(t, []string{
		"sandbox_stop dev on gpu by worker-of-gpu",
		"sandbox_delete dev on gpu by worker-of-gpu",
		"sandbox_stop slow on gpu by worker-of-gpu",
		"sandbox_delete dev on lost by worker-of-lost unknown",
		"sandbox_stop dev on lost by worker-of-lost",
	}, audited)
}

// While the workers of some coordinators cannot be read, the hosts list
// those of the others, and say that the rest are missing.
func TestSandboxes_WorkersUnread(t *testing.T) {
	t.Parallel()
	workers := fakeWorkerSandboxes{
		hosts:  []localapi.WorkerSandboxHost{{ID: "gpu", Name: "gpu-1", Ready: true, Connected: true, Workers: []string{"gpu-1"}}},
		unread: errors.New("a coordinator did not list its workers"),
	}
	server := setupBuiltinAuthServerWith(t,
		test.WithServerOptions(frontend.WithSandboxHost(newFakeSandboxHost()), frontend.WithAPIOption(localapi.WithWorkerSandboxes(workers))))

	var hosts api.SandboxHostsResponse
	server.Client().Get("/api/v1/sandboxes/hosts").WithBearerToken(getAdminToken(t, server)).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &hosts)
	require.Len(t, hosts.Hosts, 2)
	assert.True(t, hosts.Hosts[0].Server)
	assert.Equal(t, "gpu", hosts.Hosts[1].Id)
	assert.Equal(t, new("a coordinator did not list its workers"), hosts.WorkersError)
}
