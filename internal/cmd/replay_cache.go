// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/replaycache"
	"github.com/dagucloud/dagu/v3/internal/cmn/workbook"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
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

// open returns the cache of the DAGs that the command addresses.
func (c namedReplayCache) open(ctx *Context) (*replaycache.Store, error) {
	dir, err := recordingsDir(ctx)
	if err != nil {
		return nil, err
	}
	return replaycache.New(filepath.Join(dir, c.dirName)), nil
}

// recordingsDir returns the directory of the recordings of the DAGs of the
// namespace the command addresses, or of its library DAGs when the command
// is given the file of one.
func recordingsDir(ctx *Context) (string, error) {
	return ctx.Config.RecordingsDir(ctx.namespace.Name, ctx.inLibrary())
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
