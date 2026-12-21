// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

// namespacesProtocolVersion is the report protocol of a server with namespaces,
// whose runs name their namespace. Protocol 3 named it project.
const namespacesProtocolVersion = 4

// Namespace is a namespace as reports read it while namespaces are on.
type Namespace struct {
	ID          string
	Name        string
	DisplayName string
	// Events reads the namespace's run events. It is nil while the namespace's
	// stores are closed or the event store is off; reports then leave the
	// namespace's new runs out and keep where its events stand.
	Events eventstore.DAGRunReader
	// Statuses lists the namespace's top-level runs, other than those of its
	// service DAGs, when the events do not tell the runs in progress.
	Statuses RunStatuses
	// Runs reads the latest attempt of a run of the namespace. A nil Runs
	// sends its runs in progress without steps.
	Runs RunFinder
	// Schedules holds the namespace's scheduled DAGs. A nil Schedules leaves
	// them out.
	Schedules schedulerstate.Store
	// Queues sums up the namespace's own queues, those config.yaml does not
	// define, and Procs lists the namespace's runs in progress on the
	// server's processes, by queue. A nil Queues or Procs leaves out what
	// it tells.
	Queues QueueStore
	Procs  ProcLister
}

// reportedNamespace names the namespace of a run in a protocol 4 report.
type reportedNamespace struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

// eventSource is an event store whose runs reports carry: the server's
// while namespaces are off, or one namespace's.
type eventSource struct {
	// namespace is zero while namespaces are off.
	namespace reportedNamespace
	// reader is nil while the store cannot be read.
	reader   eventstore.DAGRunReader
	statuses RunStatuses
	runs     RunFinder
	// services reports that the server's service DAGs, which reports list
	// as services, run in this store's namespace.
	services bool
}

// sourcesOf returns the event stores of namespaces by namespace ID.
func sourcesOf(namespaces []Namespace) map[string]eventSource {
	sources := make(map[string]eventSource, len(namespaces))
	for _, p := range namespaces {
		sources[p.ID] = eventSource{
			namespace: reportedNamespace{ID: p.ID, Name: p.Name, DisplayName: p.DisplayName},
			reader:    p.Events,
			statuses:  p.Statuses,
			runs:      p.Runs,
			services:  p.Name == namespace.DefaultName,
		}
	}
	return sources
}
