// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import "errors"

// unsettledError is the failure of an attempt that may have changed
// something it could not confirm.
type unsettledError struct{ err error }

func (e unsettledError) Error() string { return e.err.Error() }

func (e unsettledError) Unwrap() error { return e.err }

// Unsettled marks err as the failure of an attempt that may have changed
// something outside Dagu without learning whether it did, so that running
// the step again could make the change twice. A step that fails with it is
// not retried, whatever its retry policy.
func Unsettled(err error) error {
	return unsettledError{err: err}
}

// IsUnsettled reports whether err is, or wraps, a failure Unsettled marked.
func IsUnsettled(err error) bool {
	_, ok := errors.AsType[unsettledError](err)
	return ok
}
