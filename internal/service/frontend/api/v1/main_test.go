// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/test"
)

func TestMain(m *testing.M) {
	// A license set in the environment blocks connecting to Dagu Console,
	// which the license tests do in parallel.
	for _, name := range []string{"DAGU_LICENSE", "DAGU_LICENSE_KEY"} {
		if err := os.Unsetenv(name); err != nil {
			panic(err)
		}
	}
	// The host variables TestDAGExplicitHostEnv reads; no other test uses
	// them, so that test runs in parallel.
	for _, name := range []string{"API_START_EXPLICIT_ENV", "API_ENQUEUE_EXPLICIT_ENV"} {
		if err := os.Setenv(name, "from-host"); err != nil {
			panic(err)
		}
	}
	test.Main(m)
}
