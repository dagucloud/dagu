// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

const (
	// maxRepeatCheckOutput bounds what a failed check leaves; a longer one keeps its end.
	maxRepeatCheckOutput = 64 << 10
	// maxRepeatCheckCapture bounds the end of a check's output kept in memory
	// while it runs, leaving room for masking before the cut.
	maxRepeatCheckCapture = 1 << 20
)

// setRepeatCheck records the failed check the next execution follows, or none.
func (n *Node) setRepeatCheck(check *executor.RepeatCheck) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.repeatCheck = check
}

// repeatCheckResult returns the failed check the next execution follows.
func (n *Node) repeatCheckResult() (check executor.RepeatCheck, ok bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.repeatCheck != nil {
		check, ok = *n.repeatCheck, true
	}
	return check, ok
}

// repeatCheckFile returns the file for the output of the node's repeat check,
// in the repeat check directory beside the node's logs, or "" when the node
// has no log.
func (n *Node) repeatCheckFile() string {
	stdout := n.GetStdout()
	if stdout == "" {
		return ""
	}
	name := strings.TrimSuffix(filepath.Base(stdout), filepath.Ext(stdout)) + ".check"
	return filepath.Join(filepath.Dir(stdout), logpath.RepeatCheckDirName, name)
}

// evalUntilCheck evaluates the condition of an until repeat policy. When the
// check is not met and the step's executor reads it, it keeps the check's
// output in a file and records the failed check on the node for the next
// execution.
func (r *Runner) evalUntilCheck(ctx context.Context, shell []string, node *Node, rp ir.RepeatPolicy) error {
	c := rp.Condition
	path := node.repeatCheckFile()
	node.setRepeatCheck(nil)
	if path == "" || !node.readsRepeatCheck.Load() {
		return r.evalRepeatCondition(ctx, shell, node, c)
	}

	// The output stays in memory until it is masked, so only masked text
	// reaches the disk.
	output := executor.NewTailWriter(io.Discard, maxRepeatCheckCapture)
	checkErr := r.evalRepeatCondition(withConditionOutput(ctx, output), shell, node, c)
	if !errors.Is(checkErr, ErrConditionNotMet) {
		_ = fileutil.Remove(path)
		return checkErr
	}
	text := repeatCheckOutput([]byte(output.Tail()), checkErr, node.outputs.maskBytes)
	if err := writeRepeatCheckFile(path, text); err != nil {
		logger.Warn(ctx, "Failed to save the repeat check output", tag.Error(err))
		return checkErr
	}
	// Exactly one of Condition and Eval is set.
	node.setRepeatCheck(&executor.RepeatCheck{
		Attempt:    node.State().DoneCount + 1,
		Limit:      rp.Limit,
		Command:    strings.Join(strings.Fields(c.Condition+c.Eval), " "),
		OutputFile: path,
	})
	return checkErr
}

// writeRepeatCheckFile replaces the file at path with text, readable by the
// owner only.
func writeRepeatCheckFile(path string, text []byte) error {
	if err := fileutil.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return os.WriteFile(path, text, 0o600)
}

// repeatCheckOutput returns the text the next execution reads about a failed
// check: the end of its output, or the reason when it printed nothing, with
// secrets masked. Masking comes before the cut, so the cut cannot leave part of
// a secret.
func repeatCheckOutput(output []byte, reason error, mask func([]byte) []byte) []byte {
	if len(strings.TrimSpace(string(output))) == 0 {
		output = []byte(reason.Error() + "\n")
	}
	output = mask(output)
	if len(output) > maxRepeatCheckOutput {
		output = output[len(output)-maxRepeatCheckOutput:]
	}
	return output
}

// maskBytes masks the secrets of the step in text. A step without secrets or a
// connection has no masker, and its text stays as it is.
func (oc *OutputCoordinator) maskBytes(text []byte) []byte {
	oc.mu.Lock()
	masker := oc.masker
	oc.mu.Unlock()
	if masker == nil {
		return text
	}
	return masker.MaskBytes(text)
}
