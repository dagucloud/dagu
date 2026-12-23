// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// errNoConnectionTokens fails a token request in a process that has the
// connection store but no locks to refresh under.
var errNoConnectionTokens = errors.New("connection tokens are not available in this process")

// errNoWorkspace refuses the connections of a DAG whose malformed or
// ambiguous workspace labels name no workspace.
var errNoWorkspace = errors.New("the DAG's workspace labels name no single valid workspace")

// ConnectionChecker checks a connection that a run's DAG declares, before
// the run's first step, and hands the declared connections to the run.
type ConnectionChecker interface {
	// CheckConnection returns an error that names the connection when a run
	// whose connections are those of workspace cannot use ref. The
	// workspace is the run's namespace while namespaces are on, and otherwise
	// its DAG's workspace, empty for a DAG without a workspace label.
	CheckConnection(ctx context.Context, workspace string, ref ir.ConnectionRef) error
	// Connections returns where a run whose connections are those of
	// workspace, as CheckConnection takes it, gets the connections it
	// declares and their tokens.
	Connections(workspace string) runtime.Connections
}

// NewStoreConnectionChecker returns a checker that admits connections
// against the store open returns. Its runs take tokens from one broker
// over that store and locks, which keeps the tokens it hands out, so a
// run and its in-process sub-DAGs share them. Their MCP gateway lists
// tool catalogs under catalogLocks; without them, runs have no MCP
// gateway. It calls open once, on first use. onStatusChange, when set,
// receives the status changes that the broker's writes make.
func NewStoreConnectionChecker(
	open func() (connection.Store, error),
	locks connection.Locks,
	catalogLocks connection.CatalogLocks,
	onStatusChange func(context.Context, broker.StatusChange),
) ConnectionChecker {
	return &storeConnectionChecker{open: open, locks: locks, catalogLocks: catalogLocks, onStatusChange: onStatusChange}
}

// NewDisabledConnectionChecker returns a checker that refuses every
// connection a run declares, with connection.ErrDisabled.
func NewDisabledConnectionChecker() ConnectionChecker {
	return disabledConnectionChecker{}
}

type disabledConnectionChecker struct{}

func (disabledConnectionChecker) CheckConnection(_ context.Context, _ string, ref ir.ConnectionRef) error {
	return fmt.Errorf("connection %q: %w", ref.Name, connection.ErrDisabled)
}

// Connections refuses every connection, which reaches a step only when
// the connection is checked at use.
func (disabledConnectionChecker) Connections(string) runtime.Connections {
	return refusedConnections{err: connection.ErrDisabled}
}

// refusedConnections fails every request with err.
type refusedConnections struct{ err error }

var _ runtime.Connections = refusedConnections{}

func (r refusedConnections) Connection(_ context.Context, name string) (*connection.Connection, error) {
	return nil, fmt.Errorf("connection %q: %w", name, r.err)
}

func (r refusedConnections) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	return "", 0, r.err
}

func (r refusedConnections) Rejected(context.Context, *connection.Connection, string, string, time.Duration) (string, time.Duration, error) {
	return "", 0, r.err
}

func (r refusedConnections) Account(context.Context, *connection.Connection) (string, error) {
	return "", r.err
}

// storeConnectionChecker opens its store on first use, so a run whose DAG
// declares no connection reads no connection file.
type storeConnectionChecker struct {
	open           func() (connection.Store, error)
	locks          connection.Locks
	catalogLocks   connection.CatalogLocks
	onStatusChange func(context.Context, broker.StatusChange)
	once           sync.Once
	store          connection.Store
	tokens         *broker.Broker
	err            error
	// gatewayOnce makes gateway, which the runs of the checker share.
	gatewayOnce sync.Once
	gateway     *aigateway.Gateway
	// catalogOnce makes catalog, the tool catalogs that the MCP gateway of
	// the checker's runs reads.
	catalogOnce sync.Once
	catalog     *toolcatalog.Reader
	// liveTokens reads the token state on each request, unlike tokens, so
	// the gateway checks the live status and lists with the token of the
	// generation it lists for.
	liveTokens *broker.Broker
	// staticMCP and gatewayMCP open the gateway's calls of static and of
	// OAuth mcp connections.
	staticMCP  *toolcatalog.StaticMCPLister
	gatewayMCP *toolcatalog.GatewayMCPLister
	catalogErr error
	// dial, when set, opens each connection of the MCP gateway to a server.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (c *storeConnectionChecker) load() error {
	c.once.Do(func() {
		if c.store, c.err = c.open(); c.err != nil || c.locks == nil {
			return
		}
		c.tokens, c.err = broker.New(broker.Config{
			Store:          c.store,
			Locks:          c.locks,
			CacheTokens:    true,
			OnStatusChange: c.onStatusChange,
		})
	})
	return c.err
}

func (c *storeConnectionChecker) CheckConnection(ctx context.Context, workspace string, ref ir.ConnectionRef) error {
	if err := c.load(); err != nil {
		return fmt.Errorf("connection %q: %w", ref.Name, err)
	}
	return connection.Admit(ctx, c.store, workspace, ref.Name, spec.RefConsumers(ref.Consumers), ref.Servers, ref.Origins)
}

func (c *storeConnectionChecker) Connections(workspace string) runtime.Connections {
	return &storeConnections{
		checker:   c,
		workspace: secret.NormalizeWorkspace(workspace),
		conns:     make(map[string]*connection.Connection),
		accounts:  make(map[string]string),
	}
}

// storeConnections are the connections of one workspace. It keeps each
// connection it reads, so it reads each record once; a run names only the
// connections its DAG declares.
type storeConnections struct {
	checker   *storeConnectionChecker
	workspace string

	mu       sync.Mutex
	conns    map[string]*connection.Connection
	accounts map[string]string
}

var _ runtime.Connections = (*storeConnections)(nil)

func (s *storeConnections) Connection(ctx context.Context, name string) (*connection.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if conn, ok := s.conns[name]; ok {
		return conn, nil
	}
	if err := s.checker.load(); err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	conn, err := s.checker.store.Get(ctx, connection.Key{Workspace: s.workspace, Name: name})
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	s.conns[name] = conn
	return conn, nil
}

func (s *storeConnections) Token(ctx context.Context, conn *connection.Connection, resource string, minTTL time.Duration) (string, time.Duration, error) {
	tokens, err := s.tokens()
	if err != nil {
		return "", 0, err
	}
	return tokens.Token(ctx, conn, resource, minTTL)
}

func (s *storeConnections) Rejected(ctx context.Context, conn *connection.Connection, resource, token string, minTTL time.Duration) (string, time.Duration, error) {
	tokens, err := s.tokens()
	if err != nil {
		return "", 0, err
	}
	return tokens.Rejected(ctx, conn, resource, token, minTTL)
}

// Account reads the account from conn's token state. It keeps an account
// it read, so a step that repeats reads it once per run.
func (s *storeConnections) Account(ctx context.Context, conn *connection.Connection) (string, error) {
	s.mu.Lock()
	account, ok := s.accounts[conn.Name]
	s.mu.Unlock()
	if ok {
		return account, nil
	}
	if err := s.checker.load(); err != nil {
		return "", err
	}
	state, err := s.checker.store.TokenState(ctx, conn)
	if err != nil {
		return "", fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	// A connection without an account yet may be connected later in the
	// run, so only a known account is kept.
	if state.Account != "" {
		s.mu.Lock()
		s.accounts[conn.Name] = state.Account
		s.mu.Unlock()
	}
	return state.Account, nil
}

func (s *storeConnections) tokens() (*broker.Broker, error) {
	if err := s.checker.load(); err != nil {
		return nil, err
	}
	if s.checker.tokens == nil {
		return nil, errNoConnectionTokens
	}
	return s.checker.tokens, nil
}

// ModelGatewaySource is the part of a ConnectionChecker that gives a run
// the gateway of its model requests (Spec 094 "Where the Gateway Runs"). A
// checker without it gives its runs no gateway, so a step that names a model
// connection fails before any request.
type ModelGatewaySource interface {
	// ModelGateway returns the gateway of the run runID of dagName, or nil
	// when the checker has none.
	ModelGateway(runID, dagName string) runtime.ModelGateway
}

var _ ModelGatewaySource = (*storeConnectionChecker)(nil)

// processStreams counts the open model streams of the process, so the limits
// of Spec 094 hold across every gateway of the process and for each run.
var processStreams = aigateway.NewStreams(aigateway.Limits{})

// ModelGateway returns the gateway of a local run, in its own process (Spec
// 094 "Local Mode").
func (c *storeConnectionChecker) ModelGateway(runID, dagName string) runtime.ModelGateway {
	return localModelGateway{local: aigateway.NewLocal(c.modelGateway(), runID, dagName)}
}

// modelGateway returns the gateway that the checker's runs share.
func (c *storeConnectionChecker) modelGateway() *aigateway.Gateway {
	c.gatewayOnce.Do(func() {
		// New fails only without a key source.
		c.gateway, _ = aigateway.New(aigateway.Config{Keys: storeModelKeys{checker: c}, Streams: processStreams})
	})
	return c.gateway
}

// storeModelKeys reads the keys of model connections through the checker's
// broker. A process that cannot open the store, or has no locks, fails each
// request.
type storeModelKeys struct {
	checker *storeConnectionChecker
}

var _ aigateway.KeySource = storeModelKeys{}

func (k storeModelKeys) ModelKey(ctx context.Context, conn *connection.Connection) (broker.ModelKey, error) {
	keys, err := k.broker()
	if err != nil {
		return broker.ModelKey{}, err
	}
	return keys.ModelKey(ctx, conn)
}

func (k storeModelKeys) ModelKeyRejected(ctx context.Context, conn *connection.Connection, generation int64) error {
	keys, err := k.broker()
	if err != nil {
		return err
	}
	return keys.ModelKeyRejected(ctx, conn, generation)
}

func (k storeModelKeys) broker() (*broker.Broker, error) {
	if err := k.checker.load(); err != nil {
		return nil, err
	}
	if k.checker.tokens == nil {
		return nil, errNoConnectionTokens
	}
	return k.checker.tokens, nil
}

// localModelGateway is the gateway of a local run, in its own process.
type localModelGateway struct {
	local *aigateway.Local
}

func (g localModelGateway) Transport(step string, conn *connection.Connection, protocol connection.Protocol, stepLog io.Writer) runtime.ModelTransport {
	return g.local.Transport(step, conn, protocol, stepLog)
}

// newModelGateway returns the gateway of the run's model requests, or nil
// when its checker has none.
func (a *Agent) newModelGateway() runtime.ModelGateway {
	source, ok := a.connectionChecker.(ModelGatewaySource)
	if !ok {
		return nil
	}
	return source.ModelGateway(a.dagRunID, a.dag.Name)
}

// runConnections returns where the run gets its connections, or nil when
// the run checks none or is a workflow test case, which reads no
// connection record. A run in a namespace gets its namespace's connections.
// Otherwise a DAG whose labels name no workspace gets none of them. Every
// call returns the same value, so the run's steps and its notifications read
// each connection record once.
func (a *Agent) runConnections() runtime.Connections {
	a.runConnsOnce.Do(func() { a.runConns = a.newRunConnections() })
	return a.runConns
}

func (a *Agent) newRunConnections() runtime.Connections {
	if a.connectionChecker == nil || a.testSideEffects != nil {
		return nil
	}
	if len(a.dag.Connections) == 0 && len(a.dag.MCPConnections) == 0 &&
		!slices.Contains(spec.ConnectionConsumers(a.dag), spec.ConnectionConsumerModel) {
		return nil
	}
	if namespace := a.dagRunMgr.Namespace(); namespace != "" {
		return a.connectionChecker.Connections(namespace)
	}
	name, state := workspace.WorkspaceLabelFromLabels(a.dag.Labels)
	if state == workspace.WorkspaceLabelInvalid {
		return refusedConnections{err: errNoWorkspace}
	}
	return a.connectionChecker.Connections(name)
}

// checkConnections checks every connection the DAG declares, except those
// checked at use, and, with ai.require_connections in the configuration of ctx,
// that each model step uses a model connection, an attempt that takes
// llm.connection one that its CLI can use. Then it checks the effort level
// of each attempt on a model connection against the protocol of its CLI
// there, and that no s3 step has AWS credentials of its own beside the
// identity of a connection. It returns the failures together. A workflow test
// case reads no connection record, as it reads no secret through a provider.
func (a *Agent) checkConnections(ctx context.Context) error {
	if a.testSideEffects != nil {
		return nil
	}
	var errs []error
	required := config.GetConfig(ctx).AI.RequireConnections
	if required {
		errs = spec.MissingModelConnections(a.dag)
	}
	if a.connectionChecker == nil {
		return errors.Join(errs...)
	}
	if conns := a.runConnections(); required && conns != nil {
		lookup := conns.Connection
		if src, ok := conns.(inheritedConnectionSource); ok {
			lookup = src.InheritedConnection
		}
		errs = append(errs, spec.InheritedConnectionErrors(a.dag, func(name, cli string) error {
			conn, err := lookup(ctx, name)
			if err != nil {
				return err
			}
			_, err = conn.ProtocolFor(spec.RefConsumer(cli))
			return err
		})...)
	}
	namespace := a.dagRunMgr.Namespace()
	name, state := workspace.WorkspaceLabelFromLabels(a.dag.Labels)
	for _, ref := range slices.Concat(a.dag.Connections, a.dag.MCPConnections) {
		if ref.CheckAtUse {
			continue
		}
		if namespace != "" {
			errs = append(errs, a.checkNamespaceConnection(ctx, namespace, ref))
			continue
		}
		// A malformed or ambiguous label names no workspace, and only a DAG
		// without the label may use the .global connections.
		if state == workspace.WorkspaceLabelInvalid {
			errs = append(errs, fmt.Errorf("connection %q: %w", ref.Name, errNoWorkspace))
			continue
		}
		if err := a.connectionChecker.CheckConnection(ctx, name, ref); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	conns := a.runConnections()
	if conns == nil {
		return nil
	}
	// The protocol, and with it the effort levels of a CLI, comes from the
	// record of the connection, which the load does not read. So does the
	// provider of an identity.
	errs = spec.ProtocolEffortErrors(a.dag, required, func(use agentcli.ModelConnection) (connection.Protocol, error) {
		lookup := conns.Connection
		if src, ok := conns.(inheritedConnectionSource); ok && use.Inherited {
			lookup = src.InheritedConnection
		}
		conn, err := lookup(ctx, use.Name)
		if err != nil {
			return "", err
		}
		return conn.ProtocolFor(spec.RefConsumer(use.Provider))
	})
	errs = append(errs, spec.S3IdentityConnectionErrors(a.dag, func(name string) (connection.Provider, error) {
		conn, err := conns.Connection(ctx, name)
		if err != nil {
			return "", err
		}
		return conn.Provider, nil
	})...)
	return errors.Join(errs...)
}

// inheritedConnectionSource answers the binding of the DAG's llm.connection
// that harness.run attempts naming no connection can take, apart from the
// admission of the DAG's other uses of it, as the connections of a run on a
// worker do.
type inheritedConnectionSource interface {
	InheritedConnection(ctx context.Context, name string) (*connection.Connection, error)
}

// checkNamespaceConnection checks ref among the connections of namespace, the
// run's namespace.
func (a *Agent) checkNamespaceConnection(ctx context.Context, namespace string, ref ir.ConnectionRef) error {
	err := a.connectionChecker.CheckConnection(ctx, namespace, ref)
	if errors.Is(err, connection.ErrNotFound) {
		return fmt.Errorf("%w: %q in namespace %q", connection.ErrNotFound, ref.Name, namespace)
	}
	return err
}
