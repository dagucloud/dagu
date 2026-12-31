// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testLoad(t *testing.T, opts ...ConfigLoaderOption) *Config {
	t.Helper()
	opts = append([]ConfigLoaderOption{WithAppHomeDir(t.TempDir())}, opts...)
	cfg, err := NewConfigLoader(viper.New(), opts...).Load()
	require.NoError(t, err)
	return cfg
}

func testLoadWithError(t *testing.T, opts ...ConfigLoaderOption) error {
	t.Helper()
	opts = append([]ConfigLoaderOption{WithAppHomeDir(t.TempDir())}, opts...)
	_, err := NewConfigLoader(viper.New(), opts...).Load()
	return err
}

func TestLoad_DAGRunsRetention(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		t.Setenv("DAGU_DAG_RUNS_RETENTION_DAYS", "")
		cfg := testLoad(t)
		assert.Zero(t, cfg.DAGRuns.RetentionDays)
	})

	t.Run("YAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
dag_runs:
  retention_days: 30
`)
		assert.Equal(t, 30, cfg.DAGRuns.RetentionDays)
	})

	t.Run("Environment", func(t *testing.T) {
		t.Setenv("DAGU_DAG_RUNS_RETENTION_DAYS", "14")
		cfg := testLoad(t)
		assert.Equal(t, 14, cfg.DAGRuns.RetentionDays)
	})

	t.Run("Negative", func(t *testing.T) {
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte("dag_runs:\n  retention_days: -1\n"), 0600))
		err := testLoadWithError(t, WithConfigFile(configFile))
		require.ErrorContains(t, err, "dag_runs.retention_days must be >= 0")
	})
}

func TestLoad_DAGDiscovery(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		t.Setenv("DAGU_DAG_DISCOVERY_RECURSIVE", "")
		t.Setenv("DAGU_DAG_DISCOVERY_SYMLINKS", "")
		cfg := testLoad(t)
		assert.False(t, cfg.DAGDiscovery.Recursive)
		assert.False(t, cfg.DAGDiscovery.Symlinks)
	})

	t.Run("YAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
dag_discovery:
  recursive: true
  symlinks: true
`)
		assert.True(t, cfg.DAGDiscovery.Recursive)
		assert.True(t, cfg.DAGDiscovery.Symlinks)
	})

	t.Run("Environment", func(t *testing.T) {
		t.Setenv("DAGU_DAG_DISCOVERY_RECURSIVE", "true")
		t.Setenv("DAGU_DAG_DISCOVERY_SYMLINKS", "true")
		cfg := testLoad(t)
		assert.True(t, cfg.DAGDiscovery.Recursive)
		assert.True(t, cfg.DAGDiscovery.Symlinks)
	})

	t.Run("SkipDirectories", func(t *testing.T) {
		t.Run("YAML", func(t *testing.T) {
			cfg := loadFromYAML(t, `
dag_discovery:
  recursive: true
  skip_directories:
    - jobs
    - builds
`)
			assert.Equal(t, []string{"jobs", "builds"}, cfg.DAGDiscovery.SkipDirs)
		})
		t.Run("Environment", func(t *testing.T) {
			t.Setenv("DAGU_DAG_DISCOVERY_SKIP_DIRECTORIES", "./jobs, builds/")
			cfg := testLoad(t)
			assert.Equal(t, []string{"jobs", "builds"}, cfg.DAGDiscovery.SkipDirs)
		})
	})
}

func preserveTZEnv(t *testing.T) {
	t.Helper()

	oldTZ, hadTZ := os.LookupEnv("TZ")
	t.Cleanup(func() {
		if hadTZ {
			if err := os.Setenv("TZ", oldTZ); err != nil {
				t.Fatalf("restore TZ: %v", err)
			}
			return
		}
		if err := os.Unsetenv("TZ"); err != nil {
			t.Fatalf("unset TZ: %v", err)
		}
	})
}

func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, entry := range env {
		if after, ok := strings.CutPrefix(entry, prefix); ok {
			return after, true
		}
	}
	return "", false
}

func envKeyCount(env []string, key string) int {
	prefix := key + "="
	count := 0
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			count++
		}
	}
	return count
}

func resolvedTestPath(t *testing.T, path string) string {
	t.Helper()

	resolved, err := fileutil.ResolvePath(path)
	require.NoError(t, err)
	return resolved
}

func TestLoad_Env(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	err := os.WriteFile(configFile, []byte("# minimal config"), 0600)
	require.NoError(t, err)

	testPaths := filepath.Join(tempDir, "test")

	testEnvs := map[string]string{
		"DAGU_LOG_FORMAT":    "json",
		"DAGU_BASE_PATH":     "/test/base",
		"DAGU_API_BASE_URL":  "/test/api",
		"DAGU_TZ":            "Europe/Berlin",
		"DAGU_HOST":          "test.example.com",
		"DAGU_PORT":          "9876",
		"DAGU_DEBUG":         "true",
		"DAGU_HEADLESS":      "true",
		"DAGU_CHECK_UPDATES": "false",

		"DAGU_DEFAULT_SHELL":                 "/bin/zsh",
		"DAGU_SECRETS_VAULT_ADDRESS":         "https://vault.example.com",
		"DAGU_SECRETS_VAULT_TOKEN":           "vault-token",
		"DAGU_SECRETS_KUBERNETES_NAMESPACE":  "secret-ns",
		"DAGU_SECRETS_KUBERNETES_KUBECONFIG": filepath.Join(testPaths, "kubeconfig"),
		"DAGU_SECRETS_KUBERNETES_CONTEXT":    "secret-context",

		"DAGU_UI_MAX_DASHBOARD_PAGE_LIMIT": "250",
		"DAGU_UI_LOG_ENCODING_CHARSET":     "iso-8859-1",
		"DAGU_UI_NAVBAR_COLOR":             "#123456",
		"DAGU_UI_NAVBAR_TITLE":             "Test Dagu",

		"DAGU_AUTH_MODE":           "basic",
		"DAGU_AUTH_BASIC_USERNAME": "testuser",
		"DAGU_AUTH_BASIC_PASSWORD": "testpass",

		"DAGU_CERT_FILE": filepath.Join(testPaths, "cert.pem"),
		"DAGU_KEY_FILE":  filepath.Join(testPaths, "key.pem"),

		"DAGU_DAGS_DIR":             filepath.Join(testPaths, "dags"),
		"DAGU_NAMESPACES_DIR":       filepath.Join(testPaths, "namespaces"),
		"DAGU_WIKI_DIR":             filepath.Join(testPaths, "wiki"),
		"DAGU_EXECUTABLE":           filepath.Join(testPaths, "bin", "dagu"),
		"DAGU_LOG_DIR":              filepath.Join(testPaths, "logs"),
		"DAGU_DATA_DIR":             filepath.Join(testPaths, "data"),
		"DAGU_ARTIFACT_DIR":         filepath.Join(testPaths, "artifacts"),
		"DAGU_DAG_STATE_DIR":        filepath.Join(testPaths, "dag-state"),
		"DAGU_SUSPEND_FLAGS_DIR":    filepath.Join(testPaths, "suspend"),
		"DAGU_ADMIN_LOG_DIR":        filepath.Join(testPaths, "admin"),
		"DAGU_BASE_CONFIG":          filepath.Join(testPaths, "base.yaml"),
		"DAGU_CALENDARS_DIR":        filepath.Join(testPaths, "calendars"),
		"DAGU_DAG_RUNS_DIR":         filepath.Join(testPaths, "runs"),
		"DAGU_PROC_DIR":             filepath.Join(testPaths, "proc"),
		"DAGU_QUEUE_DIR":            filepath.Join(testPaths, "queue"),
		"DAGU_SERVICE_REGISTRY_DIR": filepath.Join(testPaths, "service-registry"),
		"DAGU_ALT_DAGS_DIR":         filepath.Join(testPaths, "alt-dags"),

		"DAGU_LATEST_STATUS_TODAY": "true",

		"DAGU_QUEUE_ENABLED": "false",

		"DAGU_COORDINATOR_HOST":        "0.0.0.0",
		"DAGU_COORDINATOR_ADVERTISE":   "dagu-coordinator",
		"DAGU_COORDINATOR_PORT":        "50099",
		"DAGU_COORDINATOR_HEALTH_PORT": "50101",

		"DAGU_COORDINATOR_WORKER_WAIT_TIMEOUT": "90s",

		"DAGU_WORKER_ID":              "test-worker-123",
		"DAGU_WORKER_MAX_ACTIVE_RUNS": "200",
		"DAGU_WORKER_HEALTH_PORT":     "50102",

		"DAGU_PEER_CA_CERT_FILE": filepath.Join(testPaths, "peer-ca.crt"),
		"DAGU_PEER_CA_KEY_FILE":  filepath.Join(testPaths, "peer-ca.key"),

		"DAGU_SCHEDULER_PORT":                      "9999",
		"DAGU_SCHEDULER_ZOMBIE_DETECTION_INTERVAL": "90s",
		"DAGU_SCHEDULER_WAKE_HOLD":                 "4m",
		"DAGU_SCHEDULER_BACKFILL_MAX_SLOTS":        "500",

		"DAGU_AUTH_OIDC_CLIENT_ID":     "test-client-id",
		"DAGU_AUTH_OIDC_CLIENT_SECRET": "test-secret",
		"DAGU_AUTH_OIDC_ISSUER":        "https://auth.example.com",
		"DAGU_AUTH_OIDC_SCOPES":        "openid,profile,email",

		"DAGU_UI_DAGS_SORT_FIELD": "status",
		"DAGU_UI_DAGS_SORT_ORDER": "desc",

		"DAGU_TERMINAL_ENABLED": "true",
		"DAGU_ACCESS_LOG_MODE":  "none",

		"DAGU_AUDIT_ENABLED": "false",

		"DAGU_TUNNEL_ENABLED":                              "true",
		"DAGU_TUNNEL_TAILSCALE_AUTH_KEY":                   "tskey-test-123",
		"DAGU_TUNNEL_TAILSCALE_HOSTNAME":                   "test-dagu",
		"DAGU_TUNNEL_TAILSCALE_FUNNEL":                     "false",
		"DAGU_TUNNEL_TAILSCALE_HTTPS":                      "true",
		"DAGU_TUNNEL_ALLOW_TERMINAL":                       "true",
		"DAGU_TUNNEL_RATE_LIMITING_LOGIN_ATTEMPTS":         "10",
		"DAGU_TUNNEL_RATE_LIMITING_WINDOW_SECONDS":         "600",
		"DAGU_TUNNEL_RATE_LIMITING_BLOCK_DURATION_SECONDS": "1800",
	}

	for key, val := range testEnvs {
		t.Setenv(key, val)
	}

	cfg := testLoad(t, WithConfigFile(configFile))

	berlinLoc, _ := time.LoadLocation("Europe/Berlin")
	_, berlinOffset := time.Now().In(berlinLoc).Zone()

	require.NotEmpty(t, cfg.Paths.ConfigFileUsed)
	cfg.Paths.ConfigFileUsed = ""
	cfg.Paths.ConfigFilesUsed = nil
	cfg.Paths.DefaultConfigFile = ""

	expected := &Config{
		Core: Core{
			Debug:                  true,
			LogFormat:              "json",
			TZ:                     "Europe/Berlin",
			TzOffsetInSec:          berlinOffset,
			Location:               berlinLoc,
			DefaultShell:           "/bin/zsh",
			SkipExamples:           false,
			EnvPassthrough:         []string{},
			EnvPassthroughPrefixes: []string{},
			LoginShellPath:         LoginShellPathAuto,
			Peer: Peer{
				Insecure:        true, // Default is true
				InsecureUnset:   true,
				TokenFile:       filepath.Join(testPaths, "data", "coordinator", "peer-token"),
				CACertFile:      filepath.Join(testPaths, "peer-ca.crt"),
				CAKeyFile:       filepath.Join(testPaths, "peer-ca.key"),
				GeneratedCAFile: filepath.Join(testPaths, "data", "coordinator", "peer-ca.pem"),
				PublishedCAFile: filepath.Join(testPaths, "data", "coordinator", "peer-ca.crt"),
				FallbackFile:    filepath.Join(testPaths, "data", "coordinator", "peer-h2c.json"),
			},
			BaseEnv: cfg.Core.BaseEnv, // Dynamic, copy from actual
		},
		OpenCode:   OpenCodeConfig{Executable: "opencode", EnvPassthrough: []string{}},
		Browser:    BrowserConfig{SlotsDir: userBrowserSlotsDir(t)},
		AgentTools: defaultAgentTools(t),
		AI:         defaultAI(),
		Server: Server{
			Host:         "test.example.com",
			Port:         9876,
			BasePath:     "/test/base",
			APIBasePath:  "/test/api",
			Headless:     true,
			CheckUpdates: false,
			AccessLog:    AccessLogNone,
			Auth: Auth{
				Mode:  AuthModeBasic, // Explicit basic mode from env
				Basic: AuthBasic{Username: "testuser", Password: "testpass"},
				OIDC: AuthOIDC{
					ClientID:     "test-client-id",
					ClientSecret: "test-secret",
					Issuer:       "https://auth.example.com",
					Scopes:       []string{"openid", "profile", "email"},
					AutoSignup:   true, // Defaults to true
					ButtonLabel:  "Login with SSO",
					RoleMapping: OIDCRoleMapping{
						DefaultRole:            "viewer",
						DefaultWorkspaceAccess: OIDCDefaultWorkspaceAccessAll,
						DefaultNamespaceAccess: namespaceAccessAll,
					},
				},
				Proxy: AuthTrustedProxy{
					ButtonLabel: "Continue with SSO",
					AutoSignup:  true,
					RoleMapping: TrustedProxyRoleMapping{
						DefaultRole:            "viewer",
						DefaultWorkspaceAccess: TrustedProxyDefaultWorkspaceAccessNone,
						RequireMapping:         false,
						SkipOrgRoleSync:        false,
						DefaultNamespaceAccess: namespaceAccessNone,
						DefaultAccessBuiltIn:   true,
					},
				},
				Builtin: AuthBuiltin{
					Token: TokenConfig{TTL: 24 * time.Hour},
				},
			},
			TLS: &TLSConfig{
				CertFile: filepath.Join(testPaths, "cert.pem"),
				KeyFile:  filepath.Join(testPaths, "key.pem"),
			},
			Permissions:       map[Permission]bool{PermissionWriteDAGs: true, PermissionRunDAGs: true},
			LatestStatusToday: true,
			StrictValidation:  false,
			Metrics:           MetricsAccessPrivate,
			Terminal:          TerminalConfig{Enabled: hostShellSupported, MaxSessions: 5},
			Audit:             AuditConfig{Enabled: false, RetentionDays: 7},
			SSE: SSEConfig{
				MaxTopicsPerConnection: 20,
				MaxClients:             1000,
				HeartbeatInterval:      10 * time.Second,
				WriteBufferSize:        65536,
				SlowClientTimeout:      30 * time.Second,
			},
			A2A: A2AConfig{MaxWait: 30 * time.Second},
		},
		EventStore: EventStoreConfig{
			Enabled:       true,
			RetentionDays: 1,
		},
		Webhooks: WebhooksConfig{
			MaxPayloadSize: DefaultWebhookMaxPayloadSize,
		},
		Conversations: ConversationsConfig{
			MaxSize: DefaultConversationMaxSize,
		},
		Paths: PathsConfig{
			DAGsDir:            filepath.Join(testPaths, "dags"),
			NamespacesDir:      filepath.Join(testPaths, "namespaces"),
			WikiDir:            filepath.Join(testPaths, "wiki"),
			AltDAGsDir:         filepath.Join(testPaths, "alt-dags"),
			Executable:         filepath.Join(testPaths, "bin", "dagu"),
			LogDir:             filepath.Join(testPaths, "logs"),
			DataDir:            filepath.Join(testPaths, "data"),
			ToolsDir:           filepath.Join(testPaths, "data", "tools"),
			ArtifactDir:        filepath.Join(testPaths, "artifacts"),
			DAGStateDir:        filepath.Join(testPaths, "dag-state"),
			SuspendFlagsDir:    filepath.Join(testPaths, "suspend"),
			AdminLogsDir:       filepath.Join(testPaths, "admin"),
			EventStoreDir:      cfg.Paths.EventStoreDir,
			BaseConfig:         filepath.Join(testPaths, "base.yaml"),
			CalendarsDir:       filepath.Join(testPaths, "calendars"),
			A2ADir:             filepath.Join(testPaths, "dags", "a2a"),
			DAGRunsDir:         filepath.Join(testPaths, "runs"),
			DAGRunWorkDir:      filepath.Join(testPaths, "data", "dag-run-work"),
			ProcDir:            filepath.Join(testPaths, "proc"),
			QueueDir:           filepath.Join(testPaths, "queue"),
			ServiceRegistryDir: filepath.Join(testPaths, "service-registry"),
			UsersDir:           filepath.Join(testPaths, "data", "users"),        // Derived from DataDir
			APIKeysDir:         filepath.Join(testPaths, "data", "apikeys"),      // Derived from DataDir
			WebhooksDir:        filepath.Join(testPaths, "data", "webhooks"),     // Derived from DataDir
			ContextsDir:        filepath.Join(testPaths, "data", "contexts"),     // Derived from DataDir
			RemoteNodesDir:     filepath.Join(testPaths, "data", "remote-nodes"), // Derived from DataDir
			WorkspacesDir:      filepath.Join(testPaths, "data", "workspaces"),   // Derived from DataDir
			ViewsDir:           filepath.Join(testPaths, "data", "views"),        // Derived from DataDir
			Explicit: ExplicitPaths{
				NamespacesDir:   true,
				LogDir:          true,
				ArtifactDir:     true,
				DAGRunsDir:      true,
				QueueDir:        true,
				SuspendFlagsDir: true,
				ProcDir:         true,
			},
		},
		Secrets: SecretsConfig{
			Vault: VaultSecretsConfig{
				Address: "https://vault.example.com",
				Token:   "vault-token",
			},
			Kubernetes: KubernetesSecretsConfig{
				Namespace:  "secret-ns",
				Kubeconfig: filepath.Join(testPaths, "kubeconfig"),
				Context:    "secret-context",
			},
		},
		UI: UI{
			LogEncodingCharset:    "iso-8859-1",
			NavbarColor:           "#123456",
			NavbarTitle:           "Test Dagu",
			MaxDashboardPageLimit: 250,
			DAGs: DAGsConfig{
				SortField: "status",
				SortOrder: "desc",
			},
		},
		Queues: Queues{Enabled: false},
		Coordinator: Coordinator{
			Enabled:           true,
			Host:              "0.0.0.0",
			Advertise:         "dagu-coordinator",
			Port:              50099,
			HealthPort:        50101,
			WorkerWaitTimeout: 90 * time.Second,
		},
		Worker: Worker{
			ID:              "test-worker-123",
			MaxActiveRuns:   200,
			HealthPort:      50102,
			ShutdownTimeout: 60 * time.Second,
			PostgresPool: PostgresPoolConfig{
				MaxOpenConns:    25,
				MaxIdleConns:    5,
				ConnMaxLifetime: 300,
				ConnMaxIdleTime: 60,
			},
		},
		Proc: Proc{
			HeartbeatInterval: 5 * time.Second,
			StaleThreshold:    90 * time.Second,
		},
		Scheduler: Scheduler{
			Port:                    9999,
			LockStaleThreshold:      30 * time.Second,
			LockRetryInterval:       5 * time.Second,
			ZombieDetectionInterval: 90 * time.Second,
			RetryFailureWindow:      24 * time.Hour,
			FailoverRecoveryWindow:  2 * time.Minute,
			FailureThreshold:        3,
			WakeHold:                4 * time.Minute,
			BackfillMaxSlots:        500,
		},
		Monitoring: MonitoringConfig{
			Retention: 24 * time.Hour,
			Interval:  5 * time.Second,
		},
		Cloud: CloudConfig{AuditDrainTimeout: 25 * time.Second},
		Tunnel: TunnelConfig{
			Enabled:       true,
			AllowTerminal: true,
			Tailscale: TailscaleTunnelConfig{
				AuthKey:  "tskey-test-123",
				Hostname: "test-dagu",
				Funnel:   false,
				HTTPS:    true,
			},
			// Off: the limit needs built-in authentication, and this test uses basic.
			RateLimiting: TunnelRateLimitConfig{
				LoginAttempts:        10,
				WindowSeconds:        600,
				BlockDurationSeconds: 1800,
			},
		},
		DefaultExecMode: ExecutionModeLocal,
		Warnings: []string{fmt.Sprintf(
			"paths.suspend_flags_dir %q is outside paths.data_dir %q; suspension state may diverge across Dagu processes",
			filepath.Join(testPaths, "suspend"), filepath.Join(testPaths, "data"))},
		Cache:              CacheModeNormal,
		Sources:            cfg.Sources, // TestLoadSources covers it
		ConnectionsEnabled: true,
	}
	if !hostShellSupported {
		expected.Warnings = slices.Insert(expected.Warnings, 0, terminalIgnored)
	}

	assert.Equal(t, expected, cfg)
}

func TestLoad_HealthPortDefaults(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	err := os.WriteFile(configFile, []byte("# minimal config"), 0600)
	require.NoError(t, err)

	cfg := testLoad(t, WithConfigFile(configFile))

	assert.Equal(t, 8091, cfg.Coordinator.HealthPort)
	assert.Equal(t, 8092, cfg.Worker.HealthPort)
}

func TestLoad_HealthPortsCanBeDisabledWithZero(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	err := os.WriteFile(configFile, []byte(`
coordinator:
  health_port: 0
worker:
  health_port: 0
`), 0600)
	require.NoError(t, err)

	cfg := testLoad(t, WithConfigFile(configFile))

	assert.Zero(t, cfg.Coordinator.HealthPort)
	assert.Zero(t, cfg.Worker.HealthPort)
}

// The hold for a matching worker defaults to two minutes; "0" turns it into
// an immediate refusal, and an unparsable value keeps the default.
func TestLoad_WorkerWaitTimeout(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml string
		want time.Duration
	}{
		"default":  {yaml: "# minimal config", want: 2 * time.Minute},
		"set":      {yaml: "coordinator:\n  worker_wait_timeout: 45s\n", want: 45 * time.Second},
		"disabled": {yaml: "coordinator:\n  worker_wait_timeout: \"0\"\n", want: 0},
		"invalid":  {yaml: "coordinator:\n  worker_wait_timeout: soon\n", want: 2 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			configFile := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(configFile, []byte(tc.yaml), 0600))

			cfg := testLoad(t, WithConfigFile(configFile))

			assert.Equal(t, tc.want, cfg.Coordinator.WorkerWaitTimeout)
		})
	}
}

func TestLoad_WorkerShutdownTimeout(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.Equal(t, 60*time.Second, cfg.Worker.ShutdownTimeout)
	})

	t.Run("FromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
worker:
  shutdown_timeout: 5m
`)
		assert.Equal(t, 5*time.Minute, cfg.Worker.ShutdownTimeout)
	})

	t.Run("ZeroDisablesBound", func(t *testing.T) {
		cfg := loadFromYAML(t, `
worker:
  shutdown_timeout: 0
`)
		assert.Zero(t, cfg.Worker.ShutdownTimeout)
	})

	t.Run("FromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_WORKER_SHUTDOWN_TIMEOUT": "45s",
		})
		assert.Equal(t, 45*time.Second, cfg.Worker.ShutdownTimeout)
	})

	t.Run("InvalidFallsBackToDefault", func(t *testing.T) {
		cfg := loadFromYAML(t, `
worker:
  shutdown_timeout: soon
`)
		assert.Equal(t, 60*time.Second, cfg.Worker.ShutdownTimeout)
		require.NotEmpty(t, cfg.Warnings)
		assert.Contains(t, cfg.Warnings[len(cfg.Warnings)-1], "Invalid worker.shutdown_timeout value: soon")
	})

	t.Run("NegativeIsRejected", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `
worker:
  shutdown_timeout: -1s
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "worker.shutdown_timeout must be >= 0")
	})
}

// The blocks agent_tools and ai are file only. A variable that names a whole
// block stops Dagu at start. The error names the variable and the key, and
// never repeats the value.
func TestFileOnlyBlockVariablesStopStart(t *testing.T) {
	for _, tc := range []struct{ variable, block string }{
		{"DAGU_AGENT_TOOLS", "agent_tools"},
		{"DAGU_AI", "ai"},
	} {
		t.Run(tc.variable, func(t *testing.T) {
			t.Setenv(tc.variable, "super-secret-value")
			err := testLoadWithError(t)
			require.Error(t, err)
			assert.Equal(t, "config: the environment variable "+tc.variable+" is not read: set the block "+tc.block+" in the configuration file", err.Error())
			assert.NotContains(t, err.Error(), "super-secret-value")
		})
	}
}

func TestLoad_WithAppHomeDir(t *testing.T) {
	tempDir := t.TempDir()
	cfg := testLoad(t, WithAppHomeDir(tempDir))

	assert.Equal(t, filepath.Join(tempDir, "dags"), cfg.Paths.DAGsDir)
	assert.Equal(t, filepath.Join(tempDir, "namespaces"), cfg.Paths.NamespacesDir)
	assert.Equal(t, filepath.Join(tempDir, "data"), cfg.Paths.DataDir)
	assert.Equal(t, filepath.Join(tempDir, "logs"), cfg.Paths.LogDir)
	assert.Equal(t, filepath.Join(tempDir, "data", "artifacts"), cfg.Paths.ArtifactDir)

	baseEnv := cfg.Core.BaseEnv.AsSlice()
	require.Contains(t, baseEnv, fmt.Sprintf("DAGU_HOME=%s", tempDir))
}

func TestLoad_BaseEnvIncludesConfigDerivedOverrides(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	executablePath := filepath.Join(tempDir, "bin", "dagu")
	preserveTZEnv(t)
	require.NoError(t, os.Setenv("TZ", "America/Los_Angeles"))
	err := os.WriteFile(configFile, fmt.Appendf(nil, `
default_shell: /bin/sh
tz: UTC
paths:
  executable: %s
`, executablePath), 0o600)
	require.NoError(t, err)

	cfg := testLoad(t, WithConfigFile(configFile), WithAppHomeDir(tempDir))
	baseEnv := cfg.Core.BaseEnv.AsSlice()

	require.Contains(t, baseEnv, fmt.Sprintf("DAGU_HOME=%s", tempDir))
	require.Contains(t, baseEnv, fmt.Sprintf("DAGU_CONFIG=%s", configFile))
	require.Contains(t, baseEnv, fmt.Sprintf("DAGU_EXECUTABLE=%s", executablePath))
	require.Contains(t, baseEnv, "SHELL=/bin/sh")
	require.Contains(t, baseEnv, "TZ=UTC")
	require.NotContains(t, baseEnv, "TZ=America/Los_Angeles")
	require.Equal(t, 1, envKeyCount(baseEnv, "TZ"))
}

func TestLoad_BaseEnvPreservesInheritedTZWhenTimezoneConfigUnset(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	preserveTZEnv(t)
	require.NoError(t, os.Setenv("TZ", "America/Los_Angeles"))
	require.NoError(t, os.WriteFile(configFile, []byte("# minimal config"), 0o600))

	cfg := testLoad(t, WithConfigFile(configFile), WithAppHomeDir(tempDir))
	baseEnv := cfg.Core.BaseEnv.AsSlice()

	tzValue, ok := envValue(baseEnv, "TZ")
	require.True(t, ok)
	require.Equal(t, "America/Los_Angeles", tzValue)
	require.Equal(t, 1, envKeyCount(baseEnv, "TZ"))
	require.NotEmpty(t, cfg.Core.TZ)
}

func TestLoad_BaseEnvDoesNotInjectSyntheticTZWhenTimezoneConfigUnset(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	preserveTZEnv(t)
	require.NoError(t, os.Unsetenv("TZ"))
	require.NoError(t, os.WriteFile(configFile, []byte("# minimal config"), 0o600))

	cfg := testLoad(t, WithConfigFile(configFile), WithAppHomeDir(tempDir))
	baseEnv := cfg.Core.BaseEnv.AsSlice()

	_, ok := envValue(baseEnv, "TZ")
	require.False(t, ok)

	expectedTZ := "UTC"
	if cfg.Core.TzOffsetInSec != 0 {
		expectedTZ = fmt.Sprintf("UTC%+d", cfg.Core.TzOffsetInSec/3600)
	}
	require.Equal(t, expectedTZ, cfg.Core.TZ)
}

func TestLoad_BaseEnvIncludesConfiguredEnvPassthroughFromYAML(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	preserveTZEnv(t)
	t.Setenv("CONFIG_EXACT_ENV", "exact-value")
	t.Setenv("CONFIG_PREFIX_TOKEN", "prefix-value")
	t.Setenv("CONFIG_BLOCKED_ENV", "blocked-value")
	require.NoError(t, os.WriteFile(configFile, []byte(`
env_passthrough:
  - CONFIG_EXACT_ENV
  - CONFIG_EXACT_ENV
env_passthrough_prefixes:
  - CONFIG_PREFIX_
  - CONFIG_PREFIX_
`), 0o600))

	cfg := testLoad(t, WithConfigFile(configFile), WithAppHomeDir(tempDir))
	baseEnv := cfg.Core.BaseEnv.AsSlice()

	require.Equal(t, []string{"CONFIG_EXACT_ENV"}, cfg.Core.EnvPassthrough)
	require.Equal(t, []string{"CONFIG_PREFIX_"}, cfg.Core.EnvPassthroughPrefixes)
	require.Contains(t, baseEnv, "CONFIG_EXACT_ENV=exact-value")
	require.Contains(t, baseEnv, "CONFIG_PREFIX_TOKEN=prefix-value")
	require.NotContains(t, baseEnv, "CONFIG_BLOCKED_ENV=blocked-value")
}

func TestLoad_BaseEnvIncludesConfiguredEnvPassthroughFromEnv(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	preserveTZEnv(t)
	t.Setenv("EXACT_FROM_ENV", "exact-value")
	t.Setenv("PREFIX_FROM_ENV_TOKEN", "prefix-value")
	t.Setenv("BLOCKED_FROM_ENV", "blocked-value")
	t.Setenv("DAGU_ENV_PASSTHROUGH", " EXACT_FROM_ENV , EXACT_FROM_ENV ,,")
	t.Setenv("DAGU_ENV_PASSTHROUGH_PREFIXES", " PREFIX_FROM_ENV_ , PREFIX_FROM_ENV_ ,,")
	require.NoError(t, os.WriteFile(configFile, []byte("# minimal config"), 0o600))

	cfg := testLoad(t, WithConfigFile(configFile), WithAppHomeDir(tempDir))
	baseEnv := cfg.Core.BaseEnv.AsSlice()

	require.Equal(t, []string{"EXACT_FROM_ENV"}, cfg.Core.EnvPassthrough)
	require.Equal(t, []string{"PREFIX_FROM_ENV_"}, cfg.Core.EnvPassthroughPrefixes)
	require.Contains(t, baseEnv, "EXACT_FROM_ENV=exact-value")
	require.Contains(t, baseEnv, "PREFIX_FROM_ENV_TOKEN=prefix-value")
	require.NotContains(t, baseEnv, "BLOCKED_FROM_ENV=blocked-value")
}

func TestLoad_OpenCodeConfig(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "secret")
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
opencode:
  executable: /usr/local/bin/opencode
  env_passthrough:
    - OPENAI_API_KEY
`), 0o600))
	cfg := testLoad(t, WithConfigFile(configFile))
	require.Equal(t, "/usr/local/bin/opencode", cfg.OpenCode.Executable)
	require.Equal(t, []string{"OPENAI_API_KEY"}, cfg.OpenCode.EnvPassthrough)
}

func TestLoad_LicenseServerName(t *testing.T) {
	t.Run("YAML", func(t *testing.T) {
		t.Setenv("DAGU_LICENSE_SERVER_NAME", "")
		cfg := loadFromYAML(t, `
license:
  server_name: build-01
`)
		require.Equal(t, "build-01", cfg.License.ServerName)
	})

	t.Run("Env", func(t *testing.T) {
		t.Setenv("DAGU_LICENSE_SERVER_NAME", "prod-eu-1")
		require.Equal(t, "prod-eu-1", testLoad(t).License.ServerName)
	})
}

func TestLoad_CloudReport(t *testing.T) {
	t.Run("DefaultReportsNothing", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REPORT", "")
		report := testLoad(t).Cloud.Report
		require.Equal(t, ReportLevel(""), report)
		require.False(t, report.Reports())
	})

	t.Run("YAML", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REPORT", "")
		cfg := loadFromYAML(t, `
cloud:
  report: health
`)
		require.Equal(t, ReportHealth, cfg.Cloud.Report)
		require.True(t, cfg.Cloud.Report.Reports())
	})

	t.Run("Runs", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REPORT", "runs")
		report := testLoad(t).Cloud.Report
		require.Equal(t, ReportRuns, report)
		require.True(t, report.Reports())
	})

	t.Run("Errors", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REPORT", "errors")
		report := testLoad(t).Cloud.Report
		require.Equal(t, ReportErrors, report)
		require.True(t, report.Reports())
		require.True(t, report.ReportsRuns(), "the errors level reports runs too")
	})

	t.Run("Env", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REPORT", "Health")
		require.Equal(t, ReportHealth, testLoad(t).Cloud.Report)
	})

	t.Run("Off", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REPORT", "off")
		require.False(t, testLoad(t).Cloud.Report.Reports())
	})

	t.Run("Invalid", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REPORT", "")
		for _, value := range []string{"true", "all"} {
			err := loadWithErrorFromYAML(t, "cloud:\n  report: "+value+"\n")
			require.ErrorContains(t, err, "invalid cloud.report", value)
		}
	})
}

func TestLoad_CloudAudit(t *testing.T) {
	t.Run("DefaultSendsNothing", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT", "")
		audit := testLoad(t).Cloud.Audit
		require.Equal(t, AuditLevel(""), audit)
		require.False(t, audit.Sends())
	})

	t.Run("YAML", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT", "")
		cfg := loadFromYAML(t, `
cloud:
  audit: changes
`)
		require.Equal(t, AuditChanges, cfg.Cloud.Audit)
		require.True(t, cfg.Cloud.Audit.Sends())
	})

	t.Run("Env", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT", " All ")
		require.Equal(t, AuditAll, testLoad(t).Cloud.Audit)
	})

	t.Run("Off", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT", "off")
		require.False(t, testLoad(t).Cloud.Audit.Sends())
	})

	t.Run("Invalid", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT", "")
		for _, value := range []string{"true", "runs"} {
			err := loadWithErrorFromYAML(t, "cloud:\n  audit: "+value+"\n")
			require.ErrorContains(t, err, "invalid cloud.audit", value)
		}
	})
}

func TestLoad_CloudAuditDrainTimeout(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT_DRAIN_TIMEOUT", "")
		assert.Equal(t, 25*time.Second, testLoad(t).Cloud.AuditDrainTimeout)
	})

	t.Run("YAML", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT_DRAIN_TIMEOUT", "")
		cfg := loadFromYAML(t, "cloud:\n  audit_drain_timeout: 8s\n")
		assert.Equal(t, 8*time.Second, cfg.Cloud.AuditDrainTimeout)
	})

	t.Run("Env", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT_DRAIN_TIMEOUT", "0")
		assert.Zero(t, testLoad(t).Cloud.AuditDrainTimeout)
	})

	t.Run("Invalid", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_AUDIT_DRAIN_TIMEOUT", "")
		for _, value := range []string{"soon", "-1s", "2s"} {
			cfg := loadFromYAML(t, "cloud:\n  audit_drain_timeout: "+value+"\n")
			assert.Equal(t, 25*time.Second, cfg.Cloud.AuditDrainTimeout, value)
			assert.Contains(t, strings.Join(cfg.Warnings, "\n"), "Invalid cloud.audit_drain_timeout value: "+value)
		}
	})
}

func TestLoad_CloudRemoteAccess(t *testing.T) {
	t.Run("DefaultIsChosenInTheUI", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REMOTE_ACCESS", "")
		t.Setenv("DAGU_CLOUD_REMOTE_APPROVALS", "")
		cloud := testLoad(t).Cloud
		require.Equal(t, RemoteAccessLevel(""), cloud.RemoteAccess)
		require.Nil(t, cloud.RemoteApprovals)
	})

	t.Run("YAML", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REMOTE_ACCESS", "")
		t.Setenv("DAGU_CLOUD_REMOTE_APPROVALS", "")
		cfg := loadFromYAML(t, `
cloud:
  remote_access: Operator
  remote_approvals: false
`)
		require.Equal(t, RemoteAccessOperator, cfg.Cloud.RemoteAccess)
		require.Equal(t, new(false), cfg.Cloud.RemoteApprovals)
	})

	t.Run("Env", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REMOTE_ACCESS", "developer")
		t.Setenv("DAGU_CLOUD_REMOTE_APPROVALS", "true")
		cloud := testLoad(t).Cloud
		require.Equal(t, RemoteAccessDeveloper, cloud.RemoteAccess)
		require.Equal(t, new(true), cloud.RemoteApprovals)
	})

	t.Run("Invalid", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REMOTE_ACCESS", "")
		for _, value := range []string{"admin", "manager", "true"} {
			err := loadWithErrorFromYAML(t, "cloud:\n  remote_access: "+value+"\n")
			require.ErrorContains(t, err, "invalid cloud.remote_access", value)
		}
	})

	// A typo in the environment must not lock approvals off.
	t.Run("InvalidApprovals", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_REMOTE_ACCESS", "")
		t.Setenv("DAGU_CLOUD_REMOTE_APPROVALS", "yes please")
		err := loadWithErrorFromYAML(t, "cloud:\n  report: off\n")
		require.ErrorContains(t, err, "cloud.remote_approvals")
	})
}

// A pasted run key often carries spaces or a line end, which are not part
// of it.
func TestLoad_CloudRunKey(t *testing.T) {
	t.Run("YAML", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_RUN_KEY", "")
		cfg := loadFromYAML(t, "cloud:\n  run_key: \"  drk_from_yaml \"\n")
		require.Equal(t, "drk_from_yaml", cfg.Cloud.RunKey)
	})

	t.Run("Env", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_RUN_KEY", " drk_from_env\n")
		require.Equal(t, "drk_from_env", testLoad(t).Cloud.RunKey)
	})

	// dagu start, exec, retry, and restart load as an agent, which reports
	// with the key, at the report level, to the configured Console.
	t.Run("Agent", func(t *testing.T) {
		t.Setenv("DAGU_CLOUD_RUN_KEY", "drk_for_agent")
		t.Setenv("DAGU_CLOUD_REPORT", "runs")
		t.Setenv("DAGU_LICENSE_CLOUD_URL", "https://console.example.com")
		cfg := testLoad(t, WithService(ServiceAgent))
		require.Equal(t, "drk_for_agent", cfg.Cloud.RunKey)
		require.Equal(t, ReportRuns, cfg.Cloud.Report)
		require.Equal(t, "https://console.example.com", cfg.License.CloudURL)
	})
}

func TestLoad_OpenCodeConfigFromEnv(t *testing.T) {
	t.Setenv("DAGU_OPENCODE_EXECUTABLE", "/opt/opencode")
	t.Setenv("DAGU_OPENCODE_ENV_PASSTHROUGH", "OPENAI_API_KEY,ANTHROPIC_API_KEY")
	cfg := testLoad(t)
	require.Equal(t, "/opt/opencode", cfg.OpenCode.Executable)
	require.Equal(t, []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY"}, cfg.OpenCode.EnvPassthrough)
}

// The browser sandbox stays on unless the config file or the environment
// turns it off.
func TestLoad_BrowserSandbox(t *testing.T) {
	require.False(t, testLoad(t).Browser.NoSandbox, "the sandbox is on by default")

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("browser:\n  sandbox: false\n"), 0o600))
	require.True(t, testLoad(t, WithConfigFile(configFile)).Browser.NoSandbox)
}

func TestLoad_BrowserSandboxFromEnv(t *testing.T) {
	t.Setenv("DAGU_BROWSER_SANDBOX", "false")
	require.True(t, testLoad(t).Browser.NoSandbox)
}

// Open browsers are unlimited unless the config file or the environment sets
// browser.max_open.
func TestLoad_BrowserMaxOpen(t *testing.T) {
	require.Zero(t, testLoad(t).Browser.MaxOpen, "no limit by default")

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("browser:\n  max_open: 4\n"), 0o600))
	require.Equal(t, 4, testLoad(t, WithConfigFile(configFile)).Browser.MaxOpen)

	t.Setenv("DAGU_BROWSER_MAX_OPEN", "2")
	require.Equal(t, 2, testLoad(t).Browser.MaxOpen)

	t.Setenv("DAGU_BROWSER_MAX_OPEN", "-1")
	require.ErrorContains(t, testLoadWithError(t), "browser.max_open must not be negative")
}

// Browsers count toward browser.max_open in the user's cache directory,
// which instances with data directories of their own share, unless the
// config file or the environment names another directory.
func TestLoad_BrowserSlotsDir(t *testing.T) {
	shared := userBrowserSlotsDir(t)
	first, second := testLoad(t), testLoad(t)
	require.NotEqual(t, first.Paths.DataDir, second.Paths.DataDir)
	require.Equal(t, shared, first.Browser.SlotsDir)
	require.Equal(t, shared, second.Browser.SlotsDir)

	dir := t.TempDir()
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("browser:\n  slots_dir: '"+dir+"'\n"), 0o600))
	require.Equal(t, dir, testLoad(t, WithConfigFile(configFile)).Browser.SlotsDir)

	t.Setenv("DAGU_BROWSER_SLOTS_DIR", dir)
	require.Equal(t, dir, testLoad(t).Browser.SlotsDir)
}

// userBrowserSlotsDir is where browsers count toward browser.max_open by
// default: in the user's cache directory.
func userBrowserSlotsDir(t *testing.T) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	require.NoError(t, err)
	return filepath.Join(cache, "dagu", "browser-slots")
}

// The write gate floor and policy come from the config file or the
// environment.
func TestLoad_BrowserWriteGate(t *testing.T) {
	cfg := testLoad(t)
	require.Empty(t, cfg.Browser.WriteGate, "no gate by default")
	require.Empty(t, cfg.Browser.WritePolicy)

	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.yaml")
	policy := filepath.Join(dir, "policy.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("browser:\n  write_gate: rehearse\n  write_policy: "+policy+"\n"), 0o600))
	cfg = testLoad(t, WithConfigFile(configFile))
	require.Equal(t, "rehearse", cfg.Browser.WriteGate)
	require.Equal(t, policy, cfg.Browser.WritePolicy)

	t.Setenv("DAGU_BROWSER_WRITE_GATE", "off")
	require.Equal(t, "off", testLoad(t, WithConfigFile(configFile)).Browser.WriteGate)

	t.Setenv("DAGU_BROWSER_WRITE_GATE", "loose")
	require.ErrorContains(t, testLoadWithError(t), `browser.write_gate must be one of off, record, ask, rehearse, got "loose"`)
}

func TestLoad_LoginShellPath(t *testing.T) {
	t.Setenv("DAGU_LOGIN_SHELL_PATH", "")
	require.Equal(t, LoginShellPathAuto, testLoad(t).Core.LoginShellPath)

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("login_shell_path: never\n"), 0o600))
	require.Equal(t, LoginShellPathNever, testLoad(t, WithConfigFile(configFile)).Core.LoginShellPath)

	t.Setenv("DAGU_LOGIN_SHELL_PATH", "always")
	require.Equal(t, LoginShellPathAlways, testLoad(t, WithConfigFile(configFile)).Core.LoginShellPath)

	t.Setenv("DAGU_LOGIN_SHELL_PATH", "sometimes")
	require.ErrorContains(t, testLoadWithError(t), `login_shell_path must be one of auto, always, never, got "sometimes"`)
}

func TestLoad_InternetCheckURLs(t *testing.T) {
	t.Setenv("DAGU_INTERNET_CHECK_URLS", "")
	require.Empty(t, testLoad(t).Core.InternetCheckURLs)

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("internet_check_urls:\n  - https://intranet.example.com\n"), 0o600))
	require.Equal(t, []string{"https://intranet.example.com"}, testLoad(t, WithConfigFile(configFile)).Core.InternetCheckURLs)

	t.Setenv("DAGU_INTERNET_CHECK_URLS", "https://a.example.com/generate_204, https://b.example.com:8443")
	require.Equal(t, []string{"https://a.example.com/generate_204", "https://b.example.com:8443"},
		testLoad(t, WithConfigFile(configFile)).Core.InternetCheckURLs)

	// An entry that is not a text is checked too, and does not fall back to the
	// defaults.
	require.NoError(t, os.WriteFile(configFile, []byte("internet_check_urls: [123]\n"), 0o600))
	t.Setenv("DAGU_INTERNET_CHECK_URLS", "")
	require.ErrorContains(t, testLoadWithError(t, WithConfigFile(configFile)), "internet_check_urls[0] must start with https://")

	for value, message := range map[string]string{
		"http://intranet.example.com":        "internet_check_urls[0] must start with https:// and have a host",
		"https://a.example.com,https:///204": "internet_check_urls[1] must start with https:// and have a host",
		"https://a.example.com:70000":        "internet_check_urls[0] has a port outside 1 to 65535",
	} {
		t.Setenv("DAGU_INTERNET_CHECK_URLS", value)
		require.ErrorContains(t, testLoadWithError(t), message)
	}
}

func TestLoad_BrowserClientCertificates(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
browser:
  client_certificates:
    - hosts: [portal.example.com, "*.corp.example"]
      pfx_file: `+filepath.Join(dir, "client.p12")+`
      passphrase_file: `+filepath.Join(dir, "client.passphrase")+`
    - hosts: ["*"]
      cert_file: `+filepath.Join(dir, "client.pem")+`
      key_file: `+filepath.Join(dir, "client.key")+`
      ca_file: `+filepath.Join(dir, "ca.pem")+`
`), 0o600))

	cfg := testLoad(t, WithConfigFile(configFile))
	require.Equal(t, []BrowserClientCertificate{
		{
			Hosts:          []string{"portal.example.com", "*.corp.example"},
			PFXFile:        filepath.Join(dir, "client.p12"),
			PassphraseFile: filepath.Join(dir, "client.passphrase"),
		},
		{
			Hosts:    []string{"*"},
			CertFile: filepath.Join(dir, "client.pem"),
			KeyFile:  filepath.Join(dir, "client.key"),
			CAFile:   filepath.Join(dir, "ca.pem"),
		},
	}, cfg.Browser.ClientCertificates)
}

func TestLoad_BrowserTrustedCAs(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.yaml")
	caFile := filepath.Join(dir, "ca.pem")
	require.NoError(t, os.WriteFile(configFile, []byte("browser:\n  trusted_cas:\n    - hosts: [portal.example.com, '*.corp.example']\n      ca_file: "+caFile+"\n"), 0o600))
	cfg := testLoad(t, WithConfigFile(configFile))
	assert.Equal(t, []BrowserTrustedCA{{Hosts: []string{"portal.example.com", "*.corp.example"}, CAFile: caFile}}, cfg.Browser.TrustedCAs)
	for _, value := range []string{"hosts: []\n      ca_file: ca.pem", "hosts: [https://portal.example.com]\n      ca_file: ca.pem", "hosts: [portal.example.com]"} {
		err := loadWithErrorFromYAML(t, "browser:\n  trusted_cas:\n    - "+value+"\n")
		require.ErrorContains(t, err, "browser.trusted_cas[0]")
	}
}

// The certificate guard follows the browser's certificates unless the
// config file or the environment turns it on or off.
func TestLoad_BrowserGuardClientCertificates(t *testing.T) {
	require.Nil(t, testLoad(t).Browser.GuardClientCertificates, "unset, the guard follows the certificates")

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("browser:\n  guard_client_certificates: false\n"), 0o600))
	guard := testLoad(t, WithConfigFile(configFile)).Browser.GuardClientCertificates
	require.NotNil(t, guard)
	require.False(t, *guard)

	t.Setenv("DAGU_BROWSER_GUARD_CLIENT_CERTIFICATES", "true")
	guard = testLoad(t).Browser.GuardClientCertificates
	require.NotNil(t, guard)
	require.True(t, *guard)
}

func TestLoad_BrowserClientCertificatesRejectsMalformed(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
browser:
  client_certificates:
    - hosts: [portal.example.com]
      cert_file: /tmp/client.pem
`), 0o600))

	err := testLoadWithError(t, WithConfigFile(configFile))
	require.ErrorContains(t, err, "browser.client_certificates[0]: set pfx_file, or cert_file and key_file")
}

func TestLoad_OpenCodeRejectsReservedPassthrough(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
opencode:
  env_passthrough:
    - OPENCODE_SERVER_PASSWORD
`), 0o600))
	err := testLoadWithError(t, WithConfigFile(configFile))
	require.Error(t, err)
	require.Contains(t, err.Error(), "reserved variable")
}

func TestLoad_YAML(t *testing.T) {
	cfg := loadFromYAML(t, `
host: "0.0.0.0"
port: 9090
permissions:
  write_dags: false
  run_dags: false
debug: true
public_url: "https://dagu.example.com/workflows/"
base_path: "/dagu"
api_base_path: "/api/v1"
tz: "UTC"
log_format: "json"
headless: true
check_updates: false
latest_status_today: true
default_shell: "/bin/bash"
skip_examples: true
paths:
  dags_dir: "/var/dagu/dags"
  namespaces_dir: "/var/dagu/namespaces"
  log_dir: "/var/dagu/logs"
  data_dir: "/var/dagu/data"
  tools_dir: "/var/dagu/tools"
  suspend_flags_dir: "/var/dagu/suspend"
  admin_logs_dir: "/var/dagu/adminlogs"
  base_config: "/var/dagu/base.yaml"
  calendars_dir: "/var/dagu/calendars"
  executable: "/usr/local/bin/dagu"
ui:
  navbar_title: "Test Dagu"
  navbar_color: "#ff5733"
  log_encoding_charset: "iso-8859-1"
  max_dashboard_page_limit: 50
  dags:
    sort_field: "name"
    sort_order: "asc"
auth:
  mode: "basic"
  basic:
    username: "admin"
    password: "secret"
  oidc:
    client_id: "test-client-id"
    client_secret: "test-client-secret"
    client_url: "http://localhost:8081"
    issuer: "https://accounts.example.com"
    scopes:
      - "openid"
      - "profile"
      - "email"
    whitelist:
      - "user@example.com"
remote_nodes:
  - name: "node1"
    description: "Primary processing node"
    api_base_url: "http://node1.example.com/api"
    auth_type: basic
    basic_auth_username: "nodeuser"
    basic_auth_password: "nodepass"
    skip_tls_verify: true
  - name: "node2"
    api_base_url: "http://node2.example.com/api"
    auth_type: token
    auth_token: "node-token-123"
tls:
  cert_file: "/path/to/cert.pem"
  key_file: "/path/to/key.pem"
  ca_file: "/path/to/ca.pem"
peer:
  cert_file: "/path/to/peer-cert.pem"
  key_file: "/path/to/peer-key.pem"
  client_ca_file: "/path/to/peer-ca.pem"
  skip_tls_verify: false
  insecure: false
queues:
  enabled: true
  config:
    - name: "critical"
      max_active_runs: 5
    - name: "normal"
      max_active_runs: 10
coordinator:
  host: "coordinator.example.com"
  port: 8081
worker:
  id: "worker-1"
  max_active_runs: 50
  labels:
    env: "production"
    region: "us-west-2"
scheduler:
  port: 7890
  lock_stale_threshold: 50s
  lock_retry_interval: 10s
  zombie_detection_interval: 60s
  failover_recovery_window: 0s
  wake_hold: 3m
`)

	utcLoc, _ := time.LoadLocation("UTC")

	expected := &Config{
		Core: Core{
			Debug:                  true,
			LogFormat:              "json",
			TZ:                     "UTC",
			TzOffsetInSec:          0,
			Location:               utcLoc,
			DefaultShell:           "/bin/bash",
			SkipExamples:           true,
			EnvPassthrough:         []string{},
			EnvPassthroughPrefixes: []string{},
			LoginShellPath:         LoginShellPathAuto,
			Peer: Peer{
				CertFile:        "/path/to/peer-cert.pem",
				KeyFile:         "/path/to/peer-key.pem",
				ClientCaFile:    "/path/to/peer-ca.pem",
				SkipTLSVerify:   false,
				Insecure:        false,
				TokenFile:       filepath.Join(resolvedTestPath(t, "/var/dagu/data"), "coordinator", "peer-token"),
				GeneratedCAFile: filepath.Join(resolvedTestPath(t, "/var/dagu/data"), "coordinator", "peer-ca.pem"),
				PublishedCAFile: filepath.Join(resolvedTestPath(t, "/var/dagu/data"), "coordinator", "peer-ca.crt"),
				FallbackFile:    filepath.Join(resolvedTestPath(t, "/var/dagu/data"), "coordinator", "peer-h2c.json"),
			},
			BaseEnv: cfg.Core.BaseEnv, // Dynamic, copy from actual
		},
		OpenCode:   OpenCodeConfig{Executable: "opencode", EnvPassthrough: []string{}},
		Browser:    BrowserConfig{SlotsDir: userBrowserSlotsDir(t)},
		AgentTools: defaultAgentTools(t),
		AI:         defaultAI(),
		Server: Server{
			Host:              "0.0.0.0",
			Port:              9090,
			PublicURL:         "https://dagu.example.com/workflows",
			BasePath:          "/dagu",
			APIBasePath:       "/api/v1",
			Headless:          true,
			CheckUpdates:      false,
			AccessLog:         AccessLogNone,
			LatestStatusToday: true,
			Auth: Auth{
				Mode:  AuthModeBasic, // Explicit basic mode from YAML
				Basic: AuthBasic{Username: "admin", Password: "secret"},
				OIDC: AuthOIDC{
					ClientID:     "test-client-id",
					ClientSecret: "test-client-secret",
					ClientURL:    "http://localhost:8081",
					Issuer:       "https://accounts.example.com",
					Scopes:       []string{"openid", "profile", "email"},
					Whitelist:    []string{"user@example.com"},
					AutoSignup:   true, // Defaults to true
					ButtonLabel:  "Login with SSO",
					RoleMapping: OIDCRoleMapping{
						DefaultRole:            "viewer",
						DefaultWorkspaceAccess: OIDCDefaultWorkspaceAccessAll,
						DefaultNamespaceAccess: namespaceAccessAll,
					},
				},
				Proxy: AuthTrustedProxy{
					ButtonLabel: "Continue with SSO",
					AutoSignup:  true,
					RoleMapping: TrustedProxyRoleMapping{
						DefaultRole:            "viewer",
						DefaultWorkspaceAccess: TrustedProxyDefaultWorkspaceAccessNone,
						RequireMapping:         false,
						SkipOrgRoleSync:        false,
						DefaultNamespaceAccess: namespaceAccessNone,
						DefaultAccessBuiltIn:   true,
					},
				},
				Builtin: AuthBuiltin{
					Token: TokenConfig{TTL: 24 * time.Hour},
				},
			},
			TLS: &TLSConfig{
				CertFile: "/path/to/cert.pem",
				KeyFile:  "/path/to/key.pem",
				CAFile:   "/path/to/ca.pem",
			},
			RemoteNodes: []RemoteNode{
				{
					Name:              "node1",
					Description:       "Primary processing node",
					APIBaseURL:        "http://node1.example.com/api",
					AuthType:          "basic",
					BasicAuthUsername: "nodeuser",
					BasicAuthPassword: "nodepass",
					SkipTLSVerify:     true,
				},
				{
					Name:       "node2",
					APIBaseURL: "http://node2.example.com/api",
					AuthType:   "token",
					AuthToken:  "node-token-123",
				},
			},
			Permissions: map[Permission]bool{
				PermissionWriteDAGs: false,
				PermissionRunDAGs:   false,
			},
			Metrics:  MetricsAccessPrivate,
			Terminal: TerminalConfig{Enabled: false, MaxSessions: 5},
			Audit:    AuditConfig{Enabled: true, RetentionDays: 7},
			SSE: SSEConfig{
				MaxTopicsPerConnection: 20,
				MaxClients:             1000,
				HeartbeatInterval:      10 * time.Second,
				WriteBufferSize:        65536,
				SlowClientTimeout:      30 * time.Second,
			},
			A2A: A2AConfig{MaxWait: 30 * time.Second},
		},
		EventStore: EventStoreConfig{
			Enabled:       true,
			RetentionDays: 1,
		},
		Webhooks: WebhooksConfig{
			MaxPayloadSize: DefaultWebhookMaxPayloadSize,
		},
		Conversations: ConversationsConfig{
			MaxSize: DefaultConversationMaxSize,
		},
		Paths: PathsConfig{
			DAGsDir:            resolvedTestPath(t, "/var/dagu/dags"),
			NamespacesDir:      resolvedTestPath(t, "/var/dagu/namespaces"),
			LogDir:             resolvedTestPath(t, "/var/dagu/logs"),
			WikiDir:            resolvedTestPath(t, "/var/dagu/dags/wiki"),
			DataDir:            resolvedTestPath(t, "/var/dagu/data"),
			DAGStateDir:        resolvedTestPath(t, "/var/dagu/data/dag-state"),
			ToolsDir:           resolvedTestPath(t, "/var/dagu/tools"),
			ArtifactDir:        cfg.Paths.ArtifactDir,
			SuspendFlagsDir:    resolvedTestPath(t, "/var/dagu/suspend"),
			AdminLogsDir:       resolvedTestPath(t, "/var/dagu/adminlogs"),
			EventStoreDir:      cfg.Paths.EventStoreDir,
			BaseConfig:         resolvedTestPath(t, "/var/dagu/base.yaml"),
			CalendarsDir:       resolvedTestPath(t, "/var/dagu/calendars"),
			A2ADir:             resolvedTestPath(t, "/var/dagu/dags/a2a"),
			Executable:         resolvedTestPath(t, "/usr/local/bin/dagu"),
			DAGRunsDir:         resolvedTestPath(t, "/var/dagu/data/dag-runs"),
			DAGRunWorkDir:      resolvedTestPath(t, "/var/dagu/data/dag-run-work"),
			ProcDir:            resolvedTestPath(t, "/var/dagu/data/proc"),
			QueueDir:           resolvedTestPath(t, "/var/dagu/data/queue"),
			ServiceRegistryDir: resolvedTestPath(t, "/var/dagu/data/service-registry"),
			UsersDir:           resolvedTestPath(t, "/var/dagu/data/users"),
			APIKeysDir:         resolvedTestPath(t, "/var/dagu/data/apikeys"),
			WebhooksDir:        resolvedTestPath(t, "/var/dagu/data/webhooks"),
			ContextsDir:        resolvedTestPath(t, "/var/dagu/data/contexts"),
			RemoteNodesDir:     resolvedTestPath(t, "/var/dagu/data/remote-nodes"),
			WorkspacesDir:      resolvedTestPath(t, "/var/dagu/data/workspaces"),
			ViewsDir:           resolvedTestPath(t, "/var/dagu/data/views"),
			Explicit:           ExplicitPaths{NamespacesDir: true, LogDir: true, SuspendFlagsDir: true},
		},
		UI: UI{
			LogEncodingCharset:    "iso-8859-1",
			NavbarColor:           "#ff5733",
			NavbarTitle:           "Test Dagu",
			MaxDashboardPageLimit: 50,
			DAGs: DAGsConfig{
				SortField: "name",
				SortOrder: "asc",
			},
		},
		Queues: Queues{
			Enabled: true,
			Config: []QueueConfig{
				{Name: "critical", MaxActiveRuns: 5},
				{Name: "normal", MaxActiveRuns: 10},
			},
		},
		Coordinator: Coordinator{
			Enabled:           true,
			Host:              "coordinator.example.com",
			Port:              8081,
			HealthPort:        8091,
			WorkerWaitTimeout: 2 * time.Minute,
		},
		Worker: Worker{
			ID:              "worker-1",
			MaxActiveRuns:   50,
			HealthPort:      8092,
			ShutdownTimeout: 60 * time.Second,
			Labels: map[string]string{
				"env":    "production",
				"region": "us-west-2",
			},
			PostgresPool: PostgresPoolConfig{
				MaxOpenConns:    25,
				MaxIdleConns:    5,
				ConnMaxLifetime: 300,
				ConnMaxIdleTime: 60,
			},
		},
		Proc: Proc{
			HeartbeatInterval: 5 * time.Second,
			StaleThreshold:    90 * time.Second,
		},
		Scheduler: Scheduler{
			Port:                    7890,
			LockStaleThreshold:      50 * time.Second,
			LockRetryInterval:       10 * time.Second,
			ZombieDetectionInterval: 60 * time.Second,
			RetryFailureWindow:      24 * time.Hour,
			FailureThreshold:        3,
			WakeHold:                3 * time.Minute,
			BackfillMaxSlots:        10000,
		},
		Monitoring: MonitoringConfig{
			Retention: 24 * time.Hour,
			Interval:  5 * time.Second,
		},
		Cloud:           CloudConfig{AuditDrainTimeout: 25 * time.Second},
		DefaultExecMode: ExecutionModeLocal,
		Warnings: []string{fmt.Sprintf(
			"paths.suspend_flags_dir %q is outside paths.data_dir %q; suspension state may diverge across Dagu processes",
			resolvedTestPath(t, "/var/dagu/suspend"), resolvedTestPath(t, "/var/dagu/data"))},
		Cache:              CacheModeNormal,
		Sources:            cfg.Sources, // TestLoadSources covers it
		ConnectionsEnabled: true,
	}

	assert.Equal(t, expected, cfg)
}

func TestLoad_EdgeCases_WorkerLabels(t *testing.T) {
	t.Run("LabelsFromString", func(t *testing.T) {
		cfg := loadFromYAML(t, `
worker:
  labels: "gpu=true,memory=64G,region=us-east-1"
`)
		assert.Equal(t, map[string]string{
			"gpu":    "true",
			"memory": "64G",
			"region": "us-east-1",
		}, cfg.Worker.Labels)
	})

	t.Run("LabelsFromMap", func(t *testing.T) {
		cfg := loadFromYAML(t, `
worker:
  labels:
    gpu: "true"
    memory: "64G"
    region: "us-west-2"
`)
		assert.Equal(t, map[string]string{
			"gpu":    "true",
			"memory": "64G",
			"region": "us-west-2",
		}, cfg.Worker.Labels)
	})

	t.Run("LabelsFromEnvironment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_WORKER_LABELS": "instance-type=m5.xlarge,cpu-arch=amd64",
		})
		assert.Equal(t, map[string]string{
			"instance-type": "m5.xlarge",
			"cpu-arch":      "amd64",
		}, cfg.Worker.Labels)
	})

	t.Run("KeyOnlyLabelsAreKept", func(t *testing.T) {
		cfg := loadFromYAML(t, `
worker:
  labels: "gpu, region=us-east-1"
`)
		assert.Equal(t, map[string]string{"gpu": "", "region": "us-east-1"}, cfg.Worker.Labels)

		cfg = loadFromYAML(t, `
worker:
  labels:
    gpu:
    ssd: ""
`)
		assert.Equal(t, map[string]string{"gpu": "", "ssd": ""}, cfg.Worker.Labels)
	})

	t.Run("LabelsFromList", func(t *testing.T) {
		cfg := loadFromYAML(t, `
worker:
  labels:
    - gpu=true
    - zone=us-east
    - ssd
`)
		assert.Equal(t, map[string]string{"gpu": "true", "zone": "us-east", "ssd": ""}, cfg.Worker.Labels)
	})

	t.Run("ScalarValuesAreKeptAsText", func(t *testing.T) {
		cfg := loadFromYAML(t, `
worker:
  labels:
    gpu: true
    cores: 64
`)
		assert.Equal(t, map[string]string{"gpu": "true", "cores": "64"}, cfg.Worker.Labels)
	})
}

func TestLoad_EdgeCases_DerivedPaths(t *testing.T) {
	cfg := loadFromYAML(t, `
paths:
  data_dir: "/custom/data"
`)
	dataDir := resolvedTestPath(t, "/custom/data")
	assert.Equal(t, dataDir, cfg.Paths.DataDir)
	assert.Equal(t, filepath.Join(dataDir, "tools"), cfg.Paths.ToolsDir)
	assert.Equal(t, filepath.Join(dataDir, "dag-runs"), cfg.Paths.DAGRunsDir)
	assert.Equal(t, filepath.Join(dataDir, "dag-run-work"), cfg.Paths.DAGRunWorkDir)
	assert.Equal(t, filepath.Join(dataDir, "proc"), cfg.Paths.ProcDir)
	assert.Equal(t, filepath.Join(dataDir, "queue"), cfg.Paths.QueueDir)
	assert.Equal(t, filepath.Join(dataDir, "service-registry"), cfg.Paths.ServiceRegistryDir)
	assert.Equal(t, filepath.Join(dataDir, "users"), cfg.Paths.UsersDir)
	assert.Equal(t, filepath.Join(dataDir, "contexts"), cfg.Paths.ContextsDir)
}

func TestLoad_DAGRunWorkDir(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		cfg := loadFromYAML(t, `
paths:
  dag_run_work_dir: "/custom/dag-run-work"
`)

		assert.Equal(t, resolvedTestPath(t, "/custom/dag-run-work"), cfg.Paths.DAGRunWorkDir)
	})

	t.Run("environment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_DAG_RUN_WORK_DIR": "/env/dag-run-work",
		})

		assert.Equal(t, resolvedTestPath(t, "/env/dag-run-work"), cfg.Paths.DAGRunWorkDir)
	})
}

// A setting of the block sandbox that the configuration leaves out is nil,
// so that the UI or the built-in value gives it.
func TestLoad_Sandbox(t *testing.T) {
	t.Run("Defaults", func(t *testing.T) {
		assert.Equal(t, SandboxConfig{}, loadFromYAML(t, "# empty").Sandbox)
	})

	t.Run("Config", func(t *testing.T) {
		cfg := loadFromYAML(t, `sandbox:
  max_memory: 512MiB
  max_cpus: 0
  max_disk: 100GiB
  keep_unused: 14d
  default_image: python:3.13
  default_cpus: 4
  default_memory: 1GiB
  default_disk: 30GiB
  deny_network: ['*.internal', '10.0.0.1:22']
`)
		assert.Equal(t, SandboxConfig{
			MaxMemory: new(int64(512 << 20)), MaxCPUs: new(0), MaxDisk: new(int64(100 << 30)), KeepUnused: new(14 * 24 * time.Hour),
			DefaultImage: new("python:3.13"), DefaultCPUs: new(4), DefaultMemory: new(int64(1 << 30)), DefaultDisk: new(int64(30 << 30)),
			DenyNetwork: []string{"*.internal", "10.0.0.1:22"},
		}, cfg.Sandbox)
		assert.Equal(t, SourceKindFile, cfg.Sources[SandboxMaxMemoryKey].Kind)
		assert.Equal(t, ValueSource{Kind: SourceKindDefault}, loadFromYAML(t, "# empty").Sources[SandboxDefaultImageKey])
	})

	t.Run("Environment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_SANDBOX_MAX_MEMORY":     "2GiB",
			"DAGU_SANDBOX_MAX_CPUS":       "8",
			"DAGU_SANDBOX_MAX_DISK":       "10GiB",
			"DAGU_SANDBOX_KEEP_UNUSED":    "0",
			"DAGU_SANDBOX_DEFAULT_IMAGE":  "alpine:3.22",
			"DAGU_SANDBOX_DEFAULT_CPUS":   "1",
			"DAGU_SANDBOX_DEFAULT_MEMORY": "512MiB",
			"DAGU_SANDBOX_DEFAULT_DISK":   "5GiB",
			"DAGU_SANDBOX_DENY_NETWORK":   "*.internal,metadata.example",
		})
		assert.Equal(t, SandboxConfig{
			MaxMemory: new(int64(2 << 30)), MaxCPUs: new(8), MaxDisk: new(int64(10 << 30)), KeepUnused: new(time.Duration(0)),
			DefaultImage: new("alpine:3.22"), DefaultCPUs: new(1), DefaultMemory: new(int64(512 << 20)), DefaultDisk: new(int64(5 << 30)),
			DenyNetwork: []string{"*.internal", "metadata.example"},
		}, cfg.Sandbox)
		assert.Equal(t, ValueSource{Kind: SourceKindEnv, Name: "DAGU_SANDBOX_DEFAULT_CPUS"}, cfg.Sources[SandboxDefaultCPUsKey])
	})

	for name, tc := range map[string]struct{ yaml, want string }{
		"Size":        {"sandbox:\n  max_disk: 60GB\n", "sandbox.max_disk must be a whole number with MiB or GiB"},
		"Destination": {"sandbox:\n  deny_network: ['bad host']\n", `sandbox.deny_network entry "bad host"`},
		"Memory":      {"sandbox:\n  max_memory: 32MiB\n", "sandbox.max_memory must be at least 64MiB, got 32MiB"},
		"MaxCPUs":     {"sandbox:\n  max_cpus: -1\n", "sandbox.max_cpus must be a whole number, or 0 for no limit, got -1"},
		"Duration":    {"sandbox:\n  keep_unused: 2w\n", "sandbox.keep_unused must be a duration, such as 14d, or 0 for never, got 2w"},
		"Image":       {"sandbox:\n  default_image: ' '\n", "sandbox.default_image must be a text that is not empty"},
		"CPUs":        {"sandbox:\n  default_cpus: 0\n", "sandbox.default_cpus must be at least 1, got 0"},
		"MinMemory":   {"sandbox:\n  default_memory: 1MiB\n", "sandbox.default_memory must be at least 64MiB, got 1MiB"},
	} {
		t.Run("Refuses"+name, func(t *testing.T) {
			configFile := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(configFile, []byte(tc.yaml), 0o600))
			require.ErrorContains(t, testLoadWithError(t, WithConfigFile(configFile)), tc.want)
		})
	}
}

// Every process of a server signs with one issuer, so each reads the settings
// that give it.
func TestLoad_IssuerSettingsForEveryService(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
license:
  key: DAGU-KEY
  cloud_url: https://console.example.com
`), 0600))
	for service := range serviceRequirements {
		cfg := testLoad(t, WithConfigFile(configFile), WithService(service))
		assert.Equal(t, "https://console.example.com", cfg.Identity.CloudURL, "service %v", service)
		assert.Equal(t, "DAGU-KEY", cfg.Identity.LicenseKey, "service %v", service)
	}
}

// A service that serves no link and holds no license starts with URLs that it
// does not use, also when no issuer can follow from one.
func TestLoad_UnusedIssuerURLs(t *testing.T) {
	for content, services := range map[string][]Service{
		"public_url: dagu.example.com\n":                      {ServiceWorker, ServiceCoordinator, ServiceAgent},
		"license:\n  cloud_url: http://console.example.com\n": {ServiceScheduler, ServiceWorker, ServiceCoordinator},
	} {
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte(content), 0600))
		for _, service := range services {
			assert.NoError(t, testLoadWithError(t, WithConfigFile(configFile), WithService(service)), "service %v: %s", service, content)
		}
		assert.Error(t, testLoadWithError(t, WithConfigFile(configFile), WithService(ServiceServer)), content)
	}
}

func TestLoad_ConnectionsSwitch(t *testing.T) {
	t.Run("OnByDefault", func(t *testing.T) {
		assert.True(t, loadFromYAML(t, "# empty").ConnectionsEnabled)
	})

	t.Run("Config", func(t *testing.T) {
		assert.False(t, loadFromYAML(t, "experimental_connections: false\n").ConnectionsEnabled)
	})

	t.Run("Environment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{"DAGU_EXPERIMENTAL_CONNECTIONS": "false"})
		assert.False(t, cfg.ConnectionsEnabled)
	})
}

// A path counts as explicit when config.yaml or the environment sets it,
// even when Viper also holds a default for it.
func TestLoad_ExplicitPaths(t *testing.T) {
	t.Run("Defaults", func(t *testing.T) {
		assert.Equal(t, ExplicitPaths{}, loadFromYAML(t, "# empty").Paths.Explicit)
	})

	t.Run("Config", func(t *testing.T) {
		cfg := loadFromYAML(t, `
paths:
  artifact_dir: "/custom/artifacts"
  dag_runs_dir: "/custom/dag-runs"
  dag_run_work_dir: "/custom/dag-run-work"
  queue_dir: "/custom/queue"
  proc_dir: "/custom/proc"
  event_store_dir: "/custom/events"
`)
		assert.Equal(t, ExplicitPaths{
			ArtifactDir:   true,
			DAGRunsDir:    true,
			DAGRunWorkDir: true,
			QueueDir:      true,
			ProcDir:       true,
			EventStoreDir: true,
		}, cfg.Paths.Explicit)
	})

	t.Run("LegacyKeys", func(t *testing.T) {
		cfg := loadFromYAML(t, `
log_dir: "/legacy/logs"
artifact_dir: "/legacy/artifacts"
suspend_flags_dir: "/legacy/suspend"
event_store_dir: "/legacy/events"
`)
		assert.Equal(t, ExplicitPaths{LogDir: true, ArtifactDir: true, SuspendFlagsDir: true, EventStoreDir: true}, cfg.Paths.Explicit)
	})

	t.Run("Environment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{"DAGU_LOG_DIR": "/env/logs"})
		assert.Equal(t, ExplicitPaths{LogDir: true}, cfg.Paths.Explicit)
	})

	t.Run("EmptyEventStoreDir", func(t *testing.T) {
		cfg := loadFromYAML(t, `
paths:
  event_store_dir: ""
`)
		assert.Equal(t, ExplicitPaths{}, cfg.Paths.Explicit)
	})

	for _, name := range []string{"DAGU_EVENT_STORE_DIR", "DAGU__EVENT_STORE_DIR"} {
		t.Run(name, func(t *testing.T) {
			cfg := loadWithEnv(t, "# empty", map[string]string{name: "/env/events"})
			assert.Equal(t, ExplicitPaths{EventStoreDir: true}, cfg.Paths.Explicit)
		})
	}
}

func TestLoad_WikiDirectoryCompatibility(t *testing.T) {
	t.Run("canonical config", func(t *testing.T) {
		cfg := loadFromYAML(t, `
paths:
  wiki_dir: "/custom/wiki"
`)
		assert.Equal(t, resolvedTestPath(t, "/custom/wiki"), cfg.Paths.WikiDir)
		assert.False(t, cfg.Paths.WikiDirLegacy)
		assert.NotContains(t, strings.Join(cfg.Warnings, "\n"), "paths.docs_dir")
	})

	t.Run("legacy config", func(t *testing.T) {
		cfg := loadFromYAML(t, `
paths:
  docs_dir: "/custom/docs"
`)
		assert.Equal(t, resolvedTestPath(t, "/custom/docs"), cfg.Paths.WikiDir)
		assert.True(t, cfg.Paths.WikiDirLegacy)
		assert.Contains(t, strings.Join(cfg.Warnings, "\n"), "paths.docs_dir is deprecated")
	})

	t.Run("canonical config wins", func(t *testing.T) {
		cfg := loadFromYAML(t, `
paths:
  wiki_dir: "/custom/wiki"
  docs_dir: "/custom/docs"
`)
		assert.Equal(t, resolvedTestPath(t, "/custom/wiki"), cfg.Paths.WikiDir)
		assert.False(t, cfg.Paths.WikiDirLegacy)
		assert.Contains(t, strings.Join(cfg.Warnings, "\n"), "paths.docs_dir is deprecated and ignored")
	})

	t.Run("legacy environment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{"DAGU_DOCS_DIR": "/env/docs"})
		assert.Equal(t, resolvedTestPath(t, "/env/docs"), cfg.Paths.WikiDir)
		assert.True(t, cfg.Paths.WikiDirLegacy)
		assert.Contains(t, strings.Join(cfg.Warnings, "\n"), "paths.docs_dir is deprecated")
	})

	t.Run("adopts existing legacy default", func(t *testing.T) {
		dagsDir := t.TempDir()
		legacyDir := filepath.Join(dagsDir, "docs")
		require.NoError(t, os.Mkdir(legacyDir, 0o700))
		cfg := loadFromYAML(t, fmt.Sprintf("paths:\n  dags_dir: %q\n", dagsDir))
		assert.Equal(t, legacyDir, cfg.Paths.WikiDir)
		assert.True(t, cfg.Paths.WikiDirLegacy)
		require.Len(t, cfg.Notices, 1)
		assert.Contains(t, cfg.Notices[0], "Using existing legacy docs directory")
	})

	t.Run("rejects ambiguous defaults", func(t *testing.T) {
		dagsDir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dagsDir, "wiki"), 0o700))
		require.NoError(t, os.Mkdir(filepath.Join(dagsDir, "docs"), 0o700))
		err := loadWithErrorFromYAML(t, fmt.Sprintf("paths:\n  dags_dir: %q\n", dagsDir))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "both")
		assert.Contains(t, err.Error(), "paths.wiki_dir")
	})
}

func TestLoad_EdgeCases_ToolsDirFromConfig(t *testing.T) {
	cfg := loadFromYAML(t, `
paths:
  data_dir: "/custom/data"
  tools_dir: "/custom/tools"
`)

	assert.Equal(t, resolvedTestPath(t, "/custom/tools"), cfg.Paths.ToolsDir)
}

func TestLoad_EdgeCases_ToolsDirFromEnv(t *testing.T) {
	cfg := loadWithEnv(t, "# empty", map[string]string{
		"DAGU_TOOLS_DIR": "/tmp/custom-tools",
	})

	assert.Equal(t, resolvedTestPath(t, "/tmp/custom-tools"), cfg.Paths.ToolsDir)
}

func TestLoad_EdgeCases_ContextsDirFromEnv(t *testing.T) {
	cfg := loadWithEnv(t, "# empty", map[string]string{
		"DAGU_CONTEXTS_DIR": "/tmp/custom-contexts",
	})

	assert.Equal(t, resolvedTestPath(t, "/tmp/custom-contexts"), cfg.Paths.ContextsDir)
}

func TestLoad_ArtifactDirFromConfig(t *testing.T) {
	cfg := loadFromYAML(t, `
paths:
  artifact_dir: "/custom/artifacts"
`)

	assert.Equal(t, resolvedTestPath(t, "/custom/artifacts"), cfg.Paths.ArtifactDir)
}

func TestLoad_ArtifactDirFromEnv(t *testing.T) {
	cfg := loadWithEnv(t, "# empty", map[string]string{
		"DAGU_ARTIFACT_DIR": "/env/artifacts",
	})

	assert.Equal(t, resolvedTestPath(t, "/env/artifacts"), cfg.Paths.ArtifactDir)
}

func TestLoad_DAGStateDirFromConfig(t *testing.T) {
	cfg := loadFromYAML(t, `
paths:
  dag_state_dir: "/custom/dag-state"
`)

	assert.Equal(t, resolvedTestPath(t, "/custom/dag-state"), cfg.Paths.DAGStateDir)
}

func TestLoad_DAGStateDirFromEnv(t *testing.T) {
	cfg := loadWithEnv(t, "# empty", map[string]string{
		"DAGU_DAG_STATE_DIR": "/env/dag-state",
	})

	assert.Equal(t, resolvedTestPath(t, "/env/dag-state"), cfg.Paths.DAGStateDir)
}

func TestLoad_DAGStateDirDefaultDerivedFromDataDir(t *testing.T) {
	cfg := loadFromYAML(t, `
paths:
  data_dir: "/custom/data"
`)

	assert.Equal(t, resolvedTestPath(t, "/custom/data/dag-state"), cfg.Paths.DAGStateDir)
}

func TestLoad_SuspendFlagsDir(t *testing.T) {
	t.Run("defaults under data dir", func(t *testing.T) {
		cfg := testLoad(t)

		assert.Equal(t, filepath.Join(cfg.Paths.DataDir, "suspend"), cfg.Paths.SuspendFlagsDir)
		// The pre-move default next to the data directory is recorded for migration.
		assert.Equal(t,
			filepath.Join(filepath.Dir(cfg.Paths.DataDir), "suspend"),
			cfg.Paths.SuspendFlagsDirLegacy)
		assert.NotContains(t, strings.Join(cfg.Warnings, "\n"), "suspend_flags_dir")
	})

	t.Run("derived from configured data dir", func(t *testing.T) {
		appHome := t.TempDir()
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte(`
paths:
  data_dir: "/custom/data"
`), 0600))

		cfg := testLoad(t, WithAppHomeDir(appHome), WithConfigFile(configFile))

		assert.Equal(t, resolvedTestPath(t, "/custom/data/suspend"), cfg.Paths.SuspendFlagsDir)
		assert.Equal(t, filepath.Join(appHome, "suspend"), cfg.Paths.SuspendFlagsDirLegacy)
		assert.NotContains(t, strings.Join(cfg.Warnings, "\n"), "suspend_flags_dir")
	})

	t.Run("explicit inside data dir", func(t *testing.T) {
		cfg := loadFromYAML(t, `
paths:
  data_dir: "/custom/data"
  suspend_flags_dir: "/custom/data/flags"
`)

		assert.Equal(t, resolvedTestPath(t, "/custom/data/flags"), cfg.Paths.SuspendFlagsDir)
		assert.Empty(t, cfg.Paths.SuspendFlagsDirLegacy)
		assert.NotContains(t, strings.Join(cfg.Warnings, "\n"), "suspend_flags_dir")
	})

	t.Run("explicit outside data dir warns", func(t *testing.T) {
		cfg := loadFromYAML(t, `
paths:
  data_dir: "/custom/data"
  suspend_flags_dir: "/custom/flags"
`)

		assert.Equal(t, resolvedTestPath(t, "/custom/flags"), cfg.Paths.SuspendFlagsDir)
		assert.Empty(t, cfg.Paths.SuspendFlagsDirLegacy)
		assert.Contains(t, strings.Join(cfg.Warnings, "\n"), "outside paths.data_dir")
	})

	t.Run("explicit from env", func(t *testing.T) {
		cfg := loadWithEnv(t, `
paths:
  data_dir: "/custom/data"
`, map[string]string{
			"DAGU_SUSPEND_FLAGS_DIR": "/env/flags",
		})

		assert.Equal(t, resolvedTestPath(t, "/env/flags"), cfg.Paths.SuspendFlagsDir)
		assert.Empty(t, cfg.Paths.SuspendFlagsDirLegacy)
	})
}

func TestLoad_EdgeCases_Errors(t *testing.T) {
	t.Run("InvalidTimezone", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `tz: "Invalid/Timezone"`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to load timezone")
	})

	t.Run("IncompleteTLS", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `
tls:
  cert_file: "/path/to/cert.pem"
  key_file: ""
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "TLS configuration incomplete")
	})

	t.Run("InvalidPort_Negative", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `port: -1`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid port number")
	})

	t.Run("InvalidPort_TooLarge", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `port: 99999`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid port number")
	})

	t.Run("InvalidMaxDashboardPageLimit", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `
ui:
  max_dashboard_page_limit: 0
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid max dashboard page limit")
	})

	t.Run("InvalidSchedulerDurations", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
scheduler:
  lock_stale_threshold: "invalid"
  lock_retry_interval: "bad-duration"
  zombie_detection_interval: "not-a-duration"
`)
		assert.Equal(t, 30*time.Second, cfg.Scheduler.LockStaleThreshold)
		assert.Equal(t, 5*time.Second, cfg.Scheduler.LockRetryInterval)
		assert.Equal(t, time.Duration(0), cfg.Scheduler.ZombieDetectionInterval)

		require.Len(t, cfg.Warnings, 3)
		assert.Contains(t, cfg.Warnings[0], "Invalid scheduler.lock_stale_threshold")
		assert.Contains(t, cfg.Warnings[1], "Invalid scheduler.lock_retry_interval")
		assert.Contains(t, cfg.Warnings[2], "Invalid scheduler.zombie_detection_interval")
	})

	t.Run("ProcConfigLegacySchedulerAliases", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
proc:
  heartbeat_interval: 7s
  stale_threshold: 95s
scheduler:
  heartbeat_interval: 20s
  stale_threshold: 120s
`)

		assert.Equal(t, 7*time.Second, cfg.Proc.HeartbeatInterval)
		assert.Equal(t, 95*time.Second, cfg.Proc.StaleThreshold)
		require.Len(t, cfg.Warnings, 2)
		assert.Contains(t, cfg.Warnings[0], "scheduler.heartbeat_interval is deprecated and ignored")
		assert.Contains(t, cfg.Warnings[1], "scheduler.stale_threshold is deprecated and ignored")
	})

	t.Run("ProcConfigLegacySchedulerFallback", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
scheduler:
  heartbeat_interval: 8s
  stale_threshold: 100s
`)

		assert.Equal(t, 8*time.Second, cfg.Proc.HeartbeatInterval)
		assert.Equal(t, 100*time.Second, cfg.Proc.StaleThreshold)
		require.Len(t, cfg.Warnings, 2)
		assert.Contains(t, cfg.Warnings[0], "scheduler.heartbeat_interval is deprecated")
		assert.Contains(t, cfg.Warnings[1], "scheduler.stale_threshold is deprecated")
	})

	t.Run("ProcConfigLoadsForServiceScopedCommands", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			service Service
		}{
			{name: "Server", service: ServiceServer},
			{name: "Scheduler", service: ServiceScheduler},
			{name: "Worker", service: ServiceWorker},
			{name: "Coordinator", service: ServiceCoordinator},
			{name: "Agent", service: ServiceAgent},
		} {
			t.Run(tc.name, func(t *testing.T) {
				configFile := filepath.Join(t.TempDir(), "config.yaml")
				err := os.WriteFile(configFile, []byte(`
auth:
  mode: none
proc:
  heartbeat_interval: 6s
  stale_threshold: 75s
`), 0600)
				require.NoError(t, err)

				cfg := testLoad(t, WithConfigFile(configFile), WithService(tc.service))

				assert.Equal(t, 6*time.Second, cfg.Proc.HeartbeatInterval)
				assert.Equal(t, 75*time.Second, cfg.Proc.StaleThreshold)
			})
		}
	})

	t.Run("BuiltinAuthWithBasicAuthError", func(t *testing.T) {
		t.Parallel()
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		err := os.WriteFile(configFile, []byte(`
auth:
  mode: builtin
  builtin:
    admin:
      username: admin
    token:
      secret: test-secret
  basic:
    username: basicuser
    password: basicpass
paths:
  users_dir: /tmp/users
`), 0600)
		require.NoError(t, err)
		loadErr := testLoadWithError(t, WithConfigFile(configFile))
		require.Error(t, loadErr)
		require.Contains(t, loadErr.Error(), "auth.basic credentials are set but auth.mode is")
	})
}

func TestLoad_LegacyEnv(t *testing.T) {
	tempDir := t.TempDir()

	cfg := loadWithEnv(t, "# empty", map[string]string{
		"DAGU__ADMIN_PORT":         "1234",
		"DAGU__ADMIN_HOST":         "0.0.0.0",
		"DAGU__ADMIN_NAVBAR_TITLE": "LegacyTitle",
		"DAGU__ADMIN_NAVBAR_COLOR": "#abc123",
		"DAGU_PUBLIC_URL":          "https://dagu.example.com/ui/",
		"DAGU__DATA":               filepath.Join(tempDir, "legacy", "data"),
		"DAGU__SUSPEND_FLAGS_DIR":  filepath.Join(tempDir, "legacy", "suspend"),
		"DAGU__ADMIN_LOGS_DIR":     filepath.Join(tempDir, "legacy", "adminlogs"),
	})

	assert.Equal(t, 1234, cfg.Server.Port)
	assert.Equal(t, "0.0.0.0", cfg.Server.Host)
	assert.Equal(t, "https://dagu.example.com/ui", cfg.Server.PublicURL)
	assert.Equal(t, "LegacyTitle", cfg.UI.NavbarTitle)
	assert.Equal(t, "#abc123", cfg.UI.NavbarColor)
	assert.Equal(t, filepath.Join(tempDir, "legacy", "data"), cfg.Paths.DataDir)
	assert.Equal(t, filepath.Join(tempDir, "legacy", "suspend"), cfg.Paths.SuspendFlagsDir)
	assert.Equal(t, filepath.Join(tempDir, "legacy", "adminlogs"), cfg.Paths.AdminLogsDir)
}

func TestLoad_LoadLegacyFields(t *testing.T) {
	t.Parallel()

	t.Run("AllFieldsSet", func(t *testing.T) {
		t.Parallel()
		loader := NewConfigLoader(viper.New())
		tempDir := t.TempDir()
		testPaths := filepath.Join(tempDir, "test")

		def := Definition{
			APIBaseURL:            "/api/v1",
			DAGs:                  filepath.Join(testPaths, "legacy", "dags"),
			DAGsDir:               filepath.Join(testPaths, "new", "dags"), // Takes precedence over DAGs
			Executable:            filepath.Join(testPaths, "bin", "dagu"),
			LogDir:                filepath.Join(testPaths, "logs"),
			DataDir:               filepath.Join(testPaths, "data"),
			SuspendFlagsDir:       filepath.Join(testPaths, "suspend"),
			AdminLogsDir:          filepath.Join(testPaths, "adminlogs"),
			BaseConfig:            filepath.Join(testPaths, "base.yaml"),
			LogEncodingCharset:    "iso-8859-1",
			NavbarColor:           "#123456",
			NavbarTitle:           "Title",
			MaxDashboardPageLimit: 100,
		}

		cfg := Config{}
		err := loader.LoadLegacyFields(&cfg, def)
		require.NoError(t, err)

		// Auth
		assert.Equal(t, "/api/v1", cfg.Server.APIBasePath)

		// Paths - DAGsDir should take precedence over DAGs
		assert.Equal(t, filepath.Join(testPaths, "new", "dags"), cfg.Paths.DAGsDir)
		assert.Equal(t, filepath.Join(testPaths, "bin", "dagu"), cfg.Paths.Executable)
		assert.Equal(t, filepath.Join(testPaths, "logs"), cfg.Paths.LogDir)
		assert.Equal(t, filepath.Join(testPaths, "data"), cfg.Paths.DataDir)
		assert.Equal(t, filepath.Join(testPaths, "suspend"), cfg.Paths.SuspendFlagsDir)
		assert.Equal(t, filepath.Join(testPaths, "adminlogs"), cfg.Paths.AdminLogsDir)
		assert.Equal(t, filepath.Join(testPaths, "base.yaml"), cfg.Paths.BaseConfig)

		// UI
		assert.Equal(t, "iso-8859-1", cfg.UI.LogEncodingCharset)
		assert.Equal(t, "#123456", cfg.UI.NavbarColor)
		assert.Equal(t, "Title", cfg.UI.NavbarTitle)
		assert.Equal(t, 100, cfg.UI.MaxDashboardPageLimit)
	})

	t.Run("DAGsPrecedence", func(t *testing.T) {
		t.Parallel()
		loader := NewConfigLoader(viper.New())
		tempDir := t.TempDir()

		def := Definition{
			DAGs:    filepath.Join(tempDir, "legacy", "dags"),
			DAGsDir: filepath.Join(tempDir, "new", "dags"),
		}
		cfg := Config{}
		err := loader.LoadLegacyFields(&cfg, def)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(tempDir, "new", "dags"), cfg.Paths.DAGsDir)

		def2 := Definition{
			DAGs: filepath.Join(tempDir, "legacy", "dags"),
		}
		cfg2 := Config{}
		err = loader.LoadLegacyFields(&cfg2, def2)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(tempDir, "legacy", "dags"), cfg2.Paths.DAGsDir)
	})
}

// git_sync sets the default namespace's git sync when it turns it on or names
// a repository, so a repository with git sync off keeps the UI's settings
// from applying.
func TestLoad_GitSyncIsSet(t *testing.T) {
	off := loadFromYAML(t, "git_sync:\n  enabled: false\n  repository: https://github.com/example/dags.git\n  branch: release\n")
	assert.True(t, off.GitSync.IsSet())
	assert.False(t, off.GitSync.Enabled)
	assert.Equal(t, "release", off.GitSync.Branch)

	unset := loadFromYAML(t, "git_sync:\n  enabled: false\n")
	assert.False(t, unset.GitSync.IsSet())
}

func loadWithEnv(t *testing.T, yamlContent string, env map[string]string) *Config {
	t.Helper()

	for k, v := range env {
		t.Setenv(k, v)
	}

	return loadFromYAML(t, yamlContent)
}

// defaultAgentTools returns the block agent_tools of a file that has none.
func defaultAgentTools(t *testing.T) AgentToolsConfig {
	t.Helper()
	cfg, err := parseAgentToolsConfig(nil)
	require.NoError(t, err)
	return cfg
}

// defaultAI is the block ai of a file without one.
func defaultAI() AIConfig {
	return AIConfig{ModelsRefresh: 24 * time.Hour, ModelsTimeout: 20 * time.Second}
}

func loadFromYAML(t *testing.T, yamlContent string) *Config {
	t.Helper()

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(configFile, []byte(yamlContent), 0600)
	require.NoError(t, err)

	cfg := testLoad(t, WithConfigFile(configFile))
	cfg.Paths.ConfigFileUsed = ""
	cfg.Paths.ConfigFilesUsed = nil
	cfg.Paths.DefaultConfigFile = ""
	return cfg
}

func loadWithErrorFromYAML(t *testing.T, yamlContent string) error {
	t.Helper()

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(configFile, []byte(yamlContent), 0600)
	require.NoError(t, err)

	return testLoadWithError(t, WithConfigFile(configFile))
}

func TestLoad_OIDCWorkspaceMappingsFromYAML(t *testing.T) {
	cfg := loadFromYAML(t, `
auth:
  mode: builtin
  oidc:
    client_id: client-id
    client_secret: client-secret
    client_url: https://dagu.example.com
    issuer: https://idp.example.com
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: payments
            role: operator
          - workspace: infra
            role: developer
      default_workspace_access: none
`)

	require.Equal(t, map[string][]OIDCWorkspaceGrant{
		"sre-team": {
			{Workspace: "payments", Role: "operator"},
			{Workspace: "infra", Role: "developer"},
		},
	}, cfg.Server.Auth.OIDC.RoleMapping.WorkspaceMappings)
	require.Equal(t, OIDCDefaultWorkspaceAccessNone, cfg.Server.Auth.OIDC.RoleMapping.DefaultWorkspaceAccess)
	require.True(t, cfg.Server.Auth.OIDC.RoleMapping.WorkspaceAccessPolicyActive())
}

func TestLoad_OIDCWorkspaceMappingsEnvironmentOverridesYAML(t *testing.T) {
	cfg := loadWithEnv(t, `
auth:
  mode: builtin
  oidc:
    client_id: client-id
    client_secret: client-secret
    client_url: https://dagu.example.com
    issuer: https://idp.example.com
    role_mapping:
      workspace_mappings:
        yaml-team:
          - workspace: yaml-workspace
            role: viewer
      default_workspace_access: all
`, map[string]string{
		"DAGU_AUTH_OIDC_WORKSPACE_MAPPINGS":       `{"env-team":[{"workspace":"env-workspace","role":"manager"}]}`,
		"DAGU_AUTH_OIDC_DEFAULT_WORKSPACE_ACCESS": "none",
	})

	require.Equal(t, map[string][]OIDCWorkspaceGrant{
		"env-team": {{Workspace: "env-workspace", Role: "manager"}},
	}, cfg.Server.Auth.OIDC.RoleMapping.WorkspaceMappings)
	require.Equal(t, OIDCDefaultWorkspaceAccessNone, cfg.Server.Auth.OIDC.RoleMapping.DefaultWorkspaceAccess)
}

func TestLoad_OIDCWorkspaceMappingsEnvironmentRejectsMalformedJSON(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "Empty", value: ""},
		{name: "Array", value: `[]`},
		{name: "InvalidObject", value: `{"team":`},
		{name: "UnknownGrantField", value: `{"team":[{"workspace":"payments","role":"viewer","unknown":true}]}`},
		{name: "MultipleObjects", value: `{} {}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DAGU_AUTH_OIDC_WORKSPACE_MAPPINGS", tt.value)

			err := loadWithErrorFromYAML(t, "# minimal config")
			require.Error(t, err)
			require.Contains(t, err.Error(), "DAGU_AUTH_OIDC_WORKSPACE_MAPPINGS")
		})
	}
}

func TestLoad_OIDCWorkspaceAccessDefaultsToAll(t *testing.T) {
	cfg := loadFromYAML(t, "# minimal config")

	require.Equal(t, OIDCDefaultWorkspaceAccessAll, cfg.Server.Auth.OIDC.RoleMapping.DefaultWorkspaceAccess)
	require.False(t, cfg.Server.Auth.OIDC.RoleMapping.WorkspaceAccessPolicyActive())
}

func TestLoad_OIDCWorkspaceMappingCamelCaseKeyHints(t *testing.T) {
	tests := []struct {
		legacy string
		want   string
	}{
		{
			legacy: "auth.oidc.roleMapping.workspaceMappings",
			want:   "auth.oidc.rolemapping.workspacemappings -> auth.oidc.role_mapping.workspace_mappings",
		},
		{
			legacy: "auth.oidc.roleMapping.defaultWorkspaceAccess",
			want:   "auth.oidc.rolemapping.defaultworkspaceaccess -> auth.oidc.role_mapping.default_workspace_access",
		},
	}

	for _, tt := range tests {
		t.Run(tt.legacy, func(t *testing.T) {
			v := viper.New()
			v.Set(tt.legacy, "value")

			err := checkForLegacyKeys(v)
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestLoad_ConfigFileUsed(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	err := os.WriteFile(configFile, []byte("host: 127.0.0.1"), 0600)
	require.NoError(t, err)

	cfg := testLoad(t, WithConfigFile(configFile))

	assert.Equal(t, configFile, cfg.Paths.ConfigFileUsed)
}

func TestLoad_DefaultConfigFile(t *testing.T) {
	home := t.TempDir()
	cfg := testLoad(t, WithAppHomeDir(home))

	assert.Empty(t, cfg.Paths.ConfigFileUsed)
	assert.Equal(t, filepath.Join(home, "config.yaml"), cfg.Paths.DefaultConfigFile)
}

func TestLoad_ConfigFileUsed_RelativePath(t *testing.T) {
	tempDir := t.TempDir()
	configFile := filepath.Join(tempDir, "config.yaml")
	err := os.WriteFile(configFile, []byte("host: 127.0.0.1"), 0600)
	require.NoError(t, err)

	origDir, err := os.Getwd()
	require.NoError(t, err)
	defer func() {
		_ = os.Chdir(origDir)
	}()

	err = os.Chdir(tempDir)
	require.NoError(t, err)

	cfg := testLoad(t, WithConfigFile("config.yaml"))

	assert.True(t, filepath.IsAbs(cfg.Paths.ConfigFileUsed),
		"ConfigFileUsed should be absolute, got: %s", cfg.Paths.ConfigFileUsed)

	expectedPath, err := filepath.EvalSymlinks(configFile)
	require.NoError(t, err)
	actualPath, err := filepath.EvalSymlinks(cfg.Paths.ConfigFileUsed)
	require.NoError(t, err)
	assert.Equal(t, expectedPath, actualPath)
}

func TestBindEnv_AsPath(t *testing.T) {
	tests := []struct {
		name     string
		envValue string
		wantAbs  bool
	}{
		{
			name:     "relative path gets resolved to absolute",
			envValue: "relative/path",
			wantAbs:  true,
		},
		{
			name:     "absolute path stays absolute",
			envValue: filepath.Join(os.TempDir(), "absolute/path"),
			wantAbs:  true,
		},
		{
			name:     "empty value stays empty",
			envValue: "",
			wantAbs:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const envKey = "DAGU_DAGS_DIR"
			t.Setenv(envKey, tt.envValue)

			loader := NewConfigLoader(viper.New())
			loader.bindEnvironmentVariables()

			result := os.Getenv(envKey)
			if tt.envValue == "" {
				assert.Empty(t, result)
			} else if tt.wantAbs {
				assert.True(t, filepath.IsAbs(result), "expected absolute path, got: %s", result)
			}
		})
	}
}

func TestLoad_Monitoring(t *testing.T) {
	t.Run("FromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
monitoring:
  retention: "24h"
  interval: "10s"
`)
		assert.Equal(t, 24*time.Hour, cfg.Monitoring.Retention)
		assert.Equal(t, 10*time.Second, cfg.Monitoring.Interval)
	})

	t.Run("FromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_MONITORING_RETENTION": "30m",
			"DAGU_MONITORING_INTERVAL":  "15s",
		})
		assert.Equal(t, 30*time.Minute, cfg.Monitoring.Retention)
		assert.Equal(t, 15*time.Second, cfg.Monitoring.Interval)
	})

	t.Run("Default", func(t *testing.T) {
		cfg := loadFromYAML(t, "")
		assert.Equal(t, 24*time.Hour, cfg.Monitoring.Retention)
		assert.Equal(t, 5*time.Second, cfg.Monitoring.Interval)
	})
}

func TestLoad_SecretsConfig(t *testing.T) {
	t.Run("FromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
secrets:
  vault:
    address: "https://vault.example.com"
    token: "yaml-token"
    ca_cert: "relative/vault-ca.pem"
    client_cert: "relative/vault-client-cert.pem"
    client_key: "relative/vault-client-key.pem"
  kubernetes:
    namespace: "secret-ns"
    kubeconfig: "relative/kubeconfig"
    context: "prod"
  aws:
    region: "us-west-2"
  gcp:
    project_id: "yaml-project"
    location: "us-central1"
  azure:
    vault_url: "https://yaml.vault.azure.net"
  alibaba:
    region: "cn-hangzhou"
    endpoint: "kms-vpc.cn-hangzhou.aliyuncs.com"
    ca_file: "relative/alibaba-ca.pem"
`)

		assert.Equal(t, "https://vault.example.com", cfg.Secrets.Vault.Address)
		assert.Equal(t, "yaml-token", cfg.Secrets.Vault.Token)
		assert.Equal(t, resolvedTestPath(t, "relative/vault-ca.pem"), cfg.Secrets.Vault.CACert)
		assert.Equal(t, resolvedTestPath(t, "relative/vault-client-cert.pem"), cfg.Secrets.Vault.ClientCert)
		assert.Equal(t, resolvedTestPath(t, "relative/vault-client-key.pem"), cfg.Secrets.Vault.ClientKey)
		assert.Equal(t, "secret-ns", cfg.Secrets.Kubernetes.Namespace)
		assert.Equal(t, resolvedTestPath(t, "relative/kubeconfig"), cfg.Secrets.Kubernetes.Kubeconfig)
		assert.Equal(t, "prod", cfg.Secrets.Kubernetes.Context)
		assert.Equal(t, "us-west-2", cfg.Secrets.AWS.Region)
		assert.Equal(t, "yaml-project", cfg.Secrets.GCP.ProjectID)
		assert.Equal(t, "us-central1", cfg.Secrets.GCP.Location)
		assert.Equal(t, "https://yaml.vault.azure.net", cfg.Secrets.Azure.VaultURL)
		assert.Equal(t, "cn-hangzhou", cfg.Secrets.Alibaba.Region)
		assert.Equal(t, "kms-vpc.cn-hangzhou.aliyuncs.com", cfg.Secrets.Alibaba.Endpoint)
		assert.Equal(t, resolvedTestPath(t, "relative/alibaba-ca.pem"), cfg.Secrets.Alibaba.CAFile)
	})

	t.Run("FromEnv", func(t *testing.T) {
		kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
		alibabaCAFile := filepath.Join(t.TempDir(), "alibaba-ca.pem")
		vaultCACert := filepath.Join(t.TempDir(), "vault-ca.pem")
		vaultClientCert := filepath.Join(t.TempDir(), "vault-client-cert.pem")
		vaultClientKey := filepath.Join(t.TempDir(), "vault-client-key.pem")
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_SECRETS_VAULT_ADDRESS":         "https://vault.example.com",
			"DAGU_SECRETS_VAULT_TOKEN":           "env-token",
			"DAGU_SECRETS_VAULT_CA_CERT":         vaultCACert,
			"DAGU_SECRETS_VAULT_CLIENT_CERT":     vaultClientCert,
			"DAGU_SECRETS_VAULT_CLIENT_KEY":      vaultClientKey,
			"DAGU_SECRETS_KUBERNETES_NAMESPACE":  "env-ns",
			"DAGU_SECRETS_KUBERNETES_KUBECONFIG": kubeconfig,
			"DAGU_SECRETS_KUBERNETES_CONTEXT":    "env-context",
			"DAGU_SECRETS_AWS_REGION":            "eu-west-1",
			"DAGU_SECRETS_GCP_PROJECT_ID":        "env-project",
			"DAGU_SECRETS_GCP_LOCATION":          "europe-west1",
			"DAGU_SECRETS_AZURE_VAULT_URL":       "https://env.vault.azure.net",
			"DAGU_SECRETS_ALIBABA_REGION":        "cn-shanghai",
			"DAGU_SECRETS_ALIBABA_ENDPOINT":      "kms-vpc.cn-shanghai.aliyuncs.com",
			"DAGU_SECRETS_ALIBABA_CA_FILE":       alibabaCAFile,
		})

		assert.Equal(t, "https://vault.example.com", cfg.Secrets.Vault.Address)
		assert.Equal(t, "env-token", cfg.Secrets.Vault.Token)
		assert.Equal(t, vaultCACert, cfg.Secrets.Vault.CACert)
		assert.Equal(t, vaultClientCert, cfg.Secrets.Vault.ClientCert)
		assert.Equal(t, vaultClientKey, cfg.Secrets.Vault.ClientKey)
		assert.Equal(t, "env-ns", cfg.Secrets.Kubernetes.Namespace)
		assert.Equal(t, kubeconfig, cfg.Secrets.Kubernetes.Kubeconfig)
		assert.Equal(t, "env-context", cfg.Secrets.Kubernetes.Context)
		assert.Equal(t, "eu-west-1", cfg.Secrets.AWS.Region)
		assert.Equal(t, "env-project", cfg.Secrets.GCP.ProjectID)
		assert.Equal(t, "europe-west1", cfg.Secrets.GCP.Location)
		assert.Equal(t, "https://env.vault.azure.net", cfg.Secrets.Azure.VaultURL)
		assert.Equal(t, "cn-shanghai", cfg.Secrets.Alibaba.Region)
		assert.Equal(t, "kms-vpc.cn-shanghai.aliyuncs.com", cfg.Secrets.Alibaba.Endpoint)
		assert.Equal(t, alibabaCAFile, cfg.Secrets.Alibaba.CAFile)
	})

	t.Run("OldEnvNamesIgnored", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"VAULT_ADDR":       "https://legacy.example.com",
			"VAULT_TOKEN":      "legacy-token",
			"DAGU_VAULT_ADDR":  "https://legacy-dagu.example.com",
			"DAGU_VAULT_TOKEN": "legacy-dagu-token",
		})

		assert.Empty(t, cfg.Secrets.Vault.Address)
		assert.Empty(t, cfg.Secrets.Vault.Token)
	})

	t.Run("LoadsForServiceScopedCommands", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			service Service
		}{
			{name: "Server", service: ServiceServer},
			{name: "Scheduler", service: ServiceScheduler},
			{name: "Worker", service: ServiceWorker},
			{name: "Coordinator", service: ServiceCoordinator},
			{name: "Agent", service: ServiceAgent},
		} {
			t.Run(tc.name, func(t *testing.T) {
				configFile := filepath.Join(t.TempDir(), "config.yaml")
				err := os.WriteFile(configFile, []byte(`
secrets:
  vault:
    address: "https://vault.example.com"
    token: "scoped-token"
  kubernetes:
    namespace: "scoped-ns"
    kubeconfig: "relative/scoped-kubeconfig"
    context: "scoped-context"
  aws:
    region: "ap-northeast-1"
  gcp:
    project_id: "scoped-project"
    location: "asia-northeast1"
  azure:
    vault_url: "https://scoped.vault.azure.net"
`), 0600)
				require.NoError(t, err)

				cfg := testLoad(t, WithConfigFile(configFile), WithService(tc.service))

				assert.Equal(t, "https://vault.example.com", cfg.Secrets.Vault.Address)
				assert.Equal(t, "scoped-token", cfg.Secrets.Vault.Token)
				assert.Equal(t, "scoped-ns", cfg.Secrets.Kubernetes.Namespace)
				assert.Equal(t, resolvedTestPath(t, "relative/scoped-kubeconfig"), cfg.Secrets.Kubernetes.Kubeconfig)
				assert.Equal(t, "scoped-context", cfg.Secrets.Kubernetes.Context)
				assert.Equal(t, "ap-northeast-1", cfg.Secrets.AWS.Region)
				assert.Equal(t, "scoped-project", cfg.Secrets.GCP.ProjectID)
				assert.Equal(t, "asia-northeast1", cfg.Secrets.GCP.Location)
				assert.Equal(t, "https://scoped.vault.azure.net", cfg.Secrets.Azure.VaultURL)
			})
		}
	})
}

func TestLoad_ProcConfig(t *testing.T) {
	t.Run("FromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_AUTH_MODE":               "none",
			"DAGU_PROC_HEARTBEAT_INTERVAL": "6s",
			"DAGU_PROC_STALE_THRESHOLD":    "75s",
		})
		assert.Equal(t, 6*time.Second, cfg.Proc.HeartbeatInterval)
		assert.Equal(t, 75*time.Second, cfg.Proc.StaleThreshold)
	})

	t.Run("LegacySchedulerEnvFallback", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_AUTH_MODE":                    "none",
			"DAGU_SCHEDULER_HEARTBEAT_INTERVAL": "8s",
			"DAGU_SCHEDULER_STALE_THRESHOLD":    "100s",
		})
		assert.Equal(t, 8*time.Second, cfg.Proc.HeartbeatInterval)
		assert.Equal(t, 100*time.Second, cfg.Proc.StaleThreshold)
		require.Len(t, cfg.Warnings, 2)
		assert.Contains(t, cfg.Warnings[0], "scheduler.heartbeat_interval is deprecated")
		assert.Contains(t, cfg.Warnings[1], "scheduler.stale_threshold is deprecated")
	})
}

func TestLoad_AuthMode(t *testing.T) {
	t.Run("AuthModeNone", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: "none"
`)
		assert.Equal(t, AuthModeNone, cfg.Server.Auth.Mode)
	})

	t.Run("AuthModeBuiltin", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: "builtin"
  builtin:
    admin:
      username: "admin"
      password: "secretpass123"
    token:
      secret: "my-jwt-secret-key"
      ttl: "12h"
`)
		assert.Equal(t, AuthModeBuiltin, cfg.Server.Auth.Mode)
		assert.Equal(t, "my-jwt-secret-key", cfg.Server.Auth.Builtin.Token.Secret)
		assert.Equal(t, 12*time.Hour, cfg.Server.Auth.Builtin.Token.TTL)
	})

	t.Run("AuthModeFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_AUTH_MODE":         "builtin",
			"DAGU_AUTH_TOKEN_SECRET": "test-secret",
			"DAGU_PATHS_USERS_DIR":   t.TempDir(),
		})
		require.Equal(t, AuthModeBuiltin, cfg.Server.Auth.Mode)
	})

	t.Run("AuthModeDefaultBuiltin", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		require.Equal(t, AuthModeBuiltin, cfg.Server.Auth.Mode)
	})

	t.Run("AuthModeInvalid", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: "invalid_mode"
`)
		require.Equal(t, AuthModeBuiltin, cfg.Server.Auth.Mode)
		require.Len(t, cfg.Warnings, 1)
		assert.Contains(t, cfg.Warnings[0], "Invalid auth.mode value")
		assert.Contains(t, cfg.Warnings[0], "invalid_mode")
	})
}

func TestLoad_AuthBuiltin(t *testing.T) {
	t.Run("FromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: "builtin"
  builtin:
    token:
      secret: "jwt-signing-secret"
      ttl: "24h"
`)
		assert.Equal(t, AuthModeBuiltin, cfg.Server.Auth.Mode)
		assert.Equal(t, "jwt-signing-secret", cfg.Server.Auth.Builtin.Token.Secret)
		assert.Equal(t, 24*time.Hour, cfg.Server.Auth.Builtin.Token.TTL)
	})

	t.Run("FromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_AUTH_MODE":         "builtin",
			"DAGU_AUTH_TOKEN_SECRET": "env-jwt-secret",
			"DAGU_AUTH_TOKEN_TTL":    "48h",
		})
		assert.Equal(t, AuthModeBuiltin, cfg.Server.Auth.Mode)
		assert.Equal(t, "env-jwt-secret", cfg.Server.Auth.Builtin.Token.Secret)
		assert.Equal(t, 48*time.Hour, cfg.Server.Auth.Builtin.Token.TTL)
	})

	t.Run("DefaultTTL", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: "builtin"
  builtin:
    token:
      secret: "secret"
`)
		assert.Equal(t, 24*time.Hour, cfg.Server.Auth.Builtin.Token.TTL)
	})
}

func TestLoad_AuthBuiltinInitialAdmin(t *testing.T) {
	t.Run("FromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: "builtin"
  builtin:
    token:
      secret: "jwt-signing-secret"
      ttl: "24h"
    initial_admin:
      username: "myadmin"
      password: "strongpass123"
`)
		assert.Equal(t, "myadmin", cfg.Server.Auth.Builtin.InitialAdmin.Username)
		assert.Equal(t, "strongpass123", cfg.Server.Auth.Builtin.InitialAdmin.Password)
		assert.True(t, cfg.Server.Auth.Builtin.InitialAdmin.IsConfigured())
	})

	t.Run("FromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_AUTH_MODE":                           "builtin",
			"DAGU_AUTH_TOKEN_SECRET":                   "env-jwt-secret",
			"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME": "envadmin",
			"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD": "envpass12345",
		})
		assert.Equal(t, "envadmin", cfg.Server.Auth.Builtin.InitialAdmin.Username)
		assert.Equal(t, "envpass12345", cfg.Server.Auth.Builtin.InitialAdmin.Password)
	})

	t.Run("NotSet", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: "builtin"
  builtin:
    token:
      secret: "jwt-signing-secret"
      ttl: "24h"
`)
		assert.Equal(t, "", cfg.Server.Auth.Builtin.InitialAdmin.Username)
		assert.Equal(t, "", cfg.Server.Auth.Builtin.InitialAdmin.Password)
		assert.False(t, cfg.Server.Auth.Builtin.InitialAdmin.IsConfigured())
	})

	t.Run("WeakPasswordWarning", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: "builtin"
  builtin:
    token:
      secret: "a-strong-random-secret-value"
      ttl: "24h"
    initial_admin:
      username: "admin"
      password: "changeme"
`)
		assert.True(t, cfg.Server.Auth.Builtin.InitialAdmin.IsConfigured())
		found := false
		for _, w := range cfg.Warnings {
			if strings.Contains(w, "Initial admin password") {
				found = true
				break
			}
		}
		assert.True(t, found, "expected weak password warning, got warnings: %v", cfg.Warnings)
	})
}

func writeSecretFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestLoad_SecretFiles(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		got  func(*Config) string
	}{
		{
			name: "BasicPassword",
			yaml: "auth:\n  mode: basic\n  basic:\n    username: admin\n    password_file: %s\n",
			got:  func(cfg *Config) string { return cfg.Server.Auth.Basic.Password },
		},
		{
			name: "OIDCClientSecret",
			yaml: "auth:\n  mode: none\n  oidc:\n    client_secret_file: %s\n",
			got:  func(cfg *Config) string { return cfg.Server.Auth.OIDC.ClientSecret },
		},
		{
			name: "BuiltinTokenSecret",
			yaml: "auth:\n  mode: builtin\n  builtin:\n    token:\n      secret_file: %s\n",
			got:  func(cfg *Config) string { return cfg.Server.Auth.Builtin.Token.Secret },
		},
		{
			name: "InitialAdminPassword",
			yaml: "auth:\n  mode: builtin\n  builtin:\n    initial_admin:\n      username: admin\n      password_file: %s\n",
			got:  func(cfg *Config) string { return cfg.Server.Auth.Builtin.InitialAdmin.Password },
		},
		{
			name: "RemoteNodeBasicAuthPassword",
			yaml: "remote_nodes:\n  - name: other\n    api_base_url: https://other.example.com/api/v1\n    auth_type: basic\n    basic_auth_username: admin\n    basic_auth_password_file: %s\n",
			got:  func(cfg *Config) string { return cfg.Server.RemoteNodes[0].BasicAuthPassword },
		},
		{
			name: "RemoteNodeAuthToken",
			yaml: "remote_nodes:\n  - name: other\n    api_base_url: https://other.example.com/api/v1\n    auth_type: token\n    auth_token_file: %s\n",
			got:  func(cfg *Config) string { return cfg.Server.RemoteNodes[0].AuthToken },
		},
		{
			name: "GitSyncToken",
			yaml: "git_sync:\n  enabled: true\n  repository: https://github.com/example/dags.git\n  auth:\n    token_file: %s\n",
			got:  func(cfg *Config) string { return cfg.GitSync.Auth.Token },
		},
		{
			name: "GitSyncSSHPassphrase",
			yaml: "git_sync:\n  enabled: true\n  repository: git@github.com:example/dags.git\n  auth:\n    type: ssh\n    ssh_key_path: /keys/id_ed25519\n    ssh_passphrase_file: %s\n",
			got:  func(cfg *Config) string { return cfg.GitSync.Auth.SSHPassphrase },
		},
		{
			name: "VaultToken",
			yaml: "secrets:\n  vault:\n    address: https://vault.example.com\n    token_file: %s\n",
			got:  func(cfg *Config) string { return cfg.Secrets.Vault.Token },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSecretFile(t, "s3cr3t-from-file\n")
			cfg := loadFromYAML(t, fmt.Sprintf(tt.yaml, path))
			assert.Equal(t, "s3cr3t-from-file", tt.got(cfg))
		})
	}
}

func TestLoad_SecretFileFromEnv(t *testing.T) {
	path := writeSecretFile(t, "env-file-secret\r\n")
	cfg := loadWithEnv(t, "# empty", map[string]string{
		"DAGU_AUTH_MODE":              "builtin",
		"DAGU_AUTH_TOKEN_SECRET_FILE": path,
	})
	assert.Equal(t, "env-file-secret", cfg.Server.Auth.Builtin.Token.Secret)
}

func TestLoad_SecretFileWithEmptyEnv(t *testing.T) {
	path := writeSecretFile(t, "env-file-secret\n")
	cfg := loadWithEnv(t, "# empty", map[string]string{
		"DAGU_AUTH_MODE":              "builtin",
		"DAGU_AUTH_TOKEN_SECRET":      "",
		"DAGU_AUTH_TOKEN_SECRET_FILE": path,
	})
	assert.Equal(t, "env-file-secret", cfg.Server.Auth.Builtin.Token.Secret)
}

// An empty inline secret counts as unset, so a template that renders every
// key, such as the Helm chart, can still name the file.
func TestLoad_SecretFileWithEmptyInline(t *testing.T) {
	t.Run("FileFromEnv", func(t *testing.T) {
		path := writeSecretFile(t, "from-file\n")
		cfg := loadWithEnv(t, "auth:\n  mode: builtin\n  builtin:\n    token:\n      secret: \"\"\n      ttl: \"24h\"\n", map[string]string{
			"DAGU_AUTH_TOKEN_SECRET_FILE": path,
		})
		assert.Equal(t, "from-file", cfg.Server.Auth.Builtin.Token.Secret)
	})

	t.Run("RemoteNode", func(t *testing.T) {
		path := writeSecretFile(t, "from-file\n")
		cfg := loadFromYAML(t, fmt.Sprintf("remote_nodes:\n  - name: other\n    api_base_url: https://other.example.com/api/v1\n    auth_type: token\n    auth_token: \"\"\n    auth_token_file: %s\n", path))
		assert.Equal(t, "from-file", cfg.Server.RemoteNodes[0].AuthToken)
	})
}

func TestLoad_SecretFileErrors(t *testing.T) {
	t.Run("BothSet", func(t *testing.T) {
		path := writeSecretFile(t, "from-file")
		err := loadWithErrorFromYAML(t, fmt.Sprintf(`
auth:
  mode: builtin
  builtin:
    token:
      secret: inline-secret
      secret_file: %s
`, path))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "set either auth.builtin.token.secret or auth.builtin.token.secret_file, not both")
	})

	t.Run("BothSetWithTheFileFromEnv", func(t *testing.T) {
		path := writeSecretFile(t, "from-file")
		t.Setenv("DAGU_AUTH_TOKEN_SECRET_FILE", path)
		err := loadWithErrorFromYAML(t, `
auth:
  mode: builtin
  builtin:
    token:
      secret: inline-secret
`)
		require.Error(t, err)
		// The file is named by the variable, so the message names the variable.
		assert.Contains(t, err.Error(), "set either auth.builtin.token.secret or DAGU_AUTH_TOKEN_SECRET_FILE, not both")
	})

	t.Run("BothSetFromEnv", func(t *testing.T) {
		path := writeSecretFile(t, "from-file")
		t.Setenv("DAGU_GITSYNC_AUTH_TOKEN", "inline-token")
		err := loadWithErrorFromYAML(t, fmt.Sprintf(`
git_sync:
  enabled: true
  repository: https://github.com/example/dags.git
  auth:
    token_file: %s
`, path))
		require.Error(t, err)
		// The inline value is in the environment, so the message names it.
		assert.Contains(t, err.Error(), "set either DAGU_GITSYNC_AUTH_TOKEN or git_sync.auth.token_file, not both")
	})

	t.Run("MissingFile", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing")
		err := loadWithErrorFromYAML(t, fmt.Sprintf(`
remote_nodes:
  - name: other
    api_base_url: https://other.example.com/api/v1
    auth_type: token
    auth_token_file: %s
`, path))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read remote_nodes[0].auth_token_file:")
		assert.Contains(t, err.Error(), path)
	})

	t.Run("BlankFile", func(t *testing.T) {
		path := writeSecretFile(t, " \t\n")
		err := loadWithErrorFromYAML(t, fmt.Sprintf(`
secrets:
  vault:
    token_file: %s
`, path))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "secrets.vault.token_file "+path+" is empty")
	})

	t.Run("EmptyFile", func(t *testing.T) {
		path := writeSecretFile(t, "\n")
		err := loadWithErrorFromYAML(t, fmt.Sprintf(`
secrets:
  vault:
    token_file: %s
`, path))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "secrets.vault.token_file "+path+" is empty")
	})
}

// loadServerRemoteNodes copies the fields one by one, so a field added to
// RemoteNodeDef and RemoteNode but not to the copy would be dropped without a
// compile error. Each field of the definition, except the _file keys that
// loadSecretFiles consumes, must arrive in the runtime node.
func TestLoadServerRemoteNodesCopiesEveryField(t *testing.T) {
	var def RemoteNodeDef
	defValue := reflect.ValueOf(&def).Elem()
	for i := range defValue.NumField() {
		//nolint:exhaustive // The default fails the test for any kind it cannot fill.
		switch field := defValue.Field(i); field.Kind() {
		case reflect.String:
			field.SetString("value-" + defValue.Type().Field(i).Name)
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Int:
			field.SetInt(7)
		default:
			t.Fatalf("RemoteNodeDef.%s has the kind %s: teach this test to fill it", defValue.Type().Field(i).Name, field.Kind())
		}
	}

	var cfg Config
	(&ConfigLoader{}).loadServerRemoteNodes(&cfg, Definition{RemoteNodes: []RemoteNodeDef{def}})
	require.Len(t, cfg.Server.RemoteNodes, 1)

	node := reflect.ValueOf(cfg.Server.RemoteNodes[0])
	for i := range defValue.NumField() {
		name := defValue.Type().Field(i).Name
		// The two _file fields that loadSecretFiles consumes. A path that the
		// runtime node should carry, such as a future CA file, must arrive.
		if name == "BasicAuthPasswordFile" || name == "AuthTokenFile" {
			continue
		}
		got := node.FieldByName(name)
		require.True(t, got.IsValid(), "RemoteNode has no field %s", name)
		assert.Equal(t, defValue.Field(i).Interface(), got.Interface(), "RemoteNode.%s", name)
	}
}

func TestLoad_SecretFileSkippedForOtherServices(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
auth:
  mode: basic
  basic:
    username: admin
    password_file: /nonexistent/password
`), 0o600))

	_ = testLoad(t, WithConfigFile(configFile), WithService(ServiceWorker))
	err := testLoadWithError(t, WithConfigFile(configFile), WithService(ServiceServer))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read auth.basic.password_file:")
}

// A worker sees the same queue settings as other services, so a dag.enqueue
// step on it fails with the worker restriction, not with disabled queues.
func TestLoad_WorkerQueueConfig(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		cfg := testLoad(t, WithService(ServiceWorker))
		assert.True(t, cfg.Queues.Enabled)
	})

	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			configFile := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(configFile, []byte(fmt.Sprintf(`
queues:
  enabled: %t
  config:
    - name: batch
      max_concurrency: 2
`, enabled)), 0o600))

			cfg := testLoad(t, WithConfigFile(configFile), WithService(ServiceWorker))
			assert.Equal(t, enabled, cfg.Queues.Enabled)
			assert.Equal(t, []QueueConfig{{Name: "batch", MaxActiveRuns: 2}}, cfg.Queues.Config)
			if enabled {
				require.NotNil(t, cfg.FindQueueConfig("batch"))
				assert.Equal(t, 2, cfg.QueueLimit("batch"))
			} else {
				assert.Nil(t, cfg.FindQueueConfig("batch"))
			}
		})
	}
}

// A coordinator started first migrates v2 state, which keeps the runs
// queued in each configured queue where the scheduler reads them.
func TestLoad_CoordinatorQueueConfig(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
queues:
  config:
    - name: batch
      max_active_runs: 2
`), 0o600))

	cfg := testLoad(t, WithConfigFile(configFile), WithService(ServiceCoordinator))
	assert.True(t, cfg.Queues.Enabled)
	assert.Equal(t, []QueueConfig{{Name: "batch", MaxActiveRuns: 2}}, cfg.Queues.Config)
}

// A scheduler running on its own delivers notifications, so it sees the
// public_url their links use and the permissions command channels need,
// just as the server does for the same config.
func TestLoad_SchedulerNotificationSettings(t *testing.T) {
	tests := []struct {
		name            string
		yaml            string
		env             string
		wantPublicURL   string
		wantPermissions map[Permission]bool
	}{
		{
			name:            "Defaults",
			wantPermissions: map[Permission]bool{PermissionWriteDAGs: true, PermissionRunDAGs: true},
		},
		{
			name:            "YAML",
			yaml:            "public_url: https://dagu.example.com/\npermissions:\n  run_dags: false\n",
			wantPublicURL:   "https://dagu.example.com",
			wantPermissions: map[Permission]bool{PermissionWriteDAGs: true, PermissionRunDAGs: false},
		},
		{
			name:            "Env",
			env:             "https://env.example.com",
			wantPublicURL:   "https://env.example.com",
			wantPermissions: map[Permission]bool{PermissionWriteDAGs: true, PermissionRunDAGs: true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DAGU_PUBLIC_URL", tt.env)
			configFile := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(configFile, []byte(tt.yaml), 0o600))

			for _, service := range []Service{ServiceScheduler, ServiceServer} {
				cfg := testLoad(t, WithConfigFile(configFile), WithService(service))
				assert.Equal(t, tt.wantPublicURL, cfg.Server.PublicURL, "service %d", service)
				assert.Equal(t, tt.wantPermissions, cfg.Server.Permissions, "service %d", service)
			}
		})
	}
}

func TestLoad_MetricsAccess(t *testing.T) {
	t.Run("MetricsAccessPublic", func(t *testing.T) {
		cfg := loadFromYAML(t, `
metrics: "public"
`)
		assert.Equal(t, MetricsAccessPublic, cfg.Server.Metrics)
	})

	t.Run("MetricsAccessPrivate", func(t *testing.T) {
		cfg := loadFromYAML(t, `
metrics: "private"
`)
		assert.Equal(t, MetricsAccessPrivate, cfg.Server.Metrics)
	})

	t.Run("MetricsAccessDefault", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.Equal(t, MetricsAccessPrivate, cfg.Server.Metrics)
	})

	t.Run("MetricsAccessFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_SERVER_METRICS": "public",
		})
		assert.Equal(t, MetricsAccessPublic, cfg.Server.Metrics)
	})

	t.Run("MetricsAccessInvalid", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
metrics: "invalid_value"
`)
		assert.Equal(t, MetricsAccessPrivate, cfg.Server.Metrics)
		require.Len(t, cfg.Warnings, 1)
		assert.Contains(t, cfg.Warnings[0], "Invalid server.metrics value")
		assert.Contains(t, cfg.Warnings[0], "invalid_value")
	})
}

func TestLoad_CORSAllowedOrigins(t *testing.T) {
	t.Run("EmptyDisablesCORS", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
cors_allowed_origins: []
`)
		assert.Empty(t, cfg.Server.CORSAllowedOrigins)
		assert.Empty(t, cfg.Warnings)
	})

	t.Run("ExplicitOrigins", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
cors_allowed_origins:
  - https://app.example.com
  - https://admin.example.com
`)
		assert.Equal(t, []string{"https://app.example.com", "https://admin.example.com"}, cfg.Server.CORSAllowedOrigins)
		assert.Empty(t, cfg.Warnings)
	})

	t.Run("WildcardWarning", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: builtin
cors_allowed_origins:
  - "*"
`)
		assert.Equal(t, []string{"*"}, cfg.Server.CORSAllowedOrigins)
		require.Len(t, cfg.Warnings, 1)
		assert.Contains(t, cfg.Warnings[0], "any website may make browser requests")
	})

	t.Run("WildcardWithoutAuthWarning", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
cors_allowed_origins:
  - "*"
`)
		assert.Equal(t, []string{"*"}, cfg.Server.CORSAllowedOrigins)
		require.Len(t, cfg.Warnings, 1)
		assert.Contains(t, cfg.Warnings[0], `auth.mode "none"`)
		assert.Contains(t, cfg.Warnings[0], "execute workflows without authentication")
	})
}

func TestLoad_IPAccess(t *testing.T) {
	t.Run("DefaultDisabled", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")

		assert.Empty(t, cfg.Server.IPAccess.AllowedIPs)
		assert.Empty(t, cfg.Server.IPAccess.TrustedProxies)
	})

	t.Run("YAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
ip_access:
  allowed_ips:
    - 203.0.113.10
    - 10.0.0.0/8
  trusted_proxies:
    - 127.0.0.1
    - 10.42.0.0/16
`)

		assert.Equal(t, []string{"203.0.113.10", "10.0.0.0/8"}, cfg.Server.IPAccess.AllowedIPs)
		assert.Equal(t, []string{"127.0.0.1", "10.42.0.0/16"}, cfg.Server.IPAccess.TrustedProxies)
	})

	t.Run("Environment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_IP_ACCESS_ALLOWED_IPS":     "203.0.113.10, 2001:db8::/32",
			"DAGU_IP_ACCESS_TRUSTED_PROXIES": "127.0.0.1, ::1",
		})

		assert.Equal(t, []string{"203.0.113.10", "2001:db8::/32"}, cfg.Server.IPAccess.AllowedIPs)
		assert.Equal(t, []string{"127.0.0.1", "::1"}, cfg.Server.IPAccess.TrustedProxies)
	})
}

func TestLoad_AllowedHosts(t *testing.T) {
	t.Run("YAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
allowed_hosts:
  - dagu.lan
  - .corp.example
`)

		assert.Equal(t, []string{"dagu.lan", ".corp.example"}, cfg.Server.AllowedHosts)
	})

	t.Run("Environment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_ALLOWED_HOSTS": "dagu.lan, .corp.example",
		})

		assert.Equal(t, []string{"dagu.lan", ".corp.example"}, cfg.Server.AllowedHosts)
	})

	// A wildcard accepts every name even beside specific entries.
	t.Run("WildcardWarning", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: builtin
allowed_hosts:
  - dagu.lan
  - "*"
`)
		require.Len(t, cfg.Warnings, 1)
		assert.Contains(t, cfg.Warnings[0], "first-admin setup through DNS rebinding")
	})

	t.Run("WildcardWithoutAuthWarning", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
allowed_hosts:
  - "*"
`)
		require.Len(t, cfg.Warnings, 1)
		assert.Contains(t, cfg.Warnings[0], `auth.mode "none"`)
		assert.Contains(t, cfg.Warnings[0], "execute workflows without authentication")
	})
}

func TestLoad_AccessLogMode(t *testing.T) {
	t.Run("AccessLogAll", func(t *testing.T) {
		cfg := loadFromYAML(t, `
access_log_mode: "all"
`)
		assert.Equal(t, AccessLogAll, cfg.Server.AccessLog)
	})

	t.Run("AccessLogNonPublic", func(t *testing.T) {
		cfg := loadFromYAML(t, `
access_log_mode: "non-public"
`)
		assert.Equal(t, AccessLogNonPublic, cfg.Server.AccessLog)
	})

	t.Run("AccessLogNone", func(t *testing.T) {
		cfg := loadFromYAML(t, `
access_log_mode: "none"
`)
		assert.Equal(t, AccessLogNone, cfg.Server.AccessLog)
	})

	t.Run("AccessLogDefault", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.Equal(t, AccessLogNone, cfg.Server.AccessLog)
	})

	t.Run("AccessLogFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_ACCESS_LOG_MODE": "non-public",
		})
		assert.Equal(t, AccessLogNonPublic, cfg.Server.AccessLog)
	})

	t.Run("AccessLogInvalid", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
access_log_mode: "invalid"
`)
		assert.Equal(t, AccessLogNone, cfg.Server.AccessLog)
		require.Len(t, cfg.Warnings, 1)
		assert.Contains(t, cfg.Warnings[0], "Invalid access_log_mode value")
		assert.Contains(t, cfg.Warnings[0], "invalid")
	})
}

func TestLoad_CacheConfig(t *testing.T) {
	t.Run("DefaultCacheMode", func(t *testing.T) {
		cfg := loadFromYAML(t, ``)
		assert.Equal(t, CacheModeNormal, cfg.Cache)
	})

	t.Run("CacheModeLow", func(t *testing.T) {
		cfg := loadFromYAML(t, `
cache: low
`)
		assert.Equal(t, CacheModeLow, cfg.Cache)
	})

	t.Run("CacheModeNormal", func(t *testing.T) {
		cfg := loadFromYAML(t, `
cache: normal
`)
		assert.Equal(t, CacheModeNormal, cfg.Cache)
	})

	t.Run("CacheModeHigh", func(t *testing.T) {
		cfg := loadFromYAML(t, `
cache: high
`)
		assert.Equal(t, CacheModeHigh, cfg.Cache)
	})

	t.Run("CacheModeInvalid", func(t *testing.T) {
		cfg := loadFromYAML(t, `
auth:
  mode: none
cache: invalid
`)
		assert.Equal(t, CacheModeNormal, cfg.Cache)
		require.Len(t, cfg.Warnings, 1)
		assert.Contains(t, cfg.Warnings[0], "Invalid cache mode")
	})

	t.Run("CacheModeFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, ``, map[string]string{
			"DAGU_CACHE": "low",
		})
		assert.Equal(t, CacheModeLow, cfg.Cache)
	})
}

func TestLoad_WebhooksConfig(t *testing.T) {
	t.Run("DefaultMaxPayloadSize", func(t *testing.T) {
		cfg := loadFromYAML(t, ``)
		assert.Equal(t, DefaultWebhookMaxPayloadSize, cfg.Webhooks.MaxPayloadSize)
	})

	t.Run("MaxPayloadSizeFromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
webhooks:
  max_payload_size: 2097152
`)
		assert.Equal(t, 2097152, cfg.Webhooks.MaxPayloadSize)
	})

	t.Run("MaxPayloadSizeFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, ``, map[string]string{
			"DAGU_WEBHOOKS_MAX_PAYLOAD_SIZE": "3145728",
		})
		assert.Equal(t, 3145728, cfg.Webhooks.MaxPayloadSize)
	})

	t.Run("EnvOverridesYAML", func(t *testing.T) {
		cfg := loadWithEnv(t, `
webhooks:
  max_payload_size: 2097152
`, map[string]string{
			"DAGU_WEBHOOKS_MAX_PAYLOAD_SIZE": "3145728",
		})
		assert.Equal(t, 3145728, cfg.Webhooks.MaxPayloadSize)
	})

	t.Run("RejectsNonPositiveMaxPayloadSize", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `
webhooks:
  max_payload_size: 0
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "webhooks.max_payload_size must be > 0")
	})
}

func TestLoad_ConversationsConfig(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		cfg := loadFromYAML(t, ``)
		assert.Equal(t, DefaultConversationMaxSize, cfg.Conversations.MaxSize)
	})

	t.Run("FromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
conversations:
  max_size: 1048576
`)
		assert.Equal(t, int64(1048576), cfg.Conversations.MaxSize)
	})

	t.Run("EnvOverridesYAML", func(t *testing.T) {
		cfg := loadWithEnv(t, `
conversations:
  max_size: 1048576
`, map[string]string{
			"DAGU_CONVERSATIONS_MAX_SIZE": "2097152",
		})
		assert.Equal(t, int64(2097152), cfg.Conversations.MaxSize)
	})

	t.Run("RejectsNonPositive", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `
conversations:
  max_size: 0
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "conversations.max_size must be > 0")
	})
}

func TestParseCoordinatorAddresses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		input            any
		expectedAddrs    []string
		expectedWarnings int // Number of expected warnings
	}{
		// Valid string input tests
		{"empty string", "", nil, 0},
		{"single address string", "host:8080", []string{"host:8080"}, 0},
		{"multiple addresses string", "host1:8080,host2:9090", []string{"host1:8080", "host2:9090"}, 0},
		{"whitespace trimmed string", " host1:8080 , host2:9090 ", []string{"host1:8080", "host2:9090"}, 0},
		{"empty parts filtered", "host1:8080,,host2:9090", []string{"host1:8080", "host2:9090"}, 0},
		{"trailing comma", "host:8080,", []string{"host:8080"}, 0},
		{"leading comma", ",host:8080", []string{"host:8080"}, 0},
		{"IPv6 address", "[::1]:8080", []string{"[::1]:8080"}, 0},

		// Valid []interface{} input tests (YAML)
		{"empty interface slice", []any{}, nil, 0},
		{"interface slice with addresses", []any{"host1:8080", "host2:9090"}, []string{"host1:8080", "host2:9090"}, 0},
		{"interface slice filters non-strings", []any{"host:8080", 123, "host2:9090"}, []string{"host:8080", "host2:9090"}, 0},
		{"interface slice filters empty strings", []any{"host:8080", "", "host2:9090"}, []string{"host:8080", "host2:9090"}, 0},
		{"interface slice trims whitespace", []any{" host1:8080 ", " host2:9090 "}, []string{"host1:8080", "host2:9090"}, 0},

		// Valid []string input tests
		{"empty string slice", []string{}, nil, 0},
		{"string slice with addresses", []string{"host1:8080", "host2:9090"}, []string{"host1:8080", "host2:9090"}, 0},
		{"string slice trims whitespace", []string{" host1:8080 ", " host2:9090 "}, []string{"host1:8080", "host2:9090"}, 0},
		{"string slice filters empty", []string{"host:8080", "", "host2:9090"}, []string{"host:8080", "host2:9090"}, 0},

		// Edge cases
		{"nil input", nil, nil, 0},
		{"unsupported type int", 12345, nil, 0},
		{"unsupported type map", map[string]string{"key": "value"}, nil, 0},

		// Invalid addresses - should generate warnings
		{"missing port", "host", nil, 1},
		{"invalid port", "host:abc", nil, 1},
		{"port out of range", "host:70000", nil, 1},
		{"port zero", "host:0", nil, 1},
		{"empty host", ":8080", nil, 1},
		{"mixed valid and invalid", "host1:8080,invalid,host2:9090", []string{"host1:8080", "host2:9090"}, 1},
		{"all invalid", []string{"invalid1", "invalid2"}, nil, 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result, warnings := parseCoordinatorAddresses(tt.input)
			assert.Equal(t, tt.expectedAddrs, result)
			assert.Len(t, warnings, tt.expectedWarnings)
		})
	}
}

// hostShellSupported reports whether terminal.enabled takes effect: the web
// terminal cannot open a shell on a Windows host.
const hostShellSupported = runtime.GOOS != "windows"

func TestLoad_Terminal(t *testing.T) {
	t.Run("TerminalDefault", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.False(t, cfg.Server.Terminal.Enabled)
		assert.Equal(t, 5, cfg.Server.Terminal.MaxSessions)
	})

	t.Run("TerminalEnabled", func(t *testing.T) {
		cfg := loadFromYAML(t, `
terminal:
  enabled: true
  max_sessions: 7
`)
		assert.Equal(t, hostShellSupported, cfg.Server.Terminal.Enabled)
		assert.Equal(t, 7, cfg.Server.Terminal.MaxSessions)
		assert.Equal(t, !hostShellSupported, slices.Contains(cfg.Warnings, terminalIgnored))
	})

	t.Run("TerminalDisabled", func(t *testing.T) {
		cfg := loadFromYAML(t, `
terminal:
  enabled: false
`)
		assert.False(t, cfg.Server.Terminal.Enabled)
	})

	t.Run("TerminalEnabledFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_TERMINAL_ENABLED":      "true",
			"DAGU_TERMINAL_MAX_SESSIONS": "8",
		})
		assert.Equal(t, hostShellSupported, cfg.Server.Terminal.Enabled)
		assert.Equal(t, 8, cfg.Server.Terminal.MaxSessions)
	})

	t.Run("TerminalDisabledFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_TERMINAL_ENABLED": "false",
		})
		assert.False(t, cfg.Server.Terminal.Enabled)
	})

	t.Run("TerminalEnvOverridesYAML", func(t *testing.T) {
		cfg := loadWithEnv(t, `
terminal:
  enabled: false
  max_sessions: 3
`, map[string]string{
			"DAGU_TERMINAL_ENABLED":      "true",
			"DAGU_TERMINAL_MAX_SESSIONS": "9",
		})
		assert.Equal(t, hostShellSupported, cfg.Server.Terminal.Enabled)
		assert.Equal(t, 9, cfg.Server.Terminal.MaxSessions)
	})
}

func TestLoad_LocalSocket(t *testing.T) {
	assert.False(t, loadFromYAML(t, "# empty").Server.LocalSocket)
	assert.True(t, loadFromYAML(t, `
server:
  local_socket: true
`).Server.LocalSocket)
	assert.True(t, loadWithEnv(t, "# empty", map[string]string{
		"DAGU_SERVER_LOCAL_SOCKET": "true",
	}).Server.LocalSocket)
}

func TestLoad_LocalSocketUser(t *testing.T) {
	assert.Empty(t, loadFromYAML(t, "# empty").Server.LocalSocketUser)
	assert.Equal(t, "alice", loadFromYAML(t, `
server:
  local_socket_user: alice
`).Server.LocalSocketUser)
	assert.Equal(t, "bob", loadWithEnv(t, "# empty", map[string]string{
		"DAGU_SERVER_LOCAL_SOCKET_USER": "bob",
	}).Server.LocalSocketUser)
}

func TestLoad_CheckUpdates(t *testing.T) {
	t.Run("CheckUpdatesDefault", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.True(t, cfg.Server.CheckUpdates)
	})

	t.Run("CheckUpdatesDisabled", func(t *testing.T) {
		cfg := loadFromYAML(t, `
check_updates: false
`)
		assert.False(t, cfg.Server.CheckUpdates)
	})

	t.Run("CheckUpdatesEnabled", func(t *testing.T) {
		cfg := loadFromYAML(t, `
check_updates: true
`)
		assert.True(t, cfg.Server.CheckUpdates)
	})

	t.Run("CheckUpdatesDisabledFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_CHECK_UPDATES": "false",
		})
		assert.False(t, cfg.Server.CheckUpdates)
	})

	t.Run("CheckUpdatesEnvOverridesYAML", func(t *testing.T) {
		cfg := loadWithEnv(t, `
check_updates: true
`, map[string]string{
			"DAGU_CHECK_UPDATES": "false",
		})
		assert.False(t, cfg.Server.CheckUpdates)
	})
}

func TestLoad_AllowWebUpgrade(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.False(t, cfg.Server.AllowWebUpgrade)
	})

	t.Run("Enabled", func(t *testing.T) {
		cfg := loadFromYAML(t, "allow_web_upgrade: true\n")
		assert.True(t, cfg.Server.AllowWebUpgrade)
	})

	t.Run("EnabledFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_ALLOW_WEB_UPGRADE": "true",
		})
		assert.True(t, cfg.Server.AllowWebUpgrade)
	})
}

func TestLoad_Audit(t *testing.T) {
	t.Run("AuditDefault", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.True(t, cfg.Server.Audit.Enabled)
	})

	t.Run("AuditEnabled", func(t *testing.T) {
		cfg := loadFromYAML(t, `
audit:
  enabled: true
`)
		assert.True(t, cfg.Server.Audit.Enabled)
	})

	t.Run("AuditDisabled", func(t *testing.T) {
		cfg := loadFromYAML(t, `
audit:
  enabled: false
`)
		assert.False(t, cfg.Server.Audit.Enabled)
	})

	t.Run("AuditEnabledFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_AUDIT_ENABLED": "true",
		})
		assert.True(t, cfg.Server.Audit.Enabled)
	})

	t.Run("AuditDisabledFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_AUDIT_ENABLED": "false",
		})
		assert.False(t, cfg.Server.Audit.Enabled)
	})

	t.Run("AuditEnvOverridesYAML", func(t *testing.T) {
		cfg := loadWithEnv(t, `
audit:
  enabled: true
`, map[string]string{
			"DAGU_AUDIT_ENABLED": "false",
		})
		assert.False(t, cfg.Server.Audit.Enabled)
	})
}

func TestLoad_Coordinator(t *testing.T) {
	t.Run("CoordinatorDefault", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.True(t, cfg.Coordinator.Enabled)
	})

	t.Run("CoordinatorDisabled", func(t *testing.T) {
		cfg := loadFromYAML(t, `
coordinator:
  enabled: false
`)
		assert.False(t, cfg.Coordinator.Enabled)
	})

	t.Run("CoordinatorDisabledFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_COORDINATOR_ENABLED": "false",
		})
		assert.False(t, cfg.Coordinator.Enabled)
	})

	t.Run("CoordinatorEnvOverridesYAML", func(t *testing.T) {
		cfg := loadWithEnv(t, `
coordinator:
  enabled: true
`, map[string]string{
			"DAGU_COORDINATOR_ENABLED": "false",
		})
		assert.False(t, cfg.Coordinator.Enabled)
	})
}

// A run command loads no coordinator section, yet reads whether this host
// has a coordinator.
func TestConfigLoaderCoordinatorEnabled(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		env  string
		want bool
	}{
		{name: "default", yaml: "# empty", want: true},
		{name: "disabled", yaml: "coordinator:\n  enabled: false\n", want: false},
		{name: "disabled from env", yaml: "# empty", env: "false", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv("DAGU_COORDINATOR_ENABLED", tc.env)
			}
			configFile := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(configFile, []byte(tc.yaml), 0600))
			loader := NewConfigLoader(viper.New(), WithAppHomeDir(t.TempDir()), WithConfigFile(configFile), WithService(ServiceAgent))
			_, err := loader.Load()
			require.NoError(t, err)
			assert.Equal(t, tc.want, loader.CoordinatorEnabled())
		})
	}
}

func TestLoad_TunnelConfig(t *testing.T) {
	t.Run("TunnelDefault", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.False(t, cfg.Tunnel.Enabled)
		assert.Empty(t, cfg.Tunnel.Tailscale.AuthKey)
		assert.Empty(t, cfg.Tunnel.Tailscale.Hostname)
		assert.False(t, cfg.Tunnel.Tailscale.Funnel)
		assert.False(t, cfg.Tunnel.Tailscale.HTTPS)
	})

	t.Run("TunnelFromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
tunnel:
  enabled: true
  tailscale:
    auth_key: "tskey-yaml-test"
    hostname: "yaml-dagu"
    funnel: false
    https: true
    state_dir: "/var/dagu/tailscale"
  allow_terminal: true
  allowed_ips:
    - "192.168.1.0/24"
    - "10.0.0.0/8"
  rate_limiting:
    enabled: true
    login_attempts: 5
    window_seconds: 300
    block_duration_seconds: 900
`)
		assert.True(t, cfg.Tunnel.Enabled)
		assert.Equal(t, "tskey-yaml-test", cfg.Tunnel.Tailscale.AuthKey)
		assert.Equal(t, "yaml-dagu", cfg.Tunnel.Tailscale.Hostname)
		assert.False(t, cfg.Tunnel.Tailscale.Funnel)
		assert.True(t, cfg.Tunnel.Tailscale.HTTPS)
		assert.Equal(t, "/var/dagu/tailscale", cfg.Tunnel.Tailscale.StateDir)
		assert.True(t, cfg.Tunnel.AllowTerminal)
		assert.Equal(t, []string{"192.168.1.0/24", "10.0.0.0/8"}, cfg.Tunnel.AllowedIPs)
		assert.True(t, cfg.Tunnel.RateLimiting.Enabled)
		assert.Equal(t, 5, cfg.Tunnel.RateLimiting.LoginAttempts)
		assert.Equal(t, 300, cfg.Tunnel.RateLimiting.WindowSeconds)
		assert.Equal(t, 900, cfg.Tunnel.RateLimiting.BlockDurationSeconds)
	})

	t.Run("TunnelFromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_TUNNEL_ENABLED":                              "true",
			"DAGU_TUNNEL_TAILSCALE_AUTH_KEY":                   "tskey-env-test",
			"DAGU_TUNNEL_TAILSCALE_HOSTNAME":                   "env-dagu",
			"DAGU_TUNNEL_TAILSCALE_FUNNEL":                     "false",
			"DAGU_TUNNEL_TAILSCALE_HTTPS":                      "true",
			"DAGU_TUNNEL_ALLOW_TERMINAL":                       "true",
			"DAGU_TUNNEL_RATE_LIMITING_ENABLED":                "true",
			"DAGU_TUNNEL_RATE_LIMITING_LOGIN_ATTEMPTS":         "10",
			"DAGU_TUNNEL_RATE_LIMITING_WINDOW_SECONDS":         "600",
			"DAGU_TUNNEL_RATE_LIMITING_BLOCK_DURATION_SECONDS": "1800",
		})
		assert.True(t, cfg.Tunnel.Enabled)
		assert.Equal(t, "tskey-env-test", cfg.Tunnel.Tailscale.AuthKey)
		assert.Equal(t, "env-dagu", cfg.Tunnel.Tailscale.Hostname)
		assert.False(t, cfg.Tunnel.Tailscale.Funnel)
		assert.True(t, cfg.Tunnel.Tailscale.HTTPS)
		assert.True(t, cfg.Tunnel.AllowTerminal)
		assert.True(t, cfg.Tunnel.RateLimiting.Enabled)
		assert.Equal(t, 10, cfg.Tunnel.RateLimiting.LoginAttempts)
		assert.Equal(t, 600, cfg.Tunnel.RateLimiting.WindowSeconds)
		assert.Equal(t, 1800, cfg.Tunnel.RateLimiting.BlockDurationSeconds)
	})

	t.Run("TunnelEnvOverridesYAML", func(t *testing.T) {
		cfg := loadWithEnv(t, `
tunnel:
  enabled: true
  tailscale:
    auth_key: "yaml-key"
    hostname: "yaml-host"
    https: false
`, map[string]string{
			"DAGU_TUNNEL_TAILSCALE_AUTH_KEY": "env-key",
			"DAGU_TUNNEL_TAILSCALE_HTTPS":    "true",
		})
		assert.True(t, cfg.Tunnel.Enabled)
		assert.Equal(t, "env-key", cfg.Tunnel.Tailscale.AuthKey)
		assert.Equal(t, "yaml-host", cfg.Tunnel.Tailscale.Hostname)
		assert.True(t, cfg.Tunnel.Tailscale.HTTPS)
	})

	t.Run("TunnelDefaultHostname", func(t *testing.T) {
		cfg := loadFromYAML(t, `
tunnel:
  enabled: true
`)
		assert.True(t, cfg.Tunnel.Enabled)
		assert.Equal(t, AppSlug, cfg.Tunnel.Tailscale.Hostname)
	})

	t.Run("TunnelDefaultRateLimiting", func(t *testing.T) {
		cfg := loadFromYAML(t, `
tunnel:
  enabled: true
`)
		assert.Equal(t, 5, cfg.Tunnel.RateLimiting.LoginAttempts)
		assert.Equal(t, 300, cfg.Tunnel.RateLimiting.WindowSeconds)
		assert.Equal(t, 900, cfg.Tunnel.RateLimiting.BlockDurationSeconds)
	})

	t.Run("TunnelDisabledNoDefaults", func(t *testing.T) {
		cfg := loadFromYAML(t, `
tunnel:
  enabled: false
`)
		assert.False(t, cfg.Tunnel.Enabled)
		assert.Empty(t, cfg.Tunnel.Tailscale.Hostname)
	})

	t.Run("TunnelInvalidAllowedIP", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `
tunnel:
  enabled: true
  allowed_ips:
    - 100.64.0.0/10
    - 10.0.0.0/33
`)
		require.ErrorContains(t, err, `tunnel.allowed_ips[1] "10.0.0.0/33"`)
	})
}

func TestLoad_DefaultExecutionMode(t *testing.T) {
	t.Run("DefaultIsLocal", func(t *testing.T) {
		cfg := loadFromYAML(t, "# empty")
		assert.Equal(t, ExecutionModeLocal, cfg.DefaultExecMode)
	})

	t.Run("SetToDistributed", func(t *testing.T) {
		cfg := loadFromYAML(t, `
default_execution_mode: distributed
`)
		assert.Equal(t, ExecutionModeDistributed, cfg.DefaultExecMode)
	})

	t.Run("SetToLocal", func(t *testing.T) {
		cfg := loadFromYAML(t, `
default_execution_mode: local
`)
		assert.Equal(t, ExecutionModeLocal, cfg.DefaultExecMode)
	})

	t.Run("FromEnv", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_DEFAULT_EXECUTION_MODE": "distributed",
		})
		assert.Equal(t, ExecutionModeDistributed, cfg.DefaultExecMode)
	})

	t.Run("InvalidValue", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `
default_execution_mode: invalid
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid default_execution_mode")
	})
}

func TestLoad_SignalHandling(t *testing.T) {
	t.Run("DefaultDisabled", func(t *testing.T) {
		cfg := testLoad(t)
		assert.False(t, cfg.SignalHandling.EnablePropagation)
		assert.Zero(t, cfg.SignalHandling.DrainTimeout)
	})

	t.Run("DrainTimeoutYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
signal_handling:
  drain_timeout: 5m
`)
		assert.Equal(t, 5*time.Minute, cfg.SignalHandling.DrainTimeout)
	})

	t.Run("DrainTimeoutEnvironment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_SIGNAL_DRAIN_TIMEOUT": "90s",
		})
		assert.Equal(t, 90*time.Second, cfg.SignalHandling.DrainTimeout)
	})

	t.Run("DrainTimeoutInvalid", func(t *testing.T) {
		for _, value := range []string{"soon", "-1m"} {
			cfg := loadFromYAML(t, "signal_handling:\n  drain_timeout: "+value+"\n")
			assert.Zero(t, cfg.SignalHandling.DrainTimeout, value)
			assert.Contains(t, cfg.Warnings, "Invalid signal_handling.drain_timeout value: "+value)
		}
	})

	t.Run("YAML", func(t *testing.T) {
		cfg := loadFromYAML(t, `
signal_handling:
  enable_propagation: true
`)
		assert.True(t, cfg.SignalHandling.EnablePropagation)
	})

	t.Run("Environment", func(t *testing.T) {
		cfg := loadWithEnv(t, "# empty", map[string]string{
			"DAGU_SIGNAL_PROPAGATION": "true",
		})
		assert.True(t, cfg.SignalHandling.EnablePropagation)
	})

	t.Run("EnvironmentOverridesYAML", func(t *testing.T) {
		cfg := loadWithEnv(t, `
signal_handling:
  enable_propagation: false
`, map[string]string{
			"DAGU_SIGNAL_PROPAGATION": "true",
		})
		assert.True(t, cfg.SignalHandling.EnablePropagation)
	})

	// The camelCase spelling is rejected in config.yaml like every other
	// legacy key, but remains accepted in admin.yaml for compatibility.
	t.Run("CamelCaseYAMLRejected", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, `
signalHandling:
  enablePropagation: true
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "signal_handling.enable_propagation")
	})

	t.Run("CamelCaseAdminYAML", func(t *testing.T) {
		homeDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(homeDir, "admin.yaml"), []byte(`
signalHandling:
  enablePropagation: true
`), 0600))
		cfg := testLoad(t, WithAppHomeDir(homeDir))
		assert.True(t, cfg.SignalHandling.EnablePropagation)
	})

	for _, camelCase := range []bool{false, true} {
		t.Run(fmt.Sprintf("EnvironmentDisablesAdmin/%t", camelCase), func(t *testing.T) {
			homeDir := t.TempDir()
			yaml := "signal_handling:\n  enable_propagation: true\n"
			if camelCase {
				yaml = "signalHandling:\n  enablePropagation: true\n"
			}
			require.NoError(t, os.WriteFile(filepath.Join(homeDir, "admin.yaml"), []byte(yaml), 0600))
			t.Setenv("DAGU_SIGNAL_PROPAGATION", "false")
			cfg := testLoad(t, WithAppHomeDir(homeDir))
			assert.False(t, cfg.SignalHandling.EnablePropagation)
		})
	}

	t.Run("CanonicalDisablesLegacy", func(t *testing.T) {
		homeDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(homeDir, "admin.yaml"), []byte("signalHandling:\n  enablePropagation: true\n"), 0600))
		require.NoError(t, os.WriteFile(filepath.Join(homeDir, "config.yaml"), []byte("signal_handling:\n  enable_propagation: false\n"), 0600))
		cfg := testLoad(t, WithAppHomeDir(homeDir))
		assert.False(t, cfg.SignalHandling.EnablePropagation)
	})
}

// TestLoadAdminConfigFile shows that Config names the legacy admin.yaml that
// Load merged, and none when a config file is given, which merges none.
func TestLoadAdminConfigFile(t *testing.T) {
	homeDir := t.TempDir()
	adminFile := filepath.Join(homeDir, "admin.yaml")
	configFile := filepath.Join(homeDir, "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("debug: true\n"), 0600))

	assert.Empty(t, testLoad(t, WithAppHomeDir(homeDir)).Paths.AdminConfigFile)

	require.NoError(t, os.WriteFile(adminFile, []byte("debug: true\n"), 0600))
	assert.Equal(t, adminFile, testLoad(t, WithAppHomeDir(homeDir)).Paths.AdminConfigFile)
	assert.Empty(t, testLoad(t, WithAppHomeDir(homeDir), WithConfigFile(configFile)).Paths.AdminConfigFile)
}

// A []string, as a caller other than the YAML loader passes, parses like a
// YAML list.
func TestParseWorkerLabelsStringSlice(t *testing.T) {
	t.Parallel()

	require.Equal(t, map[string]string{"gpu": "", "zone": "a"}, ParseWorkerLabels([]string{" gpu ", "zone=b", "", "zone=a"}))
}

func TestLoad_AuthBuiltinServiceAccounts(t *testing.T) {
	const head = `
auth:
  mode: "builtin"
  builtin:
    token:
      secret: "jwt-signing-secret"
    service_accounts:
`
	t.Run("FromYAML", func(t *testing.T) {
		cfg := loadFromYAML(t, head+fmt.Sprintf(`
      - name: orqlet-a2a
        description: Orqlet A2A client
        role: operator
        allowed_surfaces: [a2a]
        api_key_file: %s
      - name: orqlet-mcp
        role: viewer
        allowed_surfaces: [mcp, rest_api]
        api_key_file: %s
`, writeSecretFile(t, "dagu_a2a\n"), writeSecretFile(t, "dagu_mcp")))
		assert.Equal(t, []ServiceAccount{
			{
				Name: "orqlet-a2a", Description: "Orqlet A2A client", Role: auth.RoleOperator,
				AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceA2A},
				APIKey:          "dagu_a2a",
			},
			{
				Name: "orqlet-mcp", Role: auth.RoleViewer,
				AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceMCP, auth.APIKeySurfaceREST},
				APIKey:          "dagu_mcp",
			},
		}, cfg.Server.Auth.Builtin.ServiceAccounts)
	})

	t.Run("RequiresKeyFile", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, head+"      - name: orqlet-a2a\n")
		require.ErrorContains(t, err, "auth.builtin.service_accounts[0].api_key_file is required")
	})
}
