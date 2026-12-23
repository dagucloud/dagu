// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"sync/atomic"

	"github.com/dagucloud/dagu/v2/internal/audit"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/connection/modelcatalog"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/dagpin"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
	"github.com/dagucloud/dagu/v2/internal/remotenode"
	"github.com/dagucloud/dagu/v2/internal/secret"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
	"github.com/dagucloud/dagu/v2/internal/view"
	"github.com/dagucloud/dagu/v2/internal/wiki"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// Stores contains the persistence dependencies used by the frontend server.
type Stores struct {
	WorkspaceBaseConfig  dagsettings.BaseConfigProvider
	BaseConfig           dagsettings.BaseConfigStore
	Calendar             persis.CalendarStore
	AuthService          *authservice.Service
	UserStore            authmodel.UserStore
	AuthSetupRequired    bool
	RemoteNode           remotenode.Store
	Secret               secret.Store
	Profile              profile.Store
	DAGSettings          dagsettings.Store
	DAGPins              dagpin.Store
	Wiki                 wiki.PageStore
	Notification         notification.Store
	NotificationState    chatbridge.StateStore
	NewNotificationLease func() chatbridge.Lease
	Incident             incident.Store
	IncidentState        chatbridge.StateStore
	NewIncidentLease     func() chatbridge.Lease
	Workspace            workspace.Store
	Upgrade              upgrade.CacheStore
	Audit                audit.Store
	Event                *eventstore.Service
	View                 view.Store
	Inventory            inventory.Store
	HostKeys             inventory.HostKeyStore
	WorkerNodes          inventory.WorkerNodeStore
	PublicWebhooks       publicwebhook.Store
	// Namespaces is the namespace registry. It is nil while namespaces are off.
	Namespaces namespace.Registry
	// DefaultGitSync opens the default namespace's git sync settings, which
	// the UI and API set when git_sync in config.yaml does not.
	DefaultGitSync func() (*store.GitSyncStore, error)
	// Connections keeps OAuth apps and connections. It is nil without
	// encrypted storage or while connections are off, as Connect,
	// ToolCatalog, StaticMCP, ModelCatalog, and ConnectEvents are.
	Connections connection.Store
	// StoredConnections opens the connections that an earlier run stored,
	// or returns nil when there are none. It is set while connections are
	// off, so workspace deletes and renames still check them.
	StoredConnections func() (connection.Store, error)
	// Connect runs connect sessions.
	Connect *connect.Engine
	// ToolCatalog reads the tool catalogs of connections. It is the
	// process's one reader, which Connect's probes also save through.
	ToolCatalog *toolcatalog.Reader
	// StaticMCP lists the tools of static mcp connections for ToolCatalog,
	// and opens their Try it calls.
	StaticMCP *toolcatalog.StaticMCPLister
	// ModelCatalog reads the model catalogs of model connections. It is
	// the process's one reader, so its reads of a catalog join.
	ModelCatalog *modelcatalog.Reader
	// ConnectEvents receives what Connect and Connections report.
	ConnectEvents *ConnectEvents
	// NotificationConnections hands out the notification connection and
	// its tokens to the process's notification service. Its broker caches
	// tokens, so a burst of notifications reads the token state once.
	NotificationConnections broker.Connections
	// ConnectionTokens hands out the tokens of the server's own uses of
	// connections, such as git sync's. It is nil while Connections is.
	ConnectionTokens broker.Source
	// Cloud reads the accounts that Dagu Cloud holds for the server's
	// workspace. It is nil while Connections is.
	Cloud *cloudconn.Client
	// Identity publishes and rotates the keys of the server's identity
	// tokens. It is nil while workload identity is off.
	Identity *identity.Publisher
	// IdentityProber tests identity connections. It is nil while Identity is.
	IdentityProber *probe.Prober
	// RecordConnectionStatus records a status change that this process
	// made to a connection or an OAuth app.
	RecordConnectionStatus func(context.Context, broker.StatusChange)
	// NamespaceLifecycle creates and deletes the registry's namespaces. It is
	// nil while namespaces are off.
	NamespaceLifecycle apiv1.NamespaceLifecycle
	// NamespaceWiki returns the wiki of a registered namespace other than the
	// default one. It is nil while namespaces are off.
	NamespaceWiki func(namespace.Namespace) wiki.PageStore
	// NamespaceWikiDir returns the wiki directory of a registered namespace
	// other than the default one, whether or not it exists yet. The pages of
	// a namespace migrated from a v2 workspace stay in the default wiki
	// directory until it does. It is nil while namespaces are off.
	NamespaceWikiDir func(context.Context, namespace.Namespace) (string, error)
	// BoundUser is the desktop user of the desktop service under builtin
	// authentication. It is nil otherwise.
	BoundUser *authservice.BoundUser
}

// ConnectEvents passes the reports of a connect engine and a connection
// store, which the stores build before the API exists, to the handlers
// that the server sets. A report that comes before its handler is set is
// dropped.
type ConnectEvents struct {
	revoked atomic.Pointer[func(context.Context, connect.Revocation)]
	changed atomic.Pointer[func()]
}

// Changed calls the handler that HandleChanged set.
func (e *ConnectEvents) Changed() {
	if fn := e.changed.Load(); fn != nil {
		(*fn)()
	}
}

// HandleChanged sets the handler of Changed.
func (e *ConnectEvents) HandleChanged(fn func()) {
	e.changed.Store(&fn)
}

// Revoked passes r to the handler that HandleRevoked set.
func (e *ConnectEvents) Revoked(ctx context.Context, r connect.Revocation) {
	if fn := e.revoked.Load(); fn != nil {
		(*fn)(ctx, r)
	}
}

// HandleRevoked sets the handler of Revoked.
func (e *ConnectEvents) HandleRevoked(fn func(context.Context, connect.Revocation)) {
	e.revoked.Store(&fn)
}
