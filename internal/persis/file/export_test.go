// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import "time"

// SetOpenRetryForTest sets the first wait before c opens failed stores
// again; each later wait doubles. It must be called before Run.
func (c *ProjectStoreCache) SetOpenRetryForTest(wait time.Duration) {
	c.retryMin = wait
}
