// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/intake"
)

// WithAdmission makes the API refuse every request that would admit a run
// while gate refuses admission.
func WithAdmission(gate *intake.Gate) APIOption {
	return func(a *API) {
		a.admission = gate
	}
}

// requireAdmission refuses a request that would admit a run, such as a
// start, an enqueue, a retry, or a webhook trigger, with 503 while the
// service admits none.
func (a *API) requireAdmission() error {
	reason, closed := a.admission.Closed()
	if !closed {
		return nil
	}
	return &Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeAdmissionClosed,
		Message:    reason,
	}
}
