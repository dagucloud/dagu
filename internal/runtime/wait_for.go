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
var errWaitTimeout = errors.New("the wait reached its longest time")

// waitTimeoutError is the error of a wait that reached its longest time. It
// matches errWaitTimeout, and its text is the one that the step shows.
type waitTimeoutError string

func (e waitTimeoutError) Error() string { return string(e) }

func (waitTimeoutError) Is(target error) bool { return target == errWaitTimeout }

// waitTexts are what a wait says of a condition, by its kind, once the wait
// ends: unmet when the condition was not met in time, and met when it was.
var waitTexts = map[ir.WaitKind]struct{ unmet, met string }{
	ir.WaitInternet: {unmet: "was not reachable", met: "is reachable"},
	ir.WaitService:  {unmet: "was not available", met: "answered"},
	ir.WaitFile:     {unmet: "did not exist", met: "exists"},
}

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
	// stopped is closed once the run is stopped. A handler has none, since a
	// stop does not end it.
	stopped <-chan struct{}
	// report saves the state of the node when it changes.
	report func()
}

// waitForConditions waits until all conditions in the wait_for of the node's
// step are met (Spec 119). It returns at once for a step without wait_for, for
// a command step with nodes, which waits in the child run of each node, and in
// a run that skips waits. It returns ctx.Err() when ctx ends or the run is
// stopped, and an error that matches errWaitTimeout once the wait reaches its
// longest time.
func waitForConditions(ctx context.Context, node *Node, hooks waitHooks) error {
	step := node.Step()
	if step.WaitFor == nil || runsOnEachNode(step) || skipsWaits(ctx) || preRunAbortErr(ctx, node) != nil {
		return nil
	}
	conditions, err := resolveWaitConditions(ctx, node)
	if err != nil {
		return err
	}
	defer closeConditions(conditions)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if hooks.stopped != nil {
		go func() {
			select {
			case <-hooks.stopped:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	checkCtx := ctx
	if step.WaitFor.Timeout > 0 {
		var cancelTimeout context.CancelFunc
		checkCtx, cancelTimeout = context.WithTimeoutCause(ctx, step.WaitFor.Timeout, errWaitTimeout)
		defer cancelTimeout()
	}

	// met ends a wait whose conditions are all met. A stop requested during
	// the last check wins.
	met := func() error {
		select {
		case <-hooks.stopped:
			return context.Canceled
		default:
			return ctx.Err()
		}
	}

	since := time.Now()
	unmet, err := checkConditions(checkCtx, conditions)
	if err != nil {
		return err
	}
	if unmet == nil {
		return met()
	}
	// ended tells why the wait ended before its conditions were met, with the
	// reason of the last check that the end of the wait did not cut off.
	ended := func(reason string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		text := fmt.Sprintf("wait_for: %s %s within %v", unmet.target.Name(), waitTexts[unmet.target.Kind].unmet, step.WaitFor.Timeout)
		if reason != "" {
			text += ": " + reason
		}
		return waitTimeoutError(text)
	}
	if checkCtx.Err() != nil {
		return ended("")
	}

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
			logWait(node, fmt.Sprintf("%s %s after %v", unmet.target.Name(), waitTexts[unmet.target.Kind].met, time.Since(since).Truncate(time.Second)))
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
	for _, text := range texts {
		condition, err := resolveWaitCondition(ctx, node, text)
		if err != nil {
			closeConditions(conditions)
			return nil, err
		}
		conditions = append(conditions, condition)
	}
	return conditions, nil
}

// resolveWaitCondition resolves the references in one condition of wait_for,
// and parses the result. A reference without a value fails the step, as the
// text left with it can still be a valid path that never exists. A plain
// variable without a value fails only a path, since a URL can hold a $ as
// text, and the check of a service names its host. No error repeats the
// condition, since it can hold resolved secrets.
func resolveWaitCondition(ctx context.Context, node *Node, text string) (waitCondition, error) {
	env := GetEnv(ctx)
	field := cmnvalue.WaitForField("wait_for")
	var unresolved cmnvalue.ValueReferenceNoticeCollector
	resolver := newResolver(env, cmnvalue.WithValueReferenceNotices(&unresolved), cmnvalue.RejectUnqualifiedItemFields())
	resolved, err := resolver.String(ctx, text, field)
	// An output restored masked leaves starred text in the condition.
	if readErr := maskedReadError(ctx, node); readErr != nil {
		return nil, readErr
	}
	if err != nil {
		return nil, fmt.Errorf("wait_for: failed to evaluate: %w", err)
	}
	if err := noValueError(unresolved.Notices()); err != nil {
		return nil, err
	}
	parsed, err := ir.ParseWaitCondition(resolved)
	if err != nil {
		return nil, fmt.Errorf("wait_for: %w", err)
	}
	switch parsed.Kind {
	case ir.WaitInternet:
		condition, err := newInternetCondition(ctx)
		return condition, err
	case ir.WaitService:
		return newServiceCondition(parsed.Service), nil
	default:
		// The resolver leaves a plain variable without a value, such as
		// $INBOX, as it is and reports nothing. It reads the variables of the
		// run, not of the host.
		cmnvalue.ReportUnresolvedEnvExpansionNotices(text, field, env.Scope.Except(cmnvalue.EnvSourceOS), &unresolved)
		if err := noValueError(unresolved.Notices()); err != nil {
			return nil, err
		}
		condition, err := newFileCondition(ctx, parsed.Path)
		return condition, err
	}
}

// noValueError names the first reference of notices, which has no value, or
// is nil without notices.
func noValueError(notices []cmnvalue.ValueReferenceNotice) error {
	if len(notices) == 0 {
		return nil
	}
	return fmt.Errorf("wait_for: %s has no value; give it one, or correct the reference", notices[0].Token)
}

func closeConditions(conditions []waitCondition) {
	for _, condition := range conditions {
		condition.close()
	}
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
