// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !race

package queue_test

func raceEnabled() bool {
	return false
}
