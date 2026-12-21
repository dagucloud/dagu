// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cloudreport"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
)

// cloudReportServicesDirectoryReadInterval bounds how long reports go without
// reading the DAG directory. It spans several reports at the default interval
// of one minute, and a DAG file changed outside Dagu waits this long at most.
const cloudReportServicesDirectoryReadInterval = 5 * time.Minute

// cloudReportServices reads the service DAGs that reports to Dagu Console
// list as services, as GET /service-dags reads them.
type cloudReportServices struct {
	dags    *persis.DAGRepository
	runs    *persis.DAGRunRepository
	history runtime.Manager
	backoff schedulerstate.RestartBackoffStore
	pause   schedulerstate.PauseStore

	// now stands in for time.Now in tests.
	now func() time.Time
	// readAt is when List last read the DAG directory. It needs no lock, as
	// the reporter builds one report at a time.
	readAt time.Time
}

var _ cloudreport.ServiceDAGs = (*cloudReportServices)(nil)

// namespaceReportServices reads the service DAGs of namespace ns, whose
// stores are given, with the restart backoff the scheduler keeps for it.
func namespaceReportServices(ctx *Context, ns namespace.Namespace, stores *persisfile.NamespaceStores) *cloudReportServices {
	services := &cloudReportServices{
		dags: stores.DAGRepository, runs: stores.DAGRunRepository, history: ctx.DAGRunMgr,
		backoff: ctx.Persistence.RestartBackoffStore, pause: ctx.Persistence.SchedulerPauseStore,
	}
	if ns.Name != namespace.DefaultName {
		services.history = runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, ctx.Config,
			runtime.WithManagerNamespace(ns.Name))
		services.backoff = ctx.serverStores.RestartBackoffStore.ForNamespace(ns.ID)
	}
	return services
}

// List returns the service DAGs by name with their state. What cannot be
// read of the restart backoff or of a pause only leaves out when the next
// restart is. Between reads of the DAG directory it reads the listing that the
// DAG store saved last, which a write through Dagu clears.
func (s *cloudReportServices) List(ctx context.Context) ([]cloudreport.ServiceDAG, error) {
	var backoff map[string]schedulerstate.RestartBackoff
	if s.backoff != nil {
		backoff, _ = s.backoff.Load(ctx)
	}
	held := false
	if s.pause != nil {
		if pause, err := s.pause.Get(ctx); err == nil && pause.Paused && !pause.WakeHold() {
			held = true
		}
	}
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	readAt := now()
	saved := !s.readAt.IsZero() && readAt.Sub(s.readAt) < cloudReportServicesDirectoryReadInterval
	views, _, err := scheduler.ListServiceDAGs(ctx, scheduler.ServiceDAGSources{
		DAGs: s.dags, Runs: s.runs, History: s.history, Backoff: backoff, Held: held,
		Saved: saved,
	})
	if err != nil {
		return nil, err
	}
	if !saved {
		s.readAt = readAt
	}
	out := make([]cloudreport.ServiceDAG, 0, len(views))
	for _, v := range views {
		dag := cloudreport.ServiceDAG{
			Name: v.Item.Name, RestartPolicy: string(v.Item.RestartPolicy), RestartWait: v.Item.RestartWait,
			State: string(v.State), NextRestartAt: v.NextRestartAt,
		}
		if v.Latest.DAGRunID != "" {
			latest := v.Latest
			dag.Latest = &latest
		}
		out = append(out, dag)
	}
	return out, nil
}

// Names returns the names of the service DAGs.
func (s *cloudReportServices) Names(ctx context.Context) ([]string, error) {
	return s.dags.ServiceDAGNames(ctx)
}

// HistoryDir returns the directory of a service DAG's run history.
func (s *cloudReportServices) HistoryDir(name string) (string, bool) {
	return s.runs.RunHistoryDir(name)
}
