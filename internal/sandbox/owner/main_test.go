// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// The tests of this package run real sandboxes; the documentation of the
// package tells how. Without DAGU_SANDBOX_TEST, they skip. With it, a host
// that cannot start a sandbox fails them.

const (
	// clientMode runs the test binary as a step's Dagu process.
	clientMode = "sandbox-test-client"
	// checkMode runs the test binary as a Dagu process that checks whether
	// its host can start a sandbox in the folder that its argument names.
	checkMode = "sandbox-test-check"
	// testIdle is how long a sandbox stays idle in these tests.
	testIdle = 3 * time.Second
	// testSaveDelay is how long a named sandbox stays idle in these tests
	// before its owner saves it.
	testSaveDelay = time.Second
)

// Images of the tests, from the mirror of Docker Hub by Google, which does
// not limit anonymous pulls as Docker Hub does.
var (
	alpine  = envOr("DAGU_SANDBOX_TEST_IMAGE", "mirror.gcr.io/library/alpine:3.22")
	busybox = envOr("DAGU_SANDBOX_TEST_IMAGE2", "mirror.gcr.io/library/busybox:1.37")
)

// host is the host of every test, which shares its images, and defaults
// are its defaults.
var (
	host     storage.Host
	defaults storage.Defaults
)

// defaultNamespace is the namespace of the named sandboxes of the tests.
var defaultNamespace = storage.Namespace{Name: "default"}

func TestMain(m *testing.M) {
	owner.SetIdleTimeout(testIdle)
	owner.SetSaveDelay(testSaveDelay)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case ownerwire.Command:
			if err := owner.Serve(os.Stdin, os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		case clientMode:
			os.Exit(clientMain())
		case checkMode:
			if err := client.Check(storage.Host{Dir: os.Args[2]}); err != nil {
				fmt.Println(err)
				os.Exit(1)
			}
			os.Exit(0)
		}
		if code, ok := sandboxProgram(os.Args[1:]); ok {
			os.Exit(code)
		}
	}
	dir, err := os.MkdirTemp("", "dagu-sandbox-test-")
	if err != nil {
		panic(err)
	}
	// The host names the open files of processes by paths without symbolic
	// links, as /private/var for /var on macOS.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		panic(err)
	}
	// The saves of these tests stay far below the disk limit, so that Dagu
	// deletes no sandbox for space while a test still needs it.
	host = storage.Host{Dir: dir, Configured: storage.HostSettings{
		MaxMemory: new(int64(8 << 30)), MaxDisk: new(int64(16 << 30)), KeepUnused: new(time.Hour), DefaultImage: new(alpine),
	}}
	if defaults, err = host.Defaults(); err != nil {
		panic(err)
	}
	code := m.Run()
	// Owners end once their sandboxes are idle.
	if err := awaitNoOwner(dir, 2*time.Minute); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func envOr(name, value string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return value
}

// requireHost skips the test unless DAGU_SANDBOX_TEST is set, and fails it
// when the host cannot start a sandbox.
func requireHost(t *testing.T) {
	t.Helper()
	if os.Getenv("DAGU_SANDBOX_TEST") == "" {
		t.Skip("set DAGU_SANDBOX_TEST to run real sandboxes")
	}
	require.NoError(t, client.Check(host))
}

// named returns the request of a step for the sandbox name, with less
// memory and disk than the defaults.
func named(name string) client.Request {
	return client.Request{
		Namespace: defaultNamespace,
		Sandbox:   ir.Sandbox{Name: name, Image: alpine, CPUs: 2, Memory: 1 << 30, Disk: 256 << 20},
		Defaults:  defaults,
		Log:       io.Discard,
	}
}

// namedDir returns the folder of the sandbox name of the namespace default.
func namedDir(name string) string {
	return filepath.Join(host.Dir, "named", "default", name)
}

func open(t *testing.T, req client.Request) *client.Sandbox {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := client.Open(ctx, host, req)
	require.NoError(t, err)
	return sb
}

// writable returns the shares of paths that a command can change.
func writable(paths []string) []client.Share {
	shares := make([]client.Share, len(paths))
	for i, path := range paths {
		shares[i] = client.Share{Path: path}
	}
	return shares
}

// sh runs script with /bin/sh in sb, and returns its output.
func sh(t *testing.T, sb *client.Sandbox, script string, shares ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd, err := sb.Command(ctx, client.Access{Shares: writable(shares)}, "/bin/sh", "-c", script)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	cmd.Env, cmd.Dir = sb.Env(), "/"
	if len(shares) > 0 {
		cmd.Dir = shares[0]
	}
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return out.String(), err
}

// mustSh runs script, which must succeed, and returns its output without
// the final newline.
func mustSh(t *testing.T, sb *client.Sandbox, script string, shares ...string) string {
	t.Helper()
	out, err := sh(t, sb, script, shares...)
	require.NoError(t, err, out)
	return strings.TrimSuffix(out, "\n")
}

// eventually waits until cond holds, for up to timeout.
func eventually(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("after %s: %s", timeout, what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func awaitNoOwner(dir string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var left []int
		for _, pid := range processes(ownerwire.Command) {
			if opensIn(pid, dir) {
				left = append(left, pid)
			}
		}
		if len(left) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("owners %v still run after %s", left, timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// clientConfig is the configuration of a test binary in clientMode.
type clientConfig struct {
	Host    storage.Host
	Request client.Request
	Script  string
}

// startClient runs the test binary as a step's Dagu process that runs
// script in the sandbox of req on h, and returns once the script printed
// its first line.
func startClient(t *testing.T, h storage.Host, req client.Request, script string) *exec.Cmd {
	t.Helper()
	req.Log = nil
	config, err := json.Marshal(clientConfig{Host: h, Request: req, Script: script})
	require.NoError(t, err)
	cmd := exec.Command(os.Args[0], clientMode)
	cmd.Stdin = bytes.NewReader(config)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err, "the client printed nothing")
	require.NotEmpty(t, strings.TrimSpace(line))
	return cmd
}

func clientMain() int {
	var c clientConfig
	if err := json.NewDecoder(os.Stdin).Decode(&c); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	c.Request.Log = os.Stderr
	ctx := context.Background()
	sb, err := client.Open(ctx, c.Host, c.Request)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer func() { _ = sb.Close() }()
	cmd, err := sb.Command(ctx, client.Access{}, "/bin/sh", "-c", c.Script)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = sb.Env(), "/", os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*guest.ExitError](err); ok {
			return exit.Code
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}

// kill9 kills the process pid with SIGKILL.
func kill9(t *testing.T, pid int) {
	t.Helper()
	require.NoError(t, syscall.Kill(pid, syscall.SIGKILL))
}
