// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	rtagent "github.com/dagucloud/dagu/v3/internal/runtime/agent"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v3/internal/secret"
	"github.com/dagucloud/dagu/v3/internal/secret/providers"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator/subflow"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
)

// EnqueueStores are the stores and directories that record a run that
// dag.enqueue admits.
type EnqueueStores = subflow.EnqueueStores

// SubWorkflowRunnerConfig contains dependencies for child workflow execution.
type SubWorkflowRunnerConfig struct {
	// Dispatcher is caller-owned and remains live after a child runner is cleaned up.
	Dispatcher         dispatch.Dispatcher
	DAGRunMgr          runtime.Manager
	DAGRepository      *persis.DAGRepository
	DAGRunRepository   *persis.DAGRunRepository
	RunStateStore      runstate.Store
	QueueStore         queue.QueueStore
	StateStore         dagrun.StateStore
	SecretStore        secret.Store
	SecretResolver     func(*ir.DAG) providers.ReferenceResolver
	ConnectionChecker  func(*ir.DAG) rtagent.ConnectionChecker
	ProfileStore       profile.Store
	ProfileResolver    func(*ir.DAG) profile.RuntimeResolver
	ServiceRegistry    serviceregistry.ServiceRegistry
	PeerConfig         config.Peer
	WorkspaceBundleDir string
	DefaultExecMode    config.ExecutionMode
	StatusPusher       runtime.StatusPusher
	LogWriterFactory   runctx.LogWriterFactory
	ArtifactFinalizer  runtime.ArtifactFinalizer
	RemoteDAGLoader    rtagent.RemoteDAGLoader
	WorkerID           string
	DAGRunLogDir       string
	DAGRunArtifactDir  string

	// LocalAddress is Config.LocalAddress for the dispatcher that the factory
	// opens.
	LocalAddress func(advertised string) string
	// NewIdentitySource, when set, makes the source of each child run's
	// identity tokens.
	NewIdentitySource func(identity.Run) identity.Source
	// Nodes, when set, gives each child run the nodes of its DAG in place of
	// its parent's.
	Nodes func(*ir.DAG) (runtime.NodeSelector, runtime.TrustedHostKeys)
	// StateStoreFor, when set, finds each child DAG's state store from the
	// DAG's file, in place of StateStore.
	StateStoreFor func(ctx context.Context, path string) (dagrun.StateStore, error)
	// LibraryDAG, when set, finds from each child DAG's file whether it is a
	// library DAG.
	LibraryDAG func(ctx context.Context, path string) (bool, error)
	// ChildStatus, when set, reads the status that a child run in this
	// process continues from, in place of this process's stores. It returns
	// dagrun.ErrDAGRunIDNotFound for a child that has not run.
	ChildStatus func(ctx context.Context, root ir.DAGRunRef, name, runID string) (*ir.DAGRunStatus, error)
	// Commands is set on a worker, for each child run in its process.
	Commands rtagent.Commands
	// EnqueueStoresFor, when set, finds from a DAG's file the stores and
	// directories that record a run of it that dag.enqueue admits, in place
	// of DAGRunRepository, QueueStore, and the DAG-run directories.
	EnqueueStoresFor func(ctx context.Context, path string) (EnqueueStores, error)
	// Namespace is the namespace whose runs the children that go to workers
	// are, when the factory opens its own dispatcher.
	Namespace dispatch.NamespaceScope
	// LocalOnly runs every child workflow in this process, never on a
	// worker.
	LocalOnly bool
}

// NewSubWorkflowRunnerFactory creates recursive child workflow runners.
func NewSubWorkflowRunnerFactory(cfg SubWorkflowRunnerConfig) func(context.Context) (runtimeexec.SubWorkflowRunner, error) {
	var factory func(context.Context) (runtimeexec.SubWorkflowRunner, error)
	factory = func(context.Context) (runtimeexec.SubWorkflowRunner, error) {
		distributed, err := newDistributedRunner(cfg)
		if err != nil {
			return nil, err
		}
		return subflow.NewRouter(
			distributed,
			subflow.NewLocal(
				cfg.DAGRunMgr,
				cfg.DAGRepository,
				subflow.WithLocalDAGRunRepository(cfg.DAGRunRepository),
				subflow.WithLocalRunStateStore(cfg.RunStateStore),
				subflow.WithLocalQueueStore(cfg.QueueStore),
				subflow.WithLocalStateStore(cfg.StateStore),
				subflow.WithLocalStateStoreFor(cfg.StateStoreFor),
				subflow.WithLocalLibraryDAG(cfg.LibraryDAG),
				subflow.WithLocalChildStatus(cfg.ChildStatus),
				subflow.WithLocalCommands(cfg.Commands),
				subflow.WithLocalEnqueueStoresFor(cfg.EnqueueStoresFor),
				subflow.WithLocalSecretStore(cfg.SecretStore),
				subflow.WithLocalSecretResolver(cfg.SecretResolver),
				subflow.WithLocalConnectionChecker(cfg.ConnectionChecker),
				subflow.WithLocalNewIdentitySource(cfg.NewIdentitySource),
				subflow.WithLocalNodes(cfg.Nodes),
				subflow.WithLocalProfileStore(cfg.ProfileStore),
				subflow.WithLocalProfileResolver(cfg.ProfileResolver),
				subflow.WithLocalServiceRegistry(cfg.ServiceRegistry),
				subflow.WithLocalStatusPusher(cfg.StatusPusher),
				subflow.WithLocalLogWriterFactory(cfg.LogWriterFactory),
				subflow.WithLocalArtifactFinalizer(cfg.ArtifactFinalizer),
				subflow.WithLocalSubWorkflowRunnerFactory(factory),
				subflow.WithLocalRemoteDAGLoader(cfg.RemoteDAGLoader),
				subflow.WithLocalWorkerID(cfg.WorkerID),
				subflow.WithLocalDAGRunDirs(cfg.DAGRunLogDir, cfg.DAGRunArtifactDir),
				subflow.WithLocalAll(cfg.LocalOnly),
			),
		), nil
	}
	return factory
}

// newDistributedRunner returns the runner that hands child workflows to
// workers, or nil when cfg runs every child in this process.
func newDistributedRunner(cfg SubWorkflowRunnerConfig) (runtimeexec.SubWorkflowRunner, error) {
	if cfg.LocalOnly {
		return nil, nil
	}
	dispatcher := cfg.Dispatcher
	var runnerOpts []subflow.Option
	if dispatcher == nil {
		var err error
		dispatcher, err = NewRuntimeDispatcher(cfg.ServiceRegistry, cfg.PeerConfig, cfg.WorkspaceBundleDir, cfg.LocalAddress)
		if err != nil {
			return nil, err
		}
		if client, ok := dispatcher.(Client); ok {
			dispatcher = InNamespace(client, cfg.Namespace)
		}
	} else {
		runnerOpts = append(runnerOpts, subflow.WithoutDispatcherCleanup())
	}
	return subflow.New(dispatcher, cfg.DefaultExecMode, runnerOpts...), nil
}
