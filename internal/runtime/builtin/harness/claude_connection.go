// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// The adapters of Spec 093 "Adapters": an attempt of a CLI on a model
// connection talks to a loopback relay of Spec 094 with the relay secret as
// its key, and loads no login and no settings but those of an empty config
// directory of its own. This file holds the lifecycle that every adapter
// shares, and the claude adapter.

const (
	// claudeConfigDirEnv names the config directory of Claude Code, which
	// holds its settings, its login, and its state.
	claudeConfigDirEnv = "CLAUDE_CONFIG_DIR"
	// claudeHostRoutingEnv makes Claude Code ignore the provider, endpoint,
	// and credential variables of its settings files, so no settings file,
	// managed ones included, routes the CLI past the relay.
	claudeHostRoutingEnv = "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"
	// claudeSettingSourcesFlag selects the settings files that Claude Code
	// loads. Only "user", the empty config directory, is passed, so no
	// project or local settings file sets a variable or a credential.
	claudeSettingSourcesFlag = "setting-sources"
	// relayKeyEnv holds the relay secret for a CLI whose config names the
	// variable of its key, so the secret never appears in the CLI's
	// arguments or config. An untrusted step gets no variable that starts
	// with DAGU_.
	relayKeyEnv = "MODEL_RELAY_API_KEY"
)

// cliAdapter is the part of an adapter that differs from one CLI to
// another.
type cliAdapter struct {
	// configDirPrefix starts the name of the attempt's config directory.
	configDirPrefix string
	// options sets the options of an attempt on the model connection of use.
	options func(cfg *providerConfig, use ir.HarnessModelConnection)
	// relayFlags, when set, changes flags, the attempt's own copy, into the
	// options that the CLI gets with the relay at baseURL.
	relayFlags func(flags map[string]any, baseURL string)
	// environ returns env with the relay at baseURL as the CLI's only route
	// and secret as its only credential, and configDir as its config
	// directory.
	environ func(env []string, baseURL, secret, configDir string) []string
	// config, when set, returns the variables that hold the CLI's config
	// for the relay at baseURL, which serves protocol, and flags, the
	// attempt's options. The CLI's environment gets them after environ.
	config func(protocol connection.Protocol, baseURL string, flags map[string]any) []string
	// configFile, when set, returns the name and the content of a file of
	// the CLI's config for the relay at baseURL, which serves protocol, and
	// flags, the attempt's options. The CLI can read the file and cannot
	// write it. With configFileEnv, the file is the only one of a new folder
	// that the CLI cannot write, rename, or replace either, and that
	// configFileEnv names to the CLI, which writes its data in the config
	// directory. Without it, the file is in the config directory, for a CLI
	// that reads its config only from the folder where it writes its data;
	// the user of the CLI, which owns that folder, can rename the file.
	configFile    func(protocol connection.Protocol, baseURL string, flags map[string]any) (name string, content []byte)
	configFileEnv string
}

// cliAdapters are the adapters of this version, by CLI.
var cliAdapters = map[string]cliAdapter{
	connection.ConsumerClaude: {configDirPrefix: "dagu-claude-", options: useClaudeConnection, environ: claudeEnvironment},
	connection.ConsumerCodex: {
		configDirPrefix: "dagu-codex-", options: useCodexConnection, relayFlags: codexRelayFlags, environ: codexEnvironment,
		configFile: codexConfigTOML,
	},
	connection.ConsumerOpenCode: {
		configDirPrefix: "dagu-opencode-", options: useOpenCodeConnection, environ: openCodeEnvironment, config: openCodeConfig,
	},
	connection.ConsumerPi: {
		configDirPrefix: "dagu-pi-", options: usePiConnection, environ: piEnvironment, configFile: piModels, configFileEnv: piAgentDirEnv,
	},
}

// errNoModelGateway refuses a model connection in a run without the model
// gateway, so the CLI never falls back to its own sign-in.
var errNoModelGateway = errors.New("this run has no model gateway, which a model connection needs")

// checkModelConnections returns the model connections that the attempts of
// step use. It fails the step before any CLI starts when an attempt has an
// option that conflicts with its connection, runs in a container, or has no
// model or an effort its CLI does not accept, or when the run has no model
// gateway, so that no attempt runs with the CLI's own sign-in or another
// credential. The step's provider has resolved, so the checks of an attempt
// whose provider was a reference run here.
func checkModelConnections(ctx context.Context, step ir.Step, dag *ir.DAG) ([]ir.HarnessModelConnection, error) {
	var defs ir.HarnessDefinitions
	var llm *ir.LLMConfig
	inContainer := step.Container != nil
	if dag != nil {
		defs, llm = dag.Harnesses, dag.LLM
		inContainer = inContainer || dag.Container != nil
	}
	uses := ir.HarnessModelConnections(step, defs, llm)
	if len(uses) == 0 {
		return nil, nil
	}
	attempts := ir.HarnessAttempts(step.ExecutorConfig.Config)
	for _, use := range uses {
		if keys := ir.HarnessConflictingOptions(use.Provider, attempts[use.Attempt]); len(keys) > 0 {
			return nil, fmt.Errorf("step %q: %w", step.Name, ir.HarnessOptionConflict(use, keys[0]))
		}
		if inContainer {
			return nil, fmt.Errorf("step %q: %w", step.Name, ir.HarnessContainerConflict(use))
		}
		if err := spec.HarnessAttemptError(use, attempts[use.Attempt]); err != nil {
			return nil, fmt.Errorf("step %q: %w", step.Name, err)
		}
	}
	rCtx, ok := runtime.LookupDAGContext(ctx)
	if !ok || rCtx.ModelGateway == nil || rCtx.Connections == nil {
		return nil, fmt.Errorf("step %q: connection %q: %w", step.Name, uses[0].Name, errNoModelGateway)
	}
	return uses, nil
}

// useClaudeConnection sets the options of an attempt of claude on the
// model connection of use: connection is no flag, the model ID of use, its
// own or an inherited llm.model, passes as written, and only the settings
// of the empty config directory load.
func useClaudeConnection(cfg *providerConfig, use ir.HarnessModelConnection) {
	cfg.connection = use.Name
	delete(cfg.flags, ir.HarnessConnectionKey)
	if use.Model != "" {
		// The flags hold scalars as their YAML types, so a model ID such as
		// "false" would otherwise be a bool and pass no flag.
		cfg.flags["model"] = use.Model
	}
	cfg.flags[claudeSettingSourcesFlag] = "user"
}

// modelConnection is the relay and the config directory of one attempt of
// a CLI on a model connection.
type modelConnection struct {
	name      string
	adapter   cliAdapter
	relay     *aigateway.Relay
	configDir string
	// config holds the variables of the CLI's config, from the adapter's
	// config.
	config    []string
	removeDir func() error
	// stepLog takes the lines of the relay, the gateway, and the CLI's
	// stderr, which arrive from several goroutines.
	stepLog io.Writer
}

// startModelConnection starts the relay of cfg, an attempt on a model
// connection, makes the step's logs mask its secret, and makes the
// attempt's empty config directory. The relay ends with ctx.
func (e *harnessExecutor) startModelConnection(ctx context.Context, cfg providerConfig) (*modelConnection, error) {
	name, adapter := cfg.connection, cliAdapters[cfg.name]
	rCtx := runtime.GetDAGContext(ctx)
	conn, err := rCtx.Connections.Connection(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	protocol, err := conn.ProtocolFor(cfg.name)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	stepLog := &lockedWriter{w: e.stderrWriter()}
	relay, err := aigateway.StartRelay(ctx, protocol, func() aigateway.RelayTransport {
		return rCtx.ModelGateway.Transport(e.step.Name, conn, protocol, stepLog)
	}, stepLog)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	if e.maskSecrets != nil {
		e.maskSecrets(relay.Secret())
	}
	untrustedStep := untrusted.FromContext(ctx)
	configDir, removeDir, err := untrustedStep.TempDir(adapter.configDirPrefix)
	if err != nil {
		_ = relay.Close()
		return nil, fmt.Errorf("connection %q: make the config directory of the CLI: %w", name, err)
	}
	var config []string
	if adapter.configFile != nil {
		fileDir, removeFileDir, err := writeConfigFile(untrustedStep, configDir, adapter, protocol, relay.URL(), cfg.flags)
		if err != nil {
			_ = relay.Close()
			_ = removeDir()
			return nil, fmt.Errorf("connection %q: write the config of the CLI: %w", name, err)
		}
		removeConfigDir := removeDir
		removeDir = func() error { return errors.Join(removeConfigDir(), removeFileDir()) }
		if adapter.configFileEnv != "" {
			config = append(config, adapter.configFileEnv+"="+fileDir)
		}
	}
	if adapter.config != nil {
		config = append(config, adapter.config(protocol, relay.URL(), cfg.flags)...)
	}
	return &modelConnection{
		name: name, adapter: adapter, relay: relay, configDir: configDir, config: config, removeDir: removeDir, stepLog: stepLog,
	}, nil
}

// flags returns the options of the attempt that point its CLI at the
// relay. flags stays as it is, since the step's later attempts read it.
func (c *modelConnection) flags(flags map[string]any) map[string]any {
	if c.adapter.relayFlags == nil {
		return flags
	}
	flags = maps.Clone(flags)
	c.adapter.relayFlags(flags, c.relay.URL())
	return flags
}

// environ returns env with the relay as the CLI's only route and
// credential, and the attempt's config directory and config.
func (c *modelConnection) environ(env []string) []string {
	return append(c.adapter.environ(env, c.relay.URL(), c.relay.Secret(), c.configDir), c.config...)
}

// writeConfigFile writes the config file of adapter, which the CLI can read
// and cannot write, and returns its folder with the func that removes what
// it made. With configFileEnv, the folder is a new folder of step that the
// CLI cannot write: the restricted user of an isolated step owns configDir,
// and a process that an earlier attempt left can still replace a file
// there. Without it, the file goes in configDir.
func writeConfigFile(step *untrusted.Step, configDir string, adapter cliAdapter, protocol connection.Protocol, baseURL string, flags map[string]any) (string, func() error, error) {
	dir, remove := configDir, func() error { return nil }
	if adapter.configFileEnv != "" {
		var err error
		if dir, remove, err = step.ReadOnlyDir(adapter.configDirPrefix); err != nil {
			return "", nil, err
		}
	}
	name, content := adapter.configFile(protocol, baseURL, flags)
	path := filepath.Join(dir, name)
	if err := writeNewFile(path, content); err != nil {
		_ = remove()
		return "", nil, err
	}
	if err := step.ShareReadOnly(path); err != nil {
		_ = remove()
		return "", nil, err
	}
	return dir, remove, nil
}

// writeNewFile writes content to a new file at path with the mode 0600. An
// entry that is already at path, such as a link that the restricted user
// made in its own folder, fails the write rather than take it.
func writeNewFile(path string, content []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // a path of the attempt's own folders
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	return errors.Join(err, file.Close())
}

// claudeEnvironment returns env with the relay as the only route and
// credential of claude, routing that no settings file overrides, and
// configDir as its config directory.
func claudeEnvironment(env []string, baseURL, secret, configDir string) []string {
	env = slices.DeleteFunc(relayEnvironment(env, baseURL, secret), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(key, claudeConfigDirEnv) || strings.EqualFold(key, claudeHostRoutingEnv)
	})
	return append(env, claudeConfigDirEnv+"="+configDir, claudeHostRoutingEnv+"=1")
}

// failed returns err of the attempt with the connection and the reason that
// the gateway gave the attempt's latest request. The CLI has exited, so the
// relay closes first, which settles the reason of each open request.
func (c *modelConnection) failed(err error) error {
	_ = c.relay.Close()
	if reason := c.relay.Failure(); reason != nil {
		return fmt.Errorf("connection %q: %w: %w", c.name, reason, err)
	}
	return fmt.Errorf("connection %q: %w", c.name, err)
}

// close stops the relay and removes the config directory. A directory
// that stays is named in the step log.
func (c *modelConnection) close(ctx context.Context) {
	if err := c.relay.Close(); err != nil {
		logger.Warn(ctx, "Model relay did not close", tag.Error(err))
	}
	if err := c.removeDir(); err != nil {
		_, _ = fmt.Fprintf(c.stepLog, "harness: the config directory %s of the CLI was not removed: %v\n", c.configDir, err)
	}
}

// lockedWriter serializes the writes of several goroutines to w.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// relayEnvironment returns the environment of the CLI for an attempt with a
// relay: the base URL of the relay, the relay secret as the placeholder key, and
// NO_PROXY with 127.0.0.1 and localhost added, so that a proxy of the deployment
// never gets a request for the relay. It drops each variable of the environment
// that can give the CLI another route or another credential: the names that
// start with ANTHROPIC_ or CLAUDE_CODE_USE_, and CLAUDE_CODE_OAUTH_TOKEN, in
// any letter case, as Windows reads them. The step gets no model route of
// the egress proxy.
func relayEnvironment(env []string, baseURL, secret string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_CODE_USE_") || key == "CLAUDE_CODE_OAUTH_TOKEN" {
			continue
		}
		out = append(out, entry)
	}
	out = loopbackNoProxy(out)
	return append(out,
		"ANTHROPIC_BASE_URL="+baseURL,
		"ANTHROPIC_API_KEY="+secret,
	)
}

// loopbackNoProxy adds 127.0.0.1 and localhost to NO_PROXY and no_proxy, so that a
// proxy of the deployment never gets a request for the relay. It keeps the
// hosts of NO_PROXY in any letter case, as Windows reads it.
func loopbackNoProxy(env []string) []string {
	var noProxy []string
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "NO_PROXY") {
			out = append(out, entry)
			continue
		}
		for item := range strings.SplitSeq(value, ",") {
			if item = strings.TrimSpace(item); item != "" {
				noProxy = append(noProxy, item)
			}
		}
	}
	for _, local := range []string{"127.0.0.1", "localhost"} {
		if !slices.Contains(noProxy, local) {
			noProxy = append(noProxy, local)
		}
	}
	list := strings.Join(noProxy, ",")
	return append(out, "NO_PROXY="+list, "no_proxy="+list)
}
