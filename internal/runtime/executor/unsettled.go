// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"errors"

	"github.com/dagucloud/dagu/v3/internal/ir"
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

// Unsettler is implemented by an executor that can tell that another attempt
// could do its work twice, also when the step fails after its run, as in the
// capture of its outputs.
type Unsettler interface {
	// Unsettled reports whether every failure of the step from now on is
	// unsettled.
	Unsettled() bool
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
