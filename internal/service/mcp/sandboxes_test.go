// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	daguapi "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	frontendapi "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
)

// sandboxHostStub has the sandboxes called names, of which busy is in use,
// and slow agrees to a stop or a deletion that ends a minute later, and
// records the stops and deletions. One that stalls lists nothing until its
// caller gives up. The MCP tools have no sign-ins, so it has no methods of
// them.
type sandboxHostStub struct {
	frontendapi.SandboxHost
	names   []string
	listErr error
	stalls  bool
	need    *sandbox.HostError
	actions []string
}

func (h *sandboxHostStub) ID() (string, error) { return "server-id", nil }

func (h *sandboxHostStub) List(ctx context.Context) ([]storage.Info, error) {
	if h.stalls {
		<-ctx.Done()
		return nil, frontendapi.ErrSandboxAnswerLost
	}
	if h.listErr != nil {
		return nil, h.listErr
	}
	var infos []storage.Info
	for _, name := range h.names {
		infos = append(infos, storage.Info{Name: name, Namespace: storage.Namespace{Name: "default"}})
	}
	return infos, nil
}

func (h *sandboxHostStub) Stop(_ context.Context, _ storage.Namespace, name string) (client.Ending, error) {
	return h.act("stop", name)
}

func (h *sandboxHostStub) Delete(_ context.Context, _ storage.Namespace, name string) (client.Ending, error) {
	return h.act("delete", name)
}

func (h *sandboxHostStub) act(action, name string) (client.Ending, error) {
	switch {
	case !slices.Contains(h.names, name):
		return nil, storage.ErrNotFound
	case name == "busy":
		return nil, fmt.Errorf("%w: a step of etl runs in it", client.ErrInUse)
	}
	h.actions = append(h.actions, action+" "+name)
	end := time.Now()
	if name == "slow" {
		// Past the wait of the API.
		end = end.Add(time.Minute)
	}
	return endingStub{at: end}, nil
}

// endingStub is an end that comes at at.
type endingStub struct{ at time.Time }

func (e endingStub) Wait(ctx context.Context) error {
	select {
	case <-time.After(time.Until(e.at)):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *sandboxHostStub) Check(context.Context) error {
	if h.need != nil {
		return h.need
	}
	return nil
}

func (h *sandboxHostStub) Unsupported() error { return nil }

func (h *sandboxHostStub) Limits() (storage.Limits, error) { return storage.Limits{}, nil }

func (h *sandboxHostStub) Defaults() (storage.Defaults, error) { return storage.Defaults{}, nil }

// Settings returns settings whose default image is node:26.
func (h *sandboxHostStub) Settings(context.Context) (storage.SettingsReport, error) {
	return storage.SettingsReport{DefaultImage: storage.Setting[string]{Value: "node:26", BuiltIn: "node:26"}}, nil
}

type workerHostStub struct {
	frontendapi.WorkerSandboxHost
	host *sandboxHostStub
}

type workerSandboxesStub []workerHostStub

func (w workerSandboxesStub) Hosts(context.Context) ([]frontendapi.WorkerSandboxHost, error) {
	var hosts []frontendapi.WorkerSandboxHost
	for _, h := range w {
		hosts = append(hosts, h.WorkerSandboxHost)
	}
	return hosts, nil
}

func (w workerSandboxesStub) Host(_ context.Context, id string) (frontendapi.SandboxHost, string, error) {
	for _, h := range w {
		if h.ID == id {
			return h.host, h.Workers[0], nil
		}
	}
	return nil, "", frontendapi.ErrSandboxHostNotFound
}

// newSandboxService returns a service whose API serves the default namespace.
func newSandboxService(t *testing.T, opts ...frontendapi.APIOption) *Service {
	t.Helper()
	cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}}
	opts = append(opts, withDefaultNamespace(t))
	return &Service{api: frontendapi.New(nil, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil, opts...)}
}

func workerHost(id string, ready, connected bool, host *sandboxHostStub) workerHostStub {
	return workerHostStub{host: host, WorkerSandboxHost: frontendapi.WorkerSandboxHost{
		ID: id, Name: id, Ready: ready, Connected: connected, Workers: []string{"worker-" + id},
	}}
}

// target=sandboxes shows each host with what it lacks and its settings, and
// a host that does not answer hides none of the others.
func TestReadSandboxes(t *testing.T) {
	t.Parallel()
	svc := newSandboxService(t,
		frontendapi.WithSandboxHost(&sandboxHostStub{need: &sandbox.HostError{Missing: []sandbox.Need{{What: "KVM", Fix: "sudo modprobe kvm"}}}}),
		frontendapi.WithWorkerSandboxes(workerSandboxesStub{
			workerHost("linux", true, true, &sandboxHostStub{names: []string{"dev"}}),
			workerHost("lost", true, true, &sandboxHostStub{listErr: frontendapi.ErrSandboxCallFailed}),
			workerHost("off", true, false, &sandboxHostStub{names: []string{"old"}}),
		}))

	result := callUpgrade(t, cloudUser(auth.RoleViewer), svc.readTool, map[string]any{"target": "sandboxes"})
	require.False(t, result.IsError)
	data, ok := structuredMap(t, result)["data"].(map[string]any)
	require.True(t, ok)
	hosts, ok := data["hosts"].([]sandboxHostView)
	require.True(t, ok)
	require.Len(t, hosts, 4)

	server, linux, lost, off := hosts[0], hosts[1], hosts[2], hosts[3]
	assert.True(t, server.Server)
	assert.Empty(t, server.ID)
	assert.Equal(t, new(false), server.CanRun)
	assert.Equal(t, []daguapi.SandboxHostNeed{{What: "KVM", Fix: new("sudo modprobe kvm")}}, server.Missing)
	assert.Equal(t, []daguapi.Sandbox{}, server.Sandboxes)
	require.NotNil(t, server.Settings)
	assert.Equal(t, "node:26", server.Settings.DefaultImage.Value)

	assert.Equal(t, "linux", linux.ID)
	assert.Equal(t, new(true), linux.CanRun)
	assert.Equal(t, []daguapi.SandboxHostNeed{}, linux.Missing)
	require.Len(t, linux.Sandboxes, 1)
	assert.Equal(t, "dev", linux.Sandboxes[0].Name)
	require.NotNil(t, linux.Settings)

	assert.Nil(t, lost.Sandboxes)
	assert.Equal(t, frontendapi.ErrSandboxCallFailed.Error(), lost.Error)
	assert.Nil(t, off.Sandboxes)
	assert.Nil(t, off.Settings)
	assert.NotEmpty(t, off.Error)
}

// A host where Dagu never starts a sandbox has no settings to show.
func TestReadSandboxesUnsupported(t *testing.T) {
	t.Parallel()
	svc := newSandboxService(t, frontendapi.WithSandboxHost(&sandboxHostStub{need: &sandbox.HostError{Unsupported: true}}))
	data, err := svc.listSandboxes(t.Context())
	require.NoError(t, err)
	hosts, ok := data["hosts"].([]sandboxHostView)
	require.True(t, ok)
	require.Len(t, hosts, 1)
	assert.Equal(t, new(false), hosts[0].CanRun)
	assert.Nil(t, hosts[0].Settings)
	assert.Empty(t, hosts[0].Error)
}

// A worker that takes the call and never answers holds the read no longer
// than its own share of it.
func TestReadSandboxesStalledWorker(t *testing.T) {
	t.Parallel()
	svc := newSandboxService(t,
		frontendapi.WithSandboxHost(&sandboxHostStub{names: []string{"dev"}}),
		frontendapi.WithWorkerSandboxes(workerSandboxesStub{workerHost("stalled", true, true, &sandboxHostStub{stalls: true})}))
	synctest.Test(t, func(t *testing.T) {
		data, err := svc.listSandboxes(context.Background())
		require.NoError(t, err)
		hosts, ok := data["hosts"].([]sandboxHostView)
		require.True(t, ok)
		require.Len(t, hosts, 2)
		assert.Len(t, hosts[0].Sandboxes, 1)
		assert.Equal(t, frontendapi.ErrSandboxAnswerLost.Error(), hosts[1].Error)
	})
}

func TestSandboxActions(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		role   auth.Role
		args   map[string]any
		code   string
		server []string
		worker []string
	}{
		"Stop":          {role: auth.RoleOperator, args: map[string]any{"action": "stop_sandbox", "name": "dev"}, server: []string{"stop dev"}},
		"Delete":        {role: auth.RoleAdmin, args: map[string]any{"action": "delete_sandbox", "name": "dev"}, server: []string{"delete dev"}},
		"WorkerHost":    {role: auth.RoleAdmin, args: map[string]any{"action": "delete_sandbox", "name": "dev", "host": "linux"}, worker: []string{"delete dev"}},
		"ViewerStop":    {role: auth.RoleViewer, args: map[string]any{"action": "stop_sandbox", "name": "dev"}, code: executeErrorUnauthorized},
		"NonAdmin":      {role: auth.RoleManager, args: map[string]any{"action": "delete_sandbox", "name": "dev"}, code: executeErrorUnauthorized},
		"InUse":         {role: auth.RoleAdmin, args: map[string]any{"action": "delete_sandbox", "name": "busy"}, code: executeErrorConflict},
		"Missing":       {role: auth.RoleAdmin, args: map[string]any{"action": "stop_sandbox", "name": "gone"}, code: executeErrorResourceNotFound},
		"NoHost":        {role: auth.RoleAdmin, args: map[string]any{"action": "stop_sandbox", "name": "dev", "host": "gone"}, code: executeErrorResourceNotFound},
		"NoName":        {role: auth.RoleAdmin, args: map[string]any{"action": "delete_sandbox"}, code: executeErrorInvalidToolInput},
		"OtherField":    {role: auth.RoleAdmin, args: map[string]any{"action": "delete_sandbox", "name": "dev", "dagRunId": "r1"}, code: executeErrorInvalidToolInput},
		"HostElsewhere": {role: auth.RoleAdmin, args: map[string]any{"action": "start", "name": "etl", "host": "linux"}, code: executeErrorInvalidToolInput},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := &sandboxHostStub{names: []string{"dev", "busy"}}
			worker := &sandboxHostStub{names: []string{"dev"}}
			svc := newSandboxService(t, frontendapi.WithSandboxHost(server),
				frontendapi.WithWorkerSandboxes(workerSandboxesStub{workerHost("linux", true, true, worker)}))

			result := callUpgrade(t, cloudUser(tc.role), svc.executeTool, tc.args)

			output := structuredMap(t, result)
			assert.Equal(t, tc.code != "", result.IsError)
			if tc.code != "" {
				assert.Equal(t, tc.code, output["code"])
				assert.NotContains(t, output, "dagName")
			}
			assert.Equal(t, tc.server, server.actions)
			assert.Equal(t, tc.worker, worker.actions)
			if tc.code == "" {
				assert.Equal(t, true, output["ended"])
			}
		})
	}
}

// A stop or a deletion that goes on past the wait of the API says so.
func TestSandboxActionsGoOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := newSandboxService(t, frontendapi.WithSandboxHost(&sandboxHostStub{names: []string{"slow"}}))
		for _, action := range []string{"stop_sandbox", "delete_sandbox"} {
			result := callUpgrade(t, cloudUser(auth.RoleAdmin), svc.executeTool, map[string]any{"action": action, "name": "slow"})
			require.False(t, result.IsError)
			assert.Equal(t, false, structuredMap(t, result)["ended"], action)
		}
		// The ends come a minute later, and the server waits for them.
		time.Sleep(time.Minute)
	})
}

// A server that keeps no sandboxes, such as an embedded one, says so.
func TestSandboxesNotManaged(t *testing.T) {
	t.Parallel()
	svc := newSandboxService(t)
	ctx := cloudUser(auth.RoleAdmin)

	read := callUpgrade(t, ctx, svc.readTool, map[string]any{"target": "sandboxes"})
	assert.Equal(t, readErrorResourceNotFound, structuredMap(t, read)["code"])
	stop := callUpgrade(t, ctx, svc.executeTool, map[string]any{"action": "stop_sandbox", "name": "dev"})
	assert.Equal(t, executeErrorResourceNotFound, structuredMap(t, stop)["code"])
}
