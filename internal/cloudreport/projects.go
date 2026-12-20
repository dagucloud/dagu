// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

// projectsProtocolVersion is the report protocol of a server with projects,
// whose runs name their project.
const projectsProtocolVersion = 3

// Project is a project as reports read it while projects are on.
type Project struct {
	ID          string
	Name        string
	DisplayName string
	// Events reads the project's run events. It is nil while the project's
	// stores are closed or the event store is off; reports then leave the
	// project's new runs out and keep where its events stand.
	Events eventstore.DAGRunReader
	// Statuses lists the project's top-level runs, other than those of its
	// service DAGs, when the events do not tell the runs in progress.
	Statuses RunStatuses
	// Runs reads the latest attempt of a run of the project. A nil Runs
	// sends its runs in progress without steps.
	Runs RunFinder
	// Schedules holds the project's scheduled DAGs. A nil Schedules leaves
	// them out.
	Schedules schedulerstate.Store
	// DAGs lists the project's DAGs. A nil DAGs lists none, as for a
	// project being deleted; a project whose DAGs cannot be read now needs
	// a DAGs that fails, so that reports leave the DAGs out.
	DAGs DAGFiles
	// Queues sums up the project's own queues, those config.yaml does not
	// define, and Procs lists the project's runs in progress on the
	// server's processes, by queue. A nil Queues or Procs leaves out what
	// it tells.
	Queues QueueStore
	Procs  ProcLister
}

// reportedProject names the project of a run in a protocol 3 report.
type reportedProject struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

// eventSource is an event store whose runs reports carry: the server's
// while projects are off, or one project's.
type eventSource struct {
	// project is zero while projects are off.
	project reportedProject
	// reader is nil while the store cannot be read.
	reader   eventstore.DAGRunReader
	statuses RunStatuses
	runs     RunFinder
	// services reports that the server's service DAGs, which reports list
	// as services, run in this store's project.
	services bool
}

// sourcesOf returns the event stores of projects by project ID.
func sourcesOf(projects []Project) map[string]eventSource {
	sources := make(map[string]eventSource, len(projects))
	for _, p := range projects {
		sources[p.ID] = eventSource{
			project:  reportedProject{ID: p.ID, Name: p.Name, DisplayName: p.DisplayName},
			reader:   p.Events,
			statuses: p.Statuses,
			runs:     p.Runs,
			services: p.Name == project.DefaultName,
		}
	}
	return sources
}
