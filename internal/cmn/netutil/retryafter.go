// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package netutil

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxRetryAfter is where a longer Retry-After saturates.
const maxRetryAfter = math.MaxInt32 * time.Second

// RetryAt returns the time that a Retry-After value names (RFC 9110,
// section 10.2.3): delay-seconds, of decimal digits alone, or an HTTP date.
// A delay past math.MaxInt32 seconds saturates there. It reports false for an
// empty or invalid value.
func RetryAt(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	if strings.Trim(value, "0123456789") == "" {
		seconds, err := strconv.ParseInt(value, 10, 64)
		delay := time.Duration(seconds) * time.Second
		if err != nil || seconds > int64(maxRetryAfter/time.Second) {
			delay = maxRetryAfter
		}
		return now.Add(delay), true
	}
	at, err := http.ParseTime(value)
	return at, err == nil
}
