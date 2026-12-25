// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec035_file_dependencies_test

import (
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

func TestLocalFileDependencies(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell command")
	}

	dagu := harness.NewRunner(t)
	for _, file := range []string{"local.yaml", "inline-child.yaml"} {
		result := dagu.Run("start", file)
		result.ExpectExitCode(0)
	}
}

func TestFileDependenciesRejectValueReferences(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("validate", "value-reference.yaml")
	result.ExpectExitCode(1)
	result.ExpectStderrContains("dependencies", "literal")
}
