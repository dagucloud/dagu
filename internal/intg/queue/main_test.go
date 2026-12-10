// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/test"
)

// The tests mostly wait on step processes, schedulers, and timers.
func TestMain(m *testing.M) {
	test.Main(m, test.WithParallelPerCPU(2))
}
