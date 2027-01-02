// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"errors"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// unsettledError is a failure that Unsettled marked.
type unsettledError struct{ err error }

func (e unsettledError) Error() string { return e.err.Error() }

func (e unsettledError) Unwrap() error { return e.err }

// Unsettled marks err as a failure that only a person may follow with another
// attempt: the failed one may have changed something outside Dagu without
// learning whether it did, so that running the step again could make the change
// twice, or a person rejected the child run of the step. A step that fails with
// it is not retried, whatever its retry policy.
func Unsettled(err error) error {
	return unsettledError{err: err}
}

// IsUnsettled reports whether err is, or wraps, a failure Unsettled marked.
func IsUnsettled(err error) bool {
	_, ok := errors.AsType[unsettledError](err)
	return ok
}

// UnsettledFailure marks err as unsettled when one of the child runs has an
// unsettled failure, or was rejected by a person: running the step again would
// run that child again.
func UnsettledFailure(err error, results ...*ir.RunStatus) error {
	if err == nil || IsUnsettled(err) {
		return err
	}
	for _, result := range results {
		if result != nil && (result.Unsettled || result.Status == ir.Rejected) {
			return Unsettled(err)
		}
	}
	return err
}
