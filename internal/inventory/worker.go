// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package inventory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// daguHostWorkerID is the worker ID that runs on the Dagu host report.
const daguHostWorkerID = "local"

var (
	// ErrWorkerNodeNotFound reports a name that names no worker node.
	ErrWorkerNodeNotFound = errors.New("worker node not found")
	// ErrWorkerNodeOnline reports a worker node that cannot be forgotten
	// while its worker is online.
	ErrWorkerNodeOnline = errors.New("the worker is online")
)

// WorkerNode is a worker that sets worker.id, as the coordinator last
// recorded it (RFC 012 §Workers). The worker ID is the node's name.
type WorkerNode struct {
	Name string
	// Host is the host the worker reports. It is shown only.
	Host   string
	Labels ir.Labels
	// Online is false from when the worker stops sending heartbeats until
	// it connects again.
	Online bool
	// LastSeenAt is when the coordinator last recorded the worker: when it
	// connected, changed its host or labels, or went offline.
	LastSeenAt time.Time
}

// WorkerNodeStore keeps the worker nodes of an installation, which every
// namespace shares. Names are compared without case.
type WorkerNodeStore interface {
	// List returns every worker node, in name order.
	List(ctx context.Context) ([]WorkerNode, error)
	// Get returns the worker node named name, or ErrWorkerNodeNotFound.
	Get(ctx context.Context, name string) (WorkerNode, error)
	// Record stores node in place of the worker node of its name.
	Record(ctx context.Context, node WorkerNode) error
	// MarkOffline records the worker node seen as offline, last seen at
	// lastSeen. It changes nothing when the store no longer holds seen
	// exactly, because a newer record replaced it or it was forgotten.
	MarkOffline(ctx context.Context, seen WorkerNode, lastSeen time.Time) error
	// Forget removes an offline worker node until its worker connects
	// again. It fails with ErrWorkerNodeOnline while the worker is online,
	// and with ErrWorkerNodeNotFound when no worker node has the name. A
	// worker recorded as online whose heartbeats stopped is offline, even
	// when no coordinator is left to record that.
	Forget(ctx context.Context, name string) error
}

// WorkerConflict is a worker whose ID names a node of an inventory, so the
// worker is not a node.
type WorkerConflict struct {
	Worker WorkerNode
	// Node is the inventory node that holds the name.
	Node ResolvedNode
}

// IsNodeName reports whether a worker ID can name a node. A worker is a
// node only when its ID can, which the ID of a worker without worker.id,
// generated as hostname@pid, never does, and neither does local, the worker
// ID of runs on the Dagu host.
func IsNodeName(name string) bool {
	return ValidateNodeName(name) == nil && !strings.EqualFold(name, daguHostWorkerID)
}

// NamespaceNodes reads a namespace's nodes: the nodes of its inventories and the
// worker nodes, which every namespace shares (RFC 012 §Selecting nodes).
type NamespaceNodes struct {
	inventories nodeLister
	workers     WorkerNodeStore
}

// nodeLister lists the nodes of a namespace's inventories, as Store does.
type nodeLister interface {
	Nodes(ctx context.Context) ([]ResolvedNode, error)
}

// NewNamespaceNodes returns the nodes of inventories, which lists them as
// Store.Nodes does, and of workers. A nil workers holds no worker nodes.
func NewNamespaceNodes(inventories nodeLister, workers WorkerNodeStore) NamespaceNodes {
	return NamespaceNodes{inventories: inventories, workers: workers}
}

// Nodes returns every node in name order. A worker whose ID names an
// inventory node is not a node (SplitWorkers).
func (p NamespaceNodes) Nodes(ctx context.Context) ([]ResolvedNode, error) {
	nodes, err := p.inventories.Nodes(ctx)
	if err != nil || p.workers == nil {
		return nodes, err
	}
	workers, err := p.workers.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read the worker nodes: %w", err)
	}
	return withWorkers(nodes, workers), nil
}

// Select returns the nodes a selector matches, in name order.
func (p NamespaceNodes) Select(ctx context.Context, selector string) ([]ResolvedNode, error) {
	filters, err := ParseSelector(selector)
	if err != nil {
		return nil, err
	}
	nodes, err := p.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	return Select(nodes, filters), nil
}

// Named returns the nodes names names, compared without case, and each node
// they connect through, in name order. A name of no node is left out. The
// worker nodes are read only when a name is no inventory node's.
func (p NamespaceNodes) Named(ctx context.Context, names []string) ([]ResolvedNode, error) {
	nodes, err := p.inventories.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	named := Named(nodes, names)
	if p.workers == nil || namesAll(named, names) {
		return named, nil
	}
	workers, err := p.workers.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read the worker nodes: %w", err)
	}
	return Named(withWorkers(nodes, workers), names), nil
}

// namesAll reports whether nodes holds a node of each of names, compared
// without case.
func namesAll(nodes []ResolvedNode, names []string) bool {
	return !slices.ContainsFunc(names, func(name string) bool {
		return !slices.ContainsFunc(nodes, func(n ResolvedNode) bool { return strings.EqualFold(n.Name, name) })
	})
}

// withWorkers returns nodes and the workers that are nodes, in name order.
func withWorkers(nodes []ResolvedNode, workers []WorkerNode) []ResolvedNode {
	kept, _ := SplitWorkers(workers, nodes)
	all := slices.Grow(slices.Clone(nodes), len(kept))
	for _, w := range kept {
		all = append(all, w.node())
	}
	slices.SortFunc(all, func(a, b ResolvedNode) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// node returns the worker node as a node that selectors match and runs bind
// to.
func (w WorkerNode) node() ResolvedNode {
	return ResolvedNode{Name: w.Name, Kind: NodeKindWorker, Host: w.Host, Labels: slices.Clone(w.Labels)}
}

// SplitWorkers returns the workers that are nodes, and the workers whose
// name a node of nodes holds, compared without case, which are not. Both
// keep the order of workers.
func SplitWorkers(workers []WorkerNode, nodes []ResolvedNode) ([]WorkerNode, []WorkerConflict) {
	// Node names are ASCII, so lowercasing compares them without case.
	byName := make(map[string]ResolvedNode, len(nodes))
	for _, n := range nodes {
		byName[strings.ToLower(n.Name)] = n
	}
	kept := make([]WorkerNode, 0, len(workers))
	var conflicts []WorkerConflict
	for _, w := range workers {
		if n, ok := byName[strings.ToLower(w.Name)]; ok {
			conflicts = append(conflicts, WorkerConflict{Worker: w, Node: n})
			continue
		}
		kept = append(kept, w)
	}
	return kept, conflicts
}
