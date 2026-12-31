// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"strings"
	"time"

	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// Keys of the fields of a wait, on a step and in defaults (Spec 119).
const (
	waitForKey        = "wait_for"
	waitTimeoutSecKey = "wait_timeout_sec"
	onWaitTimeoutKey  = "on_wait_timeout"
)

// waitForNone is the wait_for that waits for nothing. It turns off the
// wait_for of defaults.
const waitForNone = "none"

// handlerWaitLimit is the longest wait of a handler without wait_timeout_sec,
// so that a handler does not keep a run from ending for days.
const handlerWaitLimit = time.Hour

// waitFields are the fields of a wait as written, on a step or in defaults.
// A field that is not written is nil.
type waitFields struct {
	waitFor        any
	waitTimeoutSec any
	onWaitTimeout  any
}

// parsedWait is what the written fields of a wait mean.
type parsedWait struct {
	// conditions is empty when wait_for is none or not written.
	conditions []string
	timeout    time.Duration
	onTimeout  ir.WaitTimeoutMode
}

// waitFields returns the fields of a wait in d, which can be nil.
func (d *defaults) waitFields() waitFields {
	if d == nil {
		return waitFields{}
	}
	return waitFields{waitFor: d.WaitFor, waitTimeoutSec: d.WaitTimeoutSec, onWaitTimeout: d.OnWaitTimeout}
}

// buildStepWaitFor builds what the step waits for before each attempt. Each
// field of the wait that the step does not set comes from defaults. A step
// that cannot wait ignores defaults.
func buildStepWaitFor(ctx stepBuildContext, s *step) (*ir.WaitFor, error) {
	own := waitFields{waitFor: s.WaitFor, waitTimeoutSec: s.WaitTimeoutSec, onWaitTimeout: s.OnWaitTimeout}
	switch {
	case strings.TrimSpace(s.Action) == humanTaskAction:
		// It waits for a person. Its action rejects the fields that it sets.
		return nil, nil
	case strings.TrimSpace(s.Call) != "" && s.Nodes != nil:
		if keys := own.keys(); len(keys) > 0 {
			return nil, ir.NewValidationError(keys[0], nil,
				errors.New("a dag.run step with nodes runs another DAG on each node; put wait_for on the steps of the called DAG"))
		}
		return nil, nil
	}

	fields := own.orDefaults(s.stepDefaults.waitFields())
	// The fields of defaults were checked with defaults, so an error is
	// about a field of the step.
	wait, err := fields.parse("")
	if err != nil {
		return nil, err
	}
	if len(wait.conditions) == 0 {
		// A field that the step takes from defaults is meant for the steps
		// that wait, so only the step's own fields need a wait_for.
		for _, key := range own.keys() {
			if key != waitForKey {
				return nil, ir.NewValidationError(key, nil, errors.New("needs wait_for"))
			}
		}
		return nil, nil
	}

	timeout := wait.timeout
	if timeout == 0 && ctx.handler {
		timeout = handlerWaitLimit
	}
	// A wait without limit never reaches its time, so on_wait_timeout would
	// not act. One that the step takes from defaults counts only when nothing
	// sets wait_timeout_sec, so that a 0 can still remove the limit.
	if timeout == 0 && (own.onWaitTimeout != nil || fields.onWaitTimeout != nil && fields.waitTimeoutSec == nil) {
		return nil, ir.NewValidationError(onWaitTimeoutKey, nil, errors.New("needs wait_timeout_sec"))
	}
	onTimeout := wait.onTimeout
	if onTimeout == "" {
		onTimeout = ir.WaitTimeoutFail
	}
	return &ir.WaitFor{
		Conditions: wait.conditions,
		Timeout:    timeout,
		OnTimeout:  onTimeout,
		TimeoutSet: fields.waitTimeoutSec != nil,
	}, nil
}

// handlerSetsWait reports whether d sets a field of the wait on its handler
// name, none included.
func (d *dag) handlerSetsWait(name ir.HandlerType) bool {
	raw := d.rawHandler(name)
	for _, key := range []string{waitForKey, waitTimeoutSecKey, onWaitTimeoutKey} {
		if _, ok := raw[key]; ok {
			return true
		}
	}
	return false
}

// keys returns the keys of the fields that are set.
func (f waitFields) keys() []string {
	var keys []string
	if f.waitFor != nil {
		keys = append(keys, waitForKey)
	}
	if f.waitTimeoutSec != nil {
		keys = append(keys, waitTimeoutSecKey)
	}
	if f.onWaitTimeout != nil {
		keys = append(keys, onWaitTimeoutKey)
	}
	return keys
}

// orDefaults returns f with each field that it does not set taken from d.
func (f waitFields) orDefaults(d waitFields) waitFields {
	if f.waitFor == nil {
		f.waitFor = d.waitFor
	}
	if f.waitTimeoutSec == nil {
		f.waitTimeoutSec = d.waitTimeoutSec
	}
	if f.onWaitTimeout == nil {
		f.onWaitTimeout = d.onWaitTimeout
	}
	return f
}

// parse checks the fields that are set. An error names its field with prefix
// before it, such as defaults.
func (f waitFields) parse(prefix string) (parsedWait, error) {
	var wait parsedWait
	if f.waitFor != nil {
		conditions, err := parseWaitConditions(prefix+waitForKey, f.waitFor)
		if err != nil {
			return wait, err
		}
		wait.conditions = conditions
	}
	if f.waitTimeoutSec != nil {
		seconds, ok := asInt(f.waitTimeoutSec)
		if !ok || seconds < 0 {
			return wait, ir.NewValidationError(prefix+waitTimeoutSecKey, f.waitTimeoutSec,
				errors.New("must be a whole number of seconds, or 0 for no limit"))
		}
		timeout, err := ir.DurationFromSeconds(int64(seconds))
		if err != nil {
			return wait, ir.NewValidationError(prefix+waitTimeoutSecKey, f.waitTimeoutSec, err)
		}
		wait.timeout = timeout
	}
	if f.onWaitTimeout != nil {
		mode, _ := f.onWaitTimeout.(string)
		switch ir.WaitTimeoutMode(mode) {
		case ir.WaitTimeoutFail, ir.WaitTimeoutSkip:
			wait.onTimeout = ir.WaitTimeoutMode(mode)
		default:
			return wait, ir.NewValidationError(prefix+onWaitTimeoutKey, f.onWaitTimeout, errors.New("must be fail or skip"))
		}
	}
	return wait, nil
}

// parseWaitConditions returns the conditions of a wait_for: a text or a list
// of texts. none returns no condition. A condition with a reference is
// checked once the reference resolves. An error leaves the condition out,
// since a URL can hold a token.
func parseWaitConditions(field string, value any) ([]string, error) {
	var conditions []string
	switch v := value.(type) {
	case string:
		conditions = []string{v}
	case []any:
		if len(v) == 0 {
			return nil, ir.NewValidationError(field, nil, errors.New("names nothing to wait for; use none to turn off the default"))
		}
		for _, item := range v {
			text, ok := item.(string)
			if !ok {
				return nil, errWaitForNotText(field)
			}
			conditions = append(conditions, text)
		}
	default:
		return nil, errWaitForNotText(field)
	}

	for i, condition := range conditions {
		entry := field
		if _, isList := value.([]any); isList {
			entry = fmt.Sprintf("%s[%d]", field, i)
		}
		if strings.TrimSpace(condition) == waitForNone {
			if len(conditions) > 1 {
				return nil, ir.NewValidationError(entry, nil, errors.New("cannot have none beside other conditions"))
			}
			return nil, nil
		}
		if cmnvalue.HasAnyReference(condition) {
			continue
		}
		if _, err := ir.ParseServiceURL(condition); err != nil {
			return nil, ir.NewValidationError(entry, nil, err)
		}
	}
	return conditions, nil
}

func errWaitForNotText(field string) error {
	return ir.NewValidationError(field, nil, errors.New("must be a text or a list of texts; set the longest wait with wait_timeout_sec"))
}
