// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	rtagent "github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// errNoWorkspace refuses the connections of a DAG whose malformed or
// ambiguous workspace labels name no workspace.
var errNoWorkspace = errors.New("the DAG's workspace labels name no single valid workspace")

// The engine has no namespaces and keeps v2's layout, so its runs find
// connections as v2 runs do:
//
//	DAG without a workspace label ──▶ the .global connections
//	DAG labelled workspace=X      ──▶ X's connections, no fallback
//
// Each workspace's connections open as a store of their own, whose keys
// name the default namespace.

// v2ConnectionChecker checks the connections of a run of one DAG among
// those of the v2 workspace its label names.
type v2ConnectionChecker struct {
	checker rtagent.ConnectionChecker
	// workspace is the workspace the DAG's label names, or empty for the
	// .global connections.
	workspace string
	// err refuses every connection of a DAG whose labels name no single
	// valid workspace.
	err error
}

var _ rtagent.ConnectionChecker = v2ConnectionChecker{}

// newV2ConnectionChecker returns the checker of a run of dag, whose
// workspace's store open opens.
func newV2ConnectionChecker(dag *ir.DAG, open func(workspace string) (connection.Store, error), locks connection.Locks, catalogLocks connection.CatalogLocks) rtagent.ConnectionChecker {
	name, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	if state == workspace.WorkspaceLabelInvalid {
		return v2ConnectionChecker{err: errNoWorkspace}
	}
	owner := secret.NormalizeWorkspace(name)
	opener := func() (connection.Store, error) { return open(owner) }
	return v2ConnectionChecker{
		// The embedded engine has no event store, so its status changes
		// record no event, as its runs record none.
		checker:   rtagent.NewStoreConnectionChecker(opener, locks, catalogLocks, nil),
		workspace: name,
	}
}

func (c v2ConnectionChecker) CheckConnection(ctx context.Context, _ string, ref ir.ConnectionRef) error {
	if c.err != nil {
		return fmt.Errorf("connection %q: %w", ref.Name, c.err)
	}
	err := c.checker.CheckConnection(ctx, namespace.DefaultName, ref)
	if !errors.Is(err, connection.ErrNotFound) {
		return err
	}
	if c.workspace == "" {
		return fmt.Errorf("%w: %q", connection.ErrNotFound, ref.Name)
	}
	return fmt.Errorf("%w: %q in workspace %q", connection.ErrNotFound, ref.Name, c.workspace)
}

func (c v2ConnectionChecker) Connections(string) runtime.Connections {
	if c.err != nil {
		return nil
	}
	return c.checker.Connections(namespace.DefaultName)
}

// ModelGateway gives the run the model gateway of its workspace's
// connections.
func (c v2ConnectionChecker) ModelGateway(runID, dagName string) runtime.ModelGateway {
	if source, ok := c.checker.(rtagent.ModelGatewaySource); ok {
		return source.ModelGateway(runID, dagName)
	}
	return nil
}

// MCPGateway gives the run the MCP gateway of its workspace's connections.
func (c v2ConnectionChecker) MCPGateway() runtime.MCPGateway {
	if source, ok := c.checker.(rtagent.MCPGatewaySource); ok {
		return source.MCPGateway()
	}
	return nil
}
