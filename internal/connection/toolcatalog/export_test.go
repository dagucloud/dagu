// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import "time"

// SetListTimeout shortens the bound of r's listings.
func SetListTimeout(r *Reader, d time.Duration) { r.listTimeout = d }
