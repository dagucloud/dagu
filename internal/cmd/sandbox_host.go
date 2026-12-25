// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/terminal"
	"github.com/dagucloud/dagu/v2/internal/service/worker"
)

// sandboxHost gives the server the named sandboxes of this host, which the
// commands of dagu sandbox manage too.
type sandboxHost struct {
	host owner.Host
}

var _ frontend.SandboxHost = sandboxHost{}

func (h sandboxHost) ID() (string, error) { return h.host.ID() }

func (h sandboxHost) List(ctx context.Context) ([]owner.Info, error) {
	return owner.List(ctx, h.host)
}

func (h sandboxHost) Stop(ctx context.Context, ns owner.Namespace, name string) error {
	return owner.Stop(ctx, h.host, ns, name)
}

func (h sandboxHost) Delete(ctx context.Context, ns owner.Namespace, name string) error {
	return owner.Delete(ctx, h.host, ns, name)
}

func (h sandboxHost) Check(context.Context) error { return owner.Check(h.host) }

func (sandboxHost) Unsupported() error { return owner.Unsupported() }

func (h sandboxHost) OpenShell(ctx context.Context, ns namespace.Namespace, name, image string, log io.Writer) (terminal.Sandbox, error) {
	sb, err := sandboxstep.OpenShell(ctx, h.host, owner.ShellRequest{Namespace: owner.NamespaceOf(ns), Name: name, Image: image, Log: log})
	if err != nil {
		return nil, err
	}
	return shellSandbox{sb}, nil
}

// shellSandbox runs the shells of terminals in a sandbox of this host.
type shellSandbox struct {
	*sandboxstep.ShellSandbox
}

func (b shellSandbox) StartShell(ctx context.Context, vars []string, size guest.TerminalSize, stdin io.Reader, stdout io.Writer) (terminal.Shell, error) {
	cmd, err := b.Shell(ctx, vars)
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
func sandboxHostName(host owner.Host, workerID string) (id, name string, err error) {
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

func (h workerSandboxHost) OpenShell(ctx context.Context, ns owner.Namespace, name, image string, log io.Writer) (worker.ShellSandbox, error) {
	ns, err := sandboxstep.WorkerNamespace(ctx, ns, h.registry)
	if err != nil {
		return nil, err
	}
	sb, err := sandboxstep.OpenShell(ctx, h.host, owner.ShellRequest{Namespace: ns, Name: name, Image: image, Log: log})
	if err != nil {
		return nil, err
	}
	return sb, nil
}
