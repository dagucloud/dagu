// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package subflow

import "time"

// WithUnavailableLimit sets how long a wait keeps going while no coordinator
// can serve it.
func WithUnavailableLimit(limit time.Duration) Option {
	return func(r *Runner) {
		r.unavailableLimit = limit
	}
}
