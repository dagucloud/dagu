// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/replaycache"
	"github.com/dagucloud/dagu/v3/internal/cmn/workbook"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	filedag "github.com/dagucloud/dagu/v3/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/service/worker"
	"github.com/spf13/cobra"
)

// namedReplayCache is the replay cache of one step type, such as browser.
type namedReplayCache struct {
	kind string
	// dirName is the step type's directory among the recordings.
	dirName string
}

var (
	browserReplayCache  = namedReplayCache{kind: browserhost.AgentProvider, dirName: browserhost.DataDirName}
	computerReplayCache = namedReplayCache{kind: computerhost.AgentProvider, dirName: computerhost.DataDirName}
	xlsxReplayCache     = namedReplayCache{kind: xlsxCacheKind, dirName: workbook.DataDirName}
	// replayCaches lists the replay caches of every step type that records
	// actions.
	replayCaches = []namedReplayCache{browserReplayCache, computerReplayCache, xlsxReplayCache}
)

// findsRemoteRecordings reports whether commandName names a command of the
// recordings of steps that finds its namespace with recordingsNamespace, and
// so also takes one that the registry of this host does not hold.
func findsRemoteRecordings(commandName string) bool {
	switch commandName {
	case "browser cache clear", "browser writes list", "browser writes approve", "browser writes revoke",
		"browser session export", "computer cache clear", "computer cache show", "xlsx cache clear":
		return true
	default:
		return false
	}
}

// recordingsNamespace returns the namespace that a command of
// findsRemoteRecordings addresses, as addressedNamespace finds it. --namespace
// or DAGU_NAMESPACE may also give the name or the ID of a namespace that the
// registry of this host does not hold, whose runs on a worker here keep
// recordings: the command then addresses those recordings, and the default
// namespace's DAGs. An ID comes before a name, and a name that more than one
// such namespace has is refused.
func recordingsNamespace(ctx context.Context, cmd *cobra.Command, cfg *config.Config, owners *filedag.Owners) (namespace.Namespace, *worker.RemoteNamespace, error) {
	name := namedNamespace(cmd)
	if name == "" {
		p, err := addressedNamespace(ctx, cmd, cfg, owners)
		return p, nil, err
	}
	p, err := registeredNamespace(ctx, namespaceregistry.New(cfg.Paths.DataDir), name)
	if !errors.Is(err, namespace.ErrNotFound) {
		return p, nil, err
	}
	remote, err := worker.RemoteNamespaces(cfg.Paths.DataDir)
	if err != nil {
		return namespace.Namespace{}, nil, err
	}
	if i := slices.IndexFunc(remote, func(ns worker.RemoteNamespace) bool { return ns.ID == name }); i >= 0 {
		return defaultNamespace(), &remote[i], nil
	}
	named := slices.DeleteFunc(remote, func(ns worker.RemoteNamespace) bool { return !strings.EqualFold(ns.Name, name) })
	switch len(named) {
	case 0:
		return namespace.Namespace{}, nil, unknownNamespaceError(cmd, name)
	case 1:
		return defaultNamespace(), &named[0], nil
	}
	ids := make([]string, len(named))
	for i, ns := range named {
		ids[i] = ns.ID
	}
	_, source := namespaceSource(cmd)
	return namespace.Namespace{}, nil, fmt.Errorf("namespace %q, which %s names, is the name of more than one namespace whose runs on workers keep recordings on this host, with the IDs %s; %s takes the ID of the one meant",
		name, source, strings.Join(ids, ", "), source)
}

// open returns the cache of the DAGs that the command addresses.
func (c namedReplayCache) open(ctx *Context) (*replaycache.Store, error) {
	dir, err := ctx.recordingsDir(ctx.inLibrary())
	if err != nil {
		return nil, err
	}
	return replaycache.New(filepath.Join(dir, c.dirName)), nil
}

// replayCacheOpFlag names one task of a step by its position in with.do,
// counted from 1 as the run log and the timeline do.
var replayCacheOpFlag = commandLineFlag{
	name:  "op",
	usage: "With --step: forget only the task at this position in with.do, counted from 1",
}

// clearReplayCacheOp forgets the recording of one task of a step, so the
// next run asks the model for that task and replays the rest.
func clearReplayCacheOp(ctx *Context, dagArg string, cache namedReplayCache, opArg string) error {
	dagName, err := extractDAGName(ctx, dagArg)
	if err != nil {
		return fmt.Errorf("failed to extract DAG name: %w", err)
	}
	step, err := ctx.StringParam(replayCacheStepFlag.name)
	if err != nil {
		return err
	}
	if step == "" {
		return errors.New("--op needs --step")
	}
	position, err := strconv.Atoi(opArg)
	if err != nil || position < 1 {
		return fmt.Errorf("--op must be a position in with.do from 1, not %q", opArg)
	}
	store, err := cache.open(ctx)
	if err != nil {
		return err
	}
	removed, err := store.Drop(ctx, dagName, step, func(entry json.RawMessage) bool {
		var recorded struct {
			Op int `json:"op"`
		}
		return json.Unmarshal(entry, &recorded) == nil && recorded.Op == position-1
	})
	if err != nil {
		return fmt.Errorf("failed to forget task %d of step %q of %q: %w", position, step, dagName, err)
	}
	if ctx.Quiet {
		return nil
	}
	out := ctx.Command.OutOrStdout()
	if removed == 0 {
		_, err = fmt.Fprintf(out, "No recording of task %d of step %q of DAG %q\n", position, step, dagName)
		return err
	}
	_, err = fmt.Fprintf(out, "Forgot the recording of task %d of step %q of DAG %q\n", position, step, dagName)
	return err
}

// clearReplayCache clears the recorded actions of a DAG's steps, or of the
// step named by --step, and reports what it removed.
func clearReplayCache(ctx *Context, dagArg string, cache namedReplayCache) error {
	dagName, err := extractDAGName(ctx, dagArg)
	if err != nil {
		return fmt.Errorf("failed to extract DAG name: %w", err)
	}
	step, err := ctx.StringParam(replayCacheStepFlag.name)
	if err != nil {
		return err
	}
	store, err := cache.open(ctx)
	if err != nil {
		return err
	}

	removed, err := store.Clear(dagName, step)
	if err != nil {
		return fmt.Errorf("failed to clear %s replay cache for %q: %w", cache.kind, dagName, err)
	}
	if ctx.Quiet {
		return nil
	}

	out := ctx.Command.OutOrStdout()
	if len(removed) == 0 {
		if step != "" {
			_, err = fmt.Fprintf(out, "No %s replay cache for step %q of DAG %q\n", cache.kind, step, dagName)
		} else {
			_, err = fmt.Fprintf(out, "No %s replay cache for DAG %q\n", cache.kind, dagName)
		}
		return err
	}
	for _, s := range removed {
		if _, err := fmt.Fprintf(out, "Removed %s replay cache for step %q of DAG %q\n", cache.kind, s, dagName); err != nil {
			return err
		}
	}
	return nil
}
