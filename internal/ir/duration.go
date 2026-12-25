// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"fmt"
	"math"
	"time"
)

// maxDurationSeconds is the largest number of whole seconds a time.Duration
// holds.
const maxDurationSeconds = math.MaxInt64 / int64(time.Second)

// DurationFromSeconds returns seconds as a time.Duration. It returns an error
// when the value does not fit in a time.Duration.
func DurationFromSeconds(seconds int64) (time.Duration, error) {
	switch {
	case seconds > maxDurationSeconds:
		return 0, fmt.Errorf("exceeds the maximum of %d seconds", maxDurationSeconds)
	case seconds < -maxDurationSeconds:
		return 0, fmt.Errorf("is below the minimum of %d seconds", -maxDurationSeconds)
	}
	return time.Duration(seconds) * time.Second, nil
}
