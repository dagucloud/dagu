// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/adrg/xdg"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

// Service represents the type of service that is loading configuration.
// This allows the loader to only load configuration sections relevant to
// the specific service, improving performance and reducing unnecessary processing.
type Service int

const (
	// ServiceNone indicates no specific service - loads all configuration.
	// Use this for CLI commands or when full configuration is needed.
	ServiceNone Service = iota

	// ServiceServer is the web UI server service.
	// Requires: Core, Server, Paths, UI, Queues, Coordinator, Monitoring
	ServiceServer

	// ServiceScheduler is the scheduler service for automated DAG execution.
	// Requires: Core, Paths, Scheduler, Queues, Coordinator
	ServiceScheduler

	// ServiceWorker is the worker service that polls the coordinator for tasks.
	// Requires: Core, Paths, Worker, Coordinator (peer config), Queues
	ServiceWorker

	// ServiceCoordinator is the coordinator gRPC server for distributed execution.
	// Requires: Core, Paths, Coordinator
	ServiceCoordinator

	// ServiceAgent is for the DAG runtime executor.
	// Requires: Core, Paths, Queues (to check if distributed execution is enabled)
	ServiceAgent
)

// ConfigLoader reads and merges configuration from various sources.
type ConfigLoader struct {
	v                                *viper.Viper
	configFile                       string
	notices                          []string
	warnings                         []string
	additionalBaseEnv                []string
	appHomeDir                       string
	service                          Service
	trustedProxyGroupMappings        map[string]string
	trustedProxyGroupMappingsSet     bool
	trustedProxyWorkspaceMappings    map[string][]TrustedProxyWorkspaceGrant
	trustedProxyWorkspaceMappingsSet bool
	trustedProxyNamespaceMappings    map[string][]NamespaceMappingGrant
	trustedProxyNamespaceMappingsSet bool
	// trustedProxyLegacyNamespaceMappings holds the proxy mappings a config
	// file gives under the old key project_mappings.
	trustedProxyLegacyNamespaceMappings    map[string][]NamespaceMappingGrant
	trustedProxyLegacyNamespaceMappingsSet bool
	legacySuspendFlagsDir                  string
	// homePaths holds the default paths of the Dagu home, before the
	// configuration moves any.
	homePaths Paths
	// legacySettings holds, by setting key, what Settings reports for a
	// setting that Load filled from a deprecated key or variable.
	legacySettings map[string]Setting
	// flags holds, by config key, the command-line flag that set the key.
	flags map[string]string
	// sources holds what Config.Sources reports.
	sources map[string]ValueSource
	// configFileUsed and adminConfig are the config files valueSource
	// names. adminConfig is nil without a legacy admin.yaml.
	configFileUsed string
	adminConfig    *viper.Viper
	// defaultConfigFile is what Config.Paths.DefaultConfigFile reports.
	defaultConfigFile string
	// desktop is the desktop profile Load applies, or nil.
	desktop *desktopProfile
	// run is the profile that the process that launched this run passed,
	// or nil.
	run *runProfile
	// withoutDesktop makes Load resolve as for a binary without the
	// desktop-profile marker.
	withoutDesktop bool
	// desktopService is set for the desktop service.
	desktopService bool
	// fileRead is the configuration file that Load opened, as opened: the
	// config file, else the legacy admin.yaml, else empty.
	fileRead string
	// stderr receives the lines about variables the desktop profile
	// ignores; nil means os.Stderr.
	stderr io.Writer
}

// ConfigLoaderOption defines a functional option for configuring a ConfigLoader.
type ConfigLoaderOption func(*ConfigLoader)

// WithConfigFile returns a ConfigLoaderOption that sets the configuration file path.
func WithConfigFile(configFile string) ConfigLoaderOption {
	return func(l *ConfigLoader) {
		l.configFile = configFile
	}
}

// WithAppHomeDir returns a ConfigLoaderOption that sets the application home directory
// used by the ConfigLoader, overriding the default DAGU_HOME resolution.
func WithAppHomeDir(dir string) ConfigLoaderOption {
	return func(l *ConfigLoader) {
		l.appHomeDir = dir
	}
}

// WithFlags names, by config key, the command-line flags that set keys, so
// Config.Sources reports them, such as "--coordinator.host" for
// "coordinator.host".
func WithFlags(flags map[string]string) ConfigLoaderOption {
	return func(l *ConfigLoader) {
		l.flags = flags
	}
}

// WithDesktopService loads the configuration of the desktop service,
// start-all with --lifeline=stdin, which is in desktop mode (Spec 110).
func WithDesktopService() ConfigLoaderOption {
	return func(l *ConfigLoader) {
		l.desktopService = true
	}
}

// WithService sets the service type, determining which configuration sections to load.
func WithService(service Service) ConfigLoaderOption {
	return func(l *ConfigLoader) {
		l.service = service
	}
}

// ConfigSection represents a specific section of the configuration using bit flags.
type ConfigSection uint16

const (
	// SectionNone means "always load regardless of service type".
	// Use this for settings that apply universally across all services.
	SectionNone        ConfigSection = 0
	SectionServer      ConfigSection = 1 << iota // 2
	SectionScheduler                             // 4
	SectionWorker                                // 8
	SectionCoordinator                           // 16
	SectionUI                                    // 32
	SectionQueues                                // 64
	SectionMonitoring                            // 128
	SectionGitSync                               // 256
	SectionTunnel                                // 512
	SectionLicense                               // 1024
	SectionProc                                  // 2048

	// SectionAll combines all sections (useful for ServiceNone/CLI)
	SectionAll = SectionServer | SectionScheduler | SectionWorker | SectionCoordinator | SectionUI | SectionQueues | SectionMonitoring | SectionGitSync | SectionTunnel | SectionLicense | SectionProc
)

// serviceRequirements maps services to their required config sections using bitwise OR.
var serviceRequirements = map[Service]ConfigSection{
	ServiceNone:        SectionAll,
	ServiceServer:      SectionServer | SectionScheduler | SectionCoordinator | SectionUI | SectionQueues | SectionMonitoring | SectionGitSync | SectionTunnel | SectionLicense | SectionProc,
	ServiceScheduler:   SectionScheduler | SectionCoordinator | SectionQueues | SectionProc,
	ServiceWorker:      SectionWorker | SectionCoordinator | SectionProc | SectionQueues,
	ServiceCoordinator: SectionCoordinator | SectionProc,
	ServiceAgent:       SectionQueues | SectionProc | SectionLicense,
}

// requires checks if the loader's service requires the given config section.
func (l *ConfigLoader) requires(section ConfigSection) bool {
	req, ok := serviceRequirements[l.service]
	if !ok {
		req = SectionAll
	}
	return req&section != 0
}

// resolvePath resolves a path to an absolute path. Empty paths are returned as-is.
func (l *ConfigLoader) resolvePath(fieldName, pathValue string) (string, error) {
	if pathValue == "" {
		return "", nil
	}
	resolved, err := fileutil.ResolvePath(pathValue)
	if err != nil {
		return "", fmt.Errorf("failed to resolve %s path %q: %w", fieldName, pathValue, err)
	}
	return resolved, nil
}

// loadBrowserTrustedCAs resolves the file of each trusted authority and
// rejects a malformed one.
func (l *ConfigLoader) loadBrowserTrustedCAs(defs []BrowserTrustedCADef) ([]BrowserTrustedCA, error) {
	var authorities []BrowserTrustedCA
	for i, def := range defs {
		field := fmt.Sprintf("browser.trusted_cas[%d]", i)
		caFile, err := l.resolvePath(field+".ca_file", def.CAFile)
		if err != nil {
			return nil, err
		}
		authority := BrowserTrustedCA{Hosts: def.Hosts, CAFile: caFile}
		if err := authority.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		authorities = append(authorities, authority)
	}
	return authorities, nil
}

// loadBrowserClientCertificates resolves the files of each client
// certificate and rejects a malformed one.
func (l *ConfigLoader) loadBrowserClientCertificates(defs []BrowserClientCertificateDef) ([]BrowserClientCertificate, error) {
	var certificates []BrowserClientCertificate
	for i, def := range defs {
		field := fmt.Sprintf("browser.client_certificates[%d]", i)
		certificate := BrowserClientCertificate{Hosts: def.Hosts, Passphrase: def.Passphrase}
		for _, file := range []struct {
			name  string
			value string
			into  *string
		}{
			{"pfx_file", def.PFXFile, &certificate.PFXFile},
			{"cert_file", def.CertFile, &certificate.CertFile},
			{"key_file", def.KeyFile, &certificate.KeyFile},
			{"ca_file", def.CAFile, &certificate.CAFile},
			{"passphrase_file", def.PassphraseFile, &certificate.PassphraseFile},
		} {
			resolved, err := l.resolvePath(field+"."+file.name, file.value)
			if err != nil {
				return nil, err
			}
			*file.into = resolved
		}
		if err := certificate.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		certificates = append(certificates, certificate)
	}
	return certificates, nil
}

// secretFile is a secret key whose value can also come from the file named
// by the key with a _file suffix.
type secretFile struct {
	key   string
	file  string
	value *string
	// env names the environment variable that gives the key, when one is set.
	env string
}

// loadSecretFiles replaces each secret that has a _file key with the content
// of that file, so the section loaders see the value as if it were inline.
// Only the sections the service loads are read.
func (l *ConfigLoader) loadSecretFiles(def *Definition) error {
	var secrets []secretFile
	if def.Secrets != nil && def.Secrets.Vault != nil {
		vault := def.Secrets.Vault
		secrets = append(secrets, newSecretFile("secrets.vault.token", vault.TokenFile, &vault.Token))
	}
	if l.requires(SectionServer) {
		if auth := def.Auth; auth != nil {
			if auth.Basic != nil {
				secrets = append(secrets, newSecretFile("auth.basic.password", auth.Basic.PasswordFile, &auth.Basic.Password))
			}
			if auth.OIDC != nil {
				secrets = append(secrets, newSecretFile("auth.oidc.client_secret", auth.OIDC.ClientSecretFile, &auth.OIDC.ClientSecret))
			}
			if auth.Builtin != nil && auth.Builtin.Token != nil {
				token := auth.Builtin.Token
				secrets = append(secrets, newSecretFile("auth.builtin.token.secret", token.SecretFile, &token.Secret))
			}
			if auth.Builtin != nil && auth.Builtin.InitialAdmin != nil {
				admin := auth.Builtin.InitialAdmin
				secrets = append(secrets, newSecretFile("auth.builtin.initial_admin.password", admin.PasswordFile, &admin.Password))
			}
			if auth.Builtin != nil {
				for i := range auth.Builtin.ServiceAccounts {
					entry := &auth.Builtin.ServiceAccounts[i]
					secrets = append(secrets, newSecretFile(fmt.Sprintf("auth.builtin.service_accounts[%d].api_key", i), entry.APIKeyFile, &entry.APIKey))
				}
			}
		}
		for i := range def.RemoteNodes {
			node := &def.RemoteNodes[i]
			secrets = append(secrets,
				newSecretFile(fmt.Sprintf("remote_nodes[%d].basic_auth_password", i), node.BasicAuthPasswordFile, &node.BasicAuthPassword),
				newSecretFile(fmt.Sprintf("remote_nodes[%d].auth_token", i), node.AuthTokenFile, &node.AuthToken),
			)
		}
	}
	if l.requires(SectionGitSync) && def.GitSync != nil && def.GitSync.Auth != nil {
		auth := def.GitSync.Auth
		secrets = append(secrets,
			newSecretFile("git_sync.auth.token", auth.TokenFile, &auth.Token),
			newSecretFile("git_sync.auth.ssh_passphrase", auth.SSHPassphraseFile, &auth.SSHPassphrase),
		)
	}
	for _, secret := range secrets {
		if err := l.readSecretFile(secret); err != nil {
			return err
		}
	}
	return nil
}

// newSecretFile describes a secret at a configuration key. An empty value
// counts as unset, whether it comes from the configuration file or the
// environment.
func newSecretFile(key, file string, value *string) secretFile {
	return secretFile{key: key, file: file, value: value, env: inlineEnvName(key)}
}

// inlineEnvName returns the environment variable that gives the configuration
// key, when it is set and not empty.
func inlineEnvName(key string) string {
	for _, b := range envBindings {
		if b.key != key {
			continue
		}
		name := strings.ToUpper(AppSlug) + "_" + b.env
		if os.Getenv(name) != "" {
			return name
		}
	}
	return ""
}

// readSecretFile sets the secret to the content of its file, without its
// trailing line ends: every trailing \r and \n is removed, so a secret cannot
// end with one. A non-empty key beside its _file key is an error, as is a file
// that cannot be read or holds only blanks. An empty key is ignored. A file
// with no content is an error here, unlike the passphrase_file of a TLS
// certificate, because an empty credential is a configuration mistake and not
// a key without a passphrase.
func (l *ConfigLoader) readSecretFile(secret secretFile) error {
	if secret.file == "" {
		return nil
	}
	if *secret.value != "" {
		// The inline value may come from the environment, where the operator
		// looks for the variable and not for the key.
		// The same holds for the _file side: DAGU_..._FILE can name the file while
		// the key is in the configuration file.
		inline, fileKey := secret.key, secret.key+"_file"
		if secret.env != "" {
			inline = secret.env
		}
		if env := inlineEnvName(fileKey); env != "" {
			fileKey = env
		}
		return fmt.Errorf("set either %s or %s, not both", inline, fileKey)
	}
	path, err := l.resolvePath(secret.key+"_file", secret.file)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path) //nolint:gosec // the secret file is the configured input
	if err != nil {
		return fmt.Errorf("read %s_file: %w", secret.key, err)
	}
	value := strings.TrimRight(string(data), "\r\n")
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s_file %s is empty", secret.key, path)
	}
	*secret.value = value
	return nil
}

// parseDuration parses a duration string, returning zero and adding a warning if invalid.
func (l *ConfigLoader) parseDuration(fieldName, value string) time.Duration {
	if value == "" {
		return 0
	}
	duration, err := time.ParseDuration(value)
	if err != nil {
		l.warnings = append(l.warnings, fmt.Sprintf("Invalid %s value: %s", fieldName, value))
		return 0
	}
	return duration
}

// NewConfigLoader creates a ConfigLoader with the given viper instance and options.
func NewConfigLoader(v *viper.Viper, options ...ConfigLoaderOption) *ConfigLoader {
	loader := &ConfigLoader{v: v}
	for _, opt := range options {
		opt(loader)
	}
	return loader
}

// Load reads configuration files, applies defaults and environment overrides,
// and returns a validated Config instance.
func (l *ConfigLoader) Load() (*Config, error) {
	if err := checkFileOnlyBlocks(); err != nil {
		return nil, err
	}
	homeDir, err := getHomeDir()
	if err != nil {
		return nil, err
	}

	xdgConfig := XDGConfig{
		DataHome:   xdg.DataHome,
		ConfigHome: filepath.Join(homeDir, ".config"),
	}
	if err := l.useRunProfile(); err != nil {
		return nil, err
	}
	if err := l.useDesktopProfile(homeDir); err != nil {
		return nil, err
	}
	if l.desktop != nil {
		// The desktop profile ignores XDG_DATA_HOME.
		xdgConfig.DataHome = defaultDataHome(homeDir)
	}

	if l.appHomeDir != "" {
		l.additionalBaseEnv = append(l.additionalBaseEnv, fmt.Sprintf("DAGU_HOME=%s", fileutil.ResolvePathOrBlank(l.appHomeDir)))
	}

	notices, err := l.setupViper(xdgConfig, homeDir, l.configFile, l.appHomeDir)
	if err != nil {
		return nil, err
	}
	l.notices = append(l.notices, notices...)

	if err := l.v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("failed to read config: %w", err)
		}
	}

	var configFilesUsed []string
	if l.v.ConfigFileUsed() != "" {
		configFilesUsed = append(configFilesUsed, l.v.ConfigFileUsed())
	}
	l.fileRead = l.v.ConfigFileUsed()

	if err := checkForLegacyKeys(l.v); err != nil {
		return nil, err
	}
	if l.requires(SectionServer) {
		if err := l.mergeTrustedProxyMappingsFile(l.v.ConfigFileUsed()); err != nil {
			return nil, err
		}
	}

	configFileUsed, err := l.resolvePath("config file", l.v.ConfigFileUsed())
	if err != nil {
		return nil, err
	}

	// Merge legacy admin.yaml for backward compatibility
	var adminFileUsed string
	l.v.SetConfigName("admin")
	if err := l.v.MergeInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("failed to read admin config: %w", err)
		}
	} else {
		adminFileUsed = l.v.ConfigFileUsed()
		if l.fileRead == "" {
			l.fileRead = adminFileUsed
		}
		if l.requires(SectionServer) {
			configFilesUsed = append(configFilesUsed, adminFileUsed)
			if err := l.mergeTrustedProxyMappingsFile(adminFileUsed); err != nil {
				return nil, err
			}
		}
	}
	l.applyDesktopPaths()
	l.setSourceFiles(configFileUsed, fileutil.ResolvePathOrBlank(adminFileUsed))
	l.sources = l.valueSources()
	if err := l.loadOIDCWorkspaceMappingsEnv(); err != nil {
		return nil, err
	}
	// While namespaces are off, the namespace mapping variables are not read.
	namespaces, err := l.readNamespacesSwitch()
	if err != nil {
		return nil, err
	}
	if namespaces {
		if err := l.loadOIDCNamespaceMappingsEnv(); err != nil {
			return nil, err
		}
	}
	if l.requires(SectionServer) {
		if err := l.loadTrustedProxyMappingsEnv(); err != nil {
			return nil, err
		}
		if namespaces {
			if err := l.loadTrustedProxyNamespaceMappingsEnv(); err != nil {
				return nil, err
			}
		}
	}
	if err := l.readRenamedKeys(renamedKeys, namespaces); err != nil {
		return nil, err
	}
	if l.requires(SectionServer) {
		if err := l.validateTrustedProxyConfigKeys(); err != nil {
			return nil, err
		}
		if err := l.validateExternalAuthConfigKeys(); err != nil {
			return nil, err
		}
	}

	var def Definition
	if err := l.v.Unmarshal(&def); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}
	l.applyTrustedProxyMappings(&def)
	if namespaces {
		if err := l.readLegacyGrants(&def); err != nil {
			return nil, err
		}
	}

	cfg, err := l.buildConfig(def)
	if err != nil {
		return nil, fmt.Errorf("failed to build config: %w", err)
	}

	cfg.Paths.ConfigFileUsed = configFileUsed
	cfg.Paths.DefaultConfigFile = l.defaultConfigFile
	// With a config file given, the merge reads that file again.
	cfg.Paths.AdminConfigFile = fileutil.ResolvePathOrBlank(adminFileUsed)
	if cfg.Paths.AdminConfigFile == configFileUsed {
		cfg.Paths.AdminConfigFile = ""
	}
	for _, filename := range configFilesUsed {
		resolved, err := l.resolvePath("config file", filename)
		if err != nil {
			return nil, err
		}
		cfg.Paths.ConfigFilesUsed = append(cfg.Paths.ConfigFilesUsed, resolved)
	}
	l.finalizeBaseEnv(cfg)
	cfg.Notices = l.notices
	cfg.Warnings = l.warnings
	cfg.Sources = l.sources
	cfg.WorkspaceAccessKeys = l.workspaceAccessKeys()
	if !l.withoutDesktop {
		if cfg.Desktop, err = l.desktopMode(cfg); err != nil {
			return nil, err
		}
	}
	l.warnIgnoredVariables(cfg)

	return cfg, nil
}

// workspaceAccessKeys returns the workspace access keys set by a config
// file or the environment.
func (l *ConfigLoader) workspaceAccessKeys() []string {
	const proxyWorkspaceMappings = "auth.proxy.role_mapping.workspace_mappings"
	var keys []string
	for _, key := range []string{
		"auth.oidc.role_mapping.workspace_mappings",
		"auth.oidc.role_mapping.default_workspace_access",
		proxyWorkspaceMappings,
		"auth.proxy.role_mapping.default_workspace_access",
	} {
		if l.v.IsSet(key) || key == proxyWorkspaceMappings && l.trustedProxyWorkspaceMappingsSet {
			keys = append(keys, key)
		}
	}
	return keys
}

// buildConfig transforms the Definition into a validated Config structure,
// loading only sections required by the configured service.
func (l *ConfigLoader) buildConfig(def Definition) (*Config, error) {
	cfg := Config{
		UI: UI{MaxDashboardPageLimit: 1},
		Server: Server{
			Port: 8080,
			Auth: Auth{Mode: AuthModeNone},
			Terminal: TerminalConfig{
				MaxSessions: 5,
			},
		},
		Webhooks: WebhooksConfig{
			MaxPayloadSize: DefaultWebhookMaxPayloadSize,
		},
		Conversations: ConversationsConfig{
			MaxSize: DefaultConversationMaxSize,
		},
	}

	if err := l.loadCoreConfig(&cfg, def); err != nil {
		return nil, err
	}
	if err := l.loadPathsConfig(&cfg, def); err != nil {
		return nil, err
	}
	cfg.NamespacesEnabled = l.v.GetBool(namespacesSwitchKey)
	cfg.ConnectionsEnabled = l.v.GetBool(connectionsSwitchKey)
	cfg.SandboxEnabled = l.v.GetBool(sandboxSwitchKey)
	if err := l.loadSandboxConfig(&cfg); err != nil {
		return nil, err
	}
	if def.License != nil {
		cfg.Identity.CloudURL = strings.TrimSpace(def.License.CloudURL)
		cfg.Identity.LicenseKey = def.License.Key
	}
	if err := l.loadSecretFiles(&def); err != nil {
		return nil, err
	}
	l.loadSecretsConfig(&cfg, def)
	l.loadEventStoreConfig(&cfg, def)
	l.loadDAGRunsConfig(&cfg, def)

	// Load service-specific sections
	sectionLoaders := []struct {
		section ConfigSection
		load    func()
	}{
		{SectionServer, func() { l.loadServerConfig(&cfg, def) }},
		{SectionServer | SectionScheduler, func() { l.loadServerNotificationConfig(&cfg, def) }},
		{SectionUI, func() { l.loadUIConfig(&cfg, def) }},
		{SectionQueues, func() { l.loadQueuesConfig(&cfg, def) }},
		{SectionCoordinator, func() { l.loadCoordinatorConfig(&cfg, def) }},
		{SectionWorker, func() { l.loadWorkerConfig(&cfg, def) }},
		{SectionProc, func() { l.loadProcConfig(&cfg, def) }},
		{SectionScheduler, func() { l.loadSchedulerConfig(&cfg, def) }},
		{SectionMonitoring, func() { l.loadMonitoringConfig(&cfg, def) }},
		{SectionGitSync, func() { l.loadGitSyncConfig(&cfg, def) }},
		{SectionTunnel, func() { l.loadTunnelConfig(&cfg, def) }},
		{SectionLicense, func() { l.loadLicenseConfig(&cfg, def) }},
		{SectionLicense, func() { l.loadCloudConfig(&cfg, def) }},
	}

	for _, sl := range sectionLoaders {
		if l.requires(sl.section) {
			sl.load()
		}
	}

	l.loadCacheConfig(&cfg, def)
	l.loadWebhooksConfig(&cfg, def)
	l.loadConversationsConfig(&cfg, def)
	l.loadExecutionModeConfig(&cfg, def)
	l.loadSignalHandlingConfig(&cfg, def)

	if err := l.LoadLegacyFields(&cfg, def); err != nil {
		return nil, err
	}
	l.loadLegacyEnv(&cfg)
	cfg.Paths.Explicit = l.explicitPaths(cfg.Paths, def)
	l.readLegacyNamespacesDir(&cfg)
	l.applyRunPaths(&cfg)
	if err := l.finalizePaths(&cfg); err != nil {
		return nil, err
	}
	if l.run == nil {
		// A run keeps what the process that launched it found.
		cfg.Paths.EventStoreApart = l.eventStoreApart(cfg.Paths)
	}
	if err := l.loadAgentToolsConfig(&cfg); err != nil {
		return nil, err
	}
	if err := l.loadAIConfig(&cfg); err != nil {
		return nil, err
	}
	if l.requires(SectionServer) {
		if err := l.readNamespaceAccess(&cfg); err != nil {
			return nil, err
		}
	}

	// Only explicit input can make the wait non-positive, since it defaults
	// to 30s; a Config built by hand may leave it zero.
	if l.requires(SectionServer) && cfg.Server.A2A.MaxWait <= 0 {
		return nil, fmt.Errorf("a2a.max_wait must be > 0")
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func (l *ConfigLoader) loadCoreConfig(cfg *Config, def Definition) error {
	envPassthrough := normalizeEnvEntries(parseStringList(l.v.Get("env_passthrough")))
	envPassthroughPrefixes := normalizeEnvEntries(parseStringList(l.v.Get("env_passthrough_prefixes")))

	baseEnv := LoadBaseEnvWithExtras(envPassthrough, envPassthroughPrefixes)
	baseEnv.variables = append(baseEnv.variables, l.additionalBaseEnv...)

	cfg.Core = Core{
		Debug:                  def.Debug,
		LogFormat:              def.LogFormat,
		TZ:                     def.TZ,
		DefaultShell:           def.DefaultShell,
		SkipExamples:           l.v.GetBool("skip_examples"),
		EnvPassthrough:         envPassthrough,
		EnvPassthroughPrefixes: envPassthroughPrefixes,
		LoginShellPath:         strings.TrimSpace(def.LoginShellPath),
		BaseEnv:                baseEnv,
		Peer:                   l.loadPeerConfig(def.Peer),
	}
	if cfg.Core.LoginShellPath == "" {
		cfg.Core.LoginShellPath = LoginShellPathAuto
	}
	if !slices.Contains(LoginShellPathModes, cfg.Core.LoginShellPath) {
		return fmt.Errorf("login_shell_path must be one of %s, got %q", strings.Join(LoginShellPathModes, ", "), cfg.Core.LoginShellPath)
	}
	cfg.OpenCode = OpenCodeConfig{
		Executable:     strings.TrimSpace(l.v.GetString("opencode.executable")),
		EnvPassthrough: normalizeEnvEntries(parseStringList(l.v.Get("opencode.env_passthrough"))),
	}
	if cfg.OpenCode.Executable == "" {
		cfg.OpenCode.Executable = "opencode"
	}
	cfg.Browser = BrowserConfig{
		NoSandbox:   !l.v.GetBool("browser.sandbox"),
		MaxOpen:     l.v.GetInt("browser.max_open"),
		SlotsDir:    fileutil.ResolvePathOrBlank(strings.TrimSpace(l.v.GetString("browser.slots_dir"))),
		WriteGate:   strings.TrimSpace(l.v.GetString("browser.write_gate")),
		WritePolicy: strings.TrimSpace(l.v.GetString("browser.write_policy")),
	}
	if cfg.Browser.MaxOpen < 0 {
		return fmt.Errorf("browser.max_open must not be negative, got %d", cfg.Browser.MaxOpen)
	}
	if cfg.Browser.SlotsDir == "" {
		cfg.Browser.SlotsDir = defaultBrowserSlotsDir()
	}
	if mode := cfg.Browser.WriteGate; mode != "" && !slices.Contains(BrowserWriteGateModes, mode) {
		return fmt.Errorf("browser.write_gate must be one of %s, got %q", strings.Join(BrowserWriteGateModes, ", "), mode)
	}
	if l.v.IsSet("browser.guard_client_certificates") {
		guard := l.v.GetBool("browser.guard_client_certificates")
		cfg.Browser.GuardClientCertificates = &guard
	}
	if def.Browser != nil {
		certificates, err := l.loadBrowserClientCertificates(def.Browser.ClientCertificates)
		if err != nil {
			return err
		}
		cfg.Browser.ClientCertificates = certificates
		authorities, err := l.loadBrowserTrustedCAs(def.Browser.TrustedCAs)
		if err != nil {
			return err
		}
		cfg.Browser.TrustedCAs = authorities
	}
	cfg.DAGDiscovery = DAGDiscoveryConfig{
		Recursive: l.v.GetBool("dag_discovery.recursive"),
		Symlinks:  l.v.GetBool("dag_discovery.symlinks"),
		SkipDirs:  skipDirectories(l.v.Get("dag_discovery.skip_directories")),
	}

	if err := setTimezone(&cfg.Core); err != nil {
		return fmt.Errorf("failed to set timezone: %w", err)
	}
	if def.TZ != "" {
		// Only propagate an explicit timezone configuration to child
		// processes. The implicit local-time cfg.TZ value is a legacy
		// display string and must not overwrite an inherited TZ env var.
		baseEnv.variables = withEnvOverrides(baseEnv.variables, fmt.Sprintf("TZ=%s", cfg.Core.TZ))
		cfg.Core.BaseEnv = baseEnv
	}

	return nil
}

func (l *ConfigLoader) finalizeBaseEnv(cfg *Config) {
	if cfg == nil {
		return
	}

	overrides := append([]string{}, l.additionalBaseEnv...)
	if cfg.Paths.ConfigFileUsed != "" {
		overrides = append(overrides, fmt.Sprintf("DAGU_CONFIG=%s", cfg.Paths.ConfigFileUsed))
	}
	if cfg.Paths.Executable != "" {
		overrides = append(overrides, fmt.Sprintf("DAGU_EXECUTABLE=%s", cfg.Paths.Executable))
	}
	if cfg.Core.DefaultShell != "" {
		overrides = append(overrides, fmt.Sprintf("SHELL=%s", cfg.Core.DefaultShell))
	}

	cfg.Core.BaseEnv.variables = withEnvOverrides(cfg.Core.BaseEnv.variables, overrides...)
}

func (l *ConfigLoader) loadPeerConfig(def PeerDef) Peer {
	return Peer{
		CertFile:      def.CertFile,
		KeyFile:       def.KeyFile,
		ClientCaFile:  def.ClientCaFile,
		SkipTLSVerify: def.SkipTLSVerify,
		// Insecure is true while peer.insecure is unset; InsecureUnset lets a
		// TLS source still select built-in TLS.
		Insecure:      def.Insecure || !l.v.IsSet("peer.insecure"),
		InsecureUnset: !l.v.IsSet("peer.insecure"),
		MaxRetries:    def.MaxRetries,
		RetryInterval: l.parseDuration("peer.retry_interval", def.RetryInterval),
		Token:         strings.TrimSpace(def.Token),
		CACertFile:    def.CACertFile,
		CAKeyFile:     def.CAKeyFile,
	}
}

// loadPathsConfig resolves all file system paths to absolute paths.
func (l *ConfigLoader) loadPathsConfig(cfg *Config, def Definition) error {
	if def.Paths == nil {
		return nil
	}

	pathMappings := []struct {
		name   string
		target *string
		source string
	}{
		{"DAGsDir", &cfg.Paths.DAGsDir, def.Paths.DAGsDir},
		{"NamespacesDir", &cfg.Paths.NamespacesDir, def.Paths.NamespacesDir},
		{"AltDAGsDir", &cfg.Paths.AltDAGsDir, def.Paths.AltDagsDir},
		{"SuspendFlagsDir", &cfg.Paths.SuspendFlagsDir, def.Paths.SuspendFlagsDir},
		{"DataDir", &cfg.Paths.DataDir, def.Paths.DataDir},
		{"ToolsDir", &cfg.Paths.ToolsDir, def.Paths.ToolsDir},
		{"LogDir", &cfg.Paths.LogDir, def.Paths.LogDir},
		{"ArtifactDir", &cfg.Paths.ArtifactDir, def.Paths.ArtifactDir},
		{"DAGStateDir", &cfg.Paths.DAGStateDir, def.Paths.DAGStateDir},
		{"AdminLogsDir", &cfg.Paths.AdminLogsDir, def.Paths.AdminLogsDir},
		{"EventStoreDir", &cfg.Paths.EventStoreDir, def.Paths.EventStoreDir},
		{"BaseConfig", &cfg.Paths.BaseConfig, def.Paths.BaseConfig},
		{"CalendarsDir", &cfg.Paths.CalendarsDir, def.Paths.CalendarsDir},
		{"A2ADir", &cfg.Paths.A2ADir, def.Paths.A2ADir},
		{"Executable", &cfg.Paths.Executable, def.Paths.Executable},
		{"DAGRunsDir", &cfg.Paths.DAGRunsDir, def.Paths.DAGRunsDir},
		{"DAGRunWorkDir", &cfg.Paths.DAGRunWorkDir, def.Paths.DAGRunWorkDir},
		{"QueueDir", &cfg.Paths.QueueDir, def.Paths.QueueDir},
		{"ProcDir", &cfg.Paths.ProcDir, def.Paths.ProcDir},
		{"ServiceRegistryDir", &cfg.Paths.ServiceRegistryDir, def.Paths.ServiceRegistryDir},
		{"UsersDir", &cfg.Paths.UsersDir, def.Paths.UsersDir},
		{"APIKeysDir", &cfg.Paths.APIKeysDir, def.Paths.APIKeysDir},
		{"WebhooksDir", &cfg.Paths.WebhooksDir, def.Paths.WebhooksDir},
		{"ContextsDir", &cfg.Paths.ContextsDir, def.Paths.ContextsDir},
		{"RemoteNodesDir", &cfg.Paths.RemoteNodesDir, def.Paths.RemoteNodesDir},
		{"WorkspacesDir", &cfg.Paths.WorkspacesDir, def.Paths.WorkspacesDir},
		{"ViewsDir", &cfg.Paths.ViewsDir, def.Paths.ViewsDir},
	}

	for _, m := range pathMappings {
		resolved, err := l.resolvePath(m.name, m.source)
		if err != nil {
			return err
		}
		*m.target = resolved
	}

	wikiDir := def.Paths.WikiDir
	if wikiDir != "" {
		if def.Paths.DocsDir != "" {
			l.warnings = append(l.warnings, "paths.docs_dir is deprecated and ignored because paths.wiki_dir is set")
		}
	} else if def.Paths.DocsDir != "" {
		wikiDir = def.Paths.DocsDir
		cfg.Paths.WikiDirLegacy = true
		l.reportLegacyKey("paths.wiki_dir", "paths.docs_dir")
		l.warnings = append(l.warnings, "paths.docs_dir is deprecated; use paths.wiki_dir instead")
	}
	if wikiDir != "" {
		resolved, err := l.resolvePath("WikiDir", wikiDir)
		if err != nil {
			return err
		}
		cfg.Paths.WikiDir = resolved
	}

	return nil
}

func (l *ConfigLoader) loadSecretsConfig(cfg *Config, def Definition) {
	if def.Secrets == nil {
		return
	}

	if def.Secrets.Vault != nil {
		vaultCACert := def.Secrets.Vault.CACert
		if resolved, err := l.resolvePath("secrets.vault.ca_cert", vaultCACert); err != nil {
			l.warnings = append(l.warnings, err.Error())
		} else {
			vaultCACert = resolved
		}
		vaultClientCert := def.Secrets.Vault.ClientCert
		if resolved, err := l.resolvePath("secrets.vault.client_cert", vaultClientCert); err != nil {
			l.warnings = append(l.warnings, err.Error())
		} else {
			vaultClientCert = resolved
		}
		vaultClientKey := def.Secrets.Vault.ClientKey
		if resolved, err := l.resolvePath("secrets.vault.client_key", vaultClientKey); err != nil {
			l.warnings = append(l.warnings, err.Error())
		} else {
			vaultClientKey = resolved
		}
		cfg.Secrets.Vault = VaultSecretsConfig{
			Address:    def.Secrets.Vault.Address,
			Token:      def.Secrets.Vault.Token,
			CACert:     vaultCACert,
			ClientCert: vaultClientCert,
			ClientKey:  vaultClientKey,
		}
	}

	if def.Secrets.Kubernetes != nil {
		kubeconfig := def.Secrets.Kubernetes.Kubeconfig
		resolved, err := l.resolvePath("secrets.kubernetes.kubeconfig", kubeconfig)
		if err != nil {
			l.warnings = append(l.warnings, err.Error())
		} else {
			kubeconfig = resolved
		}

		cfg.Secrets.Kubernetes = KubernetesSecretsConfig{
			Namespace:  def.Secrets.Kubernetes.Namespace,
			Kubeconfig: kubeconfig,
			Context:    def.Secrets.Kubernetes.Context,
		}
	}

	if def.Secrets.AWS != nil {
		cfg.Secrets.AWS = AWSSecretsConfig{
			Region: def.Secrets.AWS.Region,
		}
	}

	if def.Secrets.GCP != nil {
		cfg.Secrets.GCP = GCPSecretsConfig{
			ProjectID: def.Secrets.GCP.ProjectID,
			Location:  def.Secrets.GCP.Location,
		}
	}

	if def.Secrets.Azure != nil {
		cfg.Secrets.Azure = AzureSecretsConfig{
			VaultURL: def.Secrets.Azure.VaultURL,
		}
	}

	if def.Secrets.Alibaba != nil {
		caFile := def.Secrets.Alibaba.CAFile
		resolved, err := l.resolvePath("secrets.alibaba.ca_file", caFile)
		if err != nil {
			l.warnings = append(l.warnings, err.Error())
		} else {
			caFile = resolved
		}
		cfg.Secrets.Alibaba = AlibabaSecretsConfig{
			Region:   def.Secrets.Alibaba.Region,
			Endpoint: def.Secrets.Alibaba.Endpoint,
			CAFile:   caFile,
		}
	}
}

func (l *ConfigLoader) loadEventStoreConfig(cfg *Config, def Definition) {
	cfg.EventStore.Enabled = true
	if def.EventStore != nil && def.EventStore.Enabled != nil {
		cfg.EventStore.Enabled = *def.EventStore.Enabled
	}
	cfg.EventStore.RetentionDays = l.v.GetInt("event_store.retention_days")
	if def.EventStore != nil && def.EventStore.RetentionDays != nil {
		cfg.EventStore.RetentionDays = *def.EventStore.RetentionDays
	}
}

func (l *ConfigLoader) loadDAGRunsConfig(cfg *Config, def Definition) {
	cfg.DAGRuns.RetentionDays = l.v.GetInt("dag_runs.retention_days")
	if def.DAGRuns != nil && def.DAGRuns.RetentionDays != nil {
		cfg.DAGRuns.RetentionDays = *def.DAGRuns.RetentionDays
	}
}

func (l *ConfigLoader) loadServerConfig(cfg *Config, def Definition) {
	cfg.Server = Server{
		Host:        def.Host,
		Port:        def.Port,
		BasePath:    def.BasePath,
		APIBasePath: def.APIBasePath,
	}

	l.loadServerRemoteNodes(cfg, def)
	l.loadServerFlags(cfg, def)
	l.loadServerTLS(cfg, def)
	l.loadServerAuth(cfg, def)
	l.loadServerDefaults(cfg, def)
}

// loadServerNotificationConfig loads the server settings that notification
// delivery reads: the public URL their links use, and the permissions that
// command channels need. The scheduler delivers notifications too, so it
// loads them even when it runs without the server.
func (l *ConfigLoader) loadServerNotificationConfig(cfg *Config, def Definition) {
	cfg.Server.PublicURL = def.PublicURL
	cfg.Server.Permissions = map[Permission]bool{
		PermissionWriteDAGs: true,
		PermissionRunDAGs:   true,
	}
	l.loadServerPermissions(cfg, def)
}

func (l *ConfigLoader) loadServerPermissions(cfg *Config, def Definition) {
	if def.Permissions.WriteDAGs != nil {
		cfg.Server.Permissions[PermissionWriteDAGs] = *def.Permissions.WriteDAGs
	}
	if def.PermissionWriteDAGs != nil {
		cfg.Server.Permissions[PermissionWriteDAGs] = *def.PermissionWriteDAGs
	}
	if def.Permissions.RunDAGs != nil {
		cfg.Server.Permissions[PermissionRunDAGs] = *def.Permissions.RunDAGs
	}
	if def.PermissionRunDAGs != nil {
		cfg.Server.Permissions[PermissionRunDAGs] = *def.PermissionRunDAGs
	}
}

func (l *ConfigLoader) loadServerRemoteNodes(cfg *Config, def Definition) {
	for _, node := range def.RemoteNodes {
		cfg.Server.RemoteNodes = append(cfg.Server.RemoteNodes, RemoteNode{
			Name:              node.Name,
			Description:       node.Description,
			APIBaseURL:        node.APIBaseURL,
			AuthType:          node.AuthType,
			BasicAuthUsername: node.BasicAuthUsername,
			BasicAuthPassword: node.BasicAuthPassword,
			AuthToken:         node.AuthToken,
			SkipTLSVerify:     node.SkipTLSVerify,
			Timeout:           node.Timeout,
		})
	}
}

func (l *ConfigLoader) loadServerFlags(cfg *Config, def Definition) {
	if def.Headless != nil {
		cfg.Server.Headless = *def.Headless
	}
	cfg.Server.AccessLog = AccessLogNone
	if def.AccessLog != nil {
		switch AccessLogMode(*def.AccessLog) {
		case AccessLogAll, AccessLogNonPublic, AccessLogNone:
			cfg.Server.AccessLog = AccessLogMode(*def.AccessLog)
		default:
			l.warnings = append(l.warnings, fmt.Sprintf(
				"Invalid access_log_mode value: %q, defaulting to 'none'", *def.AccessLog))
		}
	}
	if def.LatestStatusToday != nil {
		cfg.Server.LatestStatusToday = *def.LatestStatusToday
	}
	if def.Server != nil {
		if def.Server.LocalSocket != nil {
			cfg.Server.LocalSocket = *def.Server.LocalSocket
		}
		cfg.Server.LocalSocketUser = def.Server.LocalSocketUser
	}
}

func (l *ConfigLoader) loadServerTLS(cfg *Config, def Definition) {
	if def.TLS != nil {
		cfg.Server.TLS = &TLSConfig{
			CertFile: def.TLS.CertFile,
			KeyFile:  def.TLS.KeyFile,
			CAFile:   def.TLS.CAFile,
		}
	}
}

func (l *ConfigLoader) loadServerAuth(cfg *Config, def Definition) {
	l.setTrustedProxyDefaults(cfg)
	l.loadAuthMode(cfg, def)

	if def.Auth == nil {
		l.setAuthDefaults(cfg)
		return
	}

	l.loadBasicAuth(cfg, def.Auth)
	l.loadOIDCAuth(cfg, def.Auth)
	l.loadTrustedProxyAuth(cfg, def.Auth)
	l.loadBuiltinAuth(cfg, def.Auth)
	l.loadExternalAuth(cfg, def.Auth)
	l.setAuthDefaults(cfg)
}

func (l *ConfigLoader) loadAuthMode(cfg *Config, def Definition) {
	if def.Auth == nil || def.Auth.Mode == nil {
		cfg.Server.Auth.Mode = AuthModeBuiltin
		l.warnings = append(l.warnings, "No auth.mode configured — defaulting to 'builtin'. "+
			"Set auth.mode to 'none' to disable authentication, or complete /setup to create an admin account.")
		return
	}

	mode := AuthMode(*def.Auth.Mode)
	switch mode {
	case AuthModeNone, AuthModeBasic, AuthModeBuiltin:
		cfg.Server.Auth.Mode = mode
	default:
		l.warnings = append(l.warnings, fmt.Sprintf("Invalid auth.mode value: %q, defaulting to 'builtin'", *def.Auth.Mode))
		cfg.Server.Auth.Mode = AuthModeBuiltin
	}
}

func (l *ConfigLoader) loadBasicAuth(cfg *Config, auth *AuthDef) {
	if auth.Basic != nil {
		cfg.Server.Auth.Basic.Username = auth.Basic.Username
		cfg.Server.Auth.Basic.Password = auth.Basic.Password
	}
}

func (l *ConfigLoader) loadOIDCAuth(cfg *Config, auth *AuthDef) {
	if auth.OIDC == nil {
		return
	}

	oidc := auth.OIDC
	cfg.Server.Auth.OIDC.ClientID = oidc.ClientID
	cfg.Server.Auth.OIDC.ClientSecret = oidc.ClientSecret
	cfg.Server.Auth.OIDC.ClientURL = oidc.ClientURL
	cfg.Server.Auth.OIDC.Issuer = oidc.Issuer
	cfg.Server.Auth.OIDC.Scopes = parseStringList(l.v.Get("auth.oidc.scopes"))
	cfg.Server.Auth.OIDC.Whitelist = parseStringList(l.v.Get("auth.oidc.whitelist"))
	cfg.Server.Auth.OIDC.AllowedDomains = parseStringList(l.v.Get("auth.oidc.allowed_domains"))
	cfg.Server.Auth.OIDC.ButtonLabel = oidc.ButtonLabel

	if oidc.AutoSignup != nil {
		cfg.Server.Auth.OIDC.AutoSignup = *oidc.AutoSignup
	} else {
		cfg.Server.Auth.OIDC.AutoSignup = true
	}

	if oidc.RoleMapping != nil {
		l.loadOIDCRoleMapping(cfg, oidc.RoleMapping)
	}
}

func (l *ConfigLoader) loadOIDCRoleMapping(cfg *Config, rm *OIDCRoleMappingDef) {
	cfg.Server.Auth.OIDC.RoleMapping.DefaultRole = rm.DefaultRole
	cfg.Server.Auth.OIDC.RoleMapping.GroupsClaim = rm.GroupsClaim
	cfg.Server.Auth.OIDC.RoleMapping.GroupMappings = rm.GroupMappings
	cfg.Server.Auth.OIDC.RoleMapping.WorkspaceMappings = rm.WorkspaceMappings
	cfg.Server.Auth.OIDC.RoleMapping.DefaultWorkspaceAccess = rm.DefaultWorkspaceAccess
	cfg.Server.Auth.OIDC.RoleMapping.RoleAttributePath = rm.RoleAttributePath

	if rm.RoleAttributeStrict != nil {
		cfg.Server.Auth.OIDC.RoleMapping.RoleAttributeStrict = *rm.RoleAttributeStrict
	}
	if rm.SkipOrgRoleSync != nil {
		cfg.Server.Auth.OIDC.RoleMapping.SkipOrgRoleSync = *rm.SkipOrgRoleSync
	}
	cfg.Server.Auth.OIDC.RoleMapping.NamespaceMappings = rm.NamespaceMappings
	cfg.Server.Auth.OIDC.RoleMapping.DefaultNamespaceAccess = rm.DefaultNamespaceAccess
}

func (l *ConfigLoader) loadOIDCWorkspaceMappingsEnv() error {
	const (
		configKey = "auth.oidc.role_mapping.workspace_mappings"
		envSuffix = "AUTH_OIDC_WORKSPACE_MAPPINGS"
	)

	envName := strings.ToUpper(AppSlug) + "_" + envSuffix
	raw, exists := os.LookupEnv(envName)
	if !exists {
		return nil
	}

	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%s must be a JSON object", envName)
	}

	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	var mappings map[string][]OIDCWorkspaceGrant
	if err := decoder.Decode(&mappings); err != nil {
		return fmt.Errorf("invalid %s JSON: %w", envName, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("invalid %s JSON: expected a single object", envName)
	}
	l.v.Set(configKey, mappings)
	return nil
}

// loadOIDCNamespaceMappingsEnv reads DAGU_AUTH_OIDC_NAMESPACE_MAPPINGS, and
// the old DAGU_AUTH_OIDC_PROJECT_MAPPINGS, as their keys.
func (l *ConfigLoader) loadOIDCNamespaceMappingsEnv() error {
	for _, env := range []struct{ name, key string }{
		{"AUTH_OIDC_NAMESPACE_MAPPINGS", oidcRoleMappingKey + namespaceMappingsKey},
		{"AUTH_OIDC_PROJECT_MAPPINGS", oidcRoleMappingKey + legacyNamespaceMappingsKey},
	} {
		mappings, exists, err := loadStrictJSONObjectEnv[[]NamespaceMappingGrant](env.name)
		if err != nil {
			return err
		}
		if exists {
			l.v.Set(env.key, mappings)
		}
	}
	return nil
}

func (l *ConfigLoader) loadTrustedProxyAuth(cfg *Config, authDef *AuthDef) {
	if authDef.Proxy == nil {
		return
	}

	trustedProxyDef := authDef.Proxy
	trustedProxy := &cfg.Server.Auth.Proxy
	if trustedProxyDef.Enabled != nil {
		trustedProxy.Enabled = *trustedProxyDef.Enabled
	}
	if trustedProxyDef.Source != nil {
		trustedProxy.Source = *trustedProxyDef.Source
	}
	if trustedProxyDef.ButtonLabel != nil {
		trustedProxy.ButtonLabel = *trustedProxyDef.ButtonLabel
	}
	if trustedProxyDef.Headers != nil {
		trustedProxy.Headers.User = trustedProxyDef.Headers.User
		trustedProxy.Headers.Groups = trustedProxyDef.Headers.Groups
	}
	if trustedProxyDef.AutoSignup != nil {
		trustedProxy.AutoSignup = *trustedProxyDef.AutoSignup
	}
	if trustedProxyDef.RoleMapping == nil {
		return
	}

	roleMappingDef := trustedProxyDef.RoleMapping
	roleMapping := &trustedProxy.RoleMapping
	if roleMappingDef.DefaultRole != nil {
		roleMapping.DefaultRole = *roleMappingDef.DefaultRole
	}
	roleMapping.GroupMappings = roleMappingDef.GroupMappings
	roleMapping.WorkspaceMappings = roleMappingDef.WorkspaceMappings
	if roleMappingDef.DefaultWorkspaceAccess != nil {
		roleMapping.DefaultWorkspaceAccess = *roleMappingDef.DefaultWorkspaceAccess
	}
	if roleMappingDef.RequireMapping != nil {
		roleMapping.RequireMapping = *roleMappingDef.RequireMapping
	}
	if roleMappingDef.SkipOrgRoleSync != nil {
		roleMapping.SkipOrgRoleSync = *roleMappingDef.SkipOrgRoleSync
	}
	roleMapping.NamespaceMappings = roleMappingDef.NamespaceMappings
	if roleMappingDef.DefaultNamespaceAccess != nil {
		roleMapping.DefaultNamespaceAccess = *roleMappingDef.DefaultNamespaceAccess
	}
}

func (l *ConfigLoader) loadTrustedProxyMappingsEnv() error {
	groupMappings, exists, err := loadStrictJSONObjectEnv[string]("AUTH_PROXY_GROUP_MAPPINGS")
	if err != nil {
		return err
	}
	if exists {
		l.trustedProxyGroupMappings = cloneTrustedProxyGroupMappings(groupMappings)
		l.trustedProxyGroupMappingsSet = true
		l.v.Set("auth.proxy.role_mapping.group_mappings", groupMappings)
	}

	workspaceMappingsJSON, exists, err := loadStrictJSONObjectEnv[[]strictTrustedProxyWorkspaceGrant]("AUTH_PROXY_WORKSPACE_MAPPINGS")
	if err != nil {
		return err
	}
	if exists {
		workspaceMappings := make(map[string][]TrustedProxyWorkspaceGrant, len(workspaceMappingsJSON))
		for group, grants := range workspaceMappingsJSON {
			converted := make([]TrustedProxyWorkspaceGrant, len(grants))
			for i, grant := range grants {
				converted[i] = TrustedProxyWorkspaceGrant(grant)
			}
			workspaceMappings[group] = converted
		}
		l.trustedProxyWorkspaceMappings = cloneTrustedProxyWorkspaceMappings(workspaceMappings)
		l.trustedProxyWorkspaceMappingsSet = true
		l.v.Set("auth.proxy.role_mapping.workspace_mappings", workspaceMappings)
	}
	return nil
}

// loadTrustedProxyNamespaceMappingsEnv reads DAGU_AUTH_PROXY_NAMESPACE_MAPPINGS,
// and the old DAGU_AUTH_PROXY_PROJECT_MAPPINGS, as their keys.
func (l *ConfigLoader) loadTrustedProxyNamespaceMappingsEnv() error {
	mappings, exists, err := loadStrictJSONObjectEnv[[]NamespaceMappingGrant]("AUTH_PROXY_NAMESPACE_MAPPINGS")
	if err != nil {
		return err
	}
	if exists {
		l.trustedProxyNamespaceMappings = cloneNamespaceMappings(mappings)
		l.trustedProxyNamespaceMappingsSet = true
		l.v.Set(proxyRoleMappingKey+namespaceMappingsKey, mappings)
	}
	legacy, exists, err := loadStrictJSONObjectEnv[[]NamespaceMappingGrant]("AUTH_PROXY_PROJECT_MAPPINGS")
	if err != nil {
		return err
	}
	if exists {
		l.trustedProxyLegacyNamespaceMappings = cloneNamespaceMappings(legacy)
		l.trustedProxyLegacyNamespaceMappingsSet = true
		l.v.Set(proxyRoleMappingKey+legacyNamespaceMappingsKey, legacy)
	}
	return nil
}

type strictTrustedProxyWorkspaceGrant TrustedProxyWorkspaceGrant

func (g *strictTrustedProxyWorkspaceGrant) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for key := range fields {
		if key != "workspace" && key != "role" {
			return fmt.Errorf("json: unknown field %q", key)
		}
	}

	var grant TrustedProxyWorkspaceGrant
	if raw, ok := fields["workspace"]; ok {
		if err := json.Unmarshal(raw, &grant.Workspace); err != nil {
			return fmt.Errorf("workspace: %w", err)
		}
	}
	if raw, ok := fields["role"]; ok {
		if err := json.Unmarshal(raw, &grant.Role); err != nil {
			return fmt.Errorf("role: %w", err)
		}
	}
	*g = strictTrustedProxyWorkspaceGrant(grant)
	return nil
}

type trustedProxyMappingsDocument struct {
	Auth  *trustedProxyMappingsAuth `yaml:"auth"`
	Other map[string]yaml.Node      `yaml:",inline"`
}

type trustedProxyMappingsAuth struct {
	Proxy *AuthTrustedProxyDef `yaml:"proxy"`
	Other map[string]yaml.Node `yaml:",inline"`
}

func (l *ConfigLoader) mergeTrustedProxyMappingsFile(filename string) error {
	if filename == "" {
		return nil
	}

	data, err := os.ReadFile(filename) //nolint:gosec // filename is a config file this loader already read
	if err != nil {
		return fmt.Errorf("failed to read proxy authentication mappings from %q: %w", filename, err)
	}

	var document trustedProxyMappingsDocument
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("invalid auth.proxy config in %q: %w", filename, err)
	}
	if containsCaseVariantKey(document.Other, "auth") {
		return fmt.Errorf("invalid auth.proxy config in %q: auth key must use canonical casing", filename)
	}
	if document.Auth == nil {
		return nil
	}
	if containsCaseVariantKey(document.Auth.Other, "trusted_proxy") {
		return fmt.Errorf("invalid auth.proxy config in %q: auth.trusted_proxy is not supported; use auth.proxy", filename)
	}
	if containsCaseVariantKey(document.Auth.Other, "proxy") {
		return fmt.Errorf("invalid auth.proxy config in %q: auth.proxy key must use canonical casing", filename)
	}
	if document.Auth.Proxy == nil || document.Auth.Proxy.RoleMapping == nil {
		return nil
	}

	roleMapping := document.Auth.Proxy.RoleMapping
	if roleMapping.GroupMappings != nil {
		if l.trustedProxyGroupMappings == nil {
			l.trustedProxyGroupMappings = make(map[string]string, len(roleMapping.GroupMappings))
		}
		maps.Copy(l.trustedProxyGroupMappings, roleMapping.GroupMappings)
		l.trustedProxyGroupMappingsSet = true
	}
	if roleMapping.WorkspaceMappings != nil {
		if l.trustedProxyWorkspaceMappings == nil {
			l.trustedProxyWorkspaceMappings = make(map[string][]TrustedProxyWorkspaceGrant, len(roleMapping.WorkspaceMappings))
		}
		for group, grants := range roleMapping.WorkspaceMappings {
			l.trustedProxyWorkspaceMappings[group] = append([]TrustedProxyWorkspaceGrant(nil), grants...)
		}
		l.trustedProxyWorkspaceMappingsSet = true
	}
	if roleMapping.NamespaceMappings != nil {
		if l.trustedProxyNamespaceMappings == nil {
			l.trustedProxyNamespaceMappings = make(map[string][]NamespaceMappingGrant, len(roleMapping.NamespaceMappings))
		}
		maps.Copy(l.trustedProxyNamespaceMappings, cloneNamespaceMappings(roleMapping.NamespaceMappings))
		l.trustedProxyNamespaceMappingsSet = true
	}
	if roleMapping.LegacyNamespaceMappings != nil {
		if l.trustedProxyLegacyNamespaceMappings == nil {
			l.trustedProxyLegacyNamespaceMappings = make(map[string][]NamespaceMappingGrant, len(roleMapping.LegacyNamespaceMappings))
		}
		maps.Copy(l.trustedProxyLegacyNamespaceMappings, cloneNamespaceMappings(roleMapping.LegacyNamespaceMappings))
		l.trustedProxyLegacyNamespaceMappingsSet = true
	}
	return nil
}

func containsCaseVariantKey(fields map[string]yaml.Node, canonical string) bool {
	for key := range fields {
		if strings.EqualFold(key, canonical) {
			return true
		}
	}
	return false
}

func (l *ConfigLoader) applyTrustedProxyMappings(def *Definition) {
	if !l.trustedProxyGroupMappingsSet && !l.trustedProxyWorkspaceMappingsSet && !l.trustedProxyNamespaceMappingsSet {
		return
	}
	if def.Auth == nil {
		def.Auth = &AuthDef{}
	}
	if def.Auth.Proxy == nil {
		def.Auth.Proxy = &AuthTrustedProxyDef{}
	}
	if def.Auth.Proxy.RoleMapping == nil {
		def.Auth.Proxy.RoleMapping = &TrustedProxyRoleMappingDef{}
	}

	roleMapping := def.Auth.Proxy.RoleMapping
	if l.trustedProxyGroupMappingsSet {
		roleMapping.GroupMappings = cloneTrustedProxyGroupMappings(l.trustedProxyGroupMappings)
	}
	if l.trustedProxyWorkspaceMappingsSet {
		roleMapping.WorkspaceMappings = cloneTrustedProxyWorkspaceMappings(l.trustedProxyWorkspaceMappings)
	}
	if l.trustedProxyNamespaceMappingsSet {
		roleMapping.NamespaceMappings = cloneNamespaceMappings(l.trustedProxyNamespaceMappings)
	}
}

func cloneTrustedProxyGroupMappings(mappings map[string]string) map[string]string {
	cloned := make(map[string]string, len(mappings))
	maps.Copy(cloned, mappings)
	return cloned
}

func cloneTrustedProxyWorkspaceMappings(mappings map[string][]TrustedProxyWorkspaceGrant) map[string][]TrustedProxyWorkspaceGrant {
	cloned := make(map[string][]TrustedProxyWorkspaceGrant, len(mappings))
	for group, grants := range mappings {
		cloned[group] = append([]TrustedProxyWorkspaceGrant(nil), grants...)
	}
	return cloned
}

func (l *ConfigLoader) validateTrustedProxyConfigKeys() error {
	raw := l.v.GetStringMap("auth.proxy")
	if len(raw) == 0 {
		return nil
	}

	var decoded AuthTrustedProxyDef
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:           &decoded,
		WeaklyTypedInput: true,
		ErrorUnused:      true,
		TagName:          "mapstructure",
	})
	if err != nil {
		return fmt.Errorf("validate auth.proxy config: %w", err)
	}
	if err := decoder.Decode(raw); err != nil {
		return fmt.Errorf("invalid auth.proxy config: %w", err)
	}
	return nil
}

func loadStrictJSONObjectEnv[T any](envSuffix string) (map[string]T, bool, error) {
	envName := strings.ToUpper(AppSlug) + "_" + envSuffix
	raw, exists := os.LookupEnv(envName)
	if !exists {
		return nil, false, nil
	}
	trimmed := strings.TrimSpace(raw)
	if err := validateJSONObjectStructure(trimmed); err != nil {
		return nil, true, fmt.Errorf("invalid %s JSON: %w", envName, err)
	}

	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	var value map[string]T
	if err := decoder.Decode(&value); err != nil {
		return nil, true, fmt.Errorf("invalid %s JSON: %w", envName, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, true, fmt.Errorf("invalid %s JSON: expected a single object", envName)
	}
	return value, true, nil
}

func validateJSONObjectStructure(raw string) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	if err := consumeUniqueJSONValue(decoder, true); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return fmt.Errorf("expected a single object")
		}
		return err
	}
	return nil
}

func consumeUniqueJSONValue(decoder *json.Decoder, requireObject bool) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, isDelim := token.(json.Delim)
	if requireObject && (!isDelim || delim != '{') {
		return fmt.Errorf("must be a JSON object")
	}
	if !isDelim {
		return nil
	}

	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("object key must be a string")
			}
			if _, duplicate := seen[key]; duplicate {
				return fmt.Errorf("duplicate object key %q", key)
			}
			seen[key] = struct{}{}
			if err := consumeUniqueJSONValue(decoder, false); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil {
			return err
		}
		if closing != json.Delim('}') {
			return fmt.Errorf("invalid object terminator")
		}
	case '[':
		for decoder.More() {
			if err := consumeUniqueJSONValue(decoder, false); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil {
			return err
		}
		if closing != json.Delim(']') {
			return fmt.Errorf("invalid array terminator")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
	return nil
}

func (l *ConfigLoader) loadBuiltinAuth(cfg *Config, auth *AuthDef) {
	if auth.Builtin == nil {
		return
	}

	if auth.Builtin.Token != nil {
		cfg.Server.Auth.Builtin.Token.Secret = auth.Builtin.Token.Secret
		cfg.Server.Auth.Builtin.Token.TTL = l.parseDuration("auth.builtin.token.ttl", auth.Builtin.Token.TTL)
	}

	if auth.Builtin.InitialAdmin != nil {
		cfg.Server.Auth.Builtin.InitialAdmin.Username = auth.Builtin.InitialAdmin.Username
		cfg.Server.Auth.Builtin.InitialAdmin.Password = auth.Builtin.InitialAdmin.Password
	}

	cfg.Server.Auth.Builtin.ServiceAccounts = toServiceAccounts(auth.Builtin.ServiceAccounts)
}

func toServiceAccounts(defs []ServiceAccountDef) []ServiceAccount {
	if len(defs) == 0 {
		return nil
	}
	accounts := make([]ServiceAccount, len(defs))
	for i, def := range defs {
		accounts[i] = ServiceAccount{
			Name:            def.Name,
			Description:     def.Description,
			Role:            authmodel.Role(def.Role),
			AllowedSurfaces: make([]authmodel.APIKeySurface, len(def.AllowedSurfaces)),
			APIKey:          def.APIKey,
		}
		for j, surface := range def.AllowedSurfaces {
			accounts[i].AllowedSurfaces[j] = authmodel.APIKeySurface(surface)
		}
	}
	return accounts
}

const (
	defaultExternalTokenMaxAge    = 60 * time.Second
	defaultExternalAuthZENTimeout = 2 * time.Second
)

func (l *ConfigLoader) loadExternalAuth(cfg *Config, authDef *AuthDef) {
	def := authDef.External
	if def == nil {
		return
	}

	external := &cfg.Server.Auth.External
	external.Token.MaxAge = defaultExternalTokenMaxAge
	external.AuthZEN.Timeout = defaultExternalAuthZENTimeout
	if def.Enabled != nil {
		external.Enabled = *def.Enabled
	}
	if def.Token != nil {
		external.Token.Header = def.Token.Header
		external.Token.Issuer = def.Token.Issuer
		external.Token.Audience = def.Token.Audience
		external.Token.PublicKeysFile = def.Token.PublicKeysFile
		if def.Token.MaxAge != "" {
			external.Token.MaxAge = l.parseDuration("auth.external.token.max_age", def.Token.MaxAge)
		}
	}
	if def.AuthZEN != nil {
		external.AuthZEN.BaseURL = def.AuthZEN.BaseURL
		external.AuthZEN.TokenFile = def.AuthZEN.TokenFile
		if def.AuthZEN.Timeout != "" {
			external.AuthZEN.Timeout = l.parseDuration("auth.external.authzen.timeout", def.AuthZEN.Timeout)
		}
		external.AuthZEN.CacheTTL = l.parseDuration("auth.external.authzen.cache_ttl", def.AuthZEN.CacheTTL)
	}
}

// validateExternalAuthConfigKeys rejects unknown keys and malformed durations
// in auth.external, so that a typo cannot silently weaken the hook.
func (l *ConfigLoader) validateExternalAuthConfigKeys() error {
	raw := l.v.GetStringMap("auth.external")
	if len(raw) == 0 {
		return nil
	}

	var decoded AuthExternalDef
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:      &decoded,
		ErrorUnused: true,
		TagName:     "mapstructure",
	})
	if err != nil {
		return fmt.Errorf("validate auth.external config: %w", err)
	}
	if err := decoder.Decode(raw); err != nil {
		return fmt.Errorf("invalid auth.external config: %w", err)
	}

	var durations []struct{ key, value string }
	if decoded.Token != nil {
		durations = append(durations, struct{ key, value string }{"auth.external.token.max_age", decoded.Token.MaxAge})
	}
	if decoded.AuthZEN != nil {
		durations = append(durations,
			struct{ key, value string }{"auth.external.authzen.timeout", decoded.AuthZEN.Timeout},
			struct{ key, value string }{"auth.external.authzen.cache_ttl", decoded.AuthZEN.CacheTTL},
		)
	}
	for _, d := range durations {
		if d.value == "" {
			continue
		}
		if _, err := time.ParseDuration(d.value); err != nil {
			return fmt.Errorf("invalid auth.external config: %s must be a duration such as \"5s\" (got %q)", d.key, d.value)
		}
	}
	return nil
}

func (l *ConfigLoader) setAuthDefaults(cfg *Config) {
	if cfg.Server.Auth.Builtin.Token.TTL <= 0 {
		cfg.Server.Auth.Builtin.Token.TTL = 24 * time.Hour
	}
	if cfg.Server.Auth.Mode == AuthModeBuiltin {
		// Warn on weak/default token secrets.
		if cfg.Server.Auth.Builtin.Token.Secret != "" {
			l.warnIfWeakValue(cfg.Server.Auth.Builtin.Token.Secret,
				[]string{"changeme", "secret", "password", "test", "dagu"},
				"Token secret is a well-known default value — use a strong random value for production")
		}

		// Warn on weak initial admin passwords.
		if cfg.Server.Auth.Builtin.InitialAdmin.IsConfigured() {
			l.warnIfWeakValue(cfg.Server.Auth.Builtin.InitialAdmin.Password,
				[]string{"password", "changeme", "admin", "dagu", "12345678"},
				"Initial admin password is a well-known default value — use a strong password for production")
		}
	}
	if len(cfg.Server.Auth.OIDC.Scopes) == 0 {
		cfg.Server.Auth.OIDC.Scopes = []string{"openid", "profile", "email"}
	}
	if cfg.Server.Auth.OIDC.RoleMapping.DefaultRole == "" {
		cfg.Server.Auth.OIDC.RoleMapping.DefaultRole = "viewer"
	}
	roleMapping := &cfg.Server.Auth.OIDC.RoleMapping
	if roleMapping.DefaultWorkspaceAccess == "" && len(roleMapping.WorkspaceMappings) == 0 {
		roleMapping.DefaultWorkspaceAccess = OIDCDefaultWorkspaceAccessAll
	}
	if cfg.Server.Auth.OIDC.ButtonLabel == "" {
		cfg.Server.Auth.OIDC.ButtonLabel = "Login with SSO"
	}
}

func (l *ConfigLoader) setTrustedProxyDefaults(cfg *Config) {
	trustedProxy := &cfg.Server.Auth.Proxy
	trustedProxy.ButtonLabel = "Continue with SSO"
	trustedProxy.AutoSignup = true
	trustedProxy.RoleMapping.DefaultRole = "viewer"
	trustedProxy.RoleMapping.DefaultWorkspaceAccess = TrustedProxyDefaultWorkspaceAccessNone
	trustedProxy.RoleMapping.DefaultNamespaceAccess = namespaceAccessNone
	trustedProxy.RoleMapping.RequireMapping = false
	trustedProxy.RoleMapping.SkipOrgRoleSync = false
}

// warnIfWeakValue appends a warning if value matches any entry in weakList (case-insensitive).
func (l *ConfigLoader) warnIfWeakValue(value string, weakList []string, msg string) {
	for _, weak := range weakList {
		if strings.EqualFold(value, weak) {
			l.warnings = append(l.warnings, msg)
			return
		}
	}
}

func (l *ConfigLoader) loadServerDefaults(cfg *Config, def Definition) {
	cfg.Server.BasePath = cleanServerBasePath(cfg.Server.BasePath)
	cfg.Server.CheckUpdates = l.v.GetBool("check_updates")
	cfg.Server.AllowWebUpgrade = l.v.GetBool("allow_web_upgrade")
	cfg.Server.CORSAllowedOrigins = parseStringList(l.v.Get("cors_allowed_origins"))
	cfg.Server.AllowedHosts = parseStringList(l.v.Get("allowed_hosts"))
	if slices.Contains(cfg.Server.AllowedHosts, "*") {
		warning := `allowed_hosts contains "*"; any website may reach first-admin setup through DNS rebinding`
		if cfg.Server.Auth.Mode == AuthModeNone {
			warning = `allowed_hosts contains "*"; any website may reach the Dagu API through DNS rebinding, ` +
				`and auth.mode "none" allows those requests to execute workflows without authentication`
		}
		l.warnings = append(l.warnings, warning)
	}
	cfg.Server.IPAccess = IPAccessConfig{
		AllowedIPs:     parseStringList(l.v.Get("ip_access.allowed_ips")),
		TrustedProxies: parseStringList(l.v.Get("ip_access.trusted_proxies")),
	}
	for _, origin := range cfg.Server.CORSAllowedOrigins {
		if strings.TrimSpace(origin) != "*" {
			continue
		}
		warning := `cors_allowed_origins contains "*"; any website may make browser requests to the Dagu API`
		if cfg.Server.Auth.Mode == AuthModeNone {
			warning += `, and auth.mode "none" allows those requests to execute workflows without authentication`
		}
		l.warnings = append(l.warnings, warning)
		break
	}

	cfg.Server.Metrics = MetricsAccessPrivate
	if def.Metrics != nil {
		switch MetricsAccess(*def.Metrics) {
		case MetricsAccessPublic, MetricsAccessPrivate:
			cfg.Server.Metrics = MetricsAccess(*def.Metrics)
		default:
			l.warnings = append(l.warnings, fmt.Sprintf("Invalid server.metrics value: %q, defaulting to 'private'", *def.Metrics))
		}
	}

	cfg.Server.Terminal.Enabled = false
	if def.Terminal != nil && def.Terminal.Enabled != nil {
		cfg.Server.Terminal.Enabled = *def.Terminal.Enabled
	}
	cfg.Server.Terminal.MaxSessions = l.v.GetInt("terminal.max_sessions")
	if def.Terminal != nil && def.Terminal.MaxSessions != nil {
		cfg.Server.Terminal.MaxSessions = *def.Terminal.MaxSessions
	}

	cfg.Server.A2A.Enabled = false
	if def.A2A != nil && def.A2A.Enabled != nil {
		cfg.Server.A2A.Enabled = *def.A2A.Enabled
	}
	cfg.Server.A2A.MaxWait = 30 * time.Second
	if raw := l.v.GetString("a2a.max_wait"); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil {
			cfg.Server.A2A.MaxWait = d
		} else {
			l.warnings = append(l.warnings, fmt.Sprintf("Invalid a2a.max_wait value: %s", raw))
		}
	}

	cfg.Server.Audit.Enabled = true
	if def.Audit != nil && def.Audit.Enabled != nil {
		cfg.Server.Audit.Enabled = *def.Audit.Enabled
	}

	cfg.Server.Audit.RetentionDays = l.v.GetInt("audit.retention_days")

	cfg.Server.SSE.MaxTopicsPerConnection = l.v.GetInt("sse.max_topics_per_connection")
	cfg.Server.SSE.MaxClients = l.v.GetInt("sse.max_clients")
	cfg.Server.SSE.HeartbeatInterval = l.v.GetDuration("sse.heartbeat_interval")
	cfg.Server.SSE.WriteBufferSize = l.v.GetInt("sse.write_buffer_size")
	cfg.Server.SSE.SlowClientTimeout = l.v.GetDuration("sse.slow_client_timeout")

	if def.SSE == nil {
		return
	}

	if def.SSE.MaxTopicsPerConnection != nil {
		cfg.Server.SSE.MaxTopicsPerConnection = *def.SSE.MaxTopicsPerConnection
	}
	if def.SSE.MaxClients != nil {
		cfg.Server.SSE.MaxClients = *def.SSE.MaxClients
	}
	if def.SSE.WriteBufferSize != nil {
		cfg.Server.SSE.WriteBufferSize = *def.SSE.WriteBufferSize
	}
	if def.SSE.HeartbeatInterval != nil {
		if duration, err := time.ParseDuration(*def.SSE.HeartbeatInterval); err == nil {
			cfg.Server.SSE.HeartbeatInterval = duration
		} else {
			l.warnings = append(l.warnings, fmt.Sprintf("Invalid sse.heartbeat_interval value: %q", *def.SSE.HeartbeatInterval))
		}
	}
	if def.SSE.SlowClientTimeout != nil {
		if duration, err := time.ParseDuration(*def.SSE.SlowClientTimeout); err == nil {
			cfg.Server.SSE.SlowClientTimeout = duration
		} else {
			l.warnings = append(l.warnings, fmt.Sprintf("Invalid sse.slow_client_timeout value: %q", *def.SSE.SlowClientTimeout))
		}
	}
}

func (l *ConfigLoader) loadWebhooksConfig(cfg *Config, def Definition) {
	cfg.Webhooks.MaxPayloadSize = l.v.GetInt("webhooks.max_payload_size")
	if def.Webhooks != nil && def.Webhooks.MaxPayloadSize != nil {
		cfg.Webhooks.MaxPayloadSize = *def.Webhooks.MaxPayloadSize
	}
}

func (l *ConfigLoader) loadConversationsConfig(cfg *Config, def Definition) {
	cfg.Conversations.MaxSize = l.v.GetInt64("conversations.max_size")
	if def.Conversations != nil && def.Conversations.MaxSize != nil {
		cfg.Conversations.MaxSize = *def.Conversations.MaxSize
	}
}

func (l *ConfigLoader) loadUIConfig(cfg *Config, def Definition) {
	cfg.UI.MaxDashboardPageLimit = l.v.GetInt("ui.max_dashboard_page_limit")
	cfg.UI.NavbarTitle = l.v.GetString("ui.navbar_title")
	cfg.UI.LogEncodingCharset = l.v.GetString("ui.log_encoding_charset")
	cfg.UI.DAGs.SortField = l.v.GetString("ui.dags.sort_field")
	cfg.UI.DAGs.SortOrder = l.v.GetString("ui.dags.sort_order")

	if def.UI == nil {
		return
	}

	cfg.UI.NavbarColor = def.UI.NavbarColor
	setIfNotEmpty(&cfg.UI.NavbarTitle, def.UI.NavbarTitle)
	setIfNotEmpty(&cfg.UI.LogEncodingCharset, def.UI.LogEncodingCharset)

	if def.UI.MaxDashboardPageLimit > 0 {
		cfg.UI.MaxDashboardPageLimit = def.UI.MaxDashboardPageLimit
	}

	if def.UI.DAGs != nil {
		setIfNotEmpty(&cfg.UI.DAGs.SortField, def.UI.DAGs.SortField)
		setIfNotEmpty(&cfg.UI.DAGs.SortOrder, def.UI.DAGs.SortOrder)
	}
}

func (l *ConfigLoader) loadQueuesConfig(cfg *Config, def Definition) {
	cfg.Queues.Enabled = true
	if def.Queues == nil {
		return
	}

	cfg.Queues.Enabled = def.Queues.Enabled
	for _, qd := range def.Queues.Config {
		qc := QueueConfig{
			Name:          qd.Name,
			MaxActiveRuns: qd.MaxConcurrency,
		}
		if qd.MaxActiveRuns != nil {
			qc.MaxActiveRuns = *qd.MaxActiveRuns
		}
		cfg.Queues.Config = append(cfg.Queues.Config, qc)
	}
}

// defaultCoordinatorWorkerWaitTimeout outlasts one worker heartbeat staleness
// window and one dispatch reservation, so a worker that is merely late is not
// failed, while an unroutable run still fails within the same sitting.
const defaultCoordinatorWorkerWaitTimeout = 2 * time.Minute

const defaultFailoverRecoveryWindow = 2 * time.Minute

func (l *ConfigLoader) loadCoordinatorConfig(cfg *Config, def Definition) {
	cfg.Coordinator.Enabled = l.resolveCoordinatorEnabled(def)
	cfg.Coordinator.WorkerWaitTimeout = defaultCoordinatorWorkerWaitTimeout

	if def.Coordinator != nil {
		cfg.Coordinator.Host = def.Coordinator.Host
		cfg.Coordinator.Advertise = def.Coordinator.Advertise
		cfg.Coordinator.Port = def.Coordinator.Port
		cfg.Coordinator.HealthPort = def.Coordinator.HealthPort
		cfg.Coordinator.RequireToken = def.Coordinator.RequireToken
		cfg.Coordinator.RequireTLS = def.Coordinator.RequireTLS
		if def.Coordinator.WorkerWaitTimeout != "" {
			timeout, err := time.ParseDuration(def.Coordinator.WorkerWaitTimeout)
			if err != nil {
				l.warnings = append(l.warnings, fmt.Sprintf("Invalid coordinator.worker_wait_timeout value: %s", def.Coordinator.WorkerWaitTimeout))
			} else {
				cfg.Coordinator.WorkerWaitTimeout = timeout
			}
		}
	}

	l.setCoordinatorDefaults(cfg)
}

func (l *ConfigLoader) resolveCoordinatorEnabled(def Definition) bool {
	if !l.v.IsSet("coordinator.enabled") && def.Coordinator != nil && def.Coordinator.Enabled != nil {
		return *def.Coordinator.Enabled
	}
	return l.CoordinatorEnabled()
}

// CoordinatorEnabled reports the key coordinator.enabled, true by default,
// whichever sections the loader's service loads.
func (l *ConfigLoader) CoordinatorEnabled() bool {
	if l.v.IsSet("coordinator.enabled") {
		return l.v.GetBool("coordinator.enabled")
	}
	return true // Default: enabled
}

func (l *ConfigLoader) loadWorkerConfig(cfg *Config, def Definition) {
	if def.Worker != nil {
		cfg.Worker.ID = def.Worker.ID
		cfg.Worker.MaxActiveRuns = def.Worker.MaxActiveRuns
		cfg.Worker.HealthPort = def.Worker.HealthPort
		cfg.Worker.ShareScreen = def.Worker.ShareScreen

		if def.Worker.Labels != nil {
			cfg.Worker.Labels = ParseWorkerLabels(def.Worker.Labels)
		}

		if def.Worker.Coordinators != nil {
			addresses, addrWarnings := parseCoordinatorAddresses(def.Worker.Coordinators)
			cfg.Worker.Coordinators = addresses
			l.warnings = append(l.warnings, addrWarnings...)
		}
		cfg.Worker.Invite = strings.TrimSpace(def.Worker.Invite)

		if def.Worker.PostgresPool != nil {
			l.loadPostgresPoolConfig(&cfg.Worker.PostgresPool, def.Worker.PostgresPool)
		}
	}

	l.setWorkerDefaults(cfg)
	l.loadWorkerShutdownTimeout(cfg, def)
	l.setPostgresPoolDefaults(&cfg.Worker.PostgresPool)
}

// defaultWorkerShutdownTimeout sits under the 90s systemd TimeoutStopSec
// default with room for the worker's post-deadline cleanup.
const defaultWorkerShutdownTimeout = 60 * time.Second

// loadWorkerShutdownTimeout sets worker.shutdown_timeout. It defaults to
// defaultWorkerShutdownTimeout, also when the value is not a valid duration,
// and 0 disables the bound.
func (l *ConfigLoader) loadWorkerShutdownTimeout(cfg *Config, def Definition) {
	cfg.Worker.ShutdownTimeout = defaultWorkerShutdownTimeout
	if def.Worker == nil || def.Worker.ShutdownTimeout == "" {
		return
	}
	timeout, err := time.ParseDuration(def.Worker.ShutdownTimeout)
	if err != nil {
		l.warnings = append(l.warnings, fmt.Sprintf("Invalid worker.shutdown_timeout value: %s", def.Worker.ShutdownTimeout))
		return
	}
	cfg.Worker.ShutdownTimeout = timeout
}

func (l *ConfigLoader) setCoordinatorDefaults(cfg *Config) {
	if !l.v.IsSet("coordinator.health_port") && cfg.Coordinator.HealthPort <= 0 {
		cfg.Coordinator.HealthPort = 8091
	}
}

func (l *ConfigLoader) setWorkerDefaults(cfg *Config) {
	if !l.v.IsSet("worker.health_port") && cfg.Worker.HealthPort <= 0 {
		cfg.Worker.HealthPort = 8092
	}
}

func (l *ConfigLoader) loadPostgresPoolConfig(pool *PostgresPoolConfig, def *PostgresPoolDef) {
	setIfPositive(&pool.MaxOpenConns, def.MaxOpenConns)
	setIfPositive(&pool.MaxIdleConns, def.MaxIdleConns)
	setIfPositive(&pool.ConnMaxLifetime, def.ConnMaxLifetime)
	setIfPositive(&pool.ConnMaxIdleTime, def.ConnMaxIdleTime)
}

func setIfPositive(target *int, value int) {
	if value > 0 {
		*target = value
	}
}

func (l *ConfigLoader) setPostgresPoolDefaults(pool *PostgresPoolConfig) {
	setDefaultIfZero(&pool.MaxOpenConns, 25)
	setDefaultIfZero(&pool.MaxIdleConns, 5)
	setDefaultIfZero(&pool.ConnMaxLifetime, 300)
	setDefaultIfZero(&pool.ConnMaxIdleTime, 60)
}

func setDefaultIfZero(target *int, defaultValue int) {
	if *target == 0 {
		*target = defaultValue
	}
}

// parseCoordinatorAddresses parses coordinator addresses from comma-separated strings or string slices.
func parseCoordinatorAddresses(input any) ([]string, []string) {
	var addresses, warnings []string

	validateAndAdd := func(addr string) {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			return
		}

		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Invalid coordinator address %q: %v", addr, err))
			return
		}

		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			warnings = append(warnings, fmt.Sprintf("Invalid coordinator address %q: port must be between 1 and 65535", addr))
			return
		}

		if host == "" {
			warnings = append(warnings, fmt.Sprintf("Invalid coordinator address %q: empty host", addr))
			return
		}

		addresses = append(addresses, addr)
	}

	switch v := input.(type) {
	case string:
		if v != "" {
			for part := range strings.SplitSeq(v, ",") {
				validateAndAdd(part)
			}
		}
	case []any:
		for _, item := range v {
			if addr, ok := item.(string); ok {
				validateAndAdd(addr)
			}
		}
	case []string:
		for _, addr := range v {
			validateAndAdd(addr)
		}
	}

	return addresses, warnings
}

func (l *ConfigLoader) loadSchedulerConfig(cfg *Config, def Definition) {
	if def.Scheduler != nil {
		cfg.Scheduler.Port = def.Scheduler.Port
		cfg.Scheduler.LockStaleThreshold = l.parseDuration("scheduler.lock_stale_threshold", def.Scheduler.LockStaleThreshold)
		cfg.Scheduler.LockRetryInterval = l.parseDuration("scheduler.lock_retry_interval", def.Scheduler.LockRetryInterval)
		cfg.Scheduler.ZombieDetectionInterval = l.parseDuration("scheduler.zombie_detection_interval", def.Scheduler.ZombieDetectionInterval)
		cfg.Scheduler.RetryFailureWindow = l.parseDuration("scheduler.retry_failure_window", def.Scheduler.RetryFailureWindow)
		cfg.Scheduler.FailoverRecoveryWindow = l.parseDuration("scheduler.failover_recovery_window", def.Scheduler.FailoverRecoveryWindow)
		cfg.Scheduler.FailureThreshold = def.Scheduler.FailureThreshold
		cfg.Scheduler.WakeHold = l.parseDuration("scheduler.wake_hold", def.Scheduler.WakeHold)
		cfg.Scheduler.BackfillMaxSlots = def.Scheduler.BackfillMaxSlots
	}

	l.setSchedulerDefaults(cfg)
}

func (l *ConfigLoader) setSchedulerDefaults(cfg *Config) {
	// Only default port when not explicitly set (0 = disable health server)
	if !l.v.IsSet("scheduler.port") && cfg.Scheduler.Port <= 0 {
		cfg.Scheduler.Port = 8090
	}
	if cfg.Scheduler.LockStaleThreshold <= 0 {
		cfg.Scheduler.LockStaleThreshold = 30 * time.Second
	}
	if cfg.Scheduler.LockRetryInterval <= 0 {
		cfg.Scheduler.LockRetryInterval = 5 * time.Second
	}
	// Default ZombieDetectionInterval only if not explicitly set (0 disables detection)
	if cfg.Scheduler.ZombieDetectionInterval <= 0 && !l.v.IsSet("scheduler.zombie_detection_interval") {
		cfg.Scheduler.ZombieDetectionInterval = 45 * time.Second
	}
	// Default RetryFailureWindow only if not explicitly set (0 disables scanning)
	if cfg.Scheduler.RetryFailureWindow <= 0 && !l.v.IsSet("scheduler.retry_failure_window") {
		cfg.Scheduler.RetryFailureWindow = 24 * time.Hour
	}
	// Default FailoverRecoveryWindow only if not explicitly set (0 disables replay)
	if cfg.Scheduler.FailoverRecoveryWindow <= 0 && !l.v.IsSet("scheduler.failover_recovery_window") {
		cfg.Scheduler.FailoverRecoveryWindow = defaultFailoverRecoveryWindow
	}
	if cfg.Scheduler.FailureThreshold <= 0 {
		cfg.Scheduler.FailureThreshold = 3
	}
	if cfg.Scheduler.BackfillMaxSlots <= 0 {
		cfg.Scheduler.BackfillMaxSlots = defaultBackfillMaxSlots
	}
}

// defaultBackfillMaxSlots admits an hourly DAG over a year.
const defaultBackfillMaxSlots = 10000

func (l *ConfigLoader) loadProcConfig(cfg *Config, def Definition) {
	if l.v.IsSet("proc.heartbeat_interval") {
		cfg.Proc.HeartbeatInterval = l.parseDuration(
			"proc.heartbeat_interval", l.v.GetString("proc.heartbeat_interval"),
		)
	}
	if l.v.IsSet("proc.stale_threshold") {
		cfg.Proc.StaleThreshold = l.parseDuration(
			"proc.stale_threshold", l.v.GetString("proc.stale_threshold"),
		)
	}

	l.loadLegacySchedulerProcConfig(cfg, def)
	l.setProcDefaults(cfg)
}

func (l *ConfigLoader) loadLegacySchedulerProcConfig(cfg *Config, def Definition) {
	l.applyDeprecatedProcAlias(
		&cfg.Proc.HeartbeatInterval,
		"proc.heartbeat_interval",
		"scheduler.heartbeat_interval",
		l.schedulerLegacyValue(def, "scheduler.heartbeat_interval", func(sd *SchedulerDef) string { return sd.HeartbeatInterval }),
	)
	l.applyDeprecatedProcAlias(
		&cfg.Proc.StaleThreshold,
		"proc.stale_threshold",
		"scheduler.stale_threshold",
		l.schedulerLegacyValue(def, "scheduler.stale_threshold", func(sd *SchedulerDef) string { return sd.StaleThreshold }),
	)
}

func (l *ConfigLoader) schedulerLegacyValue(
	def Definition,
	key string,
	getter func(*SchedulerDef) string,
) string {
	if def.Scheduler != nil {
		return getter(def.Scheduler)
	}
	return l.v.GetString(key)
}

func (l *ConfigLoader) applyDeprecatedProcAlias(
	target *time.Duration,
	canonicalKey, legacyKey, legacyValue string,
) {
	if !l.v.IsSet(legacyKey) {
		return
	}
	if l.v.IsSet(canonicalKey) {
		l.warnings = append(l.warnings,
			fmt.Sprintf("%s is deprecated and ignored because %s is set", legacyKey, canonicalKey))
		return
	}

	*target = l.parseDuration(legacyKey, legacyValue)
	l.reportLegacyKey(canonicalKey, legacyKey)
	l.warnings = append(l.warnings, fmt.Sprintf("%s is deprecated; use %s instead", legacyKey, canonicalKey))
}

func (l *ConfigLoader) setProcDefaults(cfg *Config) {
	if cfg.Proc.HeartbeatInterval <= 0 {
		cfg.Proc.HeartbeatInterval = 5 * time.Second
	}
	if cfg.Proc.StaleThreshold <= 0 {
		cfg.Proc.StaleThreshold = 90 * time.Second
	}
}

func (l *ConfigLoader) loadMonitoringConfig(cfg *Config, def Definition) {
	if def.Monitoring != nil {
		cfg.Monitoring.Retention = l.parseDuration("monitoring.retention", def.Monitoring.Retention)
		cfg.Monitoring.Interval = l.parseDuration("monitoring.interval", def.Monitoring.Interval)
	}

	if cfg.Monitoring.Retention <= 0 {
		cfg.Monitoring.Retention = 24 * time.Hour
	}
	if cfg.Monitoring.Interval <= 0 {
		cfg.Monitoring.Interval = 5 * time.Second
	}
}

func (l *ConfigLoader) loadGitSyncConfig(cfg *Config, def Definition) {
	if def.GitSync == nil {
		return
	}

	// A git_sync turned off still sets the git sync when it names a
	// repository, so its other fields are kept too.
	cfg.GitSync.Enabled = def.GitSync.Enabled != nil && *def.GitSync.Enabled
	l.setGitSyncDefaults(cfg)
	l.applyGitSyncDefinition(cfg, def.GitSync)
}

func (l *ConfigLoader) setGitSyncDefaults(cfg *Config) {
	cfg.GitSync.Branch = "main"
	cfg.GitSync.PushEnabled = true
	cfg.GitSync.Auth.Type = "token"
	cfg.GitSync.AutoSync.OnStartup = true
	cfg.GitSync.AutoSync.Interval = 300
	cfg.GitSync.Commit.AuthorName = "Dagu"
	cfg.GitSync.Commit.AuthorEmail = "dagu@localhost"
}

func (l *ConfigLoader) applyGitSyncDefinition(cfg *Config, def *GitSyncDef) {
	setIfNotEmpty(&cfg.GitSync.Repository, def.Repository)
	setIfNotEmpty(&cfg.GitSync.Branch, def.Branch)
	setIfNotEmpty(&cfg.GitSync.Path, def.Path)
	setIfNotEmpty(&cfg.GitSync.InventoryPath, def.InventoryPath)

	if def.PushEnabled != nil {
		cfg.GitSync.PushEnabled = *def.PushEnabled
	}

	if def.Auth != nil {
		setIfNotEmpty(&cfg.GitSync.Auth.Type, def.Auth.Type)
		setIfNotEmpty(&cfg.GitSync.Auth.Token, def.Auth.Token)
		setIfNotEmpty(&cfg.GitSync.Auth.SSHKeyPath, def.Auth.SSHKeyPath)
		setIfNotEmpty(&cfg.GitSync.Auth.SSHPassphrase, def.Auth.SSHPassphrase)
	}

	if def.AutoSync != nil {
		if def.AutoSync.Enabled != nil {
			cfg.GitSync.AutoSync.Enabled = *def.AutoSync.Enabled
		}
		if def.AutoSync.OnStartup != nil {
			cfg.GitSync.AutoSync.OnStartup = *def.AutoSync.OnStartup
		}
		if l.v.IsSet("git_sync.auto_sync.interval") {
			cfg.GitSync.AutoSync.Interval = def.AutoSync.Interval
		}
	}

	if def.Commit != nil {
		setIfNotEmpty(&cfg.GitSync.Commit.AuthorName, def.Commit.AuthorName)
		setIfNotEmpty(&cfg.GitSync.Commit.AuthorEmail, def.Commit.AuthorEmail)
	}
}

func setIfNotEmpty(target *string, value string) {
	if value != "" {
		*target = value
	}
}

func (l *ConfigLoader) loadTunnelConfig(cfg *Config, def Definition) {
	cfg.Tunnel.Enabled = l.resolveTunnelEnabled(def)
	if !cfg.Tunnel.Enabled {
		return
	}

	l.loadTailscaleConfig(cfg, def)
	l.applyTunnelCLIOverrides(cfg)

	if def.Tunnel != nil && def.Tunnel.AllowTerminal != nil {
		cfg.Tunnel.AllowTerminal = *def.Tunnel.AllowTerminal
	}
	cfg.Tunnel.AllowedIPs = parseStringList(l.v.Get("tunnel.allowed_ips"))

	l.loadTunnelRateLimiting(cfg, def)

	if cfg.Tunnel.Tailscale.Hostname == "" {
		cfg.Tunnel.Tailscale.Hostname = AppSlug
	}
}

func (l *ConfigLoader) resolveTunnelEnabled(def Definition) bool {
	if l.v.IsSet("tunnel.enabled") {
		return l.v.GetBool("tunnel.enabled")
	}
	if def.Tunnel != nil && def.Tunnel.Enabled != nil {
		return *def.Tunnel.Enabled
	}
	return false
}

func (l *ConfigLoader) loadTailscaleConfig(cfg *Config, def Definition) {
	if def.Tunnel == nil || def.Tunnel.Tailscale == nil {
		return
	}

	ts := def.Tunnel.Tailscale
	cfg.Tunnel.Tailscale.AuthKey = ts.AuthKey
	cfg.Tunnel.Tailscale.Hostname = ts.Hostname
	cfg.Tunnel.Tailscale.StateDir = ts.StateDir

	if ts.Funnel != nil {
		cfg.Tunnel.Tailscale.Funnel = *ts.Funnel
	}
	if ts.HTTPS != nil {
		cfg.Tunnel.Tailscale.HTTPS = *ts.HTTPS
	}
}

func (l *ConfigLoader) applyTunnelCLIOverrides(cfg *Config) {
	if l.v.IsSet("tunnel.tailscale.funnel") {
		cfg.Tunnel.Tailscale.Funnel = l.v.GetBool("tunnel.tailscale.funnel")
	}
	if l.v.IsSet("tunnel.tailscale.https") {
		cfg.Tunnel.Tailscale.HTTPS = l.v.GetBool("tunnel.tailscale.https")
	}
	if l.v.IsSet("tunnel.token") {
		cfg.Tunnel.Tailscale.AuthKey = l.v.GetString("tunnel.token")
	}
}

func (l *ConfigLoader) loadTunnelRateLimiting(cfg *Config, def Definition) {
	if def.Tunnel != nil && def.Tunnel.RateLimiting != nil {
		rl := def.Tunnel.RateLimiting
		if rl.Enabled != nil {
			cfg.Tunnel.RateLimiting.Enabled = *rl.Enabled
		}
		cfg.Tunnel.RateLimiting.LoginAttempts = rl.LoginAttempts
		cfg.Tunnel.RateLimiting.WindowSeconds = rl.WindowSeconds
		cfg.Tunnel.RateLimiting.BlockDurationSeconds = rl.BlockDurationSeconds
	}

	setDefaultIfNotPositive(&cfg.Tunnel.RateLimiting.LoginAttempts, 5)
	setDefaultIfNotPositive(&cfg.Tunnel.RateLimiting.WindowSeconds, 300)
	setDefaultIfNotPositive(&cfg.Tunnel.RateLimiting.BlockDurationSeconds, 900)
}

func setDefaultIfNotPositive(target *int, defaultValue int) {
	if *target <= 0 {
		*target = defaultValue
	}
}

func (l *ConfigLoader) loadLicenseConfig(cfg *Config, def Definition) {
	if def.License == nil {
		return
	}
	cfg.License.Key = def.License.Key
	cfg.License.CloudURL = def.License.CloudURL
	cfg.License.ServerName = def.License.ServerName
}

// defaultAuditDrainTimeout fits the audit drain in Kubernetes' default
// 30-second termination grace period, with room for the rest of the stop.
const defaultAuditDrainTimeout = 25 * time.Second

// minAuditDrainTimeout leaves the audit drain time to send a batch before the
// last seconds it keeps for a stopped gap.
const minAuditDrainTimeout = 5 * time.Second

func (l *ConfigLoader) loadCloudConfig(cfg *Config, def Definition) {
	if def.Cloud != nil {
		cfg.Cloud.Report = ReportLevel(strings.ToLower(strings.TrimSpace(def.Cloud.Report)))
		cfg.Cloud.Audit = AuditLevel(strings.ToLower(strings.TrimSpace(def.Cloud.Audit)))
		cfg.Cloud.RemoteAccess = RemoteAccessLevel(strings.ToLower(strings.TrimSpace(def.Cloud.RemoteAccess)))
		cfg.Cloud.RunKey = strings.TrimSpace(def.Cloud.RunKey)
	}
	if l.v.IsSet("cloud.remote_approvals") {
		approvals := l.v.GetBool("cloud.remote_approvals")
		cfg.Cloud.RemoteApprovals = &approvals
	}
	cfg.Cloud.AuditDrainTimeout = defaultAuditDrainTimeout
	if def.Cloud == nil || def.Cloud.AuditDrainTimeout == "" {
		return
	}
	timeout, err := time.ParseDuration(strings.TrimSpace(def.Cloud.AuditDrainTimeout))
	if err != nil || timeout < 0 || timeout > 0 && timeout < minAuditDrainTimeout {
		l.warnings = append(l.warnings, fmt.Sprintf("Invalid cloud.audit_drain_timeout value: %s (must be 0 or at least %s)", def.Cloud.AuditDrainTimeout, minAuditDrainTimeout))
		return
	}
	cfg.Cloud.AuditDrainTimeout = timeout
}

func (l *ConfigLoader) loadExecutionModeConfig(cfg *Config, _ Definition) {
	mode := ExecutionMode(l.v.GetString("default_execution_mode"))
	if mode == "" {
		mode = ExecutionModeLocal
	}
	cfg.DefaultExecMode = mode
}

// loadSignalHandlingConfig loads signal handling options. The legacy camelCase
// spelling "signalHandling.enablePropagation" is still accepted when it comes
// from admin.yaml, which bypasses the legacy key check for compatibility.
func (l *ConfigLoader) loadSignalHandlingConfig(cfg *Config, def Definition) {
	if l.v.IsSet("signal_handling.enable_propagation") {
		cfg.SignalHandling.EnablePropagation = l.v.GetBool("signal_handling.enable_propagation")
	} else if l.v.IsSet("signalhandling.enablepropagation") {
		cfg.SignalHandling.EnablePropagation = l.v.GetBool("signalhandling.enablepropagation")
		l.reportLegacyKey("signal_handling.enable_propagation", "signalhandling.enablepropagation")
	}

	if def.SignalHandling == nil || def.SignalHandling.DrainTimeout == "" {
		return
	}
	timeout, err := time.ParseDuration(def.SignalHandling.DrainTimeout)
	if err != nil || timeout < 0 {
		l.warnings = append(l.warnings, fmt.Sprintf("Invalid signal_handling.drain_timeout value: %s", def.SignalHandling.DrainTimeout))
		return
	}
	cfg.SignalHandling.DrainTimeout = timeout
}

func (l *ConfigLoader) loadCacheConfig(cfg *Config, def Definition) {
	cfg.Cache = CacheModeNormal
	if def.Cache == nil {
		return
	}

	mode := CacheMode(*def.Cache)
	if mode.IsValid() {
		cfg.Cache = mode
	} else {
		l.warnings = append(l.warnings, fmt.Sprintf("Invalid cache mode: %q, using 'normal'", *def.Cache))
	}
}

// explicitPaths reports which paths the configuration sets. It runs before
// finalizePaths fills in derived defaults. log_dir and artifact_dir have
// Viper defaults, so their source decides.
func (l *ConfigLoader) explicitPaths(paths PathsConfig, def Definition) ExplicitPaths {
	return ExplicitPaths{
		NamespacesDir:   l.setBySource(namespacesDirKey) || l.setBySource(legacyNamespacesDirKey),
		LogDir:          def.LogDir != "" || l.setBySource("paths.log_dir"),
		ArtifactDir:     def.ArtifactDir != "" || l.setBySource("paths.artifact_dir"),
		DAGRunsDir:      paths.DAGRunsDir != "",
		DAGRunWorkDir:   paths.DAGRunWorkDir != "",
		QueueDir:        paths.QueueDir != "",
		SuspendFlagsDir: paths.SuspendFlagsDir != "",
		ProcDir:         paths.ProcDir != "",
	}
}

// setBySource reports whether a flag, the environment, or a config file sets
// key.
func (l *ConfigLoader) setBySource(key string) bool {
	return l.valueSource(key).Kind != SourceKindDefault
}

func (l *ConfigLoader) finalizePaths(cfg *Config) error {
	derivedPaths := []struct {
		target      *string
		defaultPath string
	}{
		{&cfg.Paths.DAGRunsDir, "dag-runs"},
		{&cfg.Paths.DAGRunWorkDir, "dag-run-work"},
		{&cfg.Paths.DAGStateDir, "dag-state"},
		{&cfg.Paths.ProcDir, "proc"},
		{&cfg.Paths.QueueDir, "queue"},
		{&cfg.Paths.ServiceRegistryDir, "service-registry"},
		{&cfg.Paths.UsersDir, "users"},
		{&cfg.Paths.APIKeysDir, "apikeys"},
		{&cfg.Paths.WebhooksDir, "webhooks"},
		{&cfg.Paths.ContextsDir, "contexts"},
		{&cfg.Paths.RemoteNodesDir, "remote-nodes"},
		{&cfg.Paths.WorkspacesDir, "workspaces"},
		{&cfg.Paths.ViewsDir, "views"},
	}

	for _, dp := range derivedPaths {
		if *dp.target == "" {
			*dp.target = filepath.Join(cfg.Paths.DataDir, dp.defaultPath)
		}
	}

	if cfg.Paths.ToolsDir == "" {
		cfg.Paths.ToolsDir = filepath.Join(cfg.Paths.DataDir, "tools")
	}
	cfg.Core.Peer.TokenFile = filepath.Join(cfg.Paths.DataDir, "coordinator", "peer-token")
	cfg.Core.Peer.GeneratedCAFile = filepath.Join(cfg.Paths.DataDir, "coordinator", "peer-ca.pem")
	cfg.Core.Peer.PublishedCAFile = filepath.Join(cfg.Paths.DataDir, "coordinator", "peer-ca.crt")
	cfg.Core.Peer.FallbackFile = filepath.Join(cfg.Paths.DataDir, "coordinator", "peer-h2c.json")

	// Suspend flags default under the shared data directory so every process
	// observing the same data_dir sees identical suspension state. A legacy
	// default location is recorded for compatibility only when the path was
	// not configured explicitly.
	if cfg.Paths.SuspendFlagsDir == "" {
		cfg.Paths.SuspendFlagsDir = filepath.Join(cfg.Paths.DataDir, "suspend")
		if l.legacySuspendFlagsDir != "" && l.legacySuspendFlagsDir != cfg.Paths.SuspendFlagsDir {
			cfg.Paths.SuspendFlagsDirLegacy = l.legacySuspendFlagsDir
		}
	} else if !pathWithinDir(cfg.Paths.DataDir, cfg.Paths.SuspendFlagsDir) {
		l.warnings = append(l.warnings, fmt.Sprintf(
			"paths.suspend_flags_dir %q is outside paths.data_dir %q; suspension state may diverge across Dagu processes",
			cfg.Paths.SuspendFlagsDir, cfg.Paths.DataDir))
	}

	if cfg.Paths.EventStoreDir == "" {
		cfg.Paths.EventStoreDir = filepath.Join(cfg.Paths.AdminLogsDir, "events")
	}
	if cfg.Paths.ArtifactDir == "" {
		cfg.Paths.ArtifactDir = filepath.Join(cfg.Paths.DataDir, "artifacts")
	}
	if cfg.Paths.WikiDir == "" {
		wikiDir := filepath.Join(cfg.Paths.DAGsDir, "wiki")
		docsDir := filepath.Join(cfg.Paths.DAGsDir, "docs")
		selected, legacy, err := selectRenamedPath(wikiDir, docsDir)
		if err != nil {
			return fmt.Errorf("wiki directory: %w", err)
		}
		cfg.Paths.WikiDir = selected
		cfg.Paths.WikiDirLegacy = legacy
		if legacy {
			l.notices = append(l.notices, fmt.Sprintf("Using existing legacy docs directory %s for the Wiki; configure paths.wiki_dir to choose another location", selected))
		}
	}

	if cfg.Paths.A2ADir == "" {
		cfg.Paths.A2ADir = filepath.Join(cfg.Paths.DAGsDir, "a2a")
	}
	if samePath(cfg.Paths.A2ADir, cfg.Paths.DAGsDir) {
		return fmt.Errorf("paths.a2a_dir must not be paths.dags_dir: publishing files would be read as DAGs")
	}
	if cfg.Paths.AltDAGsDir != "" && samePath(cfg.Paths.A2ADir, cfg.Paths.AltDAGsDir) {
		return fmt.Errorf("paths.a2a_dir must not be paths.alt_dags_dir: publishing files would be read as DAGs")
	}

	if cfg.Paths.Executable == "" {
		if executable, err := os.Executable(); err == nil {
			cfg.Paths.Executable = executable
		}
	}
	return nil
}

func selectRenamedPath(canonical, legacy string) (string, bool, error) {
	canonicalExists, err := pathExists(canonical)
	if err != nil {
		return "", false, err
	}
	legacyExists, err := pathExists(legacy)
	if err != nil {
		return "", false, err
	}
	if canonicalExists && legacyExists {
		return "", false, fmt.Errorf("both %s and %s exist; set paths.wiki_dir explicitly after reconciling them", canonical, legacy)
	}
	if legacyExists {
		return legacy, true, nil
	}
	return canonical, false, nil
}

// eventStoreApart reports whether the run storage of paths lies outside the
// Dagu home while the event store is not set and keeps its default inside it.
func (l *ConfigLoader) eventStoreApart(paths PathsConfig) bool {
	const key = "paths.event_store_dir"
	if _, legacy := l.legacySettings[key]; legacy || (l.setBySource(key) && l.v.GetString(key) != "") {
		return false
	}
	home := l.homePaths
	return paths.EventStoreDir == fileutil.ResolvePathOrBlank(home.EventStoreDir) &&
		!pathWithinDir(fileutil.ResolvePathOrBlank(filepath.Dir(home.DataDir)), paths.DAGRunsDir)
}

// pathWithinDir reports whether path is the same as or contained by dir.
func pathWithinDir(dir, path string) bool {
	if dir == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func pathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("inspect %s: %w", path, err)
}

// LoadLegacyFields applies deprecated configuration fields to the current Config.
func (l *ConfigLoader) LoadLegacyFields(cfg *Config, def Definition) error {
	if l.requires(SectionServer) {
		l.applyLegacyString(&cfg.Server.APIBasePath, def.APIBaseURL, "api_base_path", "api_base_url")
	}

	if err := l.loadLegacyPaths(cfg, def); err != nil {
		return err
	}

	if l.requires(SectionUI) {
		l.applyLegacyString(&cfg.UI.LogEncodingCharset, def.LogEncodingCharset, "ui.log_encoding_charset", "log_encoding_charset")
		l.applyLegacyString(&cfg.UI.NavbarColor, def.NavbarColor, "ui.navbar_color", "navbar_color")
		l.applyLegacyString(&cfg.UI.NavbarTitle, def.NavbarTitle, "ui.navbar_title", "navbar_title")
		if def.MaxDashboardPageLimit > 0 {
			cfg.UI.MaxDashboardPageLimit = def.MaxDashboardPageLimit
			l.reportLegacyKey("ui.max_dashboard_page_limit", "max_dashboard_page_limit")
		}
	}

	return nil
}

// applyLegacyString sets target to value, read from the deprecated key
// legacyKey in place of setting, when value is not empty.
func (l *ConfigLoader) applyLegacyString(target *string, value, setting, legacyKey string) {
	if value == "" {
		return
	}
	*target = value
	l.reportLegacyKey(setting, legacyKey)
}

func (l *ConfigLoader) loadLegacyPaths(cfg *Config, def Definition) error {
	legacyPaths := []struct {
		key     string
		setting string
		target  *string
		value   string
	}{
		{"dags", "paths.dags_dir", &cfg.Paths.DAGsDir, def.DAGs},
		{"dags_dir", "paths.dags_dir", &cfg.Paths.DAGsDir, def.DAGsDir},
		{"executable", "paths.executable", &cfg.Paths.Executable, def.Executable},
		{"log_dir", "paths.log_dir", &cfg.Paths.LogDir, def.LogDir},
		{"artifact_dir", "paths.artifact_dir", &cfg.Paths.ArtifactDir, def.ArtifactDir},
		{"data_dir", "paths.data_dir", &cfg.Paths.DataDir, def.DataDir},
		{"suspend_flags_dir", "paths.suspend_flags_dir", &cfg.Paths.SuspendFlagsDir, def.SuspendFlagsDir},
		{"admin_logs_dir", "paths.admin_logs_dir", &cfg.Paths.AdminLogsDir, def.AdminLogsDir},
		{"event_store_dir", "paths.event_store_dir", &cfg.Paths.EventStoreDir, def.EventStoreDir},
		{"base_config", "paths.base_config", &cfg.Paths.BaseConfig, def.BaseConfig},
	}

	for _, lp := range legacyPaths {
		if lp.value == "" || l.desktopOverrides(lp.setting, lp.key) {
			continue
		}
		resolved, err := l.resolvePath(lp.key, lp.value)
		if err != nil {
			return err
		}
		*lp.target = resolved
		l.reportLegacyKey(lp.setting, lp.key)
	}

	return nil
}

// loadLegacyEnv maps deprecated environment variables to current configuration.
func (l *ConfigLoader) loadLegacyEnv(cfg *Config) {
	type legacyEnvMapping struct {
		newKey  string
		setting string
		// setter applies the value and reports whether it accepted it.
		setter   func(*Config, string) bool
		requires ConfigSection
	}

	legacyEnvs := map[string]legacyEnvMapping{
		"DAGU__ADMIN_NAVBAR_COLOR": {
			newKey:   "DAGU_NAVBAR_COLOR",
			setting:  "ui.navbar_color",
			setter:   func(c *Config, v string) bool { c.UI.NavbarColor = v; return true },
			requires: SectionUI,
		},
		"DAGU__ADMIN_NAVBAR_TITLE": {
			newKey:   "DAGU_NAVBAR_TITLE",
			setting:  "ui.navbar_title",
			setter:   func(c *Config, v string) bool { c.UI.NavbarTitle = v; return true },
			requires: SectionUI,
		},
		"DAGU__ADMIN_PORT": {
			newKey:  "DAGU_PORT",
			setting: "port",
			setter: func(c *Config, v string) bool {
				i, err := strconv.Atoi(v)
				if err != nil {
					return false
				}
				c.Server.Port = i
				return true
			},
			requires: SectionServer,
		},
		"DAGU__ADMIN_HOST": {
			newKey:   "DAGU_HOST",
			setting:  "host",
			setter:   func(c *Config, v string) bool { c.Server.Host = v; return true },
			requires: SectionServer,
		},
		"DAGU__DATA": {
			newKey:   "DAGU_DATA_DIR",
			setting:  "paths.data_dir",
			setter:   func(c *Config, v string) bool { c.Paths.DataDir = fileutil.ResolvePathOrBlank(v); return true },
			requires: SectionNone,
		},
		"DAGU__SUSPEND_FLAGS_DIR": {
			newKey:   "DAGU_SUSPEND_FLAGS_DIR",
			setting:  "paths.suspend_flags_dir",
			setter:   func(c *Config, v string) bool { c.Paths.SuspendFlagsDir = fileutil.ResolvePathOrBlank(v); return true },
			requires: SectionNone,
		},
		"DAGU__ADMIN_LOGS_DIR": {
			newKey:   "DAGU_ADMIN_LOG_DIR",
			setting:  "paths.admin_logs_dir",
			setter:   func(c *Config, v string) bool { c.Paths.AdminLogsDir = fileutil.ResolvePathOrBlank(v); return true },
			requires: SectionNone,
		},
		"DAGU__EVENT_STORE_DIR": {
			newKey:   "DAGU_EVENT_STORE_DIR",
			setting:  "paths.event_store_dir",
			setter:   func(c *Config, v string) bool { c.Paths.EventStoreDir = fileutil.ResolvePathOrBlank(v); return true },
			requires: SectionNone,
		},
	}

	for oldKey, mapping := range legacyEnvs {
		if mapping.requires != SectionNone && !l.requires(mapping.requires) {
			continue
		}

		if value := os.Getenv(oldKey); value != "" {
			log.Printf("%s is deprecated. Use %s instead.", oldKey, mapping.newKey)
			if mapping.setter(cfg, value) {
				l.reportLegacy(mapping.setting, value, SourceEnvPrefix+oldKey)
			}
		}
	}
}

func (l *ConfigLoader) setupViper(xdgConfig XDGConfig, homeDir, configFile, appHomeOverride string) ([]string, error) {
	var paths Paths
	var err error

	if appHomeOverride != "" {
		paths = setUnifiedPaths(fileutil.ResolvePathOrBlank(appHomeOverride))
	} else {
		paths, err = ResolvePaths("DAGU_HOME", filepath.Join(homeDir, ".dagu"), xdgConfig)
		if err != nil {
			return nil, err
		}
	}

	l.legacySuspendFlagsDir = paths.LegacySuspendFlagsDir
	l.homePaths = paths
	l.defaultConfigFile = filepath.Join(paths.ConfigDir, "config.yaml")
	configDir := paths.ConfigDir
	if profileConfig, ok := l.profileConfigFile(); ok {
		// A recorded config file that does not exist reads as an empty one,
		// so no folder is searched for config.yaml.
		l.defaultConfigFile = profileConfig
		configDir, configFile = "", ""
		if fileutil.FileExists(profileConfig) {
			configFile = profileConfig
		}
	}
	l.configureViper(configDir, configFile)
	l.bindEnvironmentVariables()
	l.setViperDefaultValues(paths)

	return paths.Notices, nil
}

func (l *ConfigLoader) setViperDefaultValues(paths Paths) {
	// Paths
	l.v.SetDefault("skip_examples", false)
	l.v.SetDefault("dag_discovery.recursive", false)
	l.v.SetDefault("dag_discovery.symlinks", false)
	l.v.SetDefault("dag_discovery.skip_directories", []string{})
	for setting, path := range defaultPathSettings(paths) {
		l.v.SetDefault(setting, path)
	}

	// Server
	l.v.SetDefault("host", "127.0.0.1")
	l.v.SetDefault("port", 8080)
	l.v.SetDefault("debug", false)
	l.v.SetDefault("base_path", "")
	l.v.SetDefault("api_base_path", "/api/v1")
	l.v.SetDefault("check_updates", true)
	l.v.SetDefault(connectionsSwitchKey, true)
	l.v.SetDefault("allow_web_upgrade", false)
	l.v.SetDefault("latest_status_today", false)
	l.v.SetDefault("metrics", "private")
	l.v.SetDefault("cache", "normal")
	l.v.SetDefault("log_format", "text")
	l.v.SetDefault("access_log_mode", "none")

	// Coordinator
	l.v.SetDefault("coordinator.host", "127.0.0.1")
	l.v.SetDefault("coordinator.advertise", "")
	l.v.SetDefault("coordinator.port", 50055)

	// Worker
	l.v.SetDefault("worker.max_active_runs", 100)
	l.v.SetDefault("worker.postgres_pool.max_open_conns", 25)
	l.v.SetDefault("worker.postgres_pool.max_idle_conns", 5)
	l.v.SetDefault("worker.postgres_pool.conn_max_lifetime", 300)
	l.v.SetDefault("worker.postgres_pool.conn_max_idle_time", 60)

	// UI
	l.v.SetDefault("ui.navbar_title", AppName)
	l.v.SetDefault("ui.max_dashboard_page_limit", 100)
	l.v.SetDefault("ui.log_encoding_charset", getDefaultLogEncodingCharset())
	l.v.SetDefault("ui.dags.sort_field", "name")
	l.v.SetDefault("ui.dags.sort_order", "asc")

	// Execution
	l.v.SetDefault("default_execution_mode", string(ExecutionModeLocal))

	// Queues
	l.v.SetDefault("queues.enabled", true)

	// Browser steps
	l.v.SetDefault("browser.sandbox", true)

	// Sandboxed steps
	l.v.SetDefault("sandbox.max_running", defaultSandboxMaxRunning)
	l.v.SetDefault("sandbox.max_memory", defaultSandboxMaxMemory)
	l.v.SetDefault("sandbox.max_disk", defaultSandboxMaxDisk)
	l.v.SetDefault("sandbox.keep_unused", defaultSandboxKeepUnused)

	// Scheduler
	l.v.SetDefault("scheduler.lock_stale_threshold", "30s")
	l.v.SetDefault("scheduler.lock_retry_interval", "5s")
	l.v.SetDefault("scheduler.retry_failure_window", "24h")
	l.v.SetDefault("scheduler.failover_recovery_window", defaultFailoverRecoveryWindow.String())

	// Audit
	l.v.SetDefault("audit.retention_days", 7)

	// Event store
	l.v.SetDefault("event_store.enabled", true)
	l.v.SetDefault("event_store.retention_days", 1)

	// Webhooks
	l.v.SetDefault("webhooks.max_payload_size", DefaultWebhookMaxPayloadSize)

	// Conversations
	l.v.SetDefault("conversations.max_size", DefaultConversationMaxSize)

	// Terminal
	l.v.SetDefault("terminal.max_sessions", 5)
	l.v.SetDefault("a2a.max_wait", "30s")

	// SSE
	l.v.SetDefault("sse.max_topics_per_connection", 20)
	l.v.SetDefault("sse.max_clients", 1000)
	l.v.SetDefault("sse.heartbeat_interval", "10s")
	l.v.SetDefault("sse.write_buffer_size", 65536)
	l.v.SetDefault("sse.slow_client_timeout", "30s")

	// Monitoring
	l.v.SetDefault("monitoring.retention", "24h")
	l.v.SetDefault("monitoring.interval", "5s")
}

type envBinding struct {
	key      string
	env      string
	isPath   bool
	requires ConfigSection
	// secret marks a setting that carries a credential, which workflow steps
	// never inherit; see IsCredentialEnv.
	secret bool
	// namespaces marks a setting that Settings reports only while namespaces
	// are on.
	namespaces bool
}

var envBindings = []envBinding{
	// Server
	{key: "log_format", env: "LOG_FORMAT"},
	{key: "access_log_mode", env: "ACCESS_LOG_MODE"},
	{key: "public_url", env: "PUBLIC_URL"},
	{key: "base_path", env: "BASE_PATH"},
	{key: "api_base_path", env: "API_BASE_PATH"},
	{key: "api_base_url", env: "API_BASE_URL"},
	{key: "tz", env: "TZ"},
	{key: "host", env: "HOST"},
	{key: "port", env: "PORT"},
	{key: "debug", env: "DEBUG"},
	{key: "headless", env: "HEADLESS"},
	{key: "check_updates", env: "CHECK_UPDATES"},
	{key: "allow_web_upgrade", env: "ALLOW_WEB_UPGRADE"},
	{key: "cors_allowed_origins", env: "CORS_ALLOWED_ORIGINS"},
	{key: "allowed_hosts", env: "ALLOWED_HOSTS"},
	{key: "ip_access.allowed_ips", env: "IP_ACCESS_ALLOWED_IPS", requires: SectionServer},
	{key: "ip_access.trusted_proxies", env: "IP_ACCESS_TRUSTED_PROXIES", requires: SectionServer},
	{key: "latest_status_today", env: "LATEST_STATUS_TODAY"},
	{key: "metrics", env: "SERVER_METRICS"},
	{key: "server.local_socket", env: "SERVER_LOCAL_SOCKET"},
	{key: "server.local_socket_user", env: "SERVER_LOCAL_SOCKET_USER"},
	{key: "cache", env: "CACHE"},

	{key: "a2a.enabled", env: "A2A_ENABLED"},
	{key: "a2a.max_wait", env: "A2A_MAX_WAIT"},
	{key: "terminal.enabled", env: "TERMINAL_ENABLED"},
	{key: "terminal.max_sessions", env: "TERMINAL_MAX_SESSIONS"},
	{key: "audit.enabled", env: "AUDIT_ENABLED"},
	{key: "audit.retention_days", env: "AUDIT_RETENTION_DAYS"},
	{key: "event_store.enabled", env: "EVENT_STORE_ENABLED"},
	{key: "event_store.retention_days", env: "EVENT_STORE_RETENTION_DAYS"},
	{key: "dag_runs.retention_days", env: "DAG_RUNS_RETENTION_DAYS"},
	{key: "webhooks.max_payload_size", env: "WEBHOOKS_MAX_PAYLOAD_SIZE"},
	{key: "conversations.max_size", env: "CONVERSATIONS_MAX_SIZE"},
	{key: "sse.max_topics_per_connection", env: "SSE_MAX_TOPICS_PER_CONNECTION"},
	{key: "sse.max_clients", env: "SSE_MAX_CLIENTS"},
	{key: "sse.heartbeat_interval", env: "SSE_HEARTBEAT_INTERVAL"},
	{key: "sse.write_buffer_size", env: "SSE_WRITE_BUFFER_SIZE"},
	{key: "sse.slow_client_timeout", env: "SSE_SLOW_CLIENT_TIMEOUT"},

	// Core
	{key: "default_shell", env: "DEFAULT_SHELL"},
	{key: "skip_examples", env: "SKIP_EXAMPLES"},
	{key: "dag_discovery.recursive", env: "DAG_DISCOVERY_RECURSIVE"},
	{key: "dag_discovery.symlinks", env: "DAG_DISCOVERY_SYMLINKS"},
	{key: "dag_discovery.skip_directories", env: "DAG_DISCOVERY_SKIP_DIRECTORIES"},
	{key: "env_passthrough", env: "ENV_PASSTHROUGH"},
	{key: "env_passthrough_prefixes", env: "ENV_PASSTHROUGH_PREFIXES"},
	{key: "login_shell_path", env: "LOGIN_SHELL_PATH"},
	{key: "opencode.executable", env: "OPENCODE_EXECUTABLE"},
	{key: "opencode.env_passthrough", env: "OPENCODE_ENV_PASSTHROUGH"},
	{key: "browser.sandbox", env: "BROWSER_SANDBOX"},
	{key: "browser.max_open", env: "BROWSER_MAX_OPEN"},
	{key: "browser.slots_dir", env: "BROWSER_SLOTS_DIR"},
	{key: "browser.guard_client_certificates", env: "BROWSER_GUARD_CLIENT_CERTIFICATES"},
	{key: "browser.write_gate", env: "BROWSER_WRITE_GATE"},
	{key: "browser.write_policy", env: "BROWSER_WRITE_POLICY", isPath: true},
	{key: "sandbox.max_running", env: "SANDBOX_MAX_RUNNING"},
	{key: "sandbox.max_memory", env: "SANDBOX_MAX_MEMORY"},
	{key: "sandbox.max_disk", env: "SANDBOX_MAX_DISK"},
	{key: "sandbox.keep_unused", env: "SANDBOX_KEEP_UNUSED"},
	{key: "sandbox.deny_network", env: "SANDBOX_DENY_NETWORK"},

	// Secrets
	{key: "secrets.vault.address", env: "SECRETS_VAULT_ADDRESS"},
	{key: "secrets.vault.token", env: "SECRETS_VAULT_TOKEN", secret: true},
	{key: "secrets.vault.token_file", env: "SECRETS_VAULT_TOKEN_FILE", isPath: true, secret: true},
	{key: "secrets.vault.ca_cert", env: "SECRETS_VAULT_CA_CERT", isPath: true},
	{key: "secrets.vault.client_cert", env: "SECRETS_VAULT_CLIENT_CERT", isPath: true},
	{key: "secrets.vault.client_key", env: "SECRETS_VAULT_CLIENT_KEY", isPath: true},
	{key: "secrets.kubernetes.namespace", env: "SECRETS_KUBERNETES_NAMESPACE"},
	{key: "secrets.kubernetes.kubeconfig", env: "SECRETS_KUBERNETES_KUBECONFIG", isPath: true},
	{key: "secrets.kubernetes.context", env: "SECRETS_KUBERNETES_CONTEXT"},
	{key: "secrets.aws.region", env: "SECRETS_AWS_REGION"},
	{key: "secrets.gcp.project_id", env: "SECRETS_GCP_PROJECT_ID"},
	{key: "secrets.gcp.location", env: "SECRETS_GCP_LOCATION"},
	{key: "secrets.azure.vault_url", env: "SECRETS_AZURE_VAULT_URL"},
	{key: "secrets.alibaba.region", env: "SECRETS_ALIBABA_REGION"},
	{key: "secrets.alibaba.endpoint", env: "SECRETS_ALIBABA_ENDPOINT"},
	{key: "secrets.alibaba.ca_file", env: "SECRETS_ALIBABA_CA_FILE", isPath: true},

	// Scheduler
	{key: "scheduler.port", env: "SCHEDULER_PORT"},
	{key: "scheduler.lock_stale_threshold", env: "SCHEDULER_LOCK_STALE_THRESHOLD"},
	{key: "scheduler.lock_retry_interval", env: "SCHEDULER_LOCK_RETRY_INTERVAL"},
	{key: "scheduler.zombie_detection_interval", env: "SCHEDULER_ZOMBIE_DETECTION_INTERVAL"},
	{key: "scheduler.retry_failure_window", env: "SCHEDULER_RETRY_FAILURE_WINDOW"},
	{key: "scheduler.failover_recovery_window", env: "SCHEDULER_FAILOVER_RECOVERY_WINDOW"},
	{key: "scheduler.failure_threshold", env: "SCHEDULER_FAILURE_THRESHOLD"},
	{key: "scheduler.wake_hold", env: "SCHEDULER_WAKE_HOLD"},
	{key: "scheduler.backfill_max_slots", env: "SCHEDULER_BACKFILL_MAX_SLOTS"},

	// Proc
	{key: "proc.heartbeat_interval", env: "PROC_HEARTBEAT_INTERVAL"},
	{key: "proc.stale_threshold", env: "PROC_STALE_THRESHOLD"},
	// Proc (legacy scheduler aliases)
	{key: "scheduler.heartbeat_interval", env: "SCHEDULER_HEARTBEAT_INTERVAL"},
	{key: "scheduler.stale_threshold", env: "SCHEDULER_STALE_THRESHOLD"},

	// UI
	{key: "ui.max_dashboard_page_limit", env: "UI_MAX_DASHBOARD_PAGE_LIMIT"},
	{key: "ui.log_encoding_charset", env: "UI_LOG_ENCODING_CHARSET"},
	{key: "ui.navbar_color", env: "UI_NAVBAR_COLOR"},
	{key: "ui.navbar_title", env: "UI_NAVBAR_TITLE"},
	{key: "ui.dags.sort_field", env: "UI_DAGS_SORT_FIELD"},
	{key: "ui.dags.sort_order", env: "UI_DAGS_SORT_ORDER"},
	// UI (legacy)
	{key: "ui.max_dashboard_page_limit", env: "MAX_DASHBOARD_PAGE_LIMIT"},
	{key: "ui.log_encoding_charset", env: "LOG_ENCODING_CHARSET"},
	{key: "ui.navbar_color", env: "NAVBAR_COLOR"},
	{key: "ui.navbar_title", env: "NAVBAR_TITLE"},

	// Auth
	{key: "auth.mode", env: "AUTH_MODE"},
	{key: "auth.basic.username", env: "AUTH_BASIC_USERNAME"},
	{key: "auth.basic.password", env: "AUTH_BASIC_PASSWORD", secret: true},
	{key: "auth.basic.password_file", env: "AUTH_BASIC_PASSWORD_FILE", isPath: true, secret: true},
	// Auth OIDC
	{key: "auth.oidc.client_id", env: "AUTH_OIDC_CLIENT_ID"},
	{key: "auth.oidc.client_secret", env: "AUTH_OIDC_CLIENT_SECRET", secret: true},
	{key: "auth.oidc.client_secret_file", env: "AUTH_OIDC_CLIENT_SECRET_FILE", isPath: true, secret: true},
	{key: "auth.oidc.client_url", env: "AUTH_OIDC_CLIENT_URL"},
	{key: "auth.oidc.issuer", env: "AUTH_OIDC_ISSUER"},
	{key: "auth.oidc.scopes", env: "AUTH_OIDC_SCOPES"},
	{key: "auth.oidc.whitelist", env: "AUTH_OIDC_WHITELIST"},
	{key: "auth.oidc.auto_signup", env: "AUTH_OIDC_AUTO_SIGNUP"},
	{key: "auth.oidc.allowed_domains", env: "AUTH_OIDC_ALLOWED_DOMAINS"},
	{key: "auth.oidc.button_label", env: "AUTH_OIDC_BUTTON_LABEL"},
	// Auth OIDC Role Mapping
	{key: "auth.oidc.role_mapping.default_role", env: "AUTH_OIDC_DEFAULT_ROLE"},
	{key: "auth.oidc.role_mapping.groups_claim", env: "AUTH_OIDC_GROUPS_CLAIM"},
	{key: "auth.oidc.role_mapping.group_mappings", env: "AUTH_OIDC_GROUP_MAPPINGS"},
	{key: "auth.oidc.role_mapping.default_workspace_access", env: "AUTH_OIDC_DEFAULT_WORKSPACE_ACCESS"},
	{key: "auth.oidc.role_mapping.default_namespace_access", env: "AUTH_OIDC_DEFAULT_NAMESPACE_ACCESS", namespaces: true},
	{key: "auth.oidc.role_mapping.default_project_access", env: "AUTH_OIDC_DEFAULT_PROJECT_ACCESS", namespaces: true},
	{key: "auth.oidc.role_mapping.role_attribute_path", env: "AUTH_OIDC_ROLE_ATTRIBUTE_PATH"},
	{key: "auth.oidc.role_mapping.role_attribute_strict", env: "AUTH_OIDC_ROLE_ATTRIBUTE_STRICT"},
	{key: "auth.oidc.role_mapping.skip_org_role_sync", env: "AUTH_OIDC_SKIP_ORG_ROLE_SYNC"},
	// Auth proxy
	{key: "auth.proxy.enabled", env: "AUTH_PROXY_ENABLED", requires: SectionServer},
	{key: "auth.proxy.source", env: "AUTH_PROXY_SOURCE", requires: SectionServer},
	{key: "auth.proxy.button_label", env: "AUTH_PROXY_BUTTON_LABEL", requires: SectionServer},
	{key: "auth.proxy.headers.user", env: "AUTH_PROXY_HEADERS_USER", requires: SectionServer},
	{key: "auth.proxy.headers.groups", env: "AUTH_PROXY_HEADERS_GROUPS", requires: SectionServer},
	{key: "auth.proxy.auto_signup", env: "AUTH_PROXY_AUTO_SIGNUP", requires: SectionServer},
	{key: "auth.proxy.role_mapping.default_role", env: "AUTH_PROXY_DEFAULT_ROLE", requires: SectionServer},
	{key: "auth.proxy.role_mapping.default_workspace_access", env: "AUTH_PROXY_DEFAULT_WORKSPACE_ACCESS", requires: SectionServer},
	{key: "auth.proxy.role_mapping.default_namespace_access", env: "AUTH_PROXY_DEFAULT_NAMESPACE_ACCESS", requires: SectionServer, namespaces: true},
	{key: "auth.proxy.role_mapping.default_project_access", env: "AUTH_PROXY_DEFAULT_PROJECT_ACCESS", requires: SectionServer, namespaces: true},
	{key: "auth.proxy.role_mapping.require_mapping", env: "AUTH_PROXY_REQUIRE_MAPPING", requires: SectionServer},
	{key: "auth.proxy.role_mapping.skip_org_role_sync", env: "AUTH_PROXY_SKIP_ORG_ROLE_SYNC", requires: SectionServer},
	// Auth (builtin)
	{key: "auth.builtin.token.secret", env: "AUTH_TOKEN_SECRET", secret: true},
	{key: "auth.builtin.token.secret_file", env: "AUTH_TOKEN_SECRET_FILE", isPath: true, secret: true},
	{key: "auth.builtin.token.ttl", env: "AUTH_TOKEN_TTL"},
	{key: "auth.builtin.initial_admin.username", env: "AUTH_BUILTIN_INITIAL_ADMIN_USERNAME"},
	{key: "auth.builtin.initial_admin.password", env: "AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD", secret: true},
	{key: "auth.builtin.initial_admin.password_file", env: "AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD_FILE", isPath: true, secret: true},

	// TLS
	{key: "tls.cert_file", env: "CERT_FILE"},
	{key: "tls.key_file", env: "KEY_FILE"},

	// Paths
	{key: "paths.dags_dir", env: "DAGS", isPath: true},
	{key: "paths.dags_dir", env: "DAGS_DIR", isPath: true},
	{key: "paths.namespaces_dir", env: "NAMESPACES_DIR", isPath: true, namespaces: true},
	{key: "paths.projects_dir", env: "PROJECTS_DIR", isPath: true, namespaces: true},
	{key: "paths.alt_dags_dir", env: "ALT_DAGS_DIR", isPath: true},
	{key: "paths.wiki_dir", env: "WIKI_DIR", isPath: true},
	{key: "paths.docs_dir", env: "DOCS_DIR", isPath: true},
	{key: "paths.executable", env: "EXECUTABLE", isPath: true},
	{key: "paths.log_dir", env: "LOG_DIR", isPath: true},
	{key: "paths.artifact_dir", env: "ARTIFACT_DIR", isPath: true},
	{key: "paths.dag_state_dir", env: "DAG_STATE_DIR", isPath: true},
	{key: "paths.data_dir", env: "DATA_DIR", isPath: true},
	{key: "paths.tools_dir", env: "TOOLS_DIR", isPath: true},
	{key: "paths.suspend_flags_dir", env: "SUSPEND_FLAGS_DIR", isPath: true},
	{key: "paths.admin_logs_dir", env: "ADMIN_LOG_DIR", isPath: true},
	{key: "paths.event_store_dir", env: "EVENT_STORE_DIR", isPath: true},
	{key: "paths.base_config", env: "BASE_CONFIG", isPath: true},
	{key: "paths.calendars_dir", env: "CALENDARS_DIR", isPath: true},
	{key: "paths.a2a_dir", env: "A2A_DIR", isPath: true},
	{key: "paths.dag_runs_dir", env: "DAG_RUNS_DIR", isPath: true},
	{key: "paths.dag_run_work_dir", env: "DAG_RUN_WORK_DIR", isPath: true},
	{key: "paths.proc_dir", env: "PROC_DIR", isPath: true},
	{key: "paths.queue_dir", env: "QUEUE_DIR", isPath: true},
	{key: "paths.service_registry_dir", env: "SERVICE_REGISTRY_DIR", isPath: true},
	{key: "paths.users_dir", env: "USERS_DIR", isPath: true},
	{key: "paths.contexts_dir", env: "CONTEXTS_DIR", isPath: true},
	{key: "paths.workspaces_dir", env: "WORKSPACES_DIR", isPath: true},

	// Execution
	{key: "default_execution_mode", env: "DEFAULT_EXECUTION_MODE"},

	// Signal handling
	{key: "signal_handling.enable_propagation", env: "SIGNAL_PROPAGATION"},
	{key: "signal_handling.drain_timeout", env: "SIGNAL_DRAIN_TIMEOUT"},

	// Queues
	{key: "queues.enabled", env: "QUEUE_ENABLED"},

	// Coordinator
	{key: "coordinator.enabled", env: "COORDINATOR_ENABLED"},
	{key: "coordinator.host", env: "COORDINATOR_HOST"},
	{key: "coordinator.advertise", env: "COORDINATOR_ADVERTISE"},
	{key: "coordinator.port", env: "COORDINATOR_PORT"},
	{key: "coordinator.health_port", env: "COORDINATOR_HEALTH_PORT"},
	{key: "coordinator.worker_wait_timeout", env: "COORDINATOR_WORKER_WAIT_TIMEOUT"},
	{key: "coordinator.require_token", env: "COORDINATOR_REQUIRE_TOKEN"},
	{key: "coordinator.require_tls", env: "COORDINATOR_REQUIRE_TLS"},

	// Worker
	{key: "worker.id", env: "WORKER_ID"},
	{key: "worker.max_active_runs", env: "WORKER_MAX_ACTIVE_RUNS"},
	{key: "worker.labels", env: "WORKER_LABELS"},
	{key: "worker.coordinators", env: "WORKER_COORDINATORS"},
	{key: "worker.health_port", env: "WORKER_HEALTH_PORT"},
	{key: "worker.shutdown_timeout", env: "WORKER_SHUTDOWN_TIMEOUT"},
	{key: "worker.share_screen", env: "WORKER_SHARE_SCREEN"},
	{key: "worker.invite", env: "WORKER_INVITE", secret: true},

	// Peer
	{key: "peer.cert_file", env: "PEER_CERT_FILE"},
	{key: "peer.key_file", env: "PEER_KEY_FILE"},
	{key: "peer.client_ca_file", env: "PEER_CLIENT_CA_FILE"},
	{key: "peer.ca_cert_file", env: "PEER_CA_CERT_FILE"},
	{key: "peer.ca_key_file", env: "PEER_CA_KEY_FILE"},
	{key: "peer.skip_tls_verify", env: "PEER_SKIP_TLS_VERIFY"},
	{key: "peer.insecure", env: "PEER_INSECURE"},
	{key: "peer.token", env: "PEER_TOKEN", secret: true},

	// Monitoring
	{key: "monitoring.retention", env: "MONITORING_RETENTION"},
	{key: "monitoring.interval", env: "MONITORING_INTERVAL"},

	// Worker PostgreSQL pool
	{key: "worker.postgres_pool.max_open_conns", env: "WORKER_POSTGRES_POOL_MAX_OPEN_CONNS"},
	{key: "worker.postgres_pool.max_idle_conns", env: "WORKER_POSTGRES_POOL_MAX_IDLE_CONNS"},
	{key: "worker.postgres_pool.conn_max_lifetime", env: "WORKER_POSTGRES_POOL_CONN_MAX_LIFETIME"},
	{key: "worker.postgres_pool.conn_max_idle_time", env: "WORKER_POSTGRES_POOL_CONN_MAX_IDLE_TIME"},

	// Tunnel
	{key: "tunnel.enabled", env: "TUNNEL"},
	{key: "tunnel.enabled", env: "TUNNEL_ENABLED"},
	{key: "tunnel.tailscale.auth_key", env: "TUNNEL_TAILSCALE_AUTH_KEY", secret: true},
	{key: "tunnel.tailscale.hostname", env: "TUNNEL_TAILSCALE_HOSTNAME"},
	{key: "tunnel.tailscale.funnel", env: "TUNNEL_TAILSCALE_FUNNEL"},
	{key: "tunnel.tailscale.https", env: "TUNNEL_TAILSCALE_HTTPS"},
	{key: "tunnel.tailscale.state_dir", env: "TUNNEL_TAILSCALE_STATE_DIR", isPath: true},
	{key: "tunnel.allow_terminal", env: "TUNNEL_ALLOW_TERMINAL"},
	{key: "tunnel.allowed_ips", env: "TUNNEL_ALLOWED_IPS"},
	{key: "tunnel.rate_limiting.enabled", env: "TUNNEL_RATE_LIMITING_ENABLED"},
	{key: "tunnel.rate_limiting.login_attempts", env: "TUNNEL_RATE_LIMITING_LOGIN_ATTEMPTS"},
	{key: "tunnel.rate_limiting.window_seconds", env: "TUNNEL_RATE_LIMITING_WINDOW_SECONDS"},
	{key: "tunnel.rate_limiting.block_duration_seconds", env: "TUNNEL_RATE_LIMITING_BLOCK_DURATION_SECONDS"},

	// License
	{key: "license.key", env: "LICENSE_KEY", secret: true},
	{key: "license.cloud_url", env: "LICENSE_CLOUD_URL"},
	{key: "license.server_name", env: "LICENSE_SERVER_NAME"},

	// Dagu Console
	{key: "cloud.report", env: "CLOUD_REPORT"},
	{key: "cloud.audit", env: "CLOUD_AUDIT"},
	{key: "cloud.audit_drain_timeout", env: "CLOUD_AUDIT_DRAIN_TIMEOUT"},
	{key: "cloud.remote_access", env: "CLOUD_REMOTE_ACCESS"},
	{key: "cloud.remote_approvals", env: "CLOUD_REMOTE_APPROVALS"},
	{key: "cloud.run_key", env: "CLOUD_RUN_KEY", secret: true},

	// GitSync
	{key: "git_sync.enabled", env: "GITSYNC_ENABLED"},
	{key: "git_sync.repository", env: "GITSYNC_REPOSITORY"},
	{key: "git_sync.branch", env: "GITSYNC_BRANCH"},
	{key: "git_sync.path", env: "GITSYNC_PATH"},
	{key: "git_sync.inventory_path", env: "GITSYNC_INVENTORY_PATH"},
	{key: "git_sync.push_enabled", env: "GITSYNC_PUSH_ENABLED"},
	{key: "git_sync.auth.type", env: "GITSYNC_AUTH_TYPE"},
	{key: "git_sync.auth.token", env: "GITSYNC_AUTH_TOKEN", secret: true},
	{key: "git_sync.auth.token_file", env: "GITSYNC_AUTH_TOKEN_FILE", isPath: true, secret: true},
	{key: "git_sync.auth.ssh_key_path", env: "GITSYNC_AUTH_SSH_KEY_PATH", isPath: true},
	{key: "git_sync.auth.ssh_passphrase", env: "GITSYNC_AUTH_SSH_PASSPHRASE", secret: true},
	{key: "git_sync.auth.ssh_passphrase_file", env: "GITSYNC_AUTH_SSH_PASSPHRASE_FILE", isPath: true, secret: true},
	{key: "git_sync.auto_sync.enabled", env: "GITSYNC_AUTOSYNC_ENABLED"},
	{key: "git_sync.auto_sync.on_startup", env: "GITSYNC_AUTOSYNC_ON_STARTUP"},
	{key: "git_sync.auto_sync.interval", env: "GITSYNC_AUTOSYNC_INTERVAL"},
	{key: "git_sync.commit.author_name", env: "GITSYNC_COMMIT_AUTHOR_NAME"},
	{key: "git_sync.commit.author_email", env: "GITSYNC_COMMIT_AUTHOR_EMAIL"},
}

func (l *ConfigLoader) bindEnvironmentVariables() {
	prefix := strings.ToUpper(AppSlug) + "_"

	for _, b := range envBindings {
		if b.requires != SectionNone && !l.requires(b.requires) {
			continue
		}
		fullEnv := prefix + b.env

		if b.isPath {
			if val := os.Getenv(fullEnv); val != "" {
				if abs, err := filepath.Abs(val); err == nil && abs != val {
					_ = os.Setenv(fullEnv, abs)
				}
			}
		}

		_ = l.v.BindEnv(b.key, fullEnv)
	}
}

func (l *ConfigLoader) configureViper(configDir, configFile string) {
	if configFile == "" {
		l.v.AddConfigPath(configDir)
		l.v.SetConfigName("config")
	} else {
		l.v.SetConfigFile(configFile)
	}
	l.v.SetConfigType("yaml")
	l.v.SetEnvPrefix(strings.ToUpper(AppSlug))
	l.v.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	l.v.AutomaticEnv()
}

// ParseWorkerLabels parses worker labels from a string of comma-separated
// entries, a []string or []any of entries, or a map[string]any or
// map[any]any of keys to values. An entry is key or key=value. From a
// string or a slice, it trims each entry, its key, and its value, skips
// blank entries, and keeps the last value of a key given more than once.
// A key with no value or a null value is a label with no value. Any other
// type gives no labels. Entries are otherwise kept as written: the worker
// applies the label rules, so a malformed entry stops it instead of being
// dropped.
func ParseWorkerLabels(input any) map[string]string {
	labels := make(map[string]string)

	switch v := input.(type) {
	case string:
		for entry := range strings.SplitSeq(v, ",") {
			addLabelEntry(labels, entry)
		}
	case []string:
		for _, entry := range v {
			addLabelEntry(labels, entry)
		}
	case []any:
		for _, entry := range v {
			addLabelEntry(labels, labelValue(entry))
		}
	case map[string]any:
		for key, val := range v {
			labels[key] = labelValue(val)
		}
	case map[any]any:
		for key, val := range v {
			labels[fmt.Sprint(key)] = labelValue(val)
		}
	}

	return labels
}

// addLabelEntry adds one key or key=value entry, skipping a blank one.
func addLabelEntry(labels map[string]string, entry string) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return
	}
	key, value, _ := strings.Cut(entry, "=")
	labels[strings.TrimSpace(key)] = strings.TrimSpace(value)
}

// labelValue renders a label value from a config map or list, where YAML may
// give a bool or a number, and null means no value.
func labelValue(val any) string {
	if val == nil {
		return ""
	}
	return fmt.Sprint(val)
}

// parseStringList parses comma-separated strings or string slices, filtering empty entries.
func parseStringList(input any) []string {
	var result []string

	switch v := input.(type) {
	case string:
		if v != "" {
			for s := range strings.SplitSeq(v, ",") {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					result = append(result, trimmed)
				}
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					result = append(result, trimmed)
				}
			}
		}
	case []string:
		for _, s := range v {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				result = append(result, trimmed)
			}
		}
	}

	return result
}

func cleanServerBasePath(s string) string {
	if s == "" {
		return ""
	}

	// Clean and ensure absolute path
	cleanPath := path.Clean(s)
	if !path.IsAbs(cleanPath) {
		cleanPath = path.Join("/", cleanPath)
	}

	// Root path is equivalent to no base path
	if cleanPath == "/" {
		return ""
	}
	return cleanPath
}

// defaultBrowserSlotsDir is where browsers count toward browser.max_open
// unless browser.slots_dir says otherwise: the user's cache directory, which
// every Dagu process the user runs on the host shares, so instances with data
// directories of their own still keep one limit. It is empty when the user
// has no cache directory.
func defaultBrowserSlotsDir() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(cache, AppSlug, "browser-slots")
}

func getHomeDir() (string, error) {
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("could not determine home directory: %w", err)
	}
	return dir, nil
}

// skipDirectories reads dag_discovery.skip_directories as directory names,
// so "./jobs" and "jobs/" name the jobs directory.
func skipDirectories(input any) []string {
	dirs := parseStringList(input)
	for i, dir := range dirs {
		dirs[i] = filepath.Clean(dir)
	}
	return dirs
}

// samePath reports whether a and b are the same path, or the same directory
// reached through links, even when its last components do not exist yet.
func samePath(a, b string) bool {
	if resolveExisting(a) == resolveExisting(b) {
		return true
	}
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// resolveExisting cleans p and resolves the links of its longest existing
// prefix. A link to a missing target is followed too, so a link and the
// directory it will create compare as one.
func resolveExisting(p string) string {
	return resolveExistingDepth(p, 0)
}

func resolveExistingDepth(p string, depth int) string {
	p = filepath.Clean(p)
	rest := ""
	for current := p; ; {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			return filepath.Join(resolved, rest)
		}
		if info, err := os.Lstat(current); err == nil && info.Mode()&os.ModeSymlink != 0 && depth < 16 {
			if target, err := os.Readlink(current); err == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(current), target)
				}
				return filepath.Join(resolveExistingDepth(target, depth+1), rest)
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			return p
		}
		rest = filepath.Join(filepath.Base(current), rest)
		current = parent
	}
}
