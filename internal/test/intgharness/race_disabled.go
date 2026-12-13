// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !race

package intgharness

func raceEnabled() bool {
	return false
}
