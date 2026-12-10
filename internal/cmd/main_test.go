// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/test"
)

func TestMain(m *testing.M) {
	// Tests that assert plain output must not see color that the invoking
	// shell forces. Tests of color set these variables themselves.
	for _, name := range []string{"FORCE_COLOR", "CLICOLOR_FORCE"} {
		_ = os.Unsetenv(name)
	}
	test.Main(m)
}
