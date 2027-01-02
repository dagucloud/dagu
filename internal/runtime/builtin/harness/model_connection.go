// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/aigateway"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/llm"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
)

// The lifecycle of the adapters of Spec 093 "Adapters", which every CLI
// with an adapter shares: an attempt of a CLI on a model connection talks to
// a loopback relay of Spec 094 with the relay secret as its key, and loads
// no login and no settings but those of an empty config directory of its
// own.

// errNoModelGateway refuses a model connection in a run without the model
// gateway, so the CLI never falls back to its own sign-in.
var errNoModelGateway = errors.New("this run has no model gateway, which a model connection needs")

// modelKey and effortKey are the keys of the model and the effort level of
// an attempt, which reach the CLI of an attempt on a model connection only
// through its route, and a CLI that agent.run drives through its command.
const (
	modelKey  = "model"
	effortKey = "effort"
)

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
		args, err := ir.HarnessArgs(attempts[use.Attempt])
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", step.Name, err)
		}
		if options := use.ConflictingArgs(args); len(options) > 0 {
			return nil, fmt.Errorf("step %q: %w", step.Name, use.ArgConflict(options[0]))
		}
		if inContainer {
			return nil, fmt.Errorf("step %q: %w", step.Name, use.ContainerConflict())
		}
		if err := use.AttemptError(attempts[use.Attempt]); err != nil {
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
// the CLI runs, never a managed server, and the connection, the model and
// the effort level are no flags, since the route of each attempt passes
// them.
func useModelConnection(cfg *providerConfig, use agentcli.ModelConnection) {
	cfg.connection = use.Name
	cfg.mode = agentcli.ManagedMode{}
	cfg.takeModel()
	cfg.model = use.Model
	delete(cfg.flags, ir.HarnessConnectionKey)
}

// takeModel moves the model and the effort level of cfg from the flags of
// the CLI to cfg, for an attempt whose adapter or driver passes them.
func (cfg *providerConfig) takeModel() {
	cfg.model, _ = cfg.flags[modelKey].(string)
	cfg.effort, _ = cfg.flags[effortKey].(string)
	delete(cfg.flags, modelKey)
	delete(cfg.flags, effortKey)
}

// modelConnection is the relay and the config directory of one attempt of
// a CLI on a model connection.
type modelConnection struct {
	name    string
	adapter *agentcli.ModelAdapter
	relay   *aigateway.Relay
	route   agentcli.Route
	// configDir is the private folder of the attempt.
	configDir string
	// config holds the variables of the CLI's config, from the adapter's
	// config.
	config []string
	// metered counts the answers whose usage the relay read.
	metered *atomic.Int64
}

// startModelConnection starts the relay of cfg, an attempt on a model
// connection, with the limit of model turns turns, or nil for none, makes
// the step's logs mask its secret, and gives the CLI the private folder of
// files, with the files of the adapter's config, as its config directory.
// The relay writes its lines to stepLog and ends with ctx.
func (e *harnessExecutor) startModelConnection(ctx context.Context, cfg providerConfig, turns *aigateway.TurnLimit, files *attemptFiles, stepLog io.Writer) (*modelConnection, error) {
	name, adapter := cfg.connection, cfg.cli.Model
	if adapter.HostCheck != nil && e.sandbox == nil {
		if err := adapter.HostCheck(); err != nil {
			return nil, fmt.Errorf("connection %q: %w", name, err)
		}
	}
	rCtx := runtime.GetDAGContext(ctx)
	conn, err := rCtx.Connections.Connection(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	protocol, err := conn.ProtocolFor(cfg.cli.Consumer())
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	// The relay meters each answer under the connection's preset: a model
	// connection, unlike the CLI, knows what serves the calls.
	meter, metered := modelusage.FromContext(ctx), new(atomic.Int64)
	relay, err := aigateway.StartRelay(ctx, protocol, func() aigateway.RelayTransport {
		return rCtx.ModelGateway.Transport(e.step.Name, conn, protocol, stepLog)
	}, stepLog, turns, func(model string, usage llm.Usage) {
		metered.Add(1)
		meter.RecordLLMUsage(llm.UsageRecord{Provider: conn.Model.Preset, Model: cmp.Or(model, cfg.model), Usage: usage})
	})
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	if e.maskSecrets != nil {
		e.maskSecrets(relay.Secret())
	}
	configDir, err := files.Home()
	if err != nil {
		_ = relay.Close()
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	route := agentcli.Route{
		Protocol: protocol, BaseURL: relay.URL(), Model: cfg.model, Effort: cfg.effort, Sandboxed: e.sandbox != nil,
	}
	if adapter.Files != nil {
		contents := adapter.Files(route)
		for _, fileName := range slices.Sorted(maps.Keys(contents)) {
			if _, err := files.Private(fileName, contents[fileName]); err != nil {
				_ = relay.Close()
				return nil, fmt.Errorf("connection %q: write the config of the CLI: %w", name, err)
			}
		}
	}
	var config []string
	if adapter.Config != nil {
		config = append(config, adapter.Config(route)...)
	}
	return &modelConnection{
		name: name, adapter: adapter, relay: relay, route: route, configDir: configDir, config: config, metered: metered,
	}, nil
}

// attempt returns the options and the arguments of cfg with those that the
// adapter sets for the route of the attempt. cfg stays as it is, since the
// step's later attempts read it.
func (c *modelConnection) attempt(cfg providerConfig) agentcli.Attempt {
	attempt := agentcli.Attempt{Options: maps.Clone(cfg.flags), Args: slices.Clone(cfg.args)}
	if attempt.Options == nil {
		attempt.Options = map[string]any{}
	}
	if c.adapter.Use != nil {
		c.adapter.Use(&attempt, c.route)
	}
	return attempt
}

// environ returns env with the relay as the CLI's only route and
// credential, and the attempt's config directory and config.
func (c *modelConnection) environ(env []string) []string {
	return append(c.adapter.Environ(env, c.route, c.relay.Secret(), c.configDir), c.config...)
}

// settle closes the relay of an attempt whose CLI has exited, which settles
// the reason of each open request, and returns the reason that the gateway
// gave the attempt's latest request, or nil.
func (c *modelConnection) settle() error {
	_ = c.relay.Close()
	return c.relay.Failure()
}

// meteredUsage reports whether the relay of c read the usage of an answer.
// An attempt without a connection, a nil c, has no relay.
func (c *modelConnection) meteredUsage() bool {
	return c != nil && c.metered.Load() > 0
}

// failed returns err, the error of the attempt, with the connection and
// reason, what settle returned.
func (c *modelConnection) failed(err, reason error) error {
	if reason != nil {
		return fmt.Errorf("connection %q: %w: %w", c.name, reason, err)
	}
	return fmt.Errorf("connection %q: %w", c.name, err)
}

// close stops the relay.
func (c *modelConnection) close(ctx context.Context) {
	if err := c.relay.Close(); err != nil {
		logger.Warn(ctx, "Model relay did not close", tag.Error(err))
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
