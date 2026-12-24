// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandboxstep

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/docker"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
)

// A sandbox that asks for more memory than the host allows fails the step,
// and the error names both sizes.
func TestOpenRefusesMemory(t *testing.T) {
	ctx := config.WithConfig(context.Background(), &config.Config{
		SandboxEnabled: true,
		Sandbox:        config.SandboxConfig{MaxMemory: 2 << 30},
	})
	step := ir.Step{Name: "build", Sandbox: &ir.Sandbox{Image: "alpine", CPUs: 1, Memory: 4 << 30, Disk: 1 << 30}}
	ctx = runtime.NewContext(ctx, &ir.DAG{Name: "memory"}, "run-1", "")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

	_, err := Open(ctx, io.Discard)
	require.EqualError(t, err, "the sandbox asks for 4GiB of memory, over the 2GiB of sandbox.max_memory of this host")
}

// The variables of the step replace those of the image, and IS_SANDBOX
// replaces both, so that each name has one entry.
func TestCommandEnv(t *testing.T) {
	env := commandEnv(
		[]string{"PATH=/usr/bin", "HOME=/root", "LANG=C", "PATH=/bin"},
		map[string]string{"PATH": "/opt/bin", "B": "2", "A": "1", "IS_SANDBOX": "0"},
	)
	assert.Equal(t, []string{"PATH=/opt/bin", "HOME=/root", "LANG=C", "A=1", "B=2", "IS_SANDBOX=1"}, env)
}

func TestLogin(t *testing.T) {
	const ref = "registry.example.com/team/tool:1"
	login := func(t *testing.T, auth *ir.AuthConfig) (image.Login, error) {
		t.Helper()
		t.Setenv("DOCKER_AUTH_CONFIG", "")
		ctx := context.Background()
		if auth != nil {
			ctx = docker.WithRegistryAuth(ctx, map[string]*ir.AuthConfig{"registry.example.com": auth})
		}
		return loginFor(ctx, ref)
	}

	t.Run("Anonymous", func(t *testing.T) {
		got, err := login(t, nil)
		require.NoError(t, err)
		assert.Equal(t, image.Login{}, got)
	})
	t.Run("Password", func(t *testing.T) {
		got, err := login(t, &ir.AuthConfig{Username: "ci", Password: "secret"})
		require.NoError(t, err)
		assert.Equal(t, image.Login{Username: "ci", Password: "secret"}, got)
	})
	t.Run("Auth", func(t *testing.T) {
		auth := base64.StdEncoding.EncodeToString([]byte("ci:se:cret"))
		got, err := login(t, &ir.AuthConfig{Auth: auth})
		require.NoError(t, err)
		assert.Equal(t, image.Login{Username: "ci", Password: "se:cret"}, got)
	})
	t.Run("DockerAuthConfig", func(t *testing.T) {
		auth := base64.StdEncoding.EncodeToString([]byte("bot:token"))
		t.Setenv("DOCKER_AUTH_CONFIG", fmt.Sprintf(`{"auths":{"registry.example.com":{"auth":%q}}}`, auth))
		got, err := loginFor(context.Background(), ref)
		require.NoError(t, err)
		assert.Equal(t, image.Login{Username: "bot", Password: "token"}, got)
	})
	t.Run("AuthWithoutPassword", func(t *testing.T) {
		_, err := login(t, &ir.AuthConfig{Auth: base64.StdEncoding.EncodeToString([]byte("ci"))})
		require.ErrorContains(t, err, "auth is not a user and a password")
	})
}

func TestMakeExcluded(t *testing.T) {
	t.Run("MakesMissingFolders", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "node_modules"), 0o750))

		require.NoError(t, makeExcluded(dir, []string{"node_modules", ".venv", "web/node_modules"}))
		for _, entry := range []string{"node_modules", ".venv", "web/node_modules"} {
			info, err := os.Stat(filepath.Join(dir, entry))
			require.NoError(t, err)
			assert.True(t, info.IsDir(), entry)
		}
	})
	t.Run("RefusesFile", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".venv"), nil, 0o600))

		err := makeExcluded(dir, []string{".venv"})
		require.ErrorContains(t, err, "is a file or a symbolic link")
	})
	t.Run("RefusesSymbolicLink", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "node_modules")))

		err := makeExcluded(dir, []string{"node_modules"})
		require.ErrorContains(t, err, "is a file or a symbolic link")
	})
	t.Run("RefusesFolderThroughSymbolicLink", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))

		require.Error(t, makeExcluded(dir, []string{"web/node_modules"}))
		_, err := os.Stat(filepath.Join(outside, "node_modules"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}

// The log names each refused destination once, and at most maxRefusals of
// them.
func TestLogRefusal(t *testing.T) {
	var log bytes.Buffer
	s := &Sandbox{log: &log, refused: map[string]bool{}}

	s.logRefusal(guest.Refusal{Host: "169.254.169.254", Port: 80, Reason: sandbox.ErrHostAddress})
	s.logRefusal(guest.Refusal{Host: "169.254.169.254", Port: 80, Reason: sandbox.ErrHostAddress})
	s.logRefusal(guest.Refusal{Host: "2001:db8::1", Port: 443, Reason: sandbox.ErrNotListed})
	assert.Equal(t, "The sandbox refused a connection to 169.254.169.254:80: "+sandbox.ErrHostAddress.Error()+"\n"+
		"The sandbox refused a connection to [2001:db8::1]:443: "+sandbox.ErrNotListed.Error()+"\n", log.String())

	for port := range maxRefusals {
		s.logRefusal(guest.Refusal{Host: "10.0.0.1", Port: port + 1, Reason: sandbox.ErrPrivateAddress})
	}
	assert.Equal(t, maxRefusals, strings.Count(log.String(), "\n"))
}
