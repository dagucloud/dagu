// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package browserhost

import "time"

// The fake browsers of these tests stop answering as soon as they are asked
// to close, so a hung one is given up on sooner than a real browser, which
// can take seconds to write its profile.
func init() {
	exitTimeout = 2 * time.Second
}
