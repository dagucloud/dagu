// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

// Definition holds the overall configuration for the application.
// Fields are organized into logical groups for clarity.
type Definition struct {
	// Server settings
	Host               string       `mapstructure:"host"`
	Port               int          `mapstructure:"port"`
	PublicURL          string       `mapstructure:"public_url"`
	BasePath           string       `mapstructure:"base_path"`
	APIBasePath        string       `mapstructure:"api_base_path"`
	APIBaseURL         string       `mapstructure:"api_base_url"` // Deprecated: use APIBasePath
	Headless           *bool        `mapstructure:"headless"`
	CheckUpdates       *bool        `mapstructure:"check_updates"`
	AllowWebUpgrade    *bool        `mapstructure:"allow_web_upgrade"`
	TLS                *TLSDef      `mapstructure:"tls"`
	CORSAllowedOrigins []string     `mapstructure:"cors_allowed_origins"`
	AllowedHosts       []string     `mapstructure:"allowed_hosts"`
	IPAccess           *IPAccessDef `mapstructure:"ip_access"`
	Server             *ServerDef   `mapstructure:"server"`

	// Core settings
	Debug                  bool         `mapstructure:"debug"`
	DefaultShell           string       `mapstructure:"default_shell"`
	LogFormat              string       `mapstructure:"log_format"`      // "json" or "text"
	AccessLog              *string      `mapstructure:"access_log_mode"` // "all", "non-public", or "none" (default)
	TZ                     string       `mapstructure:"tz"`
	EnvPassthrough         []string     `mapstructure:"env_passthrough"`
	EnvPassthroughPrefixes []string     `mapstructure:"env_passthrough_prefixes"`
	LoginShellPath         string       `mapstructure:"login_shell_path"`
	InternetCheckURLs      []string     `mapstructure:"internet_check_urls"`
	OpenCode               *OpenCodeDef `mapstructure:"opencode"`
	Browser                *BrowserDef  `mapstructure:"browser"`
	Sandbox                *SandboxDef  `mapstructure:"sandbox"`

	// Authentication
	Auth *AuthDef `mapstructure:"auth"`

	// Permissions
	PermissionWriteDAGs *bool          `mapstructure:"permission_write_dags"`
	PermissionRunDAGs   *bool          `mapstructure:"permission_run_dags"`
	Permissions         PermissionsDef `mapstructure:"permissions"`

	// Paths (legacy flat fields)
	DAGs            string `mapstructure:"dags"` // Deprecated
	DAGsDir         string `mapstructure:"dags_dir"`
	Executable      string `mapstructure:"executable"`
	LogDir          string `mapstructure:"log_dir"`
	ArtifactDir     string `mapstructure:"artifact_dir"`
	DataDir         string `mapstructure:"data_dir"`
	SuspendFlagsDir string `mapstructure:"suspend_flags_dir"`
	AdminLogsDir    string `mapstructure:"admin_logs_dir"`
	EventStoreDir   string `mapstructure:"event_store_dir"`
	BaseConfig      string `mapstructure:"base_config"`

	// Paths (structured)
	Paths *PathsDef `mapstructure:"paths"`

	// DAG discovery
	DAGDiscovery *DAGDiscoveryDef `mapstructure:"dag_discovery"`

	// Secrets
	Secrets *SecretsDef `mapstructure:"secrets"`

	// UI settings (legacy flat fields)
	LogEncodingCharset    string `mapstructure:"log_encoding_charset"`
	NavbarColor           string `mapstructure:"navbar_color"`
	NavbarTitle           string `mapstructure:"navbar_title"`
	MaxDashboardPageLimit int    `mapstructure:"max_dashboard_page_limit"`
	LatestStatusToday     *bool  `mapstructure:"latest_status_today"`

	// UI settings (structured)
	UI *UIDef `mapstructure:"ui"`

	// Peer connections
	Peer PeerDef `mapstructure:"peer"`

	// Remote nodes
	RemoteNodes []RemoteNodeDef `mapstructure:"remote_nodes"`

	// Services
	Coordinator *CoordinatorDef `mapstructure:"coordinator"`
	Worker      *WorkerDef      `mapstructure:"worker"`
	Proc        *ProcDef        `mapstructure:"proc"`
	Scheduler   *SchedulerDef   `mapstructure:"scheduler"`
	Queues      *QueueConfigDef `mapstructure:"queues"`

	// Execution
	DefaultExecutionMode string `mapstructure:"default_execution_mode"`

	// Signal handling
	SignalHandling *SignalHandlingDef `mapstructure:"signal_handling"`

	// Features
	Monitoring *MonitoringDef `mapstructure:"monitoring"`
	Metrics    *string        `mapstructure:"metrics"` // "public" or "private"
	Cache      *string        `mapstructure:"cache"`   // "low", "normal", or "high"
	Terminal   *TerminalDef   `mapstructure:"terminal"`
	Audit      *AuditDef      `mapstructure:"audit"`
	EventStore *EventStoreDef `mapstructure:"event_store"`
	DAGRuns    *DAGRunsDef    `mapstructure:"dag_runs"`
	Webhooks   *WebhooksDef   `mapstructure:"webhooks"`
	SSE        *SSEDef        `mapstructure:"sse"`
	A2A        *A2ADef        `mapstructure:"a2a"`
	GitSync    *GitSyncDef    `mapstructure:"git_sync"`
	Tunnel     *TunnelDef     `mapstructure:"tunnel"`
	License    *LicenseDef    `mapstructure:"license"`
	Cloud      *CloudDef      `mapstructure:"cloud"`
	// Conversations configures the agent conversations of chat steps.
	Conversations *ConversationsDef `mapstructure:"conversations"`
}

// OpenCodeDef configures the process-local managed OpenCode service.
type OpenCodeDef struct {
	Executable     string   `mapstructure:"executable"`
	EnvPassthrough []string `mapstructure:"env_passthrough"`
}

// SandboxDef holds the settings of the sandboxes of this host (Spec 117).
type SandboxDef struct {
	MaxMemory     string   `mapstructure:"max_memory"`
	MaxCPUs       int      `mapstructure:"max_cpus"`
	MaxDisk       string   `mapstructure:"max_disk"`
	KeepUnused    string   `mapstructure:"keep_unused"`
	DefaultImage  string   `mapstructure:"default_image"`
	DefaultCPUs   int      `mapstructure:"default_cpus"`
	DefaultMemory string   `mapstructure:"default_memory"`
	DefaultDisk   string   `mapstructure:"default_disk"`
	DenyNetwork   []string `mapstructure:"deny_network"`
}

// BrowserDef configures the browsers that browser steps start on this host.
type BrowserDef struct {
	Sandbox                 *bool                         `mapstructure:"sandbox"`
	MaxOpen                 *int                          `mapstructure:"max_open"`
	SlotsDir                string                        `mapstructure:"slots_dir"`
	ClientCertificates      []BrowserClientCertificateDef `mapstructure:"client_certificates"`
	TrustedCAs              []BrowserTrustedCADef         `mapstructure:"trusted_cas"`
	GuardClientCertificates *bool                         `mapstructure:"guard_client_certificates"`
	WriteGate               string                        `mapstructure:"write_gate"`
	WritePolicy             string                        `mapstructure:"write_policy"`
}

// BrowserClientCertificateDef is a TLS client certificate that browsers on
// this host present to the hosts it names.
type BrowserClientCertificateDef struct {
	Hosts          []string `mapstructure:"hosts"`
	PFXFile        string   `mapstructure:"pfx_file"`
	CertFile       string   `mapstructure:"cert_file"`
	KeyFile        string   `mapstructure:"key_file"`
	CAFile         string   `mapstructure:"ca_file"`
	Passphrase     string   `mapstructure:"passphrase"`
	PassphraseFile string   `mapstructure:"passphrase_file"`
}

// BrowserTrustedCADef is a server certificate authority that browsers on
// this host trust for the hosts it names.
type BrowserTrustedCADef struct {
	Hosts  []string `mapstructure:"hosts"`
	CAFile string   `mapstructure:"ca_file"`
}

// DAGDiscoveryDef configures DAG definition discovery.
type DAGDiscoveryDef struct {
	Recursive *bool    `mapstructure:"recursive"`
	Symlinks  *bool    `mapstructure:"symlinks"`
	SkipDirs  []string `mapstructure:"skip_directories"`
}

// -----------------------------------------------------------------------------
// Server Configuration
// -----------------------------------------------------------------------------

// TLSDef configures TLS/SSL encryption.
type TLSDef struct {
	CertFile string `mapstructure:"cert_file"`
	KeyFile  string `mapstructure:"key_file"`
	CAFile   string `mapstructure:"ca_file"`
}

// IPAccessDef configures server-wide HTTP client IP filtering.
type IPAccessDef struct {
	AllowedIPs     []string `mapstructure:"allowed_ips"`
	TrustedProxies []string `mapstructure:"trusted_proxies"`
}

// ServerDef holds the settings under server.
type ServerDef struct {
	LocalSocket     *bool  `mapstructure:"local_socket"`
	LocalSocketUser string `mapstructure:"local_socket_user"`
}

// -----------------------------------------------------------------------------
// Authentication Configuration
// -----------------------------------------------------------------------------

// AuthDef configures authentication for the application.
type AuthDef struct {
	Mode     *string              `mapstructure:"mode"` // "none", "basic", or "builtin"
	Basic    *AuthBasicDef        `mapstructure:"basic"`
	OIDC     *AuthOIDCDef         `mapstructure:"oidc"`
	Proxy    *AuthTrustedProxyDef `mapstructure:"proxy"`
	Builtin  *AuthBuiltinDef      `mapstructure:"builtin"`
	External *AuthExternalDef     `mapstructure:"external"`
}

// AuthBasicDef configures basic authentication credentials.
type AuthBasicDef struct {
	Username     string `mapstructure:"username"`
	Password     string `mapstructure:"password"`
	PasswordFile string `mapstructure:"password_file"`
}

// AuthBuiltinDef configures builtin authentication with RBAC.
type AuthBuiltinDef struct {
	Token           *TokenConfigDef     `mapstructure:"token"`
	InitialAdmin    *InitialAdminDef    `mapstructure:"initial_admin"`
	ServiceAccounts []ServiceAccountDef `mapstructure:"service_accounts"`
}

// TokenConfigDef configures JWT token settings.
type TokenConfigDef struct {
	Secret     string `mapstructure:"secret"`
	SecretFile string `mapstructure:"secret_file"`
	TTL        string `mapstructure:"ttl"`
}

// InitialAdminDef configures the initial admin user for auto-provisioning.
type InitialAdminDef struct {
	Username     string `mapstructure:"username"`
	Password     string `mapstructure:"password"`
	PasswordFile string `mapstructure:"password_file"`
}

// ServiceAccountDef declares a service account that builtin auth keeps as
// declared, with the key in api_key_file as its only API key.
type ServiceAccountDef struct {
	Name            string   `mapstructure:"name"`
	Description     string   `mapstructure:"description"`
	Role            string   `mapstructure:"role"`
	AllowedSurfaces []string `mapstructure:"allowed_surfaces"`
	APIKeyFile      string   `mapstructure:"api_key_file"`
	// APIKey receives the content of APIKeyFile. The key has no inline form.
	APIKey string `mapstructure:"-"`
}

// AuthOIDCDef configures OIDC authentication.
// These fields are used when auth.mode=builtin with an OIDC provider configured.
type AuthOIDCDef struct {
	// ClientID is the OAuth client identifier (Go naming: ID not Id).
	// mapstructure tag uses lowercase "client_id" for YAML compatibility.
	ClientID         string `mapstructure:"client_id"`
	ClientSecret     string `mapstructure:"client_secret"`
	ClientSecretFile string `mapstructure:"client_secret_file"`
	// ClientURL is the application callback URL (Go naming: URL not Url).
	// mapstructure tag uses lowercase "client_url" for YAML compatibility.
	ClientURL      string              `mapstructure:"client_url"`
	Issuer         string              `mapstructure:"issuer"`
	Scopes         []string            `mapstructure:"scopes"`
	Whitelist      []string            `mapstructure:"whitelist"`
	AutoSignup     *bool               `mapstructure:"auto_signup"` // Default: true (builtin mode only)
	AllowedDomains []string            `mapstructure:"allowed_domains"`
	ButtonLabel    string              `mapstructure:"button_label"`
	RoleMapping    *OIDCRoleMappingDef `mapstructure:"role_mapping"`
}

// OIDCRoleMappingDef maps OIDC claims to Dagu roles.
type OIDCRoleMappingDef struct {
	DefaultRole            string                          `mapstructure:"default_role"`             // Default: "viewer"
	GroupsClaim            string                          `mapstructure:"groups_claim"`             // Default: "groups"
	GroupMappings          map[string]string               `mapstructure:"group_mappings"`           // IdP group -> Dagu role
	WorkspaceMappings      map[string][]OIDCWorkspaceGrant `mapstructure:"workspace_mappings"`       // IdP group -> workspace grants
	DefaultWorkspaceAccess string                          `mapstructure:"default_workspace_access"` // Default: "all"; required with workspace mappings
	RoleAttributePath      string                          `mapstructure:"role_attribute_path"`      // jq expression for role extraction
	RoleAttributeStrict    *bool                           `mapstructure:"role_attribute_strict"`    // Deny login if no global or workspace mapping matches
	SkipOrgRoleSync        *bool                           `mapstructure:"skip_org_role_sync"`       // Keep first-login authorization assignments

	NamespaceMappings      map[string][]NamespaceMappingGrant `mapstructure:"namespace_mappings"`       // IdP group -> namespace grants
	DefaultNamespaceAccess string                             `mapstructure:"default_namespace_access"` // Default: "all"; required with namespace mappings
}

// AuthTrustedProxyDef configures authentication delegated to an authenticating reverse proxy.
type AuthTrustedProxyDef struct {
	Enabled     *bool                       `mapstructure:"enabled" yaml:"enabled"`
	Source      *string                     `mapstructure:"source" yaml:"source"`
	ButtonLabel *string                     `mapstructure:"button_label" yaml:"button_label"`
	Headers     *TrustedProxyHeadersDef     `mapstructure:"headers" yaml:"headers"`
	AutoSignup  *bool                       `mapstructure:"auto_signup" yaml:"auto_signup"`
	RoleMapping *TrustedProxyRoleMappingDef `mapstructure:"role_mapping" yaml:"role_mapping"`
}

// TrustedProxyHeadersDef identifies the headers populated by the authenticating proxy.
type TrustedProxyHeadersDef struct {
	User   string `mapstructure:"user" yaml:"user"`
	Groups string `mapstructure:"groups" yaml:"groups"`
}

// TrustedProxyRoleMappingDef maps proxy groups to Dagu authorization.
type TrustedProxyRoleMappingDef struct {
	DefaultRole            *string                                 `mapstructure:"default_role" yaml:"default_role"`
	GroupMappings          map[string]string                       `mapstructure:"group_mappings" yaml:"group_mappings"`
	WorkspaceMappings      map[string][]TrustedProxyWorkspaceGrant `mapstructure:"workspace_mappings" yaml:"workspace_mappings"`
	DefaultWorkspaceAccess *string                                 `mapstructure:"default_workspace_access" yaml:"default_workspace_access"`
	RequireMapping         *bool                                   `mapstructure:"require_mapping" yaml:"require_mapping"`
	SkipOrgRoleSync        *bool                                   `mapstructure:"skip_org_role_sync" yaml:"skip_org_role_sync"`

	NamespaceMappings      map[string][]NamespaceMappingGrant `mapstructure:"namespace_mappings" yaml:"namespace_mappings"`
	DefaultNamespaceAccess *string                            `mapstructure:"default_namespace_access" yaml:"default_namespace_access"`
	// LegacyNamespaceMappings and LegacyDefaultNamespaceAccess hold the
	// deprecated keys of NamespaceMappings and DefaultNamespaceAccess, which
	// Load reads in their place.
	LegacyNamespaceMappings      map[string][]NamespaceMappingGrant `mapstructure:"project_mappings" yaml:"project_mappings"`
	LegacyDefaultNamespaceAccess *string                            `mapstructure:"default_project_access" yaml:"default_project_access"`
}

// AuthExternalDef configures the external authorization hook.
type AuthExternalDef struct {
	Enabled *bool                     `mapstructure:"enabled"`
	Token   *ExternalIdentityTokenDef `mapstructure:"token"`
	AuthZEN *ExternalAuthZENDef       `mapstructure:"authzen"`
}

// ExternalIdentityTokenDef configures verification of the gateway identity token.
type ExternalIdentityTokenDef struct {
	Header         string `mapstructure:"header"`
	Issuer         string `mapstructure:"issuer"`
	Audience       string `mapstructure:"audience"`
	MaxAge         string `mapstructure:"max_age"` // Default: 60s
	PublicKeysFile string `mapstructure:"public_keys_file"`
}

// ExternalAuthZENDef configures the AuthZEN policy decision point.
type ExternalAuthZENDef struct {
	BaseURL   string `mapstructure:"base_url"`
	Timeout   string `mapstructure:"timeout"`   // Default: 2s
	CacheTTL  string `mapstructure:"cache_ttl"` // Default: 0 (no cache)
	TokenFile string `mapstructure:"token_file"`
}

// PermissionsDef configures UI and API permissions.
type PermissionsDef struct {
	WriteDAGs *bool `mapstructure:"write_dags"`
	RunDAGs   *bool `mapstructure:"run_dags"`
}

// -----------------------------------------------------------------------------
// Path Configuration
// -----------------------------------------------------------------------------

// PathsDef configures file system paths.
type PathsDef struct {
	DAGsDir       string `mapstructure:"dags_dir"`
	NamespacesDir string `mapstructure:"namespaces_dir"`
	WikiDir       string `mapstructure:"wiki_dir"`
	// DocsDir is the deprecated name for WikiDir.
	DocsDir            string `mapstructure:"docs_dir"`
	Executable         string `mapstructure:"executable"`
	LogDir             string `mapstructure:"log_dir"`
	ArtifactDir        string `mapstructure:"artifact_dir"`
	DAGStateDir        string `mapstructure:"dag_state_dir"`
	DataDir            string `mapstructure:"data_dir"`
	ToolsDir           string `mapstructure:"tools_dir"`
	SuspendFlagsDir    string `mapstructure:"suspend_flags_dir"`
	AdminLogsDir       string `mapstructure:"admin_logs_dir"`
	EventStoreDir      string `mapstructure:"event_store_dir"`
	BaseConfig         string `mapstructure:"base_config"`
	CalendarsDir       string `mapstructure:"calendars_dir"`
	A2ADir             string `mapstructure:"a2a_dir"`
	AltDagsDir         string `mapstructure:"alt_dags_dir"`
	DAGRunsDir         string `mapstructure:"dag_runs_dir"`
	DAGRunWorkDir      string `mapstructure:"dag_run_work_dir"`
	QueueDir           string `mapstructure:"queue_dir"`
	ProcDir            string `mapstructure:"proc_dir"`
	ServiceRegistryDir string `mapstructure:"service_registry_dir"`
	UsersDir           string `mapstructure:"users_dir"`
	APIKeysDir         string `mapstructure:"api_keys_dir"`
	WebhooksDir        string `mapstructure:"webhooks_dir"`
	ContextsDir        string `mapstructure:"contexts_dir"`
	RemoteNodesDir     string `mapstructure:"remote_nodes_dir"`
	WorkspacesDir      string `mapstructure:"workspaces_dir"`
	ViewsDir           string `mapstructure:"views_dir"`
}

// SecretsDef configures shared defaults for secret providers.
type SecretsDef struct {
	Vault      *VaultSecretsDef      `mapstructure:"vault"`
	Kubernetes *KubernetesSecretsDef `mapstructure:"kubernetes"`
	AWS        *AWSSecretsDef        `mapstructure:"aws"`
	GCP        *GCPSecretsDef        `mapstructure:"gcp"`
	Azure      *AzureSecretsDef      `mapstructure:"azure"`
	Alibaba    *AlibabaSecretsDef    `mapstructure:"alibaba"`
}

// AWSSecretsDef configures global AWS Secrets Manager client defaults.
type AWSSecretsDef struct {
	Region string `mapstructure:"region"`
}

// GCPSecretsDef configures global GCP Secret Manager client defaults.
type GCPSecretsDef struct {
	ProjectID string `mapstructure:"project_id"`
	Location  string `mapstructure:"location"`
}

// AzureSecretsDef configures global Azure Key Vault client defaults.
type AzureSecretsDef struct {
	VaultURL string `mapstructure:"vault_url"`
}

// AlibabaSecretsDef configures global Alibaba Cloud KMS client defaults.
type AlibabaSecretsDef struct {
	Region   string `mapstructure:"region"`
	Endpoint string `mapstructure:"endpoint"`
	CAFile   string `mapstructure:"ca_file"`
}

// VaultSecretsDef configures global HashiCorp Vault client defaults.
type VaultSecretsDef struct {
	Address    string `mapstructure:"address"`
	Token      string `mapstructure:"token"`
	TokenFile  string `mapstructure:"token_file"`
	CACert     string `mapstructure:"ca_cert"`
	ClientCert string `mapstructure:"client_cert"`
	ClientKey  string `mapstructure:"client_key"`
}

// KubernetesSecretsDef configures global Kubernetes client defaults.
type KubernetesSecretsDef struct {
	Namespace  string `mapstructure:"namespace"`
	Kubeconfig string `mapstructure:"kubeconfig"`
	Context    string `mapstructure:"context"`
}

// -----------------------------------------------------------------------------
// UI Configuration
// -----------------------------------------------------------------------------

// UIDef configures the user interface.
type UIDef struct {
	LogEncodingCharset    string      `mapstructure:"log_encoding_charset"`
	NavbarColor           string      `mapstructure:"navbar_color"`
	NavbarTitle           string      `mapstructure:"navbar_title"`
	MaxDashboardPageLimit int         `mapstructure:"max_dashboard_page_limit"`
	DAGs                  *DAGListDef `mapstructure:"dags"`
}

// DAGListDef configures the DAGs list page.
type DAGListDef struct {
	SortField string `mapstructure:"sort_field"`
	SortOrder string `mapstructure:"sort_order"`
}

// -----------------------------------------------------------------------------
// Peer Configuration
// -----------------------------------------------------------------------------

// PeerDef configures TLS for peer gRPC connections.
type PeerDef struct {
	CertFile      string `mapstructure:"cert_file"`
	KeyFile       string `mapstructure:"key_file"`
	ClientCaFile  string `mapstructure:"client_ca_file"`
	SkipTLSVerify bool   `mapstructure:"skip_tls_verify"`
	Insecure      bool   `mapstructure:"insecure"`       // Unset is not false; see Peer.InsecureUnset
	MaxRetries    int    `mapstructure:"max_retries"`    // Default: 10
	RetryInterval string `mapstructure:"retry_interval"` // Default: 1s
	// Token is the shared token that peers send to the coordinator. When
	// empty, peers use the token the coordinator generates in the data
	// directory.
	Token string `mapstructure:"token"`
	// CACertFile is the peer CA certificate. On a coordinator it is the CA
	// that signs peer certificates, with CAKeyFile. On other processes it is
	// the CA that signs coordinator certificates.
	CACertFile string `mapstructure:"ca_cert_file"`
	// CAKeyFile is the private key of CACertFile. Only a coordinator reads it.
	CAKeyFile string `mapstructure:"ca_key_file"`
}

// RemoteNodeDef configures a remote node connection.
type RemoteNodeDef struct {
	Name                  string `mapstructure:"name"`
	Description           string `mapstructure:"description"`
	APIBaseURL            string `mapstructure:"api_base_url"`
	AuthType              string `mapstructure:"auth_type"`
	BasicAuthUsername     string `mapstructure:"basic_auth_username"`
	BasicAuthPassword     string `mapstructure:"basic_auth_password"`
	BasicAuthPasswordFile string `mapstructure:"basic_auth_password_file"`
	AuthToken             string `mapstructure:"auth_token"`
	AuthTokenFile         string `mapstructure:"auth_token_file"`
	SkipTLSVerify         bool   `mapstructure:"skip_tls_verify"`
	Timeout               int    `mapstructure:"timeout"` // seconds; 0 = use default
}

// -----------------------------------------------------------------------------
// Service Configuration
// -----------------------------------------------------------------------------

// CoordinatorDef configures the coordinator service.
type CoordinatorDef struct {
	Enabled    *bool  `mapstructure:"enabled"` // Default: true
	Host       string `mapstructure:"host"`
	Advertise  string `mapstructure:"advertise"` // Auto-detected if empty
	Port       int    `mapstructure:"port"`
	HealthPort int    `mapstructure:"health_port"`
	// WorkerWaitTimeout is a duration string such as "2m". Default: 2m; "0"
	// refuses a dispatch with no healthy matching worker at once.
	WorkerWaitTimeout string `mapstructure:"worker_wait_timeout"`
	// RequireToken limits who may call the coordinator.
	RequireToken bool `mapstructure:"require_token"`
	// RequireTLS refuses calls over h2c on a coordinator with a peer CA.
	RequireTLS bool `mapstructure:"require_tls"`
}

// WorkerDef configures the worker.
type WorkerDef struct {
	ID            string `mapstructure:"id"`
	MaxActiveRuns int    `mapstructure:"max_active_runs"`
	HealthPort    int    `mapstructure:"health_port"`
	// ShutdownTimeout is a duration string such as "60s". Default: 60s; 0
	// waits without a bound.
	ShutdownTimeout string `mapstructure:"shutdown_timeout"`
	// ShareScreen lets the worker's screen be watched. Default: false.
	ShareScreen bool `mapstructure:"share_screen"`
	// Labels accepts either a string "key=value,key2=value2,..." or map[string]string.
	// When string, parsed as comma-separated key=value pairs.
	Labels any `mapstructure:"labels"`
	// Coordinators accepts either a single string URL or []string of URLs.
	// When string, used as single coordinator address.
	Coordinators any `mapstructure:"coordinators"`
	// Invite lets the worker join over built-in TLS: dagu1.<pin>.<secret>.
	Invite       string           `mapstructure:"invite"`
	PostgresPool *PostgresPoolDef `mapstructure:"postgres_pool"`
}

// PostgresPoolDef configures PostgreSQL connection pooling.
// Lifetime fields are specified in seconds.
type PostgresPoolDef struct {
	MaxOpenConns    int `mapstructure:"max_open_conns"`     // Maximum open connections (default: 25)
	MaxIdleConns    int `mapstructure:"max_idle_conns"`     // Maximum idle connections (default: 5)
	ConnMaxLifetime int `mapstructure:"conn_max_lifetime"`  // Maximum connection lifetime in seconds (default: 300)
	ConnMaxIdleTime int `mapstructure:"conn_max_idle_time"` // Maximum idle time in seconds (default: 60)
}

// ProcDef configures local proc-file heartbeat behavior.
type ProcDef struct {
	HeartbeatInterval string `mapstructure:"heartbeat_interval"` // Default: 5s
	StaleThreshold    string `mapstructure:"stale_threshold"`    // Default: 90s
}

// SchedulerDef configures the scheduler.
type SchedulerDef struct {
	Port                    int    `mapstructure:"port"`
	LockStaleThreshold      string `mapstructure:"lock_stale_threshold"`      // Default: 30s
	LockRetryInterval       string `mapstructure:"lock_retry_interval"`       // Default: 5s
	ZombieDetectionInterval string `mapstructure:"zombie_detection_interval"` // Default: 45s; 0 disables the scheduler's check, and the coordinator then uses 45s
	RetryFailureWindow      string `mapstructure:"retry_failure_window"`      // Default: 24h, 0 to disable retry scanning. Current limitation: the window is evaluated from the original DAG-run timestamp/day bucket, not the latest failed attempt timestamp.
	FailoverRecoveryWindow  string `mapstructure:"failover_recovery_window"`  // Default: 2m, 0 to disable
	HeartbeatInterval       string `mapstructure:"heartbeat_interval"`        // Deprecated: use proc.heartbeat_interval
	StaleThreshold          string `mapstructure:"stale_threshold"`           // Deprecated: use proc.stale_threshold
	FailureThreshold        int    `mapstructure:"failure_threshold"`         // Default: 3
	WakeHold                string `mapstructure:"wake_hold"`                 // Default: 0, no hold after the host wakes
	BackfillMaxSlots        int    `mapstructure:"backfill_max_slots"`        // Default: 10000
}

// QueueConfigDef configures global queue settings.
type QueueConfigDef struct {
	Enabled bool       `mapstructure:"enabled"`
	Config  []QueueDef `mapstructure:"config"`
}

// SignalHandlingDef configures how supervising Dagu processes handle OS signals.
type SignalHandlingDef struct {
	// EnablePropagation forwards shutdown signals received by a supervising
	// process (server, scheduler, start-all) to running DAG-run subprocesses.
	EnablePropagation *bool `mapstructure:"enable_propagation"`
	// DrainTimeout is a duration string such as "5m". Default: 0.
	DrainTimeout string `mapstructure:"drain_timeout"`
}

// QueueDef configures an individual queue.
type QueueDef struct {
	Name           string `mapstructure:"name"`
	MaxActiveRuns  *int   `mapstructure:"max_active_runs"` // Deprecated: use MaxConcurrency
	MaxConcurrency int    `mapstructure:"max_concurrency"`
}

// -----------------------------------------------------------------------------
// Feature Configuration
// -----------------------------------------------------------------------------

// MonitoringDef configures system monitoring.
type MonitoringDef struct {
	Retention string `mapstructure:"retention"` // Default: 24h
	Interval  string `mapstructure:"interval"`  // Default: 5s
}

// TerminalDef configures the web-based terminal feature.
type TerminalDef struct {
	Enabled     *bool `mapstructure:"enabled"`      // Default: false
	MaxSessions *int  `mapstructure:"max_sessions"` // Default: 5
}

// AuditDef configures the audit logging feature.
type AuditDef struct {
	Enabled       *bool `mapstructure:"enabled"`        // Default: true
	RetentionDays *int  `mapstructure:"retention_days"` // Default: 7
}

// DAGRunsDef configures stored DAG runs.
type DAGRunsDef struct {
	RetentionDays *int `mapstructure:"retention_days"` // Default: 0
}

// EventStoreDef configures the centralized event store.
type EventStoreDef struct {
	Enabled       *bool `mapstructure:"enabled"`        // Default: true
	RetentionDays *int  `mapstructure:"retention_days"` // Default: 1
}

// WebhooksDef configures webhook trigger endpoints.
type WebhooksDef struct {
	MaxPayloadSize *int `mapstructure:"max_payload_size"` // Default: 1MiB
}

// ConversationsDef configures the agent conversations of chat steps.
type ConversationsDef struct {
	MaxSize *int64 `mapstructure:"max_size"` // Default: 256MiB
}

// A2ADef configures publishing workflows as A2A agents.
type A2ADef struct {
	Enabled *bool   `mapstructure:"enabled"`  // Default: false
	MaxWait *string `mapstructure:"max_wait"` // Default: 30s
}

// SSEDef configures multiplexed SSE streaming.
type SSEDef struct {
	MaxTopicsPerConnection *int    `mapstructure:"max_topics_per_connection"`
	MaxClients             *int    `mapstructure:"max_clients"`
	HeartbeatInterval      *string `mapstructure:"heartbeat_interval"`
	WriteBufferSize        *int    `mapstructure:"write_buffer_size"`
	SlowClientTimeout      *string `mapstructure:"slow_client_timeout"`
}

// -----------------------------------------------------------------------------
// Git Sync Configuration
// -----------------------------------------------------------------------------

// GitSyncDef configures Git synchronization.
type GitSyncDef struct {
	Enabled     *bool               `mapstructure:"enabled"` // Default: false
	Repository  string              `mapstructure:"repository"`
	Branch      string              `mapstructure:"branch"` // Default: main
	Path        string              `mapstructure:"path"`   // Subdirectory, empty for root
	Auth        *GitSyncAuthDef     `mapstructure:"auth"`
	AutoSync    *GitSyncAutoSyncDef `mapstructure:"auto_sync"`
	PushEnabled *bool               `mapstructure:"push_enabled"` // Default: true
	Commit      *GitSyncCommitDef   `mapstructure:"commit"`

	// InventoryPath is the node inventory file, from the repository root.
	InventoryPath string `mapstructure:"inventory_path"`
}

// GitSyncAuthDef configures Git authentication.
type GitSyncAuthDef struct {
	Type              string `mapstructure:"type"` // "token" or "ssh", default: token
	Token             string `mapstructure:"token"`
	TokenFile         string `mapstructure:"token_file"`
	SSHKeyPath        string `mapstructure:"ssh_key_path"`
	SSHPassphrase     string `mapstructure:"ssh_passphrase"`
	SSHPassphraseFile string `mapstructure:"ssh_passphrase_file"`
}

// GitSyncAutoSyncDef configures automatic synchronization.
type GitSyncAutoSyncDef struct {
	Enabled   *bool `mapstructure:"enabled"`    // Default: false
	OnStartup *bool `mapstructure:"on_startup"` // Default: true
	Interval  int   `mapstructure:"interval"`   // Seconds, default: 300
}

// GitSyncCommitDef configures Git commit metadata.
type GitSyncCommitDef struct {
	AuthorName  string `mapstructure:"author_name"`  // Default: Dagu
	AuthorEmail string `mapstructure:"author_email"` // Default: dagu@localhost
}

// -----------------------------------------------------------------------------
// Tunnel Configuration
// -----------------------------------------------------------------------------

// TunnelDef configures tunnel services.
type TunnelDef struct {
	Enabled       *bool               `mapstructure:"enabled"` // Default: false
	Tailscale     *TailscaleTunnelDef `mapstructure:"tailscale"`
	AllowTerminal *bool               `mapstructure:"allow_terminal"` // Default: false
	AllowedIPs    []string            `mapstructure:"allowed_ips"`    // Empty = allow all
	RateLimiting  *TunnelRateLimitDef `mapstructure:"rate_limiting"`
}

// TailscaleTunnelDef configures Tailscale tunnel settings.
type TailscaleTunnelDef struct {
	AuthKey  string `mapstructure:"auth_key"`
	Hostname string `mapstructure:"hostname"`  // Default: "dagu"
	Funnel   *bool  `mapstructure:"funnel"`    // Public internet access
	HTTPS    *bool  `mapstructure:"https"`     // HTTPS for tailnet-only access
	StateDir string `mapstructure:"state_dir"` // Default: $DAGU_HOME/tailscale
}

// TunnelRateLimitDef configures rate limiting for tunnel auth endpoints.
type TunnelRateLimitDef struct {
	Enabled              *bool `mapstructure:"enabled"`
	LoginAttempts        int   `mapstructure:"login_attempts"`         // Default: 5
	WindowSeconds        int   `mapstructure:"window_seconds"`         // Default: 300
	BlockDurationSeconds int   `mapstructure:"block_duration_seconds"` // Default: 900
}

// -----------------------------------------------------------------------------
// License Configuration
// -----------------------------------------------------------------------------

// LicenseDef configures license activation.
type LicenseDef struct {
	Key        string `mapstructure:"key"`
	CloudURL   string `mapstructure:"cloud_url"`
	ServerName string `mapstructure:"server_name"`
}

// CloudDef configures what a licensed server shares with Dagu Console.
type CloudDef struct {
	Report string `mapstructure:"report"` // off, health, or runs; unset reports nothing
	Audit  string `mapstructure:"audit"`  // off, changes, or all; unset sends nothing
	// AuditDrainTimeout is a duration string such as "25s"; "0" stops sending
	// at once. Default: 25s.
	AuditDrainTimeout string `mapstructure:"audit_drain_timeout"`
	// RemoteAccess is off, viewer, operator, or developer; unset is chosen in the UI.
	RemoteAccess string `mapstructure:"remote_access"`
	// RemoteApprovals is unset to choose in the UI.
	RemoteApprovals *bool `mapstructure:"remote_approvals"`
	// RunKey is a run key from Dagu Console; with it, top-level runs report
	// themselves as job runs.
	RunKey string `mapstructure:"run_key"`
}
