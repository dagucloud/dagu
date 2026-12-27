// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import "errors"

// chatWaitsError is a failure that ChatWaits marked.
type chatWaitsError struct{ err error }

func (e chatWaitsError) Error() string { return e.err.Error() }

func (e chatWaitsError) Unwrap() error { return e.err }

// ChatWaits marks err as the failure of a turn after which a chat step does
// not fail: the step shows the error and waits for the person, who decides
// what to do next (RFC 040 "When a turn fails"). Only a step that is a chat
// step takes the mark; any other step fails with err.
func ChatWaits(err error) error {
	return chatWaitsError{err: err}
}

// IsChatWaits reports whether err is, or wraps, a failure ChatWaits marked.
func IsChatWaits(err error) bool {
	_, ok := errors.AsType[chatWaitsError](err)
	return ok
}

// TurnKeeper is implemented by an executor that keeps the turn of a
// conversation before the runner has captured its outputs.
type TurnKeeper interface {
	// KeptTurnFailure returns err, a failure of the step after its turn was
	// kept, as the step takes it. The agent has seen the prompt, so the step
	// is not run again by itself.
	KeptTurnFailure(err error) error
}
