// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/pprof"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/dagucloud/dagu/v3/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v3/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v3/internal/cmn/signalctx"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/eventstore"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/launcher"
	"github.com/dagucloud/dagu/v3/internal/license"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	fileartifact "github.com/dagucloud/dagu/v3/internal/persis/file/artifact"
	filebaseconfig "github.com/dagucloud/dagu/v3/internal/persis/file/baseconfig"
	"github.com/dagucloud/dagu/v3/internal/proc"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/service/worker"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// Context holds the configuration for a command.
type Context struct {
	context.Context

	Command *cobra.Command
	Flags   []commandLineFlag
	Config  *config.Config
	Quiet   bool
	Scope   commandScope

	// configLoader is the loader that produced Config; it still knows where
	// each value came from.
	configLoader *config.ConfigLoader

	EventSourceInstance string
	Persistence         Persistence
	DAGRunMgr           runtime.Manager
	// serverStores are the stores every namespace shares.
	serverStores *file.ServerStores
	// namespace is the namespace the command addresses. namespaceStores are its
	// stores, and settings the stores of its settings. A worker opens only
	// the default namespace's settings.
	namespace namespace.Namespace
	// remote, when set, is the namespace whose recordings or browser
	// profiles the command addresses. Only a worker of this host knows it;
	// namespace is then the default namespace.
	remote          *worker.RemoteNamespace
	namespaceStores *file.NamespaceStores
	settings        *file.NamespaceSettings
	// storeOptions opens every namespace's stores with the process's caches.
	storeOptions file.NamespaceStoreOptions
	event        *eventstore.Service
	// connectionEvents records the server-wide connection status changes
	// in the default namespace's store, where the server reads them (see
	// connectionEventsOf). It is nil when that store is off or cannot open.
	connectionEvents *eventstore.Service
	// launch is what the Dagu process that launched this command passed to
	// it through the environment.
	launch launchEnv
	// instance identifies a server process; profile is what it holds on its
	// profile, and records are its discovery records.
	instance serverInstance
	profile  *profileHold
	records  *serverRecords
	// desktopCoordinator is the coordinator of the Dagu Desktop service
	// that clients of this process reach, or nil.
	desktopCoordinator *desktopCoordinator
	// stopping ends the desktop service, when its lifeline closes or a
	// stopping signal arrives, and unwatchStop stops watching for both.
	// Both are nil for any other command.
	stopping    context.Context
	unwatchStop context.CancelFunc
	// report is the pipe on which the desktop service reports how its
	// listeners came up, or nil.
	report *reportPipe
	// recordFailure records the failure of the run that the command prepared,
	// unless the run has a status. It is nil while there is no such run.
	recordFailure func(cause error, opts ...ir.StatusOption)
	// localChildren runs every child DAG of a run in this process, as a
	// workflow test case does.
	localChildren bool

	Caches         []fileutil.CacheMetrics
	Proc           proc.ProcHandle
	LicenseManager *license.Manager
	ContextStore   *cliContextStore
	CLIContext     *cliContext
	ContextName    string
	Remote         *remoteClient
}

// WithContext returns a new Context with a different underlying context.Context.
// This is useful for creating a signal-aware context for service operations.
func (c *Context) WithContext(ctx context.Context) *Context {
	clone := *c
	clone.Context = ctx
	return &clone
}

// WithEventSource returns a shallow copy whose context carries the given event source.
// If the event store is not configured, the original context is preserved.
func (c *Context) WithEventSource(service string) *Context {
	if c == nil || c.event == nil {
		return c
	}
	return c.WithContext(eventstore.WithContext(c.Context, c.event, eventstore.Source{
		Service:  service,
		Instance: c.EventSourceInstance,
	}))
}

// withRunRegistry returns a context carrying a launcher.ProcessRegistry when
// signal_handling.enable_propagation is enabled or drain_timeout is set.
// Supervising commands use the registry to wait for the DAG-run subprocesses
// they launched and to forward shutdown signals to their process groups.
// Otherwise the context is returned unchanged.
func (c *Context) withRunRegistry(ctx context.Context) context.Context {
	if c == nil || c.Config == nil {
		return ctx
	}
	handling := c.Config.SignalHandling
	if !handling.EnablePropagation && handling.DrainTimeout <= 0 {
		return ctx
	}
	var opts []launcher.RegistryOption
	if !handling.EnablePropagation {
		opts = append(opts, launcher.WithoutSignalForwarding())
	}
	return launcher.ContextWithProcessRegistry(ctx, launcher.NewProcessRegistry(opts...))
}

func (c *Context) withEvent(service *eventstore.Service) *Context {
	clone := *c
	clone.event = service
	// Every event, connection changes included, goes to service.
	clone.connectionEvents = service
	if service != nil {
		clone.Context = eventstore.WithContext(clone.Context, service, eventstore.Source{
			Service:  eventSourceServiceForCommand(clone.Command.Name()),
			Instance: clone.EventSourceInstance,
		})
	}
	return &clone
}

// LogToFile creates a new logger context with a file writer.
func (c *Context) LogToFile(f *os.File) {
	var opts []logger.Option
	if c.Config.Core.Debug {
		opts = append(opts, logger.WithDebug())
	}
	if c.Quiet {
		opts = append(opts, logger.WithQuiet())
	}
	if c.Config.Core.LogFormat != "" {
		opts = append(opts, logger.WithFormat(c.Config.Core.LogFormat))
	}
	if f != nil {
		opts = append(opts, logger.WithRunWriter(f))
	}
	c.Context = logger.WithLogger(c.Context, logger.NewLogger(opts...))
}

// NewContext creates and initializes an application Context for the given Cobra command.
// It binds command flags, loads configuration scoped to the command, configures logging
// (respecting debug, quiet, and log format settings), logs any configuration warnings,
// and initializes history, DAG run, proc, queue, and service registry stores and managers.
// Returns an initialized Context or an error if flag retrieval, configuration loading,
// or other initialization steps fail.
func NewContext(cmd *cobra.Command, flags []commandLineFlag) (*Context, error) {
	return newContext(cmd, flags, false)
}

func newContext(cmd *cobra.Command, flags []commandLineFlag, runPlaced bool) (*Context, error) {
	// Before this process starts any other.
	launcher.KeepRunBinaryLease()
	launcher.KeepCoordinator()
	launcher.KeepLocalCoordinator()
	ctx := cmd.Context()
	commandName := commandFamilyName(cmd)
	scope := scopeForCommand(commandName)

	quiet, err := cmd.Flags().GetBool("quiet")
	if err != nil {
		return nil, fmt.Errorf("failed to get quiet flag: %w", err)
	}
	cfg, loader, err := loadCommandConfig(cmd, flags)
	if err != nil {
		return nil, err
	}
	// The desktop service takes its report pipe before it starts any process,
	// such as a login shell, so that none inherits it.
	var launch desktopLaunch
	if isDesktopService(cfg) {
		if launch, err = readDesktopLaunch(cmd); err != nil {
			return nil, err
		}
	}
	// Refuse before any store creates a directory.
	if err := cfg.CheckNamespacePaths(); err != nil {
		return nil, err
	}
	if err := checkNamespaceFlag(cmd, cfg); err != nil {
		return nil, err
	}
	ctx = config.WithConfig(ctx, cfg)
	// Before any store creates a file, and before the profile lock, which a
	// socket server takes.
	if err := applyDesktopService(ctx, cfg); err != nil {
		return nil, err
	}

	requestedContextName, err := requestedCLIContextName(cmd)
	if err != nil {
		return nil, err
	}
	// A run a Dagu process placed on this host ignores the saved context.
	if runPlaced {
		requestedContextName = localContextName
	}
	selectedContextName := localContextName
	selectedContext := &cliContext{Name: localContextName}
	var (
		contextStore        *cliContextStore
		contextStoreWarning error
	)

	noState := opensNoState(commandName)
	if noState {
		if err := requireLocalContext(cmd, cfg); err != nil {
			return nil, err
		}
	} else if isContextCommand(cmd) || scope != commandScopeStatic {
		if err := checkStoreKey(ctx, cfg); err != nil {
			return nil, err
		}
		contextStore, err = newCLIContextStore(cfg.Paths.DataDir, cfg.Paths.ContextsDir)
		if err != nil {
			if shouldFailForContextStoreError(cmd, scope, requestedContextName) {
				return nil, fmt.Errorf("failed to initialize context store: %w", err)
			}
			contextStoreWarning = fmt.Errorf("failed to initialize context store, using local context: %w", err)
		} else if !isContextCommand(cmd) {
			selectedContextName, selectedContext, err = resolveCLIContext(cmd, contextStore, requestedContextName)
			if err != nil {
				if shouldFailForContextResolutionError(scope, requestedContextName) {
					return nil, err
				}
				contextStoreWarning = fmt.Errorf("failed to resolve context selection, using local context: %w", err)
				selectedContextName = localContextName
				selectedContext = &cliContext{Name: localContextName}
			}
		}
	}
	if scope == commandScopeLocalOnly && selectedContextName != localContextName {
		commandPath := strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()))
		return nil, fmt.Errorf("command %q only supports the local context", commandPath)
	}

	// Create a logger context based on config and quiet mode
	var opts []logger.Option
	if cfg.Core.Debug || os.Getenv("DEBUG") != "" {
		opts = append(opts, logger.WithDebug())
	}
	if quiet {
		opts = append(opts, logger.WithQuiet())
	}
	// For commands with progress output, suppress console output early to avoid
	// debug logs cluttering the progress display or tree output.
	if !quiet && isProgressOutputCommand(cmd.Name()) && term.IsTerminal(int(os.Stderr.Fd())) && os.Getenv("DISABLE_PROGRESS") == "" {
		opts = append(opts, logger.WithQuiet())
	}
	if cfg.Core.LogFormat != "" {
		opts = append(opts, logger.WithFormat(cfg.Core.LogFormat))
	}
	ctx = logger.WithLogger(ctx, logger.NewLogger(opts...))
	// Log messages collected during configuration loading.
	for _, notice := range cfg.Notices {
		logger.Debug(ctx, notice)
	}
	for _, warning := range cfg.Warnings {
		logger.Warn(ctx, warning)
	}
	if servesNamespaces(cmd.Name()) {
		for _, warning := range cfg.NamespaceWarnings() {
			logger.Warn(ctx, warning)
		}
	}
	if contextStoreWarning != nil {
		logger.Warn(ctx, contextStoreWarning.Error())
	}
	if launchesRuns(commandName) && !isWorkerCheck(cmd) {
		applyLoginShellPath(ctx, cfg)
	}

	// Before anything creates or migrates state.
	if noState {
		return &Context{
			Context:      ctx,
			Command:      cmd,
			Config:       cfg,
			Quiet:        quiet,
			Flags:        flags,
			configLoader: loader,
			CLIContext:   selectedContext,
			ContextName:  selectedContextName,
			Scope:        scope,
			serverStores: file.NewServerStores(cfg),
		}, nil
	}

	baseCtx := ctx
	eventSourceInstance := eventstore.DefaultSourceInstance()
	if scope == commandScopeContextAware && selectedContextName != localContextName {
		remote, err := newRemoteClient(selectedContext)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize remote context %q: %w", selectedContextName, err)
		}
		// The current directory belongs to this host, so only the flag and
		// the variable choose a namespace on the server.
		name, source := namespaceSource(cmd)
		remote.namespace = cmp.Or(name, namespace.DefaultName)
		remote.served = &namespaceCheck{context: selectedContextName, source: source}
		return &Context{
			Context:             ctx,
			Command:             cmd,
			Config:              cfg,
			Quiet:               quiet,
			Flags:               flags,
			configLoader:        loader,
			EventSourceInstance: eventSourceInstance,
			ContextStore:        contextStore,
			CLIContext:          selectedContext,
			ContextName:         selectedContextName,
			Remote:              remote,
			Scope:               scope,
		}, nil
	}
	// dagu config and the static commands read no state, so they neither
	// migrate nor open a store that would create a namespace's state before
	// the first start moves it.
	if commandName == "config" || scope == commandScopeStatic {
		return &Context{
			Context:             ctx,
			Command:             cmd,
			Config:              cfg,
			Quiet:               quiet,
			Flags:               flags,
			configLoader:        loader,
			EventSourceInstance: eventSourceInstance,
			ContextStore:        contextStore,
			CLIContext:          selectedContext,
			ContextName:         selectedContextName,
			Scope:               scope,
		}, nil
	}
	// A run that the desktop service launched reaches its coordinator, and
	// the desktop CLI the one its private discovery record names.
	desktopCoord, err := desktopCoordinatorAt(launcher.Coordinator())
	if err != nil {
		return nil, err
	}
	if desktopCoord == nil {
		desktopCoord = recordedDesktopCoordinator(ctx, cmd, cfg)
	}
	// Only a local context calls the coordinator. start-all logs the line
	// once its coordinator has published the CA certificate, dagu worker
	// once it knows its credential, and dagu worker --check prints the line
	// itself. dagu worker invite logs none, since its output is for the
	// operator to copy.
	if commandName != "start-all" && !isWorkerCommand(commandName) {
		logPeerTransport(ctx, commandName, desktopCoord.clientConfig(cfg))
	}
	// The desktop service watches its lifeline and the stopping signals from
	// here, so that a stop also ends a wait for the profile's locks or for a
	// migration, and none is lost before its services start.
	var (
		stopping    context.Context
		unwatchStop context.CancelFunc
	)
	startCtx := ctx
	if isDesktopService(cfg) {
		stopping, unwatchStop = watchStop(ctx, watchLifeline(os.Stdin))
		startCtx = stopping
	}
	// Before any listener opens, the migration gate included, and before the
	// scheduler takes its lock.
	if commandName == "start-all" {
		// A refused coordinator setting changes nothing.
		if desktopCoord, err = prepareDesktopCoordinator(cfg); err != nil {
			return nil, err
		}
	}
	var (
		instance serverInstance
		profile  *profileHold
		records  *serverRecords
		// built is set once the Context, which takes over the hold, is made.
		built bool
	)
	if commandName == "start-all" || commandName == "server" {
		locks := locksProfile(commandName, cfg)
		if instance, err = newServerInstance(ctx, cfg, locks); err != nil {
			return nil, err
		}
		if profile, err = holdProfile(startCtx, cfg, instance.profileID, locks, launch.id); err != nil {
			return nil, startError(startCtx, err)
		}
		defer func() {
			if !built {
				profile.release()
			}
		}()
		if records, err = openServerRecords(ctx, cfg, instance, profile); err != nil {
			return nil, err
		}
	}
	// Before any store opens v2 state. Worker commands open none.
	workerCommand := isWorkerCommand(commandName)
	if !workerCommand {
		var stderr io.Writer
		if !quiet {
			stderr = cmd.ErrOrStderr()
		}
		if err := migrateState(startCtx, commandName, scope, cfg, migrationServer{instance: instance, hold: profile, records: records, report: launch.report}, stderr); err != nil {
			return nil, startError(startCtx, err)
		}
	}
	serverStores := file.NewServerStores(cfg)
	settings, err := file.NewNamespaceSettings(cfg, serverStores, namespace.DefaultName)
	if err != nil {
		return nil, err
	}

	// Workers run DAGs through the remote task handler and push runtime state
	// to the coordinator, so they do not need local file-backed run stores.
	if workerCommand {
		logger.Debug(ctx, "Worker mode: skipping file-based run stores",
			slog.Any("coordinators", cfg.Worker.Coordinators),
		)
		return &Context{
			Context:             baseCtx,
			Command:             cmd,
			Config:              cfg,
			Quiet:               quiet,
			Flags:               flags,
			configLoader:        loader,
			EventSourceInstance: eventSourceInstance,
			ContextStore:        contextStore,
			CLIContext:          selectedContext,
			ContextName:         selectedContextName,
			Scope:               scope,
			serverStores:        serverStores,
			settings:            settings,
			desktopCoordinator:  desktopCoord,
			// Run stores are nil; worker execution reports runtime state to the coordinator.
			// Status is pushed to coordinator, DAG definitions come from task payload
		}, nil
	}

	// Initialize caches shared by long-running process roles.
	var dagCache *fileutil.Cache[*ir.DAG]
	var dagRunStatusCache *fileutil.Cache[*ir.DAGRunStatus]
	var artifactRecordCache *fileutil.Cache[*fileartifact.Record]
	var caches []fileutil.CacheMetrics

	switch cmd.Name() {
	case "server", "scheduler", "start-all", "coordinator":
		// Long-running processes share caches across their service roles.
		limits := cfg.Cache.Limits()
		hc := fileutil.NewCache[*ir.DAGRunStatus]("dag_run_status", limits.DAGRun.Limit, limits.DAGRun.TTL)
		hc.StartEviction(ctx)
		dagRunStatusCache = hc
		dagCache = fileutil.NewCache[*ir.DAG]("dag_definition", limits.DAG.Limit, limits.DAG.TTL)
		dagCache.StartEviction(ctx)
		// Artifact index records are read once per listed run and are far
		// smaller than a status, so the DAG-run limits are a safe bound.
		ac := fileutil.NewCache[*fileartifact.Record]("artifact_record", limits.DAGRun.Limit, limits.DAGRun.TTL)
		ac.StartEviction(ctx)
		artifactRecordCache = ac
		caches = append(caches, dagCache, hc, ac)
	}

	storeOptions := file.NamespaceStoreOptions{
		DAGCache:            dagCache,
		DAGRunStatusCache:   dagRunStatusCache,
		ArtifactRecordCache: artifactRecordCache,
	}
	addressed := defaultNamespace()
	var remote *worker.RemoteNamespace
	if findsRemoteRecordings(commandName) {
		if addressed, remote, err = recordingsNamespace(ctx, cmd, cfg, serverStores.DAGOwners()); err != nil {
			return nil, err
		}
	} else if !servesNamespaces(cmd.Name()) && !managesNamespaces(commandName) && !findsSandboxNamespace(commandName) {
		if addressed, err = addressedNamespace(ctx, cmd, cfg, serverStores.DAGOwners()); err != nil {
			return nil, err
		}
	}
	namespaceStores, err := openNamespace(ctx, cfg, serverStores, addressed, storeOptions)
	if err != nil {
		return nil, err
	}

	// A run records its events in the store of the namespace it runs in,
	// where that namespace's notifications and live updates read them.
	var eventService, connectionEvents *eventstore.Service
	switch cmd.Name() {
	case "server", "scheduler", "start-all":
	default:
		eventService, connectionEvents = newRunEventServices(ctx, cfg, namespaceStores.Paths.EventStoreDir, settings.Paths.EventStoreDir)
	}
	if eventService != nil {
		ctx = eventstore.WithContext(ctx, eventService, eventstore.Source{
			Service:  eventSourceServiceForCommand(cmd.Name()),
			Instance: eventSourceInstance,
		})
	}
	persistence := desktopCoord.persistence(newPersistence(serverStores, namespaceStores))
	managerOpts, err := namespaceManagerOptions(cfg, addressed)
	if err != nil {
		return nil, err
	}
	drm := runtime.NewManager(persistence.DAGRunRepository, persistence.ProcRepository, cfg, managerOpts...)

	// Initialize license manager for server commands
	var licMgr *license.Manager
	switch cmd.Name() {
	case "server", "start-all":
		pubKey, pubKeyErr := license.PublicKey()
		if pubKeyErr != nil {
			logger.Warn(ctx, "Failed to load license public key", tag.Error(pubKeyErr))
			break
		}
		licenseDir := file.LicenseDir(cfg)
		licStore := serverStores.LicenseStore(ctx)
		licMgr = license.NewManager(license.ManagerConfig{
			LicenseDir: licenseDir,
			ConfigKey:  cfg.License.Key,
			CloudURL:   cfg.License.CloudURL,
			ServerName: cfg.License.ServerName,
		}, pubKey, licStore, slog.Default())
		if err := licMgr.Start(ctx); err != nil {
			logger.Warn(ctx, "License manager initialization failed", tag.Error(err))
		}
	}

	// Log key configuration settings for debugging
	logger.Debug(ctx, "Configuration loaded",
		tag.Config(cfg.Paths.ConfigFileUsed),
		tag.Dir(cfg.Paths.DAGsDir),
	)
	logger.Debug(ctx, "Paths configuration",
		slog.String("log-dir", cfg.Paths.LogDir),
		slog.String("data-dir", cfg.Paths.DataDir),
		slog.String("dag-runs-dir", cfg.Paths.DAGRunsDir),
		slog.String("dag-state-dir", cfg.Paths.DAGStateDir),
	)

	// Initialize default base config if it doesn't exist
	if cfg.Paths.BaseConfig != "" {
		bcStore, bcErr := filebaseconfig.New(cfg.Paths.BaseConfig,
			filebaseconfig.WithSkipDefault(cfg.Core.SkipExamples),
		)
		if bcErr != nil {
			logger.Warn(ctx, "Failed to create base config store", tag.Error(bcErr))
		} else {
			if initErr := bcStore.Initialize(); initErr != nil {
				logger.Warn(ctx, "Failed to initialize default base config", tag.Error(initErr))
			}
		}
	}

	built = true
	return &Context{
		Context:             ctx,
		Command:             cmd,
		Config:              cfg,
		Quiet:               quiet,
		EventSourceInstance: eventSourceInstance,
		Persistence:         persistence,
		DAGRunMgr:           drm,
		serverStores:        serverStores,
		namespace:           addressed,
		remote:              remote,
		namespaceStores:     namespaceStores,
		settings:            namespaceStores.NamespaceSettings,
		storeOptions:        storeOptions,
		event:               eventService,
		connectionEvents:    connectionEvents,
		Flags:               flags,
		configLoader:        loader,
		Caches:              caches,
		LicenseManager:      licMgr,
		ContextStore:        contextStore,
		CLIContext:          selectedContext,
		ContextName:         selectedContextName,
		Scope:               scope,
		instance:            instance,
		profile:             profile,
		records:             records,
		desktopCoordinator:  desktopCoord,
		stopping:            stopping,
		unwatchStop:         unwatchStop,
		report:              launch.report,
	}, nil
}

// loadCommandConfig loads the configuration that cmd runs with, from its
// --dagu-home and --config flags and the flags bound to configuration keys,
// with the loader options opts.
func loadCommandConfig(cmd *cobra.Command, flags []commandLineFlag, opts ...config.ConfigLoaderOption) (*config.Config, *config.ConfigLoader, error) {
	v := viper.New()
	bindFlags(v, cmd, flags...)

	daguHome, err := cmd.Flags().GetString("dagu-home")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get dagu-home flag: %w", err)
	}

	var configLoaderOpts []config.ConfigLoaderOption
	if daguHome != "" {
		if resolvedHome := fileutil.ResolvePathOrBlank(daguHome); resolvedHome != "" {
			configLoaderOpts = append(configLoaderOpts, config.WithAppHomeDir(resolvedHome))
		}
	}

	// Use a custom config file if provided via the command flag "config"
	cfgPath, err := cmd.Flags().GetString("config")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get config flag: %w", err)
	}
	if cfgPath != "" {
		configLoaderOpts = append(configLoaderOpts, config.WithConfigFile(cfgPath))
	}

	configLoaderOpts = append(configLoaderOpts, config.WithFlags(setFlags(cmd, flags)))
	service, err := runsDesktopService(cmd)
	if err != nil {
		return nil, nil, err
	}
	if service {
		configLoaderOpts = append(configLoaderOpts, config.WithDesktopService())
	}

	// Set service type based on command to load only necessary config sections
	configLoaderOpts = append(configLoaderOpts, config.WithService(serviceForCommand(commandFamilyName(cmd))))
	configLoaderOpts = append(configLoaderOpts, opts...)

	loader := config.NewConfigLoader(v, configLoaderOpts...)
	cfg, err := loader.Load()
	if err != nil {
		return nil, nil, err
	}
	// Before the command creates any state.
	if err := runAsServiceUser(cmd, cfg.Paths.DataDir); err != nil {
		return nil, nil, err
	}
	return cfg, loader, nil
}

func commandFamilyName(cmd *cobra.Command) string {
	if isContextCommand(cmd) {
		return "context"
	}
	// A subcommand is named by its path below the root, so one named like a
	// top-level command, as "backfill start", does not take on its config or
	// its context scope.
	var path []string
	for current := cmd; current.HasParent(); current = current.Parent() {
		path = append([]string{current.Name()}, path...)
	}
	if len(path) == 0 {
		return cmd.Name()
	}
	return strings.Join(path, " ")
}

func isContextCommand(cmd *cobra.Command) bool {
	for current := cmd; current != nil; current = current.Parent() {
		if current.Name() == "context" {
			return true
		}
	}
	return false
}

func requestedCLIContextName(cmd *cobra.Command) (string, error) {
	if cmd.Flags().Lookup("context") == nil {
		return "", nil
	}
	contextName, err := cmd.Flags().GetString("context")
	if err != nil {
		return "", fmt.Errorf("failed to get context flag: %w", err)
	}
	return strings.TrimSpace(contextName), nil
}

func resolveCLIContext(cmd *cobra.Command, store *cliContextStore, requested string) (string, *cliContext, error) {
	contextName := strings.TrimSpace(requested)
	var err error
	if contextName == "" {
		contextName, err = store.Current(cmd.Context())
		if err != nil {
			return "", nil, fmt.Errorf("failed to resolve current context: %w", err)
		}
	}
	if contextName == "" {
		contextName = localContextName
	}
	ctx, err := store.Get(cmd.Context(), contextName)
	if err != nil {
		return "", nil, fmt.Errorf("failed to resolve context %q: %w", contextName, err)
	}
	return contextName, ctx, nil
}

func shouldFailForContextStoreError(cmd *cobra.Command, scope commandScope, requested string) bool {
	if isContextCommand(cmd) {
		return true
	}
	if scope == commandScopeStatic {
		return false
	}
	return requested != "" && requested != localContextName
}

func shouldFailForContextResolutionError(scope commandScope, requested string) bool {
	if requested == "" {
		return false
	}
	if requested == localContextName {
		return false
	}
	return scope != commandScopeStatic
}

func (c *Context) IsRemote() bool {
	return c != nil && c.Remote != nil && c.ContextName != localContextName
}

func eventSourceServiceForCommand(cmdName string) string {
	switch cmdName {
	case "scheduler":
		return eventstore.SourceServiceScheduler
	case "server":
		return eventstore.SourceServiceServer
	case "coordinator":
		return eventstore.SourceServiceCoordinator
	default:
		return eventstore.SourceServiceCLI
	}
}

// serviceForCommand determines which config.Service to load for a given command name.
// Returns the appropriate service type for the command, or ServiceNone to load all config.
func serviceForCommand(cmdName string) config.Service {
	switch cmdName {
	case "server":
		return config.ServiceServer
	case "scheduler":
		return config.ServiceScheduler
	case "worker", workerInviteCommandName:
		return config.ServiceWorker
	case "coordinator":
		return config.ServiceCoordinator
	case "start", "restart", "retry", "dry", "exec", "test":
		return config.ServiceAgent
	default:
		// For all other commands (status, stop, validate, etc.), load all config
		return config.ServiceNone
	}
}

// isWorkerCommand reports whether the command family runs on a worker
// host. Such a command loads the worker's configuration and opens no run
// or namespace stores, so it works on a host that only runs workers.
func isWorkerCommand(name string) bool {
	return name == "worker" || name == workerInviteCommandName
}

// opensNoState reports whether the command family needs only the
// configuration, so that starting it neither creates nor migrates state. Its
// Context has no run or namespace stores.
func opensNoState(name string) bool {
	return name == "upgrade"
}

// servesNamespaces reports whether the command starts a process that serves
// every namespace.
func servesNamespaces(cmdName string) bool {
	switch cmdName {
	case "server", "scheduler", "coordinator", "start-all":
		return true
	default:
		return false
	}
}

// launchesRuns reports whether cmdName names a long-running command that
// launches runs.
func launchesRuns(cmdName string) bool {
	switch cmdName {
	case "start-all", "scheduler", "server", "worker":
		return true
	default:
		return false
	}
}

func isProgressOutputCommand(cmdName string) bool {
	switch cmdName {
	case "start", "restart", "retry", "dry", "exec":
		return true
	default:
		return false
	}
}

// NewCoordinatorClient creates a new coordinator client using the global peer configuration.
// Its calls for runs address the runs the command records.
// Returns a nil client when the coordinator is disabled via configuration.
func (c *Context) NewCoordinatorClient() (coordinator.Client, error) {
	if !c.Config.Coordinator.Enabled {
		return nil, nil
	}
	return c.coordinatorClient()
}

// coordinatorEnabled reports the key coordinator.enabled, which run
// commands read from the loader since they load no coordinator section. A
// process that reaches the coordinator of the desktop service has one
// while that coordinator is known, as the service runs none by default.
func (c *Context) coordinatorEnabled() bool {
	if c.desktopCoordinator != nil {
		return c.desktopCoordinator.current() != nil
	}
	if c.configLoader == nil {
		return c.Config.Coordinator.Enabled
	}
	return c.configLoader.CoordinatorEnabled()
}

// coordinatorClient creates a coordinator client using the global peer
// configuration, whether or not this host enables a coordinator.
func (c *Context) coordinatorClient() (coordinator.Client, error) {
	clientConfig := coordinator.ConfigFromPeer(c.clientPeer())
	clientConfig.WorkspaceBundleDir = workspacebundle.StoreDir(c.Config.Paths.DataDir)
	clientConfig.LocalRegistry = c.Persistence.ServiceRegistry
	clientConfig.LocalAddress = launcher.LocalCoordinatorAddress
	if err := clientConfig.Validate(); err != nil {
		return nil, fmt.Errorf("invalid coordinator client configuration: %w", err)
	}
	return coordinator.InNamespace(coordinator.New(c.Persistence.ServiceRegistry, clientConfig), c.dispatchNamespace()), nil
}

// runOwner reaches the running DAG-runs of c, on this host and on workers.
func (c *Context) runOwner() *runtime.Manager {
	manager := c.DAGRunMgr.WithWorkerBell(c.workerBell())
	return &manager
}

// workerBell returns a bell for runtime.Manager.WithWorkerBell. A command rings
// until its run answers, so all rings share a client, which lives as long as the
// command.
func (c *Context) workerBell() func(ctx context.Context, run *ir.DAGRunStatus, op string) error {
	coordinatorClient := sync.OnceValues(c.coordinatorClient)
	return func(ctx context.Context, run *ir.DAGRunStatus, op string) error {
		client, err := coordinatorClient()
		if err != nil {
			return err
		}
		return coordinator.RingRun(ctx, client, run, op)
	}
}

// clientPeer returns the peer settings of this process's clients of a
// coordinator.
func (c *Context) clientPeer() config.Peer {
	if c.desktopCoordinator != nil {
		return desktopClientPeer(c.Config.Core.Peer)
	}
	return c.Config.Core.Peer
}

// SubWorkflowRunnerFactory returns the runners of the sub-DAGs of a run that
// workerID executes with stores. Its in-process sub-DAGs share the run's
// stores, so they take tokens from the run's broker.
func (c *Context) SubWorkflowRunnerFactory(stores executionStores, workerID string) func(context.Context) (runtimeexec.SubWorkflowRunner, error) {
	return coordinator.NewSubWorkflowRunnerFactory(coordinator.SubWorkflowRunnerConfig{
		DAGRunMgr:          c.DAGRunMgr,
		DAGRepository:      c.Persistence.DAGRepository,
		DAGRunRepository:   c.Persistence.DAGRunRepository,
		QueueStore:         c.Persistence.QueueStore,
		StateStore:         c.Persistence.StateStore,
		SecretStore:        stores.SecretStore,
		SecretResolver:     stores.subDAGSecretResolver(),
		ConnectionChecker:  stores.subDAGConnections(workerID),
		NewIdentitySource:  stores.newIdentitySourceFor(workerID),
		ProfileStore:       stores.ProfileStore,
		ProfileResolver:    stores.subDAGProfileResolver(),
		ServiceRegistry:    c.Persistence.ServiceRegistry,
		PeerConfig:         c.clientPeer(),
		LocalAddress:       launcher.LocalCoordinatorAddress,
		WorkspaceBundleDir: workspacebundle.StoreDir(c.Config.Paths.DataDir),
		DefaultExecMode:    c.Config.DefaultExecMode,
		WorkerID:           "local",
		DAGRunLogDir:       c.namespacePaths().LogDir,
		DAGRunArtifactDir:  c.namespacePaths().ArtifactDir,
		DAGScope:           c.subDAGScope(),
		EnqueueStoresFor:   c.enqueueStores(),
		Namespace:          c.dispatchNamespace(),
		LocalOnly:          c.localChildren,
	})
}

// StringParam retrieves a string parameter from the command line flags.
// It checks if the parameter is wrapped in quotes and removes them if necessary.
func (c *Context) StringParam(name string) (string, error) {
	val, err := c.Command.Flags().GetString(name)
	if err != nil {
		return "", fmt.Errorf("failed to get flag %s: %w", name, err)
	}

	// If it's wrapped in quotes, remove them
	val = stringutil.RemoveQuotes(val)
	return val, nil
}

// getWorkerID retrieves the worker ID from context, defaulting to "local" if not set or on error.
func getWorkerID(ctx *Context) string {
	workerID, err := ctx.StringParam("worker-id")
	if err != nil {
		logger.Warn(ctx, "Failed to read worker-id flag, defaulting to 'local'", tag.Error(err))
		return "local"
	}
	if workerID == "" {
		return "local"
	}
	return workerID
}

// dagRepositoryConfig contains options for creating a DAG repository.
type dagRepositoryConfig struct {
	Cache                 *fileutil.Cache[*ir.DAG] // Optional cache for DAG objects
	SearchPaths           []string                 // Additional search paths for DAG files
	SkipDirectoryCreation bool                     // Skip directory creation (for distributed worker execution)
}

// dagRepository opens another repository of the default namespace's DAGs.
func (c *Context) dagRepository(cfg dagRepositoryConfig) (*persis.DAGRepository, error) {
	return c.namespaceStores.OpenDAGRepository(
		file.WithDAGFileCache(cfg.Cache),
		file.WithDAGSearchPaths(cfg.SearchPaths),
		file.WithDAGSkipDirectoryCreation(cfg.SkipDirectoryCreation),
	)
}

// OpenLogFile creates and opens a log file for a given dag-run.
// It evaluates the log directory, validates settings, creates the log directory,
// builds a filename using the current timestamp and dag-run ID, and then opens the file.
func (c *Context) OpenLogFile(
	dag *ir.DAG,
	dagRunID string,
) (*os.File, error) {
	logPath, err := c.GenLogFileName(dag, dagRunID)
	if err != nil {
		return nil, fmt.Errorf("failed to generate log file name: %w", err)
	}
	return fileutil.OpenOrCreateFile(logPath)
}

// GenLogFileName generates a log file name based on the DAG and dag-run ID.
func (c *Context) GenLogFileName(dag *ir.DAG, dagRunID string) (string, error) {
	return logpath.Generate(c, c.namespacePaths().LogDir, dag.LogDir, dag.Name, dagRunID)
}

// GenArtifactDir generates an artifact directory path for the DAG run when artifacts are enabled.
func (c *Context) GenArtifactDir(dag *ir.DAG, dagRunID string) (string, error) {
	if dag == nil || !dag.ArtifactsEnabled() {
		return "", nil
	}

	dagArtifactDir := ""
	if dag.Artifacts != nil {
		dagArtifactDir = dag.Artifacts.Dir
	}

	return artifactpath.NewRunDir(c, c.namespacePaths().ArtifactDir, dagArtifactDir, dag.Name, dagRunID, time.Now())
}

// NewCommand creates a new command instance with the given cobra command and run function.
func NewCommand(cmd *cobra.Command, flags []commandLineFlag, runFunc func(cmd *Context, args []string) error) *cobra.Command {
	initFlags(cmd, flags...)

	cmd.SilenceUsage = true

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		buildenv.Claim()
		defer buildenv.Release()

		// Setup cpu profiling if enabled.
		cpuProfileEnabled, err := cmd.Flags().GetBool("cpu-profile")
		if err != nil {
			return fmt.Errorf("failed to read cpu-profile flag: %w", err)
		}
		if cpuProfileEnabled {
			f, err := os.Create("cpu.prof")
			if err != nil {
				return fmt.Errorf("failed to create CPU profile file: %w", err)
			}
			_ = pprof.StartCPUProfile(f)
			defer func() {
				pprof.StopCPUProfile()
				if err := f.Close(); err != nil {
					fmt.Printf("Failed to close CPU profile file: %v\n", err)
				}
			}()
		}

		// The launch values leave the environment before the configuration
		// copies it, so no step of the run inherits them.
		launch := claimLaunchEnv()
		ctx, err := newContext(cmd, flags, launch.runPlaced)
		if errors.Is(err, errStoppedStarting) {
			// The desktop service stopped before it started.
			return nil
		}
		if err != nil {
			return fmt.Errorf("initialization error: %w", err)
		}
		if err := ctx.checkDAGFile(args); err != nil {
			return err
		}
		if ctx, err = ctx.inLibraryOf(args); err != nil {
			return err
		}
		ctx.launch = launch
		err = runFunc(ctx, args)
		// That a DAG does not exist is the whole error, whatever the command
		// wanted it for.
		if missing, ok := errors.AsType[*dagNotFoundError](err); ok {
			return ctx.withHint(missing)
		}
		return err
	}

	return cmd
}

// newCommandGroup returns cmd, a group of subcommands, which run without
// one prints its help. It takes the base flags and reads no configuration
// or state, so printing help never migrates state.
func newCommandGroup(cmd *cobra.Command) *cobra.Command {
	initFlags(cmd)
	cmd.SilenceUsage = true
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return cmd.Help()
	}
	return cmd
}

// genRunID creates a new auto-generated dag-run ID.
func genRunID() (string, error) {
	return ir.NewDAGRunID()
}

// validateRunID checks if the dag-run ID is valid and not empty.
func validateRunID(dagRunID string) error {
	return ir.ValidateDAGRunID(dagRunID)
}

// signalListener is an interface for types that can receive OS signals.
type signalListener interface {
	Signal(context.Context, os.Signal)
}

// listenSignals subscribes to SIGINT and SIGTERM signals and forwards them to the provided listener.
// It also listens for context cancellation and signals the listener with an os.Interrupt.
func listenSignals(ctx context.Context, listener signalListener) {
	if signalctx.OSSignalsDisabled(ctx) {
		go func() {
			<-ctx.Done()
			listener.Signal(ctx, os.Interrupt)
		}()
		return
	}
	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		defer signal.Stop(signalChan)

		select {
		// If context is cancelled, signal with os.Interrupt.
		case <-ctx.Done():
			listener.Signal(ctx, os.Interrupt)
		// Forward the received signal.
		case sig := <-signalChan:
			listener.Signal(ctx, sig)
		}
	}()
}

// LogConfig defines configuration for log file creation.
type LogConfig = logpath.Config

// RecordEarlyFailure records a failure in the execution history before the DAG has fully started.
// This is used for infrastructure errors like singleton conflicts or process acquisition failures.
func (c *Context) RecordEarlyFailure(dag *ir.DAG, dagRunID string, err error) error {
	if dag == nil || dagRunID == "" {
		return fmt.Errorf("DAG and dag-run ID are required to record failure")
	}

	// 1. Check whether an attempt already exists for the run ID.
	ref := ir.NewDAGRunRef(dag.Name, dagRunID)
	attempt, findErr := c.Persistence.DAGRunRepository.FindAttempt(c, ref)
	if findErr != nil && !errors.Is(findErr, dagrun.ErrDAGRunIDNotFound) {
		return fmt.Errorf("failed to check for existing attempt: %w", findErr)
	}

	if attempt == nil {
		// 2. Create the attempt if not exists
		att, createErr := c.Persistence.DAGRunRepository.CreateAttempt(c, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
		if createErr != nil {
			return fmt.Errorf("failed to create run to record failure: %w", createErr)
		}
		attempt = att
	}

	// 3. Construct the "Failed" status
	statusBuilder := ir.NewStatusBuilder(dag)
	logPath, logPathErr := c.GenLogFileName(dag, dagRunID)
	if logPathErr != nil {
		logger.Warn(c, "Failed to generate log file path for early failure status",
			tag.Error(logPathErr),
			tag.DAG(dag.Name),
			tag.RunID(dagRunID),
		)
	}
	artifactDir, artifactDirErr := c.GenArtifactDir(dag, dagRunID)
	if artifactDirErr != nil {
		logger.Warn(c, "Failed to generate artifact directory for early failure status",
			tag.Error(artifactDirErr),
			tag.DAG(dag.Name),
			tag.RunID(dagRunID),
		)
	}
	status := statusBuilder.Create(dagRunID, ir.Failed, 0, time.Now(),
		ir.WithLogFilePath(logPath),
		ir.WithArchiveDir(artifactDir),
		ir.WithFinishedAt(time.Now()),
		ir.WithError(err.Error()),
	)

	// 4. Write the status
	if err := attempt.Open(c); err != nil {
		return fmt.Errorf("failed to open attempt for recording failure: %w", err)
	}
	defer func() {
		_ = attempt.Close(c)
	}()

	if err := attempt.Write(c, status); err != nil {
		return fmt.Errorf("failed to write failed status: %w", err)
	}

	return nil
}
