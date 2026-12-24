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

// FormatSize returns bytes as a size of Spec 117: in GiB when they are whole
// GiB, and in MiB otherwise.
func FormatSize(bytes int64) string {
	if bytes%(1<<gibibyteShift) == 0 {
		return strconv.FormatInt(bytes>>gibibyteShift, 10) + "GiB"
	}
	return strconv.FormatInt(bytes>>mebibyteShift, 10) + "MiB"
}
