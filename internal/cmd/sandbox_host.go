// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"io"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/terminal"
)

// sandboxHost gives the server the named sandboxes of this host, which the
// commands of dagu sandbox manage too.
type sandboxHost struct {
	host owner.Host
}

var _ frontend.SandboxHost = sandboxHost{}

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

func (h sandboxHost) OpenShell(ctx context.Context, ns namespace.Namespace, name, image string, log io.Writer) (terminal.Sandbox, error) {
	sb, err := sandboxstep.OpenShell(ctx, h.host, owner.ShellRequest{Namespace: owner.NamespaceOf(ns), Name: name, Image: image, Log: log})
	if err != nil {
		return nil, err
	}
	return sb, nil
}
