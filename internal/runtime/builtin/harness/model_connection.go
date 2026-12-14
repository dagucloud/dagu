// Copyright The Dagu Authors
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
	"sync"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// The lifecycle of the adapters of Spec 093 "Adapters", which every CLI
// with an adapter shares: an attempt of a CLI on a model connection talks to
// a loopback relay of Spec 094 with the relay secret as its key, and loads
// no login and no settings but those of an empty config directory of its
// own.

// errNoModelGateway refuses a model connection in a run without the model
// gateway, so the CLI never falls back to its own sign-in.
var errNoModelGateway = errors.New("this run has no model gateway, which a model connection needs")

// checkModelConnections returns the model connections that the attempts of
// step use, llm.connection included under ai.require_connections. It fails the step before any CLI starts when an attempt has an
// option that conflicts with its connection, runs in a container, or has no
// model or an effort its CLI does not accept, or when the run has no model
// gateway, so that no attempt runs with the CLI's own sign-in or another
// credential.
func checkModelConnections(ctx context.Context, step ir.Step, dag *ir.DAG) ([]agentcli.ModelConnection, error) {
	var defs ir.HarnessDefinitions
	var llm *ir.LLMConfig
	inContainer := step.Container != nil
	if dag != nil {
		defs, llm = dag.Harnesses, dag.LLM
		inContainer = inContainer || dag.Container != nil
	}
	uses := agentcli.ModelConnections(step, defs, llm, config.GetConfig(ctx).AI.RequireConnections)
	if len(uses) == 0 {
		return nil, nil
	}
	attempts := ir.HarnessAttempts(step.ExecutorConfig.Config)
	for _, use := range uses {
		if keys := use.ConflictingOptions(attempts[use.Attempt]); len(keys) > 0 {
			return nil, fmt.Errorf("step %q: %w", step.Name, use.OptionConflict(keys[0]))
		}
		if inContainer {
			return nil, fmt.Errorf("step %q: %w", step.Name, use.ContainerConflict())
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

// useModelConnection sets cfg, the attempt of use, on its model connection:
// connection is no flag, the CLI runs, never a managed server, and the
// adapter sets the options of the connection.
func useModelConnection(cfg *providerConfig, use agentcli.ModelConnection) {
	cfg.connection = use.Name
	cfg.managed, cfg.required, cfg.modeReason = false, false, ""
	delete(cfg.flags, ir.HarnessConnectionKey)
	attempt := agentcli.Attempt{Options: cfg.flags, Args: cfg.args}
	cfg.cli.Model.Use(&attempt, use.Model)
	cfg.args = attempt.Args
}

// modelConnection is the relay and the config directory of one attempt of
// a CLI on a model connection.
type modelConnection struct {
	name      string
	adapter   *agentcli.ModelAdapter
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
// connection, with the limit of model turns turns, or nil for none, makes
// the step's logs mask its secret, and makes the attempt's empty config
// directory. The relay ends with ctx.
func (e *harnessExecutor) startModelConnection(ctx context.Context, cfg providerConfig, turns *aigateway.TurnLimit) (*modelConnection, error) {
	name, adapter := cfg.connection, cfg.cli.Model
	rCtx := runtime.GetDAGContext(ctx)
	conn, err := rCtx.Connections.Connection(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	protocol, err := conn.ProtocolFor(cfg.cli.Consumer())
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	stepLog := &lockedWriter{w: e.stderrWriter()}
	relay, err := aigateway.StartRelay(ctx, protocol, func() aigateway.RelayTransport {
		return rCtx.ModelGateway.Transport(e.step.Name, conn, protocol, stepLog)
	}, stepLog, turns)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	if e.maskSecrets != nil {
		e.maskSecrets(relay.Secret())
	}
	agentStep := sandbox.FromContext(ctx)
	configDirPrefix := "dagu-" + cfg.cli.Name + "-"
	configDir, removeDir, err := agentStep.TempDir(configDirPrefix)
	if err != nil {
		_ = relay.Close()
		return nil, fmt.Errorf("connection %q: make the config directory of the CLI: %w", name, err)
	}
	var config []string
	if adapter.File != nil {
		fileDir, removeFileDir, err := writeConfigFile(agentStep, configDirPrefix, adapter.File, protocol, relay.URL(), cfg.flags)
		if err != nil {
			_ = relay.Close()
			_ = removeDir()
			return nil, fmt.Errorf("connection %q: write the config of the CLI: %w", name, err)
		}
		removeConfigDir := removeDir
		removeDir = func() error { return errors.Join(removeConfigDir(), removeFileDir()) }
		config = append(config, adapter.File.Env+"="+fileDir)
	}
	if adapter.Config != nil {
		config = append(config, adapter.Config(protocol, relay.URL(), cfg.flags)...)
	}
	return &modelConnection{
		name: name, adapter: adapter, relay: relay, configDir: configDir, config: config, removeDir: removeDir, stepLog: stepLog,
	}, nil
}

// flags returns the options of the attempt that point its CLI at the
// relay. flags stays as it is, since the step's later attempts read it.
func (c *modelConnection) flags(flags map[string]any) map[string]any {
	if c.adapter.RelayOptions == nil {
		return flags
	}
	flags = maps.Clone(flags)
	c.adapter.RelayOptions(flags, c.relay.URL())
	return flags
}

// environ returns env with the relay as the CLI's only route and
// credential, and the attempt's config directory and config.
func (c *modelConnection) environ(env []string) []string {
	return append(c.adapter.Environ(env, c.relay.URL(), c.relay.Secret(), c.configDir), c.config...)
}

// writeConfigFile writes file in a new folder of step, named with prefix,
// that the CLI can read and cannot write, and returns the folder with the
// func that removes it. The restricted user of an isolated step owns the
// config directory, and a process that an earlier attempt left can still
// replace it, so the file never goes there.
func writeConfigFile(step *sandbox.Step, prefix string, file *agentcli.ConfigFile, protocol connection.Protocol, baseURL string, flags map[string]any) (string, func() error, error) {
	dir, remove, err := step.ReadOnlyDir(prefix)
	if err != nil {
		return "", nil, err
	}
	name, content := file.Content(protocol, baseURL, flags)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		_ = remove()
		return "", nil, err
	}
	if err := step.ShareReadOnly(path); err != nil {
		_ = remove()
		return "", nil, err
	}
	return dir, remove, nil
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
