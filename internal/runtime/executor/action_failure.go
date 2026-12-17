// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"errors"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

type actionFailure struct {
	err    error
	source ir.ActionFailureSource
}

func (e *actionFailure) Error() string { return e.err.Error() }
func (e *actionFailure) Unwrap() error { return e.err }

// WithActionFailureSource annotates an error without changing its message.
func WithActionFailureSource(err error, source ir.ActionFailureSource) error {
	if err == nil || source == "" {
		return err
	}
	return &actionFailure{err: err, source: source}
}

// ActionFailureSource returns the source as seen by the calling action.
func ActionFailureSource(err error) ir.ActionFailureSource {
	if failure, ok := errors.AsType[*actionFailure](err); ok {
		return failure.source
	}
	return ""
}
