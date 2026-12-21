// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/migration"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/service/healthcheck"
)

// desktopMigrationError refuses a process in desktop mode, other than the
// desktop service, whose state needs a migration (Spec 110).
type desktopMigrationError struct {
	dataDir string
}

func (e desktopMigrationError) Error() string {
	return fmt.Sprintf("The data in %s needs an update that Dagu Desktop runs. Start Dagu in Dagu Desktop, then try again.", e.dataDir)
}

// checkRuntimeFolder reports whether Dagu Desktop could run the profile id
// in its runtime folder, as the desktop service's eligibility checks it.
// Tests replace it.
var checkRuntimeFolder = desktop.CheckRuntimeFolder

// migrationServer is what a server brings to the migration of state: the
// instance that its health names, its hold on the profile, whose local
// socket it serves, its discovery records, and the report pipe of the
// desktop service. The zero value is that of another command.
type migrationServer struct {
	instance serverInstance
	hold     *profileHold
	records  *serverRecords
	report   *reportPipe
}

// migrateState moves v2 state into the state directories of namespaces before
// the command opens a store, or waits for the process that does. It does
// nothing for a worker, which keeps no state of its own, and for a command
// that reads no state. While namespaces are off, it only warns when the state
// was migrated, since the process then does not see it. In desktop mode only
// the desktop service migrates, and it cancels no run (Spec 110). Meanwhile
// a server, scheduler, or coordinator answers its health endpoint with the
// progress, and every other request with 503. A socket server answers on its
// local socket too, where health also names the server's instance and, in
// the desktop service, reports admission closed.
func migrateState(ctx context.Context, cmdName string, scope commandScope, cfg *config.Config, server migrationServer) error {
	if scope == commandScopeStatic || cmdName == "worker" {
		return nil
	}
	if !cfg.NamespacesEnabled {
		warnMigrated(ctx, cfg)
		return nil
	}
	migrator := migration.New(cfg, file.NewServiceRegistry(cfg), migrationRuns(cfg))
	done, err := migrator.Done()
	if err != nil {
		return err
	}
	if done {
		return keepV2ProxyDefault(cfg)
	}
	if cfg.Desktop != nil && !cfg.Desktop.Service {
		desktopRuns, err := desktopCanRun(cfg)
		if err != nil {
			return err
		}
		if desktopRuns {
			return desktopMigrationError{dataDir: cfg.Paths.DataDir}
		}
	}

	endpoints, err := migrationGateEndpoints(ctx, cmdName, cfg, server.hold)
	if err != nil {
		return err
	}
	if len(endpoints) > 0 {
		err = migrateBehindGate(ctx, cfg, server, endpoints, migrator)
	} else {
		err = migrator.Run(ctx)
	}
	if err != nil {
		return err
	}
	return keepV2ProxyDefault(cfg)
}

// migrateBehindGate runs migrator while a migration gate answers on
// endpoints. A server holds the start lock while the gate opens and its
// discovery records are written, as for its own listeners (Spec 110), and
// until a process holds the migration lock, so that a server that starts
// meanwhile cannot begin the migration with its own rule for runs. It takes
// the lock again while the gate closes and the records are removed, and
// after a migration keeps it for the listeners it opens next.
func migrateBehindGate(ctx context.Context, cfg *config.Config, server migrationServer, endpoints []healthcheck.GateEndpoint, migrator *migration.Migrator) error {
	opts := []healthcheck.GateOption{healthcheck.WithInstance(server.instance.id, string(server.instance.profileID))}
	if isDesktopService(cfg) {
		opts = append(opts, healthcheck.WithAdmission())
	}
	gate, err := healthcheck.StartMigrationGate(ctx, endpoints, func() any { return migrator.Progress() }, opts...)
	if err != nil {
		return err
	}
	err = gateListening(ctx, cfg, server, gate)
	if err == nil {
		migrator.OnClaim(server.hold.started)
		err = migrator.Run(ctx)
	}
	if err == nil {
		err = server.hold.relock(ctx)
	}
	if err != nil {
		// Closing the gate on a failure or a stop waits for the start lock
		// no longer than a server that stops serving.
		lockCtx, cancelLock := context.WithTimeout(context.WithoutCancel(ctx), serviceStopTimeout)
		server.hold.stop(lockCtx)
		cancelLock()
	}
	if stopErr := gate.Stop(ctx); stopErr != nil {
		logger.Warn(ctx, "Failed to stop the migration health gate", tag.Error(stopErr))
	}
	server.records.unpublish(ctx)
	return err
}

// desktopCanRun reports whether the desktop service could run the profile
// of cfg, as far as its runtime folder decides. Where Dagu Desktop cannot
// use the runtime folder, such as for a socket path longer than the OS
// allows, it runs no profile, so no desktop service ever migrates.
func desktopCanRun(cfg *config.Config) (bool, error) {
	id, err := profileID(cfg)
	if err != nil {
		return false, err
	}
	err = checkRuntimeFolder(id)
	if _, unusable := errors.AsType[*desktop.UnusableRuntimeFolderError](err); unusable {
		return false, nil
	}
	return err == nil, err
}

// keepV2ProxyDefault gives proxy authentication on a data directory migrated
// from v2, whose configuration sets no default access and no mappings, the
// meaning v2's built-in default had: a user no mapping matches is a viewer
// in the default namespace. A fresh install keeps the namespace default.
func keepV2ProxyDefault(cfg *config.Config) error {
	proxy := &cfg.Server.Auth.Proxy.RoleMapping
	if !cfg.Server.Auth.Proxy.Enabled || !proxy.DefaultAccessBuiltIn || proxy.DefaultAccessFromWorkspaceKey {
		return nil
	}
	upgraded, err := migration.UpgradedFromV2(cfg)
	if err != nil {
		return fmt.Errorf("check whether the data directory was migrated from v2: %w", err)
	}
	proxy.DefaultAccessFromWorkspaceKey = upgraded
	return nil
}

// gateListening writes the discovery records of a server once its gate
// listens, and the desktop service writes its report line, as they do once
// the web server listens (Spec 110). On port 0 the server keeps the port
// that the gate got, so the URL it published stays valid after the
// migration. Another command has no records.
func gateListening(ctx context.Context, cfg *config.Config, server migrationServer, gate *healthcheck.MigrationGate) error {
	if server.records == nil {
		return nil
	}
	tcp, tcpErr := gate.Listening(gateTCPEndpoint)
	var socketErr error
	if server.hold.servesSocket() {
		_, socketErr = gate.Listening(gateSocketEndpoint)
	}
	var url string
	if addr, ok := tcp.(*net.TCPAddr); ok {
		basePath, err := frontend.BasePath(ctx, cfg)
		if err != nil {
			return err
		}
		url = frontend.LocalURL(addr, cfg.Server.TLS != nil, basePath)
		cfg.Server.Port = addr.Port
	} else {
		logger.Warn(ctx, "Serving without TCP while migrating state", tag.Error(tcpErr))
	}
	server.records.publish(ctx, url, server.hold.servesSocket() && socketErr == nil, "")
	if isDesktopService(cfg) {
		server.report.send(ctx, newLaunchReport(ctx, server.instance.id, url, tcpErr, socketErr, cfg.Paths.DataDir))
	}
	return nil
}

// warnMigrated warns when the state in paths.data_dir was migrated to
// namespaces, which a process with namespaces off neither reads nor writes.
func warnMigrated(ctx context.Context, cfg *config.Config) {
	if cfg.Paths.DataDir == "" {
		return
	}
	if done, err := migration.New(cfg, nil, migration.Runs{}).Done(); err == nil && done {
		logger.Warn(ctx, "The state in paths.data_dir was migrated to namespaces; with namespaces off, "+
			"this process does not see it and writes to the directories that migration emptied",
			tag.Dir(cfg.Paths.DataDir))
	}
}

// The gate endpoints of a server, in order.
const (
	gateTCPEndpoint = iota
	gateSocketEndpoint
)

// migrationGateEndpoints returns where the command serves its health
// endpoint: for a server, TCP and, for a socket server, the local socket of
// hold. The socket, and TCP in the desktop service, may fail to listen
// without stopping the server, as the web server's do.
func migrationGateEndpoints(ctx context.Context, cmdName string, cfg *config.Config, hold *profileHold) ([]healthcheck.GateEndpoint, error) {
	switch cmdName {
	case "server", "start-all":
		healthPath, err := frontend.HealthPath(ctx, cfg)
		if err != nil {
			return nil, err
		}
		endpoint := healthcheck.GateEndpoint{
			Addr:       net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port)),
			HealthPath: healthPath,
			Optional:   isDesktopService(cfg),
		}
		if tlsCfg := cfg.Server.TLS; tlsCfg != nil {
			cert, err := tls.LoadX509KeyPair(tlsCfg.CertFile, tlsCfg.KeyFile)
			if err != nil {
				return nil, fmt.Errorf("load TLS certificate: %w", err)
			}
			endpoint.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		}
		endpoints := []healthcheck.GateEndpoint{gateTCPEndpoint: endpoint}
		if hold.servesSocket() {
			endpoints = append(endpoints, healthcheck.GateEndpoint{
				HealthPath: healthPath,
				Listen: func() (net.Listener, error) {
					listener, err := hold.listenSocket(ctx)
					if err != nil {
						logger.Warn(ctx, "Local socket unavailable: "+err.Error())
					}
					return listener, err
				},
				Optional: true,
			})
		}
		return endpoints, nil
	case "scheduler":
		return healthPortEndpoints(cfg.Scheduler.Port), nil
	case "coordinator":
		return healthPortEndpoints(cfg.Coordinator.HealthPort), nil
	default:
		return nil, nil
	}
}

// v2RunStopper cancels the runs kept in v2's directories, as dagu stop does:
// each run whose process is live, and each run on a worker, which the
// coordinator stops when the worker next connects.
type v2RunStopper struct {
	runs      *persis.DAGRunRepository
	procs     *persis.ProcRepository
	remote    dispatch.ActiveDistributedRunStore
	manager   runtime.Manager
	requested map[string]struct{}
	// cancelled names the runs whose stop request succeeded.
	cancelled []string
	// failures counts, by run, the stop requests that failed.
	failures map[string]int
}

// maxStopAttempts bounds how often a run's stop is requested again after a
// request fails, about once a second.
const maxStopAttempts = 30

// newV2RunStopper opens the run stores in v2's directories. It does not
// access the filesystem.
func newV2RunStopper(cfg *config.Config) *v2RunStopper {
	runs := file.NewDAGRunRepository(cfg)
	procs := file.NewProcRepository(cfg)
	return &v2RunStopper{
		runs:      runs,
		procs:     procs,
		remote:    file.NewServerStores(cfg).ActiveDistributedRunStore,
		manager:   runtime.NewManager(runs, procs, cfg),
		requested: make(map[string]struct{}),
		failures:  make(map[string]int),
	}
}

// stop requests the stop of each run whose stop was not requested yet, and
// returns the runs whose process is still live and every run it has
// cancelled. A run on a worker has no local process. A failed request is
// made again on a later call, up to maxStopAttempts times.
func (s *v2RunStopper) stop(ctx context.Context) (live, cancelled []string, err error) {
	local, stop, err := s.running(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, ref := range stop {
		key := ref.String()
		if _, done := s.requested[key]; done {
			continue
		}
		err := s.stopRun(ctx, ref)
		if err == nil {
			s.requested[key] = struct{}{}
			s.cancelled = append(s.cancelled, key)
			continue
		}
		s.failures[key]++
		runCtx := logger.WithValues(ctx, tag.DAG(ref.Name), tag.RunID(ref.ID))
		if s.failures[key] < maxStopAttempts {
			logger.Warn(runCtx, "Failed to cancel a live run before migrating state to namespaces; retrying", tag.Error(err))
			continue
		}
		// Migration still waits for the run; only the requests end.
		s.requested[key] = struct{}{}
		// With namespaces on, dagu stop waits for this migration.
		logger.Error(runCtx, "Gave up cancelling a live run before migrating state to namespaces; "+
			"kill the run's process, or run dagu stop with namespaces off. Migration goes on once the "+
			"process exits or its heartbeat goes stale",
			tag.Error(err))
	}
	return runNames(local), slices.Clone(s.cancelled), nil
}

// running returns the root of each run whose process is live, and of those
// and each running run on a worker, which stop cancels.
func (s *v2RunStopper) running(ctx context.Context) (live, all []ir.DAGRunRef, err error) {
	live, err = liveRoots(ctx, s.procs)
	if err != nil {
		return nil, nil, err
	}
	all = slices.Clone(live)
	remote, err := s.remote.ListAll(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list runs on workers: %w", err)
	}
	for _, run := range remote {
		if run.Status == ir.Running {
			all = append(all, cmp.Or(run.Root, run.DAGRun))
		}
	}
	return live, all, nil
}

// migrationRuns returns how the migration of cfg's state makes sure that no
// run's process is live: the desktop service cancels no run and waits until
// none runs (Spec 110); another process cancels them.
func migrationRuns(cfg *config.Config) migration.Runs {
	if !isDesktopService(cfg) {
		return migration.StopRuns(newV2RunStopper(cfg).stop)
	}
	procs := file.NewProcRepository(cfg)
	return migration.AwaitRuns(func(ctx context.Context) ([]string, error) {
		live, err := liveRoots(ctx, procs)
		if err != nil {
			return nil, err
		}
		return runNames(live), nil
	})
}

// liveRoots returns the root of each run whose process is live in v2's
// directories.
func liveRoots(ctx context.Context, procs *persis.ProcRepository) ([]ir.DAGRunRef, error) {
	entries, err := procs.ListAllEntries(ctx)
	if err != nil {
		return nil, fmt.Errorf("list live run processes: %w", err)
	}
	var live []ir.DAGRunRef
	for _, entry := range entries {
		if entry.Fresh {
			live = append(live, cmp.Or(entry.Meta.Root(), entry.Meta.DAGRun()))
		}
	}
	return live, nil
}

// runNames returns the distinct names of refs, <DAG name>:<run ID>, sorted.
func runNames(refs []ir.DAGRunRef) []string {
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		names = append(names, ref.String())
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// stopRun requests the stop of the root run ref. The request also marks
// the stop as an operator's, so a DAG with a restart_policy does not start
// again once a scheduler runs.
func (s *v2RunStopper) stopRun(ctx context.Context, ref ir.DAGRunRef) error {
	attempt, err := s.runs.FindAttempt(ctx, ref)
	if err != nil {
		return err
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return err
	}
	if err := s.manager.Stop(ctx, dag, ref.ID); err != nil {
		return err
	}
	logger.Info(logger.WithValues(ctx, tag.DAG(ref.Name), tag.RunID(ref.ID)),
		"Cancelled a live run before migrating state to namespaces")
	return nil
}

// healthPortEndpoints returns the endpoint of a health server on port, which
// 0 disables.
func healthPortEndpoints(port int) []healthcheck.GateEndpoint {
	if port == 0 {
		return nil
	}
	return []healthcheck.GateEndpoint{{Addr: fmt.Sprintf(":%d", port), HealthPath: healthcheck.Path}}
}
