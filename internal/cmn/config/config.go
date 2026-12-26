// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/hostpattern"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// Config holds the overall configuration for the application.
type Config struct {
	Core            Core
	OpenCode        OpenCodeConfig
	Browser         BrowserConfig
	Sandbox         SandboxConfig
	AgentTools      AgentToolsConfig
	AI              AIConfig
	Server          Server
	EventStore      EventStoreConfig
	DAGRuns         DAGRunsConfig
	Webhooks        WebhooksConfig
	Conversations   ConversationsConfig
	Paths           PathsConfig
	DAGDiscovery    DAGDiscoveryConfig
	Secrets         SecretsConfig
	UI              UI
	Queues          Queues
	Coordinator     Coordinator
	Worker          Worker
	Proc            Proc
	Scheduler       Scheduler
	Monitoring      MonitoringConfig
	DefaultExecMode ExecutionMode
	SignalHandling  SignalHandlingConfig
	Cache           CacheMode
	GitSync         GitSyncConfig
	Tunnel          TunnelConfig
	License         LicenseConfig
	Cloud           CloudConfig
	Identity        IdentityConfig
	Notices         []string
	Warnings        []string
	// Sources holds, by config key such as "coordinator.host", where Load
	// found the value of each peer.* key, coordinator.enabled,
	// coordinator.host, worker.coordinators, and each setting of
	// SandboxConfig but deny_network.
	Sources map[string]ValueSource
	// WorkspaceAccessKeys lists the workspace access keys the configuration
	// sets. v3.0 reads them as their namespace equivalents until v3.1.
	WorkspaceAccessKeys []string
	// NamespacesEnabled turns namespaces on. It comes from the undocumented
	// experimental_namespaces key and is off by default.
	NamespacesEnabled bool
	// ConnectionsEnabled turns connections on. It comes from the
	// experimental_connections key and is on by default.
	ConnectionsEnabled bool
	// Desktop is what a process in desktop mode reads from the Dagu Desktop
	// settings, or nil outside desktop mode (Spec 110).
	Desktop *DesktopMode
}

// OpenCodeConfig configures the process-local managed OpenCode service.
type OpenCodeConfig struct {
	Executable     string
	EnvPassthrough []string
}

// BrowserConfig configures the browsers that browser steps start on this
// host.
type BrowserConfig struct {
	// NoSandbox turns off Chromium's sandbox for every browser started on
	// this host, for hosts where the sandbox cannot start. Pages are then
	// isolated from the host only by the operating system user.
	NoSandbox bool
	// MaxOpen is the most browsers open at once on this host, counting
	// browser steps and browser sessions; a browser past it waits for one
	// to close. Zero sets no limit.
	MaxOpen int
	// SlotsDir is where the browsers open on this host are counted toward
	// MaxOpen. Every Dagu process counting in the same directory shares
	// the limit, whatever its data directory. Empty counts them under the
	// data directory, for this Dagu instance alone.
	SlotsDir string
	// ClientCertificates are presented by every browser started on this
	// host, after the certificates a step names itself.
	ClientCertificates []BrowserClientCertificate
	// TrustedCAs add server trust only for the hosts each authority names.
	TrustedCAs []BrowserTrustedCA
	// GuardClientCertificates sends a browser's other https: requests
	// through the certificate proxy too, so the browser never asks the
	// operating system for a client certificate. Unset, it is on whenever
	// the browser presents certificates.
	GuardClientCertificates *bool
	// WriteGate is the least strict write gate mode a browser on this host
	// runs in, one of BrowserWriteGateModes; a step or a session may only
	// ask for a stricter one. Empty runs no gate.
	WriteGate string
	// WritePolicy is the file of the write gate policy browser steps on
	// this host follow: the sign-in endpoints whose writes are sent.
	WritePolicy string
}

// BrowserWriteGateModes are the modes browser.write_gate takes. The write
// gate defines what each does.
var BrowserWriteGateModes = []string{"off", "record", "ask", "rehearse"}

// BrowserTrustedCA adds server certificate authorities for specific hosts.
type BrowserTrustedCA struct {
	Hosts  []string `json:"hosts"`
	CAFile string   `json:"ca_file"`
}

// Validate rejects an authority without a file or valid host patterns.
func (c BrowserTrustedCA) Validate() error {
	if len(c.Hosts) == 0 {
		return errors.New("hosts must list at least one host pattern")
	}
	for _, host := range c.Hosts {
		if err := hostpattern.Validate(host); err != nil {
			return err
		}
	}
	if strings.TrimSpace(c.CAFile) == "" {
		return errors.New("ca_file must name a PEM certificate authority file")
	}
	return nil
}

// BrowserClientCertificate is a TLS client certificate a browser presents to
// the hosts it names, read from a PKCS#12 file or from a PEM certificate and
// key.
type BrowserClientCertificate struct {
	// Hosts are host patterns: a host name or IP address, *.example.com for
	// the subdomains of example.com, or * for every host.
	Hosts    []string `json:"hosts"`
	PFXFile  string   `json:"pfx_file,omitempty"`
	CertFile string   `json:"cert_file,omitempty"`
	KeyFile  string   `json:"key_file,omitempty"`
	// CAFile adds PEM certificates to those trusted for the hosts' servers.
	CAFile string `json:"ca_file,omitempty"`
	// Passphrase or PassphraseFile unlocks PFXFile.
	Passphrase     string `json:"passphrase,omitempty"`
	PassphraseFile string `json:"passphrase_file,omitempty"`
}

// Validate rejects a certificate whose hosts or files are malformed. A host
// holding a ${...} reference is left to be checked once it is resolved.
func (c BrowserClientCertificate) Validate() error {
	if len(c.Hosts) == 0 {
		return errors.New("hosts must list at least one host pattern")
	}
	for _, host := range c.Hosts {
		if strings.Contains(host, "$") {
			continue
		}
		if err := hostpattern.Validate(host); err != nil {
			return err
		}
	}
	switch {
	case c.PFXFile != "" && (c.CertFile != "" || c.KeyFile != ""):
		return errors.New("set either pfx_file or cert_file and key_file, not both")
	case c.PFXFile == "" && (c.CertFile == "" || c.KeyFile == ""):
		return errors.New("set pfx_file, or cert_file and key_file")
	case c.Passphrase != "" && c.PassphraseFile != "":
		return errors.New("set either passphrase or passphrase_file, not both")
	case c.PFXFile == "" && (c.Passphrase != "" || c.PassphraseFile != ""):
		return errors.New("a passphrase applies only to pfx_file; key_file must hold an unencrypted key")
	}
	return nil
}

// DAGDiscoveryConfig controls how DAG definitions are discovered.
type DAGDiscoveryConfig struct {
	Recursive bool
	Symlinks  bool
	// SkipDirs names root-level directories recursive discovery omits.
	SkipDirs []string
}

const DefaultWebhookMaxPayloadSize = 1 * 1024 * 1024

// DefaultConversationMaxSize is the default limit of the files of one agent
// conversation, in bytes.
const DefaultConversationMaxSize int64 = 256 * 1024 * 1024

// GitSyncConfig holds the configuration for Git sync functionality.
type GitSyncConfig struct {
	Enabled     bool
	Repository  string // Format: github.com/org/repo or https://github.com/org/repo.git
	Branch      string
	Path        string // Subdirectory to sync (empty = root)
	Auth        GitSyncAuthConfig
	AutoSync    GitSyncAutoSyncConfig
	PushEnabled bool
	Commit      GitSyncCommitConfig

	// InventoryPath is the node inventory file, from the repository root
	// (empty = none).
	InventoryPath string
}

// IsSet reports whether git_sync sets the default namespace's git sync: it
// turns it on or names a repository.
func (c GitSyncConfig) IsSet() bool {
	return c.Enabled || c.Repository != ""
}

// GitSyncAuthConfig holds authentication configuration for Git operations.
type GitSyncAuthConfig struct {
	Type          string // "token" or "ssh"
	Token         string // Personal access token for HTTPS
	SSHKeyPath    string
	SSHPassphrase string
}

// GitSyncAutoSyncConfig holds configuration for automatic synchronization.
type GitSyncAutoSyncConfig struct {
	Enabled   bool
	OnStartup bool
	Interval  int // Seconds; 0 disables periodic sync
}

// GitSyncCommitConfig holds configuration for Git commits.
type GitSyncCommitConfig struct {
	AuthorName  string // Default: "Dagu"
	AuthorEmail string // Default: "dagu@localhost"
}

// TunnelConfig holds the configuration for tunnel services.
type TunnelConfig struct {
	Enabled       bool
	Tailscale     TailscaleTunnelConfig
	AllowTerminal bool     // Shell of the host through the tunnel. Default: false
	AllowedIPs    []string // Clients of the tunnel, in place of ip_access.allowed_ips (empty = that list)
	RateLimiting  TunnelRateLimitConfig
}

// TailscaleTunnelConfig holds Tailscale settings.
type TailscaleTunnelConfig struct {
	AuthKey  string // Empty requires interactive login
	Hostname string // Machine name in tailnet (default: "dagu")
	Funnel   bool   // Enable public internet access
	HTTPS    bool   // Enable HTTPS for tailnet-only access
	StateDir string // Default: $DAGU_HOME/tailscale
}

// TunnelRateLimitConfig limits the failed sign-ins of each client of the
// tunnel, in place of the server's own limit.
type TunnelRateLimitConfig struct {
	Enabled              bool
	LoginAttempts        int
	WindowSeconds        int
	BlockDurationSeconds int
}

const TunnelProviderTailscale = "tailscale"

// LicenseConfig holds the configuration for license activation.
type LicenseConfig struct {
	Key      string
	CloudURL string
	// ServerName identifies this server in Dagu Console. Empty means the
	// hostname.
	ServerName string
}

// CloudConfig holds what a server with an online license shares with Dagu
// Console.
type CloudConfig struct {
	// Report is how much the server reports to Dagu Console. Empty means it
	// is not set, and the server reports nothing.
	Report ReportLevel
	// Audit is which audit entries the server sends to Dagu Console. Empty
	// means off.
	Audit AuditLevel
	// AuditDrainTimeout is how long a server stopping on a signal may spend
	// sending the audit entries left. Zero stops sending at once.
	AuditDrainTimeout time.Duration
	// RemoteAccess is the highest role a Dagu Cloud user gets on calls Dagu
	// Cloud carries to this server. Empty means it is not set, and an
	// administrator chooses it; until then it is off.
	RemoteAccess RemoteAccessLevel
	// RemoteApprovals lets those calls approve, reject, or push back steps
	// waiting for a person, send messages to waiting chat steps or end
	// their chats, release held steps, and set the status of a step. Nil
	// means it is not set, and an administrator chooses it; until then they
	// cannot.
	RemoteApprovals *bool
	// RunKey is a run key from Dagu Console. With it, a top-level run
	// reports itself to Dagu Console as a job run. Empty reports nothing.
	RunKey string
}

// RemoteAccessLevel is the highest role a Dagu Cloud user gets on a server.
type RemoteAccessLevel string

const (
	// RemoteAccessOff refuses every call from Dagu Cloud.
	RemoteAccessOff RemoteAccessLevel = "off"
	// RemoteAccessViewer lets calls read DAGs, runs, and logs.
	RemoteAccessViewer RemoteAccessLevel = "viewer"
	// RemoteAccessOperator also lets calls start, enqueue, retry, and stop
	// runs of existing DAGs.
	RemoteAccessOperator RemoteAccessLevel = "operator"
	// RemoteAccessDeveloper also lets calls change DAG definitions and run
	// inline specs. DAG steps run commands, so it lets Dagu Cloud users run
	// any command on the host as the user Dagu runs as.
	RemoteAccessDeveloper RemoteAccessLevel = "developer"
)

// AuditLevel is which audit entries a server sends to Dagu Console. It takes
// effect only with local audit on and a license with the audit feature that
// connects to Dagu Console.
type AuditLevel string

const (
	// AuditOff sends nothing.
	AuditOff AuditLevel = "off"
	// AuditChanges sends every entry but successful reads.
	AuditChanges AuditLevel = "changes"
	// AuditAll sends every entry.
	AuditAll AuditLevel = "all"
)

// Sends reports whether the level sends anything.
func (l AuditLevel) Sends() bool {
	return l == AuditChanges || l == AuditAll
}

// ReportLevel is how much a server reports to Dagu Console, beyond the
// license check-in every licensed server makes.
type ReportLevel string

const (
	// ReportOff reports nothing but, after a level that reports, one report
	// saying so.
	ReportOff ReportLevel = "off"
	// ReportHealth reports the server's version and which services run.
	ReportHealth ReportLevel = "health"
	// ReportRuns also reports DAG-run status changes.
	ReportRuns ReportLevel = "runs"
	// ReportErrors also reports why DAG runs failed: each failed step's
	// error message.
	ReportErrors ReportLevel = "errors"
)

// Reports reports whether the level sends anything.
func (l ReportLevel) Reports() bool {
	return l == ReportHealth || l.ReportsRuns()
}

// ReportsRuns reports whether the level sends DAG-run status.
func (l ReportLevel) ReportsRuns() bool {
	return l == ReportRuns || l == ReportErrors
}

// ExecutionMode represents the default execution mode for DAGs.
type ExecutionMode string

const (
	ExecutionModeLocal       ExecutionMode = "local"
	ExecutionModeDistributed ExecutionMode = "distributed"
)

// MonitoringConfig holds the configuration for system monitoring.
// Memory usage: ~4 metrics * (retention / interval) * 16 bytes per point.
type MonitoringConfig struct {
	Retention time.Duration
	Interval  time.Duration
}

// Core contains global configuration settings.
type Core struct {
	Debug                  bool
	LogFormat              string // "json" or "text"
	TZ                     string // e.g., "UTC", "UTC+9", "America/New_York"
	TzOffsetInSec          int
	Location               *time.Location
	DefaultShell           string // Platform default if empty
	SkipExamples           bool   // Skip auto-creation of example DAGs and default base config
	EnvPassthrough         []string
	EnvPassthroughPrefixes []string
	// LoginShellPath is when the commands that launch runs take the PATH of
	// the user's login shell, one of LoginShellPathModes.
	LoginShellPath string
	Peer           Peer
	BaseEnv        BaseEnv
}

// Values of login_shell_path.
const (
	// LoginShellPathAuto takes the login shell PATH when a service manager
	// started the process.
	LoginShellPathAuto = "auto"
	// LoginShellPathAlways always takes the login shell PATH.
	LoginShellPathAlways = "always"
	// LoginShellPathNever keeps the PATH of the process.
	LoginShellPathNever = "never"
)

// LoginShellPathModes are the values login_shell_path takes.
var LoginShellPathModes = []string{LoginShellPathAuto, LoginShellPathAlways, LoginShellPathNever}

// Server contains the API server configuration.
type Server struct {
	Host              string
	Port              int
	PublicURL         string // Absolute external URL used in generated links
	BasePath          string // URL path for reverse proxy subpath hosting
	APIBasePath       string
	Headless          bool
	CheckUpdates      bool
	AllowWebUpgrade   bool
	AccessLog         AccessLogMode // "all", "non-public", or "none" (default)
	LatestStatusToday bool
	TLS               *TLSConfig
	Auth              Auth
	RemoteNodes       []RemoteNode
	Permissions       map[Permission]bool
	StrictValidation  bool
	// CORSAllowedOrigins lists origins allowed to make cross-origin requests.
	// An empty list disables CORS. A literal wildcard explicitly allows every
	// origin without credentials; exact origins enable credentials.
	CORSAllowedOrigins []string
	Metrics            MetricsAccess // "private" or "public"
	Terminal           TerminalConfig
	Audit              AuditConfig
	SSE                SSEConfig
	A2A                A2AConfig
	IPAccess           IPAccessConfig
	// AllowedHosts lists host names the server answers to where no
	// credential is needed: every request with auth mode none, and
	// first-admin setup. Addresses, single-label names, and names under
	// special-use local domains such as localhost, local, internal, and
	// home.arpa are always accepted. Entries are exact names, ".example.com"
	// for a domain and its subdomains, or "*" for any name.
	AllowedHosts []string
	// LocalSocket makes a start-all or server also serve on the local socket
	// of its profile, private to the user who runs it (Spec 110).
	LocalSocket bool
	// LocalSocketUser names the user that a request on the local socket
	// without a credential acts as, under builtin authentication. Empty
	// binds no user.
	LocalSocketUser string
}

// IPAccessConfig restricts HTTP access by client network address.
type IPAccessConfig struct {
	AllowedIPs     []string
	TrustedProxies []string
}

// TerminalConfig contains configuration for the web-based terminal feature.
type TerminalConfig struct {
	// Enabled lets an admin open a shell on the host of the server. A shell
	// in a sandbox needs no setting. Default: false.
	Enabled     bool
	MaxSessions int // Default: 5
}

// A2AConfig contains configuration for publishing workflows as A2A agents.
type A2AConfig struct {
	Enabled bool          // Default: false
	MaxWait time.Duration // Default: 30s
}

// AuditConfig contains configuration for the audit logging feature.
type AuditConfig struct {
	Enabled       bool // Default: true
	RetentionDays int  // Default: 7; 0 = keep forever
}

// EventStoreConfig contains configuration for the centralized event store.
type EventStoreConfig struct {
	Enabled       bool // Default: true
	RetentionDays int  // Default: 1; 0 = keep forever
}

// DAGRunsConfig contains configuration for stored DAG runs.
type DAGRunsConfig struct {
	// RetentionDays is the least number of days a finished DAG run is kept.
	// A DAG keeps its runs for its own hist_retention_days when that is
	// longer, and a DAG that keeps a number of runs is not affected. When
	// set, the scheduler removes the runs past retention of every DAG,
	// whether or not it runs again or is still defined. 0 leaves each DAG
	// its own retention, applied when it starts a run.
	RetentionDays int // Default: 0
}

// WebhooksConfig contains configuration for webhook trigger endpoints.
type WebhooksConfig struct {
	MaxPayloadSize int // Default: 1MiB
}

// ConversationsConfig contains configuration for the agent conversations
// of chat steps.
type ConversationsConfig struct {
	// MaxSize bounds the files of one conversation, in bytes. A turn that
	// would pass it keeps nothing.
	MaxSize int64 // Default: 256MiB
}

// SSEConfig contains configuration for multiplexed SSE streaming.
type SSEConfig struct {
	MaxTopicsPerConnection int
	MaxClients             int
	HeartbeatInterval      time.Duration
	WriteBufferSize        int
	SlowClientTimeout      time.Duration
}

// Permission represents a permission string used in the application.
type Permission string

const (
	PermissionWriteDAGs Permission = "write_dags"
	PermissionRunDAGs   Permission = "run_dags"
)

// AuthMode represents the authentication mode.
type AuthMode string

const (
	AuthModeNone    AuthMode = "none"
	AuthModeBasic   AuthMode = "basic"
	AuthModeBuiltin AuthMode = "builtin"
)

// AccessLogMode represents the HTTP access log mode.
type AccessLogMode string

const (
	AccessLogAll       AccessLogMode = "all"
	AccessLogNonPublic AccessLogMode = "non-public"
	AccessLogNone      AccessLogMode = "none"
)

// MetricsAccess represents the access mode for the metrics endpoint.
type MetricsAccess string

const (
	MetricsAccessPrivate MetricsAccess = "private"
	MetricsAccessPublic  MetricsAccess = "public"
)

// Auth represents the authentication configuration.
type Auth struct {
	Mode    AuthMode
	Basic   AuthBasic
	OIDC    AuthOIDC
	Proxy   AuthTrustedProxy
	Builtin AuthBuiltin
	// External delegates authorization to an external policy decision point.
	External AuthExternal
}

// AuthBasic represents basic authentication credentials.
type AuthBasic struct {
	Username string
	Password string
}

// AuthBuiltin represents builtin authentication with RBAC.
type AuthBuiltin struct {
	Token        TokenConfig
	InitialAdmin InitialAdmin
	// ServiceAccounts are the service accounts that the configuration
	// manages.
	ServiceAccounts []ServiceAccount
}

const maxBuiltinAuthTokenTTL = 365 * 24 * time.Hour

// TokenConfig represents JWT token configuration.
type TokenConfig struct {
	Secret string
	TTL    time.Duration
}

// InitialAdmin holds optional auto-provisioning credentials for the first admin user.
// When configured and no users exist, the server creates this admin at startup.
type InitialAdmin struct {
	Username string
	Password string
}

// IsConfigured returns true when both username and password are set.
func (ia InitialAdmin) IsConfigured() bool {
	return ia.Username != "" && ia.Password != ""
}

// ServiceAccount is a service account that builtin auth keeps as declared,
// with APIKey as its only API key.
type ServiceAccount struct {
	Name        string
	Description string
	// Role applies to every workspace and namespace.
	Role            auth.Role
	AllowedSurfaces []auth.APIKeySurface
	// APIKey is the content of api_key_file.
	APIKey string
}

// AuthOIDC represents OIDC authentication configuration.
// OIDC is available as an integration under builtin auth mode (auth.mode=builtin).
type AuthOIDC struct {
	ClientID     string
	ClientSecret string
	ClientURL    string   // Application URL for callback
	Issuer       string   // OIDC provider URL
	Scopes       []string // Default: openid, profile, email
	Whitelist    []string // Email addresses always allowed

	// Builtin-specific fields
	AutoSignup     bool     // Default: true
	AllowedDomains []string // Email domain whitelist
	ButtonLabel    string   // Default: "Login with SSO"
	RoleMapping    OIDCRoleMapping
}

// OIDCPolicy contains the OIDC settings evaluated for each login.
type OIDCPolicy struct {
	AutoSignup     bool
	AllowedDomains []string
	Whitelist      []string
	RoleMapping    OIDCRoleMapping
}

// Policy returns the login-time policy from the OIDC configuration.
func (o AuthOIDC) Policy() OIDCPolicy {
	return OIDCPolicy{
		AutoSignup:     o.AutoSignup,
		AllowedDomains: o.AllowedDomains,
		Whitelist:      o.Whitelist,
		RoleMapping:    o.RoleMapping,
	}
}

// IsConfigured returns true if all required OIDC fields are set.
func (o AuthOIDC) IsConfigured() bool {
	return o.ClientID != "" && o.ClientSecret != "" && o.ClientURL != "" && o.Issuer != ""
}

// OIDCRoleMapping defines how OIDC claims are mapped to Dagu roles.
type OIDCRoleMapping struct {
	DefaultRole            string                          // Default: "viewer"
	GroupsClaim            string                          // Default: "groups"
	GroupMappings          map[string]string               // IdP group -> Dagu role
	WorkspaceMappings      map[string][]OIDCWorkspaceGrant // IdP group -> workspace grants
	DefaultWorkspaceAccess string                          // Default: "all"; required with workspace mappings
	RoleAttributePath      string                          // jq expression for role extraction
	RoleAttributeStrict    bool                            // Deny login if no global or workspace mapping matches
	SkipOrgRoleSync        bool                            // Keep first-login role and workspace access assignments
	// NamespaceMappings and DefaultNamespaceAccess apply in place of the
	// workspace keys while namespaces are on, and are empty while they are off.
	NamespaceMappings      map[string][]NamespaceMappingGrant // IdP group -> namespace grants
	DefaultNamespaceAccess string                             // Default: "all"; required with namespace mappings
	// DefaultAccessFromWorkspaceKey reports that DefaultNamespaceAccess was
	// read from default_workspace_access, whose "none" kept v2's meaning:
	// viewer on the default namespace for a user no mapping matches.
	DefaultAccessFromWorkspaceKey bool
}

// OIDCWorkspaceGrant assigns an OIDC group member a role in one workspace.
type OIDCWorkspaceGrant struct {
	Workspace string `mapstructure:"workspace" json:"workspace"`
	Role      string `mapstructure:"role" json:"role"`
}

// NamespaceMappingGrant assigns a group member a role in the namespace with the
// given name.
type NamespaceMappingGrant struct {
	Namespace string `mapstructure:"namespace" json:"namespace" yaml:"namespace"`
	Role      string `mapstructure:"role" json:"role" yaml:"role"`
	// LegacyNamespace holds the deprecated key of Namespace. Load moves it
	// to Namespace.
	LegacyNamespace string `mapstructure:"project" json:"project,omitempty" yaml:"project,omitempty"`
}

const (
	// OIDCDefaultWorkspaceAccessAll grants unmatched users access to every workspace.
	OIDCDefaultWorkspaceAccessAll = "all"
	// OIDCDefaultWorkspaceAccessNone denies unmatched users access to named workspaces.
	OIDCDefaultWorkspaceAccessNone = "none"
)

// WorkspaceAccessPolicyActive reports whether OIDC login manages workspace access.
// While namespaces are on, it also reports whether login manages namespace
// grants.
func (m OIDCRoleMapping) WorkspaceAccessPolicyActive() bool {
	return len(m.WorkspaceMappings) > 0 || m.DefaultWorkspaceAccess == OIDCDefaultWorkspaceAccessNone ||
		len(m.NamespaceMappings) > 0 || m.DefaultNamespaceAccess == namespaceAccessNone
}

// AuthTrustedProxy configures authentication delegated to an authenticating reverse proxy.
type AuthTrustedProxy struct {
	Enabled     bool
	Source      string
	ButtonLabel string
	Headers     TrustedProxyHeaders
	AutoSignup  bool
	RoleMapping TrustedProxyRoleMapping
}

// TrustedProxyHeaders identifies the headers populated by the authenticating proxy.
type TrustedProxyHeaders struct {
	User   string
	Groups string
}

// TrustedProxyRoleMapping defines how proxy groups map to Dagu authorization.
type TrustedProxyRoleMapping struct {
	DefaultRole            string
	GroupMappings          map[string]string
	WorkspaceMappings      map[string][]TrustedProxyWorkspaceGrant
	DefaultWorkspaceAccess string
	RequireMapping         bool
	SkipOrgRoleSync        bool
	// NamespaceMappings and DefaultNamespaceAccess apply in place of the
	// workspace keys while namespaces are on, and are empty while they are off.
	NamespaceMappings      map[string][]NamespaceMappingGrant
	DefaultNamespaceAccess string
	// DefaultAccessBuiltIn reports that no default access key and no
	// mappings are set, so DefaultNamespaceAccess is the built-in default.
	DefaultAccessBuiltIn bool
	// DefaultAccessFromWorkspaceKey reports that DefaultNamespaceAccess was
	// read from default_workspace_access, whose "none" kept v2's meaning:
	// viewer on the default namespace for a user no mapping matches.
	DefaultAccessFromWorkspaceKey bool
}

// TrustedProxyWorkspaceGrant assigns a proxy group member a role in one workspace.
type TrustedProxyWorkspaceGrant struct {
	Workspace string `mapstructure:"workspace" json:"workspace" yaml:"workspace"`
	Role      string `mapstructure:"role" json:"role" yaml:"role"`
}

const (
	// TrustedProxyDefaultWorkspaceAccessAll grants unmatched users access to every workspace.
	TrustedProxyDefaultWorkspaceAccessAll = "all"
	// TrustedProxyDefaultWorkspaceAccessNone denies unmatched users access to named workspaces.
	TrustedProxyDefaultWorkspaceAccessNone = "none"
)

// AuthExternal configures the external authorization hook. Dagu verifies a
// signed identity token set by an access gateway and asks an OpenID AuthZEN
// policy decision point (PDP) whether the subject may perform each action.
// It stores no users, roles or decisions and requires auth.mode "none".
type AuthExternal struct {
	Enabled bool
	Token   ExternalIdentityToken
	AuthZEN ExternalAuthZEN
}

// ExternalIdentityToken configures verification of the gateway identity token.
type ExternalIdentityToken struct {
	// Header is the request header that carries the compact JWT.
	Header string
	// Issuer is the required "iss" claim.
	Issuer string
	// Audience is a required value of the "aud" claim.
	Audience string
	// MaxAge is the maximum accepted age of the token, measured from "iat".
	MaxAge time.Duration
	// PublicKeysFile is a PEM file or a JWKS document with the verification keys.
	PublicKeysFile string
}

// ExternalAuthZEN configures the AuthZEN policy decision point.
type ExternalAuthZEN struct {
	// BaseURL is the PDP base URL; the evaluation paths are appended to it.
	BaseURL string
	// Timeout bounds each PDP request.
	Timeout time.Duration
	// CacheTTL keeps decisions in memory for this duration; zero disables the cache.
	CacheTTL time.Duration
	// TokenFile optionally holds a bearer token sent to the PDP.
	TokenFile string
}

// PathsConfig represents the file system paths configuration.
type PathsConfig struct {
	DAGsDir         string
	NamespacesDir   string
	WikiDir         string
	WikiDirLegacy   bool
	Executable      string
	LogDir          string
	ArtifactDir     string
	DAGStateDir     string
	DataDir         string
	ToolsDir        string
	SuspendFlagsDir string
	// SuspendFlagsDirLegacy is the fallback suspension directory when the
	// primary directory was not configured explicitly.
	SuspendFlagsDirLegacy string
	AdminLogsDir          string
	EventStoreDir         string
	BaseConfig            string
	CalendarsDir          string
	// A2ADir is the directory of A2A publishing files; defaults to <dags_dir>/a2a.
	A2ADir             string
	AltDAGsDir         string
	DAGRunsDir         string
	DAGRunWorkDir      string
	QueueDir           string
	ProcDir            string
	ServiceRegistryDir string
	UsersDir           string
	APIKeysDir         string
	WebhooksDir        string
	ContextsDir        string
	RemoteNodesDir     string
	WorkspacesDir      string
	ViewsDir           string
	ConfigFileUsed     string
	ConfigFilesUsed    []string
	// DefaultConfigFile is the config.yaml in the config directory, which
	// Load reads when no config file is given.
	DefaultConfigFile string
	// AdminConfigFile is the legacy admin.yaml that Load merged over the
	// config file, or empty.
	AdminConfigFile string
	// HostDir replaces DataDir for the records that HostDataDir describes
	// while DataDir is temporary, or is empty.
	HostDir string
	// Explicit reports which paths the configuration sets rather than
	// leaving to their defaults.
	Explicit ExplicitPaths
}

// HostDataDir returns the directory for the records of what Dagu leaves
// outside its own directories on this host, which a temporary DataDir must
// not take with it.
func (p PathsConfig) HostDataDir() string {
	return cmp.Or(p.HostDir, p.DataDir)
}

// ExplicitPaths reports, for each path, whether config.yaml or the
// environment sets it.
type ExplicitPaths struct {
	// NamespacesDir reports that paths.namespaces_dir, or its deprecated
	// paths.projects_dir, is set rather than defaulted.
	NamespacesDir   bool
	LogDir          bool
	ArtifactDir     bool
	DAGRunsDir      bool
	DAGRunWorkDir   bool
	QueueDir        bool
	SuspendFlagsDir bool
	ProcDir         bool
}

// SecretsConfig holds global defaults for external secret providers.
type SecretsConfig struct {
	Vault      VaultSecretsConfig
	Kubernetes KubernetesSecretsConfig
	AWS        AWSSecretsConfig
	GCP        GCPSecretsConfig
	Azure      AzureSecretsConfig
	Alibaba    AlibabaSecretsConfig
}

// AWSSecretsConfig holds shared AWS Secrets Manager client defaults.
type AWSSecretsConfig struct {
	Region string
}

// GCPSecretsConfig holds shared GCP Secret Manager client defaults.
type GCPSecretsConfig struct {
	ProjectID string
	Location  string
}

// AzureSecretsConfig holds shared Azure Key Vault client defaults.
type AzureSecretsConfig struct {
	VaultURL string
}

// AlibabaSecretsConfig holds shared Alibaba Cloud KMS client defaults.
type AlibabaSecretsConfig struct {
	Region   string
	Endpoint string
	CAFile   string
}

// VaultSecretsConfig holds shared HashiCorp Vault client defaults.
type VaultSecretsConfig struct {
	Address    string
	Token      string
	CACert     string
	ClientCert string
	ClientKey  string
}

// KubernetesSecretsConfig holds shared Kubernetes client defaults.
type KubernetesSecretsConfig struct {
	Namespace  string
	Kubeconfig string
	Context    string
}

// UI holds user interface configuration.
type UI struct {
	LogEncodingCharset    string
	NavbarColor           string
	NavbarTitle           string
	MaxDashboardPageLimit int
	DAGs                  DAGsConfig
}

// DAGsConfig holds DAG list page configuration.
type DAGsConfig struct {
	SortField string
	SortOrder string
}

// RemoteNode represents a remote node configuration.
type RemoteNode struct {
	Name              string
	Description       string
	APIBaseURL        string
	AuthType          string
	BasicAuthUsername string
	BasicAuthPassword string
	AuthToken         string
	SkipTLSVerify     bool
	Timeout           int // seconds; 0 = use default
}

// TLSConfig represents TLS configuration.
type TLSConfig struct {
	CertFile string
	KeyFile  string
	CAFile   string
}

// Queues represents global queue configuration.
type Queues struct {
	Enabled bool
	Config  []QueueConfig
}

// QueueConfig represents individual queue configuration.
type QueueConfig struct {
	Name          string
	MaxActiveRuns int
}

// FindQueueConfig returns the queue config if the queue name is defined in config.
// Returns nil if not found or queues are disabled.
func (c *Config) FindQueueConfig(queueName string) *QueueConfig {
	if !c.Queues.Enabled || c.Queues.Config == nil {
		return nil
	}
	for i := range c.Queues.Config {
		if c.Queues.Config[i].Name == queueName {
			return &c.Queues.Config[i]
		}
	}
	return nil
}

// QueueLimit returns how many runs of a queue run at once: the
// max_active_runs of a configured queue, at least 1, or 1 for a DAG's own
// queue.
func (c *Config) QueueLimit(queueName string) int {
	if queue := c.FindQueueConfig(queueName); queue != nil {
		return max(queue.MaxActiveRuns, 1)
	}
	return 1
}

// Coordinator represents the coordinator service configuration.
type Coordinator struct {
	Enabled    bool   // Default: true
	ID         string // Default: hostname@port
	Host       string // gRPC bind address
	Advertise  string // Registry address (auto-detected if empty)
	Port       int
	HealthPort int // HTTP health check port (default: 8091, 0 disables)
	// WorkerWaitTimeout is how long a dispatch with no healthy matching worker
	// is held for one to register before the run fails. Default: 2m; 0 refuses
	// such a dispatch at once.
	WorkerWaitTimeout time.Duration
	// RequireToken rejects calls that carry neither the peer token, a worker
	// certificate, nor a client certificate that Peer.ClientCaFile verified.
	RequireToken bool
	// RequireTLS refuses calls over h2c on a coordinator with a peer CA.
	RequireTLS bool
}

// Worker represents the worker configuration.
type Worker struct {
	ID            string            // Default: hostname@PID
	MaxActiveRuns int               // Default: 100
	Labels        map[string]string // Capability matching labels
	Coordinators  []string          // Static discovery addresses (host:port)
	HealthPort    int               // HTTP health check port (default: 8092, 0 disables)
	// ShutdownTimeout bounds how long a stopping worker drains running DAG
	// runs before it cancels them. Default: 60s; 0 waits without a bound.
	ShutdownTimeout time.Duration
	// ShareScreen lets developers and admins watch the worker's screen.
	// Default: false.
	ShareScreen bool
	// Invite is worker.invite, which lets the worker enroll for a worker
	// certificate. It is a secret.
	Invite       string
	PostgresPool PostgresPoolConfig
}

// Proc represents local proc-file heartbeat configuration.
type Proc struct {
	HeartbeatInterval time.Duration // Default: 5s
	StaleThreshold    time.Duration // Default: 90s
}

// SignalHandlingConfig controls how supervising Dagu processes handle OS signals.
type SignalHandlingConfig struct {
	// EnablePropagation forwards shutdown signals (SIGINT, SIGTERM) received by
	// a supervising process (server, scheduler, start-all) to the process
	// groups of running DAG-run subprocesses it launched. Default: false.
	EnablePropagation bool
	// DrainTimeout is how long a process stopping on SIGINT or SIGTERM waits
	// for the DAG runs it started to finish, starting no new ones, before it
	// stops them or leaves them running. Default: 0, no wait.
	DrainTimeout time.Duration
}

// Scheduler represents the scheduler configuration.
type Scheduler struct {
	Port                    int           // Health check port (default: 8090)
	LockStaleThreshold      time.Duration // Default: 30s
	LockRetryInterval       time.Duration // Default: 5s
	ZombieDetectionInterval time.Duration // Default: 45s; 0 disables the scheduler's check, and the coordinator then uses 45s
	RetryFailureWindow      time.Duration // Default: 24h; 0 disables DAG-level retry scanning. Current limitation: the window is evaluated from the original DAG-run timestamp/day bucket, not the latest failed attempt timestamp.
	FailureThreshold        int           // Default: 3
	// FailoverRecoveryWindow is how far back a scheduler that takes over from
	// a failed one replays missed schedule slots. 0 disables the replay.
	FailoverRecoveryWindow time.Duration // Default: 2m
	// WakeHold is how long at most the scheduler holds its ticks after the
	// host wakes from sleep, pausing itself until the pause is cleared through
	// the API, so definitions can be refreshed before the first tick. 0 (the
	// default) never holds.
	WakeHold time.Duration
	// BackfillMaxSlots bounds the slots of one backfill.
	BackfillMaxSlots int // Default: 10000
}

// PostgresPoolConfig holds PostgreSQL connection pool settings for workers.
type PostgresPoolConfig struct {
	MaxOpenConns    int // Default: 25
	MaxIdleConns    int // Default: 5
	ConnMaxLifetime int // Seconds (default: 300)
	ConnMaxIdleTime int // Seconds (default: 60)
}

// Peer holds the TLS configuration for peer connections over gRPC.
type Peer struct {
	CertFile      string
	KeyFile       string
	ClientCaFile  string
	SkipTLSVerify bool
	// Insecure selects h2c instead of TLS. It is true while peer.insecure is
	// unset; InsecureUnset tells an unset key from one set to true.
	Insecure bool
	// InsecureUnset reports that peer.insecure is unset. Insecure is then
	// true, but a client with a TLS source still uses built-in TLS.
	InsecureUnset bool
	MaxRetries    int           // Default: 10 (exponential backoff, capped at 30s)
	RetryInterval time.Duration // Default: 1s
	// Token is the shared token peers send to the coordinator. Empty means
	// the token the coordinator generates in TokenFile.
	Token string
	// TokenFile is where the coordinator keeps the token it generates, under
	// the data directory. Processes that share the data directory read it.
	TokenFile string
	// CACertFile is the peer CA certificate. On a coordinator it is the CA
	// that signs peer certificates, with CAKeyFile. On other processes it is
	// the CA that signs coordinator certificates.
	CACertFile string
	// CAKeyFile is the private key of CACertFile. Only a coordinator reads it.
	CAKeyFile string
	// GeneratedCAFile is where the coordinator keeps the CA it generates,
	// under the data directory, when neither a CA nor own certificates are set.
	GeneratedCAFile string
	// PublishedCAFile is the certificate of the CA a coordinator uses, which
	// it keeps under the data directory for the clients that share it.
	PublishedCAFile string
	// FallbackFile is where clients keep, under the data directory, the
	// coordinator addresses on which built-in TLS failed, so later processes
	// on the host use h2c there without another failed handshake.
	FallbackFile string
}

// Validate performs basic validation on the configuration to ensure required fields are set
// and that numerical values fall within acceptable ranges.
func (c *Config) Validate() error {
	if err := c.validateOpenCode(); err != nil {
		return err
	}
	if err := c.validateServer(); err != nil {
		return err
	}
	if err := c.validateUI(); err != nil {
		return err
	}
	if err := c.validateScheduler(); err != nil {
		return err
	}
	if err := c.validateCoordinator(); err != nil {
		return err
	}
	if err := c.validateWorker(); err != nil {
		return err
	}
	if err := c.validateBasicAuth(); err != nil {
		return err
	}
	if err := c.validateTrustedProxyAuth(); err != nil {
		return err
	}
	if err := c.validateBuiltinAuth(); err != nil {
		return err
	}
	if err := c.validateExternalAuth(); err != nil {
		return err
	}
	if err := c.validateExecutionMode(); err != nil {
		return err
	}
	if err := c.validateCloudRemoteAccess(); err != nil {
		return err
	}
	if err := c.validateCloudReport(); err != nil {
		return err
	}
	if err := c.validateCloudAudit(); err != nil {
		return err
	}
	if err := c.validateGitSync(); err != nil {
		return err
	}
	if err := c.validateTunnel(); err != nil {
		return err
	}
	if err := c.validateRemoteNodes(); err != nil {
		return err
	}
	if err := c.validateLicense(); err != nil {
		return err
	}
	if err := c.validateProc(); err != nil {
		return err
	}
	if err := c.validateEventStore(); err != nil {
		return err
	}
	if err := c.validateDAGRuns(); err != nil {
		return err
	}
	if err := c.validateWebhooks(); err != nil {
		return err
	}
	if err := c.validateConversations(); err != nil {
		return err
	}
	if err := ValidatePeerToken(c.Core.Peer.Token); err != nil {
		return fmt.Errorf("peer.token %w", err)
	}
	if err := c.validatePeerCA(); err != nil {
		return err
	}
	return c.validateWorkerInvite()
}

// validatePeerCA rejects peer CA settings that contradict other peer
// settings. Each check involves a CA key, so no setup without one fails.
func (c *Config) validatePeerCA() error {
	peer := c.Core.Peer
	if (peer.CACertFile != "" || peer.CAKeyFile != "") &&
		(peer.CertFile != "" || peer.KeyFile != "" || peer.ClientCaFile != "") {
		return errors.New("use the built-in CA (peer.ca_cert_file, peer.ca_key_file) or your own certificates (peer.cert_file, peer.key_file, peer.client_ca_file), not both")
	}
	if peer.CACertFile != "" && peer.SkipTLSVerify {
		return errors.New("peer.skip_tls_verify turns off the check that peer.ca_cert_file makes: remove one")
	}
	return nil
}

// validateWorkerInvite rejects peer settings that contradict worker.invite,
// which needs built-in TLS.
func (c *Config) validateWorkerInvite() error {
	peer := c.Core.Peer
	if c.Worker.Invite == "" {
		return nil
	}
	if peer.Insecure && !peer.InsecureUnset {
		return errors.New("worker.invite needs TLS: remove peer.insecure: true")
	}
	for _, setting := range []struct {
		key string
		set bool
	}{
		{"peer.cert_file", peer.CertFile != ""},
		{"peer.key_file", peer.KeyFile != ""},
		{"peer.client_ca_file", peer.ClientCaFile != ""},
		{"peer.skip_tls_verify: true", peer.SkipTLSVerify},
	} {
		if setting.set {
			return fmt.Errorf("worker.invite needs the built-in CA: remove %s or the invite", setting.key)
		}
	}
	return nil
}

// ValidatePeerToken rejects a token that gRPC metadata cannot carry, which
// holds any byte outside printable ASCII.
func ValidatePeerToken(token string) error {
	for i := range len(token) {
		if token[i] < 0x20 || token[i] > 0x7e {
			return errors.New("must contain only printable ASCII characters")
		}
	}
	return nil
}

func (c *Config) validateOpenCode() error {
	for _, key := range c.OpenCode.EnvPassthrough {
		normalized := strings.ToUpper(strings.TrimSpace(key))
		if normalized == "OPENCODE_PASSWORD" || normalized == "OPENCODE_SERVER_USERNAME" || normalized == "OPENCODE_SERVER_PASSWORD" || strings.HasPrefix(normalized, "_DAGU_INTERNAL_") {
			return fmt.Errorf("opencode.env_passthrough must not include reserved variable %q", key)
		}
	}
	return nil
}

// validateProc validates proc heartbeat settings to prevent
// configurations that would cause false-positive stale detection.
func (c *Config) validateProc() error {
	p := c.Proc
	if p.HeartbeatInterval > 0 && p.StaleThreshold > 0 && p.HeartbeatInterval >= p.StaleThreshold {
		return fmt.Errorf(
			"proc.heartbeat_interval (%s) must be less than proc.stale_threshold (%s)",
			p.HeartbeatInterval, p.StaleThreshold,
		)
	}
	return nil
}

func (c *Config) validateScheduler() error {
	if c.Scheduler.Port < 0 || c.Scheduler.Port > 65535 {
		return fmt.Errorf("invalid scheduler.port: %d", c.Scheduler.Port)
	}
	if c.Scheduler.FailureThreshold < 0 {
		return fmt.Errorf("scheduler.failure_threshold must be >= 0")
	}
	if c.Scheduler.LockStaleThreshold < 0 {
		return fmt.Errorf("scheduler.lock_stale_threshold must be >= 0")
	}
	if c.Scheduler.LockRetryInterval < 0 {
		return fmt.Errorf("scheduler.lock_retry_interval must be >= 0")
	}
	if c.Scheduler.WakeHold < 0 {
		return fmt.Errorf("scheduler.wake_hold must be >= 0")
	}
	if c.Scheduler.ZombieDetectionInterval < 0 {
		return fmt.Errorf("scheduler.zombie_detection_interval must be >= 0")
	}
	if c.Scheduler.RetryFailureWindow < 0 {
		return fmt.Errorf("scheduler.retry_failure_window must be >= 0")
	}
	if c.Scheduler.FailoverRecoveryWindow < 0 {
		return fmt.Errorf("scheduler.failover_recovery_window must be >= 0")
	}
	return nil
}

func (c *Config) validateEventStore() error {
	if c.EventStore.RetentionDays < 0 {
		return fmt.Errorf("event_store.retention_days must be >= 0")
	}
	return nil
}

func (c *Config) validateDAGRuns() error {
	if c.DAGRuns.RetentionDays < 0 {
		return fmt.Errorf("dag_runs.retention_days must be >= 0")
	}
	return nil
}

func (c *Config) validateWebhooks() error {
	if c.Webhooks.MaxPayloadSize <= 0 {
		return fmt.Errorf("webhooks.max_payload_size must be > 0")
	}
	return nil
}

func (c *Config) validateConversations() error {
	if c.Conversations.MaxSize <= 0 {
		return fmt.Errorf("conversations.max_size must be > 0")
	}
	return nil
}

func (c *Config) validateCoordinator() error {
	if c.Coordinator.Port < 0 || c.Coordinator.Port > 65535 {
		return fmt.Errorf("invalid coordinator.port: %d", c.Coordinator.Port)
	}
	if c.Coordinator.HealthPort < 0 || c.Coordinator.HealthPort > 65535 {
		return fmt.Errorf("invalid coordinator.health_port: %d", c.Coordinator.HealthPort)
	}
	if c.Coordinator.HealthPort != 0 && c.Coordinator.Port == c.Coordinator.HealthPort {
		return fmt.Errorf("coordinator.port and coordinator.health_port must be different when health checks are enabled")
	}
	if c.Coordinator.WorkerWaitTimeout < 0 {
		return fmt.Errorf("invalid coordinator.worker_wait_timeout: %s (must not be negative)", c.Coordinator.WorkerWaitTimeout)
	}
	return nil
}

func (c *Config) validateWorker() error {
	if c.Worker.HealthPort < 0 || c.Worker.HealthPort > 65535 {
		return fmt.Errorf("invalid worker.health_port: %d", c.Worker.HealthPort)
	}
	if c.Worker.ShutdownTimeout < 0 {
		return fmt.Errorf("worker.shutdown_timeout must be >= 0")
	}
	return nil
}

// validateServer validates server-related configuration.
func (c *Config) validateServer() error {
	if c.Server.Port < 0 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid port number: %d", c.Server.Port)
	}
	if c.Server.PublicURL != "" {
		normalized, err := NormalizePublicURL(c.Server.PublicURL)
		if err != nil {
			return err
		}
		c.Server.PublicURL = normalized
	}
	if err := validateIPAccessEntries("ip_access.allowed_ips", c.Server.IPAccess.AllowedIPs); err != nil {
		return err
	}
	if err := validateIPAccessEntries("ip_access.trusted_proxies", c.Server.IPAccess.TrustedProxies); err != nil {
		return err
	}

	if c.Server.TLS != nil {
		if c.Server.TLS.CertFile == "" || c.Server.TLS.KeyFile == "" {
			return fmt.Errorf("TLS configuration incomplete: both cert and key files are required")
		}
	}

	switch c.Server.Auth.Mode {
	case AuthModeNone, AuthModeBasic, AuthModeBuiltin:
		// Valid modes
	default:
		return fmt.Errorf("invalid auth mode: %q (must be one of: none, basic, builtin)", c.Server.Auth.Mode)
	}

	if c.Server.Terminal.MaxSessions <= 0 {
		return fmt.Errorf("terminal.max_sessions must be > 0")
	}
	if c.Server.A2A.MaxWait < 0 {
		return fmt.Errorf("a2a.max_wait must be >= 0")
	}
	if c.Server.A2A.Enabled && c.Server.PublicURL == "" {
		return fmt.Errorf("a2a.enabled requires public_url")
	}
	if c.Server.SSE != (SSEConfig{}) {
		if c.Server.SSE.MaxTopicsPerConnection <= 0 {
			return fmt.Errorf("sse.max_topics_per_connection must be > 0")
		}
		if c.Server.SSE.MaxClients <= 0 {
			return fmt.Errorf("sse.max_clients must be > 0")
		}
		if c.Server.SSE.HeartbeatInterval <= 0 {
			return fmt.Errorf("sse.heartbeat_interval must be > 0")
		}
	}
	if c.Server.SSE.WriteBufferSize < 0 {
		return fmt.Errorf("sse.write_buffer_size must be >= 0")
	}
	if c.Server.SSE.SlowClientTimeout < 0 {
		return fmt.Errorf("sse.slow_client_timeout must be >= 0")
	}

	return nil
}

func validateIPAccessEntries(path string, entries []string) error {
	for i, entry := range entries {
		var err error
		if strings.Contains(entry, "/") {
			prefix, parseErr := netip.ParsePrefix(entry)
			err = parseErr
			if err == nil && prefix.Addr().Is4In6() && prefix.Bits() < 96 {
				err = fmt.Errorf("mapped IPv4 prefix length must be at least 96")
			}
		} else {
			_, err = netip.ParseAddr(entry)
		}
		if err != nil {
			return fmt.Errorf("invalid %s[%d] %q: %w", path, i, entry, err)
		}
	}
	return nil
}

// NormalizePublicURL validates and normalizes the externally reachable UI URL.
func NormalizePublicURL(rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", nil
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid public_url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("public_url must use http or https")
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("public_url must include a host")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("public_url must not include query or fragment")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String(), nil
}

// validateUI validates UI-related configuration.
func (c *Config) validateUI() error {
	if c.UI.MaxDashboardPageLimit < 1 || c.UI.MaxDashboardPageLimit > 1000 {
		return fmt.Errorf("invalid max dashboard page limit: %d (must be 1-1000)", c.UI.MaxDashboardPageLimit)
	}
	return nil
}

// validateBasicAuth validates the basic authentication configuration.
func (c *Config) validateBasicAuth() error {
	if c.Server.Auth.Mode == AuthModeBasic {
		if c.Server.Auth.Basic.Username == "" || c.Server.Auth.Basic.Password == "" {
			return fmt.Errorf("basic auth requires both username and password to be set")
		}
		return nil
	}

	// Error if basic credentials are set under a non-basic mode.
	if c.Server.Auth.Basic.Username != "" || c.Server.Auth.Basic.Password != "" {
		return fmt.Errorf("auth.basic credentials are set but auth.mode is %q; set auth.mode to 'basic' or remove the auth.basic section", c.Server.Auth.Mode)
	}
	return nil
}

// validateBuiltinAuth validates the builtin authentication configuration.
func (c *Config) validateBuiltinAuth() error {
	if c.Server.Auth.Mode != AuthModeBuiltin {
		return nil
	}

	if c.Paths.UsersDir == "" {
		return fmt.Errorf("builtin auth requires paths.users_dir to be set")
	}
	if c.Server.Auth.Builtin.Token.TTL <= 0 {
		return fmt.Errorf("builtin auth requires a positive token TTL")
	}
	if c.Server.Auth.Builtin.Token.TTL > maxBuiltinAuthTokenTTL {
		return fmt.Errorf("builtin auth token TTL must not exceed 8760h (365 days)")
	}

	// Validate initial_admin: both fields must be set, or neither.
	ia := c.Server.Auth.Builtin.InitialAdmin
	if (ia.Username == "") != (ia.Password == "") {
		return fmt.Errorf("auth.builtin.initial_admin requires both username and password to be set, or neither")
	}
	for i, account := range c.Server.Auth.Builtin.ServiceAccounts {
		if account.APIKey == "" {
			return fmt.Errorf("auth.builtin.service_accounts[%d].api_key_file is required", i)
		}
	}
	if err := validateOIDCMappings(c.Server.Auth.OIDC.RoleMapping, c.NamespacesEnabled); err != nil {
		return err
	}

	if c.Server.Auth.OIDC.IsConfigured() {
		return c.validateOIDCForBuiltin()
	}
	return nil
}

// validateOIDCForBuiltin validates OIDC configuration under builtin auth mode.
func (c *Config) validateOIDCForBuiltin() error {
	oidc := c.Server.Auth.OIDC

	if _, err := auth.ParseRole(oidc.RoleMapping.DefaultRole); err != nil {
		return fmt.Errorf("OIDC roleMapping.defaultRole: %w", err)
	}

	if !slices.Contains(oidc.Scopes, "email") {
		if len(oidc.Whitelist) > 0 || len(oidc.AllowedDomains) > 0 {
			return fmt.Errorf("OIDC scopes must include 'email' when whitelist or allowedDomains is configured")
		}
		c.Warnings = append(c.Warnings, "OIDC scopes do not include 'email'; access control features will not work if added later")
	}

	return nil
}

func validateOIDCWorkspaceMappings(mapping OIDCRoleMapping) error {
	if mapping.DefaultWorkspaceAccess == "" && len(mapping.WorkspaceMappings) > 0 {
		return fmt.Errorf(
			"OIDC roleMapping.defaultWorkspaceAccess must be explicitly set to all or none when workspaceMappings is configured",
		)
	}

	switch mapping.DefaultWorkspaceAccess {
	case "", OIDCDefaultWorkspaceAccessAll, OIDCDefaultWorkspaceAccessNone:
	default:
		return fmt.Errorf(
			"OIDC roleMapping.defaultWorkspaceAccess must be one of: all, none (got: %q)",
			mapping.DefaultWorkspaceAccess,
		)
	}

	groups := make([]string, 0, len(mapping.WorkspaceMappings))
	for group := range mapping.WorkspaceMappings {
		groups = append(groups, group)
	}
	slices.Sort(groups)

	for _, group := range groups {
		if strings.TrimSpace(group) == "" {
			return fmt.Errorf("OIDC roleMapping.workspaceMappings contains a blank group name")
		}

		grants := mapping.WorkspaceMappings[group]
		if len(grants) == 0 {
			return fmt.Errorf("OIDC roleMapping.workspaceMappings[%q] must contain at least one grant", group)
		}

		seenWorkspaces := make(map[string]struct{}, len(grants))
		for i, grant := range grants {
			if err := workspace.ValidateName(grant.Workspace); err != nil {
				return fmt.Errorf(
					"OIDC roleMapping.workspaceMappings[%q][%d].workspace %q is invalid: %w",
					group, i, grant.Workspace, err,
				)
			}
			if _, exists := seenWorkspaces[grant.Workspace]; exists {
				return fmt.Errorf(
					"OIDC roleMapping.workspaceMappings[%q] contains duplicate workspace %q",
					group, grant.Workspace,
				)
			}
			seenWorkspaces[grant.Workspace] = struct{}{}

			role, err := auth.ParseRole(grant.Role)
			if err != nil {
				return fmt.Errorf(
					"OIDC roleMapping.workspaceMappings[%q][%d].role: %w",
					group, i, err,
				)
			}
			if role == auth.RoleAdmin {
				return fmt.Errorf(
					"OIDC roleMapping.workspaceMappings[%q][%d].role must not be admin",
					group, i,
				)
			}
		}
	}

	return nil
}

func (c *Config) validateTrustedProxyAuth() error {
	trustedProxy := c.Server.Auth.Proxy
	if err := validateTrustedProxySource(trustedProxy.Source); err != nil {
		return err
	}
	if !trustedProxy.Enabled {
		return nil
	}
	if c.Server.Auth.Mode != AuthModeBuiltin {
		return fmt.Errorf("auth.proxy.enabled requires auth.mode to be builtin")
	}
	if c.Server.Headless {
		return fmt.Errorf("auth.proxy.enabled is not supported when headless is true")
	}
	if c.Tunnel.Enabled {
		return fmt.Errorf("auth.proxy.enabled is not supported when tunnel.enabled is true")
	}
	if err := validateTrustedProxyHeaderName("auth.proxy.headers.user", trustedProxy.Headers.User); err != nil {
		return err
	}
	hasMappings := len(trustedProxy.RoleMapping.GroupMappings) > 0 || len(trustedProxy.RoleMapping.WorkspaceMappings) > 0 ||
		len(trustedProxy.RoleMapping.NamespaceMappings) > 0
	if trustedProxy.RoleMapping.RequireMapping && !hasMappings {
		return fmt.Errorf("auth.proxy.role_mapping.require_mapping requires at least one group_mappings or workspace_mappings entry")
	}
	if hasMappings {
		if trustedProxy.Headers.Groups == "" {
			return fmt.Errorf("auth.proxy.headers.groups is required when role mappings are configured")
		}
	}
	if trustedProxy.Headers.Groups != "" {
		if err := validateTrustedProxyHeaderName("auth.proxy.headers.groups", trustedProxy.Headers.Groups); err != nil {
			return err
		}
		if strings.EqualFold(trustedProxy.Headers.User, trustedProxy.Headers.Groups) {
			return fmt.Errorf("auth.proxy.headers.user and auth.proxy.headers.groups must be different")
		}
	}
	if err := validateProxyButtonLabel(trustedProxy.ButtonLabel); err != nil {
		return err
	}
	if err := validateTrustedProxyRoleMapping(trustedProxy.RoleMapping); err != nil {
		return err
	}
	if c.NamespacesEnabled {
		return validateTrustedProxyNamespaceMappings(trustedProxy.RoleMapping)
	}
	return nil
}

func (c *Config) validateExternalAuth() error {
	external := c.Server.Auth.External
	if !external.Enabled {
		return nil
	}
	if c.Server.Auth.Mode != AuthModeNone {
		return fmt.Errorf("auth.external.enabled requires auth.mode to be none (got %q); the external hook does not combine with basic or builtin authentication", c.Server.Auth.Mode)
	}
	if err := validateTrustedProxyHeaderName("auth.external.token.header", external.Token.Header); err != nil {
		return err
	}
	if external.Token.Issuer == "" {
		return fmt.Errorf("auth.external.token.issuer is required")
	}
	if external.Token.Audience == "" {
		return fmt.Errorf("auth.external.token.audience is required")
	}
	if external.Token.MaxAge <= 0 {
		return fmt.Errorf("auth.external.token.max_age must be a positive duration")
	}
	if external.Token.PublicKeysFile == "" {
		return fmt.Errorf("auth.external.token.public_keys_file is required")
	}
	if err := validateExternalAuthZENBaseURL(external.AuthZEN.BaseURL); err != nil {
		return err
	}
	if external.AuthZEN.Timeout <= 0 {
		return fmt.Errorf("auth.external.authzen.timeout must be a positive duration")
	}
	if external.AuthZEN.CacheTTL < 0 {
		return fmt.Errorf("auth.external.authzen.cache_ttl must not be negative")
	}
	return nil
}

func validateExternalAuthZENBaseURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("auth.external.authzen.base_url is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("auth.external.authzen.base_url is not a valid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("auth.external.authzen.base_url must use http or https (got %q)", raw)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("auth.external.authzen.base_url must be an absolute URL without credentials, query or fragment (got %q)", raw)
	}
	return nil
}

func validateTrustedProxySource(source string) error {
	const maxSourceRunes = 128
	if source == "" {
		return nil
	}
	if !utf8.ValidString(source) {
		return fmt.Errorf("auth.proxy.source must be valid UTF-8")
	}
	if strings.TrimSpace(source) != source {
		return fmt.Errorf("auth.proxy.source must not have surrounding whitespace")
	}
	if utf8.RuneCountInString(source) > maxSourceRunes {
		return fmt.Errorf("auth.proxy.source must not exceed %d characters", maxSourceRunes)
	}
	for _, r := range source {
		if unicode.IsControl(r) {
			return fmt.Errorf("auth.proxy.source must not contain control characters")
		}
	}
	return nil
}

func validateTrustedProxyHeaderName(path, name string) error {
	if name == "" {
		return fmt.Errorf("%s is required", path)
	}
	if !isHTTPFieldName(name) {
		return fmt.Errorf("%s must be a valid HTTP header field name", path)
	}
	switch {
	case strings.EqualFold(name, "Authorization"),
		strings.EqualFold(name, "Cookie"),
		strings.EqualFold(name, "Host"):
		return fmt.Errorf("%s must not use the reserved header %q", path, name)
	default:
		return nil
	}
}

func isHTTPFieldName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func validateProxyButtonLabel(label string) error {
	const maxButtonLabelRunes = 128
	if strings.TrimSpace(label) == "" {
		return fmt.Errorf("auth.proxy.button_label must not be empty")
	}
	if !utf8.ValidString(label) {
		return fmt.Errorf("auth.proxy.button_label must be valid UTF-8")
	}
	if utf8.RuneCountInString(label) > maxButtonLabelRunes {
		return fmt.Errorf("auth.proxy.button_label must not exceed %d characters", maxButtonLabelRunes)
	}
	for _, r := range label {
		if unicode.IsControl(r) {
			return fmt.Errorf("auth.proxy.button_label must not contain control characters")
		}
	}
	return nil
}

func validateTrustedProxyRoleMapping(mapping TrustedProxyRoleMapping) error {
	if _, err := auth.ParseRole(mapping.DefaultRole); err != nil {
		return fmt.Errorf("auth.proxy.role_mapping.default_role: %w", err)
	}
	switch mapping.DefaultWorkspaceAccess {
	case TrustedProxyDefaultWorkspaceAccessAll, TrustedProxyDefaultWorkspaceAccessNone:
	default:
		return fmt.Errorf(
			"auth.proxy.role_mapping.default_workspace_access must be one of: all, none (got: %q)",
			mapping.DefaultWorkspaceAccess,
		)
	}

	groups := make([]string, 0, len(mapping.GroupMappings))
	for group := range mapping.GroupMappings {
		groups = append(groups, group)
	}
	slices.Sort(groups)
	for _, group := range groups {
		path := fmt.Sprintf("auth.proxy.role_mapping.group_mappings[%q]", group)
		if err := validateTrustedProxyMappingGroup(path, group); err != nil {
			return err
		}
		if _, err := auth.ParseRole(mapping.GroupMappings[group]); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}

	groups = groups[:0]
	for group := range mapping.WorkspaceMappings {
		groups = append(groups, group)
	}
	slices.Sort(groups)
	for _, group := range groups {
		path := fmt.Sprintf("auth.proxy.role_mapping.workspace_mappings[%q]", group)
		if err := validateTrustedProxyMappingGroup(path, group); err != nil {
			return err
		}
		grants := mapping.WorkspaceMappings[group]
		if len(grants) == 0 {
			return fmt.Errorf("%s must contain at least one grant", path)
		}
		seenWorkspaces := make(map[string]struct{}, len(grants))
		for i, grant := range grants {
			grantPath := fmt.Sprintf("%s[%d]", path, i)
			if err := workspace.ValidateName(grant.Workspace); err != nil {
				return fmt.Errorf("%s.workspace %q is invalid: %w", grantPath, grant.Workspace, err)
			}
			if _, exists := seenWorkspaces[grant.Workspace]; exists {
				return fmt.Errorf("%s contains duplicate workspace %q", path, grant.Workspace)
			}
			seenWorkspaces[grant.Workspace] = struct{}{}
			role, err := auth.ParseRole(grant.Role)
			if err != nil {
				return fmt.Errorf("%s.role: %w", grantPath, err)
			}
			if role == auth.RoleAdmin {
				return fmt.Errorf("%s.role must not be admin", grantPath)
			}
		}
	}

	return nil
}

func validateTrustedProxyMappingGroup(path, group string) error {
	if group == "" {
		return fmt.Errorf("%s must not use an empty group name", path)
	}
	if strings.Trim(group, " \t") != group {
		return fmt.Errorf("%s group name must not have surrounding whitespace", path)
	}
	if !utf8.ValidString(group) {
		return fmt.Errorf("%s group name must be valid UTF-8", path)
	}
	if len(group) > 512 {
		return fmt.Errorf("%s group name must not exceed 512 bytes", path)
	}
	for _, r := range group {
		if unicode.IsControl(r) {
			return fmt.Errorf("%s group name must not contain control characters", path)
		}
	}
	return nil
}

// validateExecutionMode validates the default execution mode.
func (c *Config) validateExecutionMode() error {
	switch c.DefaultExecMode {
	case ExecutionModeLocal, ExecutionModeDistributed:
		return nil
	default:
		return fmt.Errorf("invalid default_execution_mode: %q (must be one of: local, distributed)", c.DefaultExecMode)
	}
}

// validateCloudReport validates what the server reports to Dagu Console.
func (c *Config) validateCloudReport() error {
	switch c.Cloud.Report {
	case "", ReportOff, ReportHealth, ReportRuns, ReportErrors:
		return nil
	default:
		return fmt.Errorf("invalid cloud.report: %q (must be one of: off, health, runs, errors)", c.Cloud.Report)
	}
}

// validateCloudAudit validates which audit entries go to Dagu Console.
func (c *Config) validateCloudAudit() error {
	switch c.Cloud.Audit {
	case "", AuditOff, AuditChanges, AuditAll:
		return nil
	default:
		return fmt.Errorf("invalid cloud.audit: %q (must be one of: off, changes, all)", c.Cloud.Audit)
	}
}

// validateCloudRemoteAccess validates the role cap on calls from Dagu Cloud.
func (c *Config) validateCloudRemoteAccess() error {
	switch c.Cloud.RemoteAccess {
	case "", RemoteAccessOff, RemoteAccessViewer, RemoteAccessOperator, RemoteAccessDeveloper:
		return nil
	default:
		return fmt.Errorf("invalid cloud.remote_access: %q (must be one of: off, viewer, operator, developer)", c.Cloud.RemoteAccess)
	}
}

// validateGitSync validates the Git sync configuration.
func (c *Config) validateGitSync() error {
	if !c.GitSync.Enabled {
		return nil
	}
	if c.GitSync.Repository == "" {
		return fmt.Errorf("git sync requires repository to be set (git_sync.repository)")
	}
	if c.GitSync.Branch == "" {
		return fmt.Errorf("git sync requires branch to be set (git_sync.branch)")
	}

	switch c.GitSync.Auth.Type {
	case "", "token", "ssh":
		// Valid (empty defaults to token)
	default:
		return fmt.Errorf("git sync auth type must be 'token' or 'ssh' (got: %q)", c.GitSync.Auth.Type)
	}

	if c.GitSync.Auth.Type == "ssh" && c.GitSync.Auth.SSHKeyPath == "" {
		return fmt.Errorf("git sync SSH auth requires ssh_key_path to be set")
	}
	if c.GitSync.AutoSync.Interval < 0 {
		return fmt.Errorf("git sync auto_sync.interval must be non-negative (got: %d)", c.GitSync.AutoSync.Interval)
	}
	return nil
}

// validateTunnel validates the tunnel configuration.
func (c *Config) validateTunnel() error {
	if !c.Tunnel.Enabled {
		return nil
	}
	// Public tunnels (Tailscale Funnel) require authentication
	if c.Tunnel.Tailscale.Funnel && c.Server.Auth.Mode == AuthModeNone {
		return fmt.Errorf("tunnel with public access requires authentication; set server.auth.mode=builtin or disable tailscale funnel for private access")
	}
	if err := validateIPAccessEntries("tunnel.allowed_ips", c.Tunnel.AllowedIPs); err != nil {
		return err
	}
	return c.validateTunnelRateLimiting()
}

// validateTunnelRateLimiting validates rate limiting configuration for tunnels.
func (c *Config) validateTunnelRateLimiting() error {
	rl := c.Tunnel.RateLimiting
	if !rl.Enabled {
		return nil
	}
	if c.Server.Auth.Mode != AuthModeBuiltin {
		return fmt.Errorf("tunnel.rate_limiting.enabled requires auth.mode to be builtin (got %q); it limits failed sign-ins at the built-in login, which no other mode has", c.Server.Auth.Mode)
	}
	if rl.LoginAttempts <= 0 {
		return fmt.Errorf("tunnel rate limiting login_attempts must be positive")
	}
	if rl.WindowSeconds <= 0 {
		return fmt.Errorf("tunnel rate limiting window_seconds must be positive")
	}
	if rl.BlockDurationSeconds <= 0 {
		return fmt.Errorf("tunnel rate limiting block_duration_seconds must be positive")
	}
	return nil
}

// IsTunnelPublic returns true if the tunnel exposes the service to the public internet.
func (c *Config) IsTunnelPublic() bool {
	return c.Tunnel.Enabled && c.Tunnel.Tailscale.Funnel
}

// validateRemoteNodes validates the remote node configuration.
func (c *Config) validateRemoteNodes() error {
	for i, n := range c.Server.RemoteNodes {
		if n.Name == "" {
			continue
		}
		if n.APIBaseURL == "" {
			return fmt.Errorf("remote_nodes[%d] (%q): api_base_url is required", i, n.Name)
		}
		if err := validateRemoteNodeAPIBaseURL(n.APIBaseURL); err != nil {
			return fmt.Errorf("remote_nodes[%d] (%q): %w", i, n.Name, err)
		}
		switch n.AuthType {
		case "", "none", "basic", "token":
			// valid
		default:
			return fmt.Errorf("remote_nodes[%d] (%q): invalid auth_type %q (must be one of: none, basic, token)", i, n.Name, n.AuthType)
		}
		if n.AuthType == "basic" {
			if n.BasicAuthUsername == "" || n.BasicAuthPassword == "" {
				return fmt.Errorf("remote_nodes[%d] (%q): basic auth requires both basic_auth_username and basic_auth_password", i, n.Name)
			}
		}
		if n.AuthType == "token" {
			if n.AuthToken == "" {
				return fmt.Errorf("remote_nodes[%d] (%q): token auth requires auth_token", i, n.Name)
			}
		}
		if n.Timeout < 0 {
			return fmt.Errorf("remote_nodes[%d] (%q): timeout must not be negative", i, n.Name)
		}
	}
	return nil
}

func validateRemoteNodeAPIBaseURL(rawURL string) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid api_base_url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("api_base_url must use http or https")
	}
	if parsed.Host == "" {
		return fmt.Errorf("api_base_url must include a host")
	}
	if parsed.User != nil {
		return fmt.Errorf("api_base_url must not include credentials")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("api_base_url must not include query parameters or fragments")
	}
	return nil
}

// validateLicense validates the license configuration.
func (c *Config) validateLicense() error {
	if c.License.CloudURL != "" {
		u, err := url.Parse(c.License.CloudURL)
		if err != nil {
			return fmt.Errorf("invalid license cloud URL: %w", err)
		}
		if u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("license cloud URL must include scheme and host (e.g., https://cloud.example.com)")
		}
		if u.Scheme != "https" {
			return fmt.Errorf("license cloud URL must use HTTPS")
		}
	}
	return nil
}
