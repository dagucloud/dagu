// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
)

func newIdentity(t *testing.T) *runtime.StepIdentity {
	t.Helper()
	dir, err := runtime.NewIdentityDir()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, dir.Remove()) })
	return &runtime.StepIdentity{
		Dir:   dir,
		Env:   map[string]string{"AWS_ROLE_ARN": "role", "AWS_REGION": ""},
		Unset: []string{"AWS_ACCESS_KEY_ID", "AWS_PROFILE", "AWS_SESSION_TOKEN"},
	}
}

// containerRequest is what a client asks the daemon to create or to execute.
type containerRequest struct {
	Env        []string
	HostConfig struct{ Mounts []mount.Mount }
}

// identityDaemon records the containers and commands it is asked to start, and
// starts none.
func identityDaemon(t *testing.T, running bool) (*Client, *[]containerRequest) {
	t.Helper()
	var requests []containerRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/images/etl/json"):
			writeDockerJSON(w, `{"Id":"etl","Config":{"Env":["PATH=/bin","AWS_PROFILE=image"]}}`)
		case strings.HasSuffix(path, "/containers/ctr/json"):
			writeDockerJSON(w, `{"Id":"ctr","State":{"Running":true},"Config":{"Env":["PATH=/bin","AWS_PROFILE=image"]}}`)
		case strings.HasSuffix(path, "/containers/create"), strings.HasSuffix(path, "/containers/ctr/exec"):
			var request containerRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
			requests = append(requests, request)
			http.Error(w, `{"message":"starts nothing"}`, http.StatusInternalServerError)
		default:
			http.Error(w, `{"message":"unexpected"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	cli := &Client{
		cfg: &Config{
			Image:     "etl",
			Pull:      ir.PullPolicyNever,
			Container: &container.Config{Env: []string{"AWS_ACCESS_KEY_ID=step", "AWS_ROLE_ARN=step", "KEPT=yes"}},
			Host:      &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeTmpfs, Target: "/scratch"}}},
		},
		cli: newFakeDaemonSDK(t, server),
	}
	if running {
		cli.containerID = "ctr"
		cli.started.Store(true)
	}
	return cli, &requests
}

// A new container can read the files but not write them, except for the login
// that a tool keeps, which never reaches the host. It gets the variables of the
// identity, and no other credentials from the step or the image.
func TestIdentityNewContainer(t *testing.T) {
	cli, requests := identityDaemon(t, false)
	id := newIdentity(t)
	cli.cfg.Identity = id
	_, err := cli.Run(t.Context(), []string{"aws"}, nil, io.Discard, io.Discard, nil)
	require.ErrorContains(t, err, "starts nothing")

	require.Len(t, *requests, 1)
	assert.Equal(t, []mount.Mount{
		{Type: mount.TypeTmpfs, Target: "/scratch"},
		{Type: mount.TypeBind, Source: id.Dir.Path(), Target: id.Dir.Path(), ReadOnly: true},
		{Type: mount.TypeTmpfs, Target: id.Dir.ConfigPath()},
	}, (*requests)[0].HostConfig.Mounts)
	assert.ElementsMatch(t, []string{"AWS_ROLE_ARN=role", "AWS_REGION=", "KEPT=yes", "AWS_PROFILE"}, (*requests)[0].Env)
	assert.Len(t, cli.cfg.Host.Mounts, 1, "the configuration stays as the step wrote it")
}

// A container that Dagu did not start for the step has no credentials for it.
func TestIdentityRefused(t *testing.T) {
	t.Run("RunningContainer", func(t *testing.T) {
		cli, requests := identityDaemon(t, true)
		cli.cfg.Identity = newIdentity(t)
		_, err := cli.Run(t.Context(), []string{"aws"}, nil, io.Discard, io.Discard, nil)
		require.ErrorIs(t, err, errIdentityRunning)
		assert.Empty(t, *requests)
	})
	t.Run("DAGContainerWithoutFiles", func(t *testing.T) {
		cli, requests := identityDaemon(t, true)
		_, err := cli.Exec(t.Context(), []string{"aws"}, nil, io.Discard, io.Discard, ExecOptions{Identity: newIdentity(t)})
		require.ErrorIs(t, err, errIdentityNotMounted)
		assert.Empty(t, *requests)
	})
	t.Run("RemoteHost", func(t *testing.T) {
		_, err := InitializeClient(t.Context(), &Config{DaemonHost: "tcp://127.0.0.1:1", Image: "etl", Identity: newIdentity(t)})
		require.ErrorIs(t, err, errIdentityRemoteHost)
	})
	t.Run("WindowsHost", func(t *testing.T) {
		require.ErrorIs(t, identityMountError("npipe:////./pipe/docker_engine", "windows"), errIdentityWindows)
		require.NoError(t, identityMountError("unix:///var/run/docker.sock", "linux"))
	})
}

// A command in a container that has the files gets the variables, whether the
// container is the DAG's or the step's own.
func TestIdentityExec(t *testing.T) {
	want := []string{"PATH=/bin", "KEPT=yes", "AWS_ROLE_ARN=role", "AWS_REGION=", "AWS_PROFILE"}
	for _, tc := range []struct {
		name string
		opts func(*Client, *runtime.StepIdentity) ExecOptions
	}{
		{name: "DAGContainer", opts: func(cli *Client, id *runtime.StepIdentity) ExecOptions {
			id.InDAGContainer = true
			cli.cfg.Identity = &runtime.StepIdentity{Dir: id.Dir}
			return ExecOptions{Identity: id}
		}},
		{name: "OwnContainer", opts: func(cli *Client, id *runtime.StepIdentity) ExecOptions {
			cli.cfg.Identity = id
			return ExecOptions{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli, requests := identityDaemon(t, true)
			_, err := cli.Exec(t.Context(), []string{"aws"}, nil, io.Discard, io.Discard, tc.opts(cli, newIdentity(t)))
			require.Error(t, err)
			require.Len(t, *requests, 1)
			assert.ElementsMatch(t, want, (*requests)[0].Env)
		})
	}
}
