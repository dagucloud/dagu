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
