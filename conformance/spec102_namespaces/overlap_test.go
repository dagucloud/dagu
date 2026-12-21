// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec102_namespaces_test holds black-box conformance tests for
// Spec 102: Namespaces.
package spec102_namespaces_test

import (
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// TestOverlappingPathsRefuseStart proves Spec 102 "Overlapping Paths". The
// install keeps paths.data_dir at its Dagu home, as the Helm chart does, so
// the default paths.namespaces_dir is <data_dir>/namespaces, which holds
// namespace state. With namespaces on, a CLI command and the scheduler
// refuse to start and name both paths. Moving paths.namespaces_dir lets the
// command start, and with namespaces off the same install starts as before.
// The old variables of the switch and the directory still work, each with a
// warning.
func TestOverlappingPathsRefuseStart(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	env := []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + home}
	namespacesOn := append(slices.Clone(env), "DAGU_EXPERIMENTAL_NAMESPACES=true")
	overlap := "paths.namespaces_dir " + strconv.Quote(filepath.Join(home, "namespaces")) + " is <data_dir>/namespaces"

	for _, args := range [][]string{{"validate", "noop.yaml"}, {"scheduler"}} {
		result := dagu.RunWithEnv(namespacesOn, args...)
		result.ExpectNonZeroExitCode()
		result.ExpectStderrContains(overlap)
	}

	moved := append(slices.Clone(namespacesOn), "DAGU_NAMESPACES_DIR="+filepath.Join(t.TempDir(), "namespaces"))
	dagu.RunWithEnv(moved, "validate", "noop.yaml").ExpectExitCode(0)
	dagu.RunWithEnv(env, "validate", "noop.yaml").ExpectExitCode(0)

	// The directory warns only while the switch turns namespaces on, and the
	// command starts only when the directory moves.
	legacy := append(slices.Clone(env), "DAGU_EXPERIMENTAL_PROJECTS=true", "DAGU_PROJECTS_DIR="+filepath.Join(t.TempDir(), "projects"))
	result := dagu.RunWithEnv(legacy, "validate", "noop.yaml")
	result.ExpectExitCode(0)
	result.ExpectStderrContains("DAGU_EXPERIMENTAL_PROJECTS is read as experimental_namespaces until v3.1; rename it")
	result.ExpectStderrContains("DAGU_PROJECTS_DIR is read as paths.namespaces_dir until v3.1; rename it")
}
