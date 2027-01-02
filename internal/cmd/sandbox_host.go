// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/platform"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/service/frontend"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/terminal"
	"github.com/dagucloud/dagu/v3/internal/service/worker"
)

// sandboxHost gives the server the named sandboxes of this host, which the
// commands of dagu sandbox manage too.
type sandboxHost struct {
	host storage.Host
	// sources tells where the configuration of this process found each
	// setting of the host that it sets, as config.Config.Sources does.
	sources map[string]config.ValueSource
}

var _ frontend.SandboxHost = sandboxHost{}

func (h sandboxHost) ID() (string, error) { return h.host.ID() }

func (h sandboxHost) List(ctx context.Context) ([]storage.Info, error) {
	return storage.List(ctx, h.host)
}

func (h sandboxHost) Stop(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	return client.Stop(ctx, h.host, ns, name)
}

func (h sandboxHost) Delete(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	return client.Delete(ctx, h.host, ns, name)
}

func (h sandboxHost) Check(context.Context) error { return client.Check(h.host) }

func (sandboxHost) Unsupported() error { return platform.Unsupported() }

func (h sandboxHost) Limits() (storage.Limits, error) { return h.host.Limits() }

func (h sandboxHost) Defaults() (storage.Defaults, error) { return h.host.Defaults() }

func (h sandboxHost) Settings(ctx context.Context) (storage.SettingsReport, error) {
	return storage.ReportSettings(ctx, h.host, h.sources)
}

func (h sandboxHost) SetSettings(ctx context.Context, set storage.HostSettings) (storage.SettingsReport, error) {
	if err := h.host.SetSettings(set); err != nil {
		return storage.SettingsReport{}, err
	}
	return h.Settings(ctx)
}

func (h sandboxHost) ListCache(ctx context.Context) ([]storage.CacheItem, error) {
	return storage.ListCache(ctx, h.host)
}

func (h sandboxHost) DeleteCache(ctx context.Context, id string) (storage.CacheItem, error) {
	return storage.DeleteCache(ctx, h.host, id)
}

func (h sandboxHost) DeleteUnusedCache(ctx context.Context) ([]storage.CacheItem, error) {
	return storage.DeleteUnusedCache(ctx, h.host)
}

func (h sandboxHost) SignIns(_ context.Context, ns storage.Namespace) ([]storage.SignIn, error) {
	return storage.SignIns(h.host, ns)
}

func (h sandboxHost) SignOut(ctx context.Context, ns storage.Namespace, cli string) error {
	return storage.SignOut(ctx, h.host, ns, cli)
}

func (h sandboxHost) OpenShell(ctx context.Context, ns namespace.Namespace, name, image string, log io.Writer) (terminal.Sandbox, error) {
	sb, err := openShell(ctx, h.host, storage.NamespaceOf(ns), name, image, log)
	if err != nil {
		return nil, err
	}
	return terminalSandbox{sb}, nil
}

func (h sandboxHost) OpenSignIn(ctx context.Context, ns namespace.Namespace, cli string, log io.Writer) (terminal.Sandbox, error) {
	sb, err := sandboxstep.OpenSignIn(ctx, h.host, sandboxstep.SignInRequest{Namespace: storage.NamespaceOf(ns), CLI: cli, Log: log})
	if err != nil {
		return nil, err
	}
	return terminalSandbox{sb}, nil
}

// openShell opens the sandbox called name of ns on host for the shells of
// terminals.
func openShell(ctx context.Context, host storage.Host, ns storage.Namespace, name, image string, log io.Writer) (worker.TerminalSandbox, error) {
	sb, err := sandboxstep.OpenShell(ctx, host, client.ShellRequest{Namespace: ns, Name: name, Image: image, Log: log})
	if err != nil {
		return nil, err
	}
	return shellSandbox{sb}, nil
}

// shellSandbox runs the shell of root in a named sandbox of this host.
type shellSandbox struct {
	*sandboxstep.ShellSandbox
}

func (b shellSandbox) Command(ctx context.Context, vars []string) (*guest.Cmd, error) {
	return b.Shell(ctx, vars)
}

// terminalSandbox runs the command of a terminal of the server in a sandbox
// of this host: a shell, or a sign-in.
type terminalSandbox struct {
	worker.TerminalSandbox
}

func (b terminalSandbox) StartShell(ctx context.Context, vars []string, size guest.TerminalSize, stdin io.Reader, stdout io.Writer) (terminal.Shell, error) {
	cmd, err := b.Command(ctx, vars)
	if err != nil {
		return nil, err
	}
	cmd.Terminal = &size
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// sandboxHostName returns the ID of the folder of the sandboxes of host, and
// what people know the host by: workerID, the ID that its worker was given,
// or else the name of the machine.
func sandboxHostName(host storage.Host, workerID string) (id, name string, err error) {
	if id, err = host.ID(); err != nil {
		return "", "", fmt.Errorf("read the ID of the sandboxes of the host: %w", err)
	}
	if workerID != "" {
		return id, workerID, nil
	}
	if name, err = os.Hostname(); err != nil {
		return "", "", fmt.Errorf("read the name of the host: %w", err)
	}
	return id, name, nil
}

// workerSandboxHost gives a worker the named sandboxes of its host, which
// the server manages through the worker.
type workerSandboxHost struct {
	sandboxHost
	// registry is the namespace registry of this host.
	registry namespace.Registry
}

var _ worker.SandboxHost = workerSandboxHost{}

func (h workerSandboxHost) OpenShell(ctx context.Context, ns storage.Namespace, name, image string, log io.Writer) (worker.TerminalSandbox, error) {
	ns, err := sandboxstep.WorkerNamespace(ctx, ns, h.registry)
	if err != nil {
		return nil, err
	}
	return openShell(ctx, h.host, ns, name, image, log)
}

func (h workerSandboxHost) OpenSignIn(ctx context.Context, ns storage.Namespace, cli string, log io.Writer) (worker.TerminalSandbox, error) {
	sb, err := sandboxstep.OpenSignIn(ctx, h.host, sandboxstep.SignInRequest{Namespace: ns, CLI: cli, Log: log})
	if err != nil {
		return nil, err
	}
	return sb, nil
}
