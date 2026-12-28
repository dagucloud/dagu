// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"fmt"
	"regexp"
	"strconv"
)

var sizePattern = regexp.MustCompile(`^([1-9][0-9]*)(MiB|GiB)$`)

const (
	mebibyteShift = 20
	gibibyteShift = 30
)

// ParseSize returns the bytes of a size of Spec 117: a whole number with MiB
// or GiB, such as 4GiB.
func ParseSize(text string) (int64, error) {
	match := sizePattern.FindStringSubmatch(text)
	if match == nil {
		return 0, fmt.Errorf("must be a whole number with MiB or GiB, such as 4GiB, got %s", text)
	}
	shift := mebibyteShift
	if match[2] == "GiB" {
		shift = gibibyteShift
	}
	number, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || number > (1<<62)>>shift {
		return 0, fmt.Errorf("%s is too large", text)
	}
	return number << shift, nil
}

// FormatSize returns n bytes as a size of Spec 117: in GiB when they are
// whole GiB, and otherwise in MiB. Bytes that are no whole MiB, as measured
// ones, get a decimal place, in GiB from 1GiB on, and below 1MiB are whole
// KiB, rounded up.
func FormatSize(n int64) string {
	const kib, mib, gib = 1 << 10, 1 << mebibyteShift, 1 << gibibyteShift
	switch {
	case n%gib == 0:
		return strconv.FormatInt(n/gib, 10) + "GiB"
	case n%mib == 0:
		return strconv.FormatInt(n/mib, 10) + "MiB"
	case n < mib:
		return strconv.FormatInt((n+kib-1)/kib, 10) + "KiB"
	case n >= gib:
		return strconv.FormatFloat(float64(n)/gib, 'f', 1, 64) + "GiB"
	default:
		return strconv.FormatFloat(float64(n)/mib, 'f', 1, 64) + "MiB"
	}
}
