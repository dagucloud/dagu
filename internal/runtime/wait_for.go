// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// waitCheckInterval is the pause after a round of checks that found a condition
// not met, before the next round. Tests shorten it.
var waitCheckInterval = 5 * time.Second

// waitCheckTimeout is the longest time of one check, as the default
// request_timeout of wait.http.
const waitCheckTimeout = 10 * time.Second

// errWaitTimeout marks a wait that reached the longest time of its step. The
// step fails and is not retried.
var errWaitTimeout = errors.New("the service did not answer in time")

// waitCondition is one entry of the wait_for of a step, with its references
// resolved.
type waitCondition interface {
	// target tells what the condition is about, without since.
	target() ir.StepWait
	// check looks once. It returns why the condition is not met, or "" when it
	// is. An error ends the wait and fails the step.
	check(ctx context.Context) (reason string, err error)
	// close releases what the checks hold.
	close()
}

// unmetCondition is a condition that a round of checks found not met.
type unmetCondition struct {
	index  int // its place in the list
	target ir.StepWait
	reason string
}

// waitHooks is what the runner gives the wait of a node.
type waitHooks struct {
	// stopped is closed once the run is stopped, which aborts the step. A
	// handler has none, since a stop does not end it.
	stopped <-chan struct{}
	// report saves the state of the node when it changes.
	report func()
	// waited is called once the wait is over, whatever ended it.
	waited func()
}

// waitForConditions waits until all conditions in the wait_for of the node's
// step are met (Spec 119). It returns at once for a step without wait_for, for
// a command step with nodes, which waits in the child run of each node, and in
// a run that skips waits. When ctx ends or hooks.stopped is closed, it returns
// an error that wraps errNodeExecutionAborted and the cause. When the wait
// reaches its longest time, or a stop ends the wait of a handler, it returns an
// error that wraps errWaitTimeout.
func waitForConditions(ctx context.Context, node *Node, hooks waitHooks) error {
	step := node.Step()
	if step.WaitFor == nil || runsOnEachNode(step) || skipsWaits(ctx) || preRunAbortErr(ctx, node) != nil {
		return nil
	}
	if hooks.waited != nil {
		defer hooks.waited()
	}
	conditions, err := resolveWaitConditions(ctx, node)
	if err != nil {
		return err
	}
	defer func() {
		for _, condition := range conditions {
			condition.close()
		}
	}()

	ctx, cancel := withStop(ctx, hooks.stopped)
	defer cancel()
	checkCtx := ctx
	if step.WaitFor.Timeout > 0 {
		var cancelTimeout context.CancelFunc
		checkCtx, cancelTimeout = context.WithTimeoutCause(ctx, step.WaitFor.Timeout, errWaitTimeout)
		defer cancelTimeout()
	}

	// aborted is the error of a wait that the end of the run cut off. No
	// attempt ran, so the step's own timeout had no part in it.
	aborted := func(cause error) error {
		return fmt.Errorf("%w: %w", errNodeExecutionAborted, cause)
	}
	// met ends a wait whose conditions are all met. A stop requested during
	// the last check wins.
	met := func() error {
		if isClosed(hooks.stopped) {
			return aborted(context.Canceled)
		}
		if err := ctx.Err(); err != nil {
			return aborted(err)
		}
		return nil
	}

	since := time.Now()
	unmet, err := checkConditions(checkCtx, conditions)
	if err != nil {
		return err
	}
	if unmet == nil {
		return met()
	}
	// A stop of the run ends the wait of a handler as its longest time does,
	// once its first round is over, so that a handler whose conditions are met
	// still runs.
	env, _ := LookupEnv(ctx)
	runStopped := env.handlerStopped
	// ended tells why the wait ended before its conditions were met, with the
	// reason of the last check that the end of the wait did not cut off.
	ended := func(reason string) error {
		if err := ctx.Err(); err != nil {
			return aborted(err)
		}
		limit := fmt.Sprintf("within %v", step.WaitFor.Timeout)
		if isClosed(runStopped) {
			limit = "when the run was stopped"
		}
		text := fmt.Sprintf("wait_for: %s did not answer %s", unmet.target.Name(), limit)
		if reason != "" {
			text += ": " + reason
		}
		return fmt.Errorf("%s: %w", text, errWaitTimeout)
	}
	if checkCtx.Err() != nil {
		return ended("")
	}
	if isClosed(runStopped) {
		return ended(unmet.reason)
	}
	checkCtx, endWait := withStop(checkCtx, runStopped)
	defer endWait()

	show := func() {
		wait := unmet.target
		wait.Since = stringutil.FormatTime(since)
		node.setWaitingFor(&wait)
		hooks.saveState()
	}
	show()
	defer func() {
		node.setWaitingFor(nil)
		hooks.saveState()
	}()
	logWait(node, fmt.Sprintf("waiting for %s: %s", unmet.target.Name(), unmet.reason))

	timer := time.NewTimer(waitCheckInterval)
	defer timer.Stop()
	for {
		select {
		case <-checkCtx.Done():
			return ended(unmet.reason)
		case <-timer.C:
		}
		latest, err := checkConditions(checkCtx, conditions)
		switch {
		case err != nil:
			return err
		case latest == nil:
			if err := met(); err != nil {
				return err
			}
			logWait(node, fmt.Sprintf("%s answered after %v", unmet.target.Name(), time.Since(since).Truncate(time.Second)))
			return nil
		case checkCtx.Err() != nil:
			// A check that the end of the wait cut off says nothing of its
			// condition, only that those before it are met.
			if latest.index > unmet.index {
				unmet = latest
				return ended("")
			}
			return ended(unmet.reason)
		case *latest != *unmet:
			moved := latest.index != unmet.index
			unmet = latest
			if moved {
				show()
			}
			logWait(node, fmt.Sprintf("waiting for %s: %s", unmet.target.Name(), unmet.reason))
		}
		timer.Reset(waitCheckInterval)
	}
}

// checkConditions checks the conditions in their order. It returns the first
// one that is not met, or nil when all are.
func checkConditions(ctx context.Context, conditions []waitCondition) (*unmetCondition, error) {
	for i, condition := range conditions {
		reason, err := condition.check(ctx)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			return &unmetCondition{index: i, target: condition.target(), reason: reason}, nil
		}
	}
	return nil, nil
}

// resolveWaitConditions resolves the references in the wait_for of the node's
// step, and parses the results.
func resolveWaitConditions(ctx context.Context, node *Node) ([]waitCondition, error) {
	texts := node.Step().WaitFor.Conditions
	conditions := make([]waitCondition, 0, len(texts))
	for i, text := range texts {
		// An error names the entry of a list, as validation does.
		field := "wait_for"
		if len(texts) > 1 {
			field = fmt.Sprintf("wait_for[%d]", i)
		}
		resolved, err := resolveRuntimeString(ctx, text, cmnvalue.WorkflowField(field))
		// An output restored masked leaves starred text in the condition.
		if readErr := maskedReadError(ctx, node); readErr != nil {
			return nil, readErr
		}
		if err != nil {
			return nil, fmt.Errorf("%s: failed to evaluate url: %w", field, err)
		}
		address, err := ir.ParseServiceURL(resolved)
		if err != nil {
			hint := ""
			if cmnvalue.HasAnyReference(text) {
				// The value is left out, as it may hold resolved secrets.
				hint = " (value holds an unresolved reference)"
			}
			return nil, fmt.Errorf("%s: url %w%s", field, err, hint)
		}
		conditions = append(conditions, newServiceCondition(address))
	}
	return conditions, nil
}

// withStop returns a copy of ctx that also ends once stopped is closed.
func withStop(ctx context.Context, stopped <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	if stopped != nil {
		go func() {
			select {
			case <-stopped:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	return ctx, cancel
}

// isClosed reports whether ch is closed. A nil ch never is.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// waitSkipped reports whether err ends a wait of the node's step that reached
// its longest time with on_wait_timeout: skip.
func waitSkipped(node *Node, err error) bool {
	return errors.Is(err, errWaitTimeout) && node.Step().WaitFor.OnTimeout == ir.WaitTimeoutSkip
}

func (h waitHooks) saveState() {
	if h.report != nil {
		h.report()
	}
}

// logWait writes msg to the step's standard error, readable at once: the log
// is flushed on its own only while a command runs. msg names no more of a
// service than its host and port, since its URL can hold a token.
func logWait(node *Node, msg string) {
	_ = node.outputs.writeStderr("wait_for: " + msg + "\n")
	_ = node.outputs.flushWriters()
}
