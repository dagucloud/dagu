// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package stringutil

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// FormatDuration formats a duration into a human-readable string.
// It handles negative durations by prepending a "-" sign.
// Examples:
//   - 500ms -> "500ms"
//   - 1.5s -> "1.5s"
//   - 2m30s -> "2m 30s"
//   - 1h30m -> "1h 30m"
//   - -500ms -> "-500ms"
//   - -2m30s -> "-2m 30s"
func FormatDuration(d time.Duration) string {
	if d == 0 {
		return "0s"
	}

	// Handle negative durations
	if d < 0 {
		if d == math.MinInt64 {
			// -math.MinInt64 overflows int64; it differs from -math.MaxInt64 by 1ns,
			// well below the minute precision used for hour-scale durations.
			return "-" + FormatDuration(math.MaxInt64)
		}
		return "-" + FormatDuration(-d)
	}

	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	} else if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	} else if d < time.Hour {
		mins := int(d.Minutes())
		secs := int(d.Seconds()) % 60
		return fmt.Sprintf("%dm %ds", mins, secs)
	}
	hours := int(d.Hours())
	mins := int(d.Minutes()) % 60
	return fmt.Sprintf("%dh %dm", hours, mins)
}

// Match every digit and dot before "d" so ParseFloat validates the whole number.
var reDays = regexp.MustCompile(`([\d.]+)d`)

// ParseDuration extends time.ParseDuration with support for "d" (days = 24h).
// Rejects empty strings and zero/negative durations.
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration string")
	}
	var convErr error
	s = reDays.ReplaceAllStringFunc(s, func(v string) string {
		n, err := strconv.ParseFloat(strings.TrimSuffix(v, "d"), 64)
		if err != nil {
			convErr = fmt.Errorf("invalid day value in %q: %w", v, err)
			return v
		}
		return strconv.FormatFloat(n*24, 'f', -1, 64) + "h"
	})
	if convErr != nil {
		return 0, convErr
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration must be positive")
	}
	return d, nil
}
