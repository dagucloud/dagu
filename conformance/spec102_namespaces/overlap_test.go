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
// namespace state. A CLI command and the scheduler refuse to start, name both
// paths, and name the setting that ends the overlap. Moving
// paths.namespaces_dir lets the command start, and the old variable of the
// directory still moves it, with a warning.
func TestOverlappingPathsRefuseStart(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	env := []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + home}
	overlap := "paths.namespaces_dir " + strconv.Quote(filepath.Join(home, "namespaces")) + " is <data_dir>/namespaces"
	fix := "Set paths.namespaces_dir (DAGU_NAMESPACES_DIR) to a directory apart from state"

	for _, args := range [][]string{{"validate", "noop.yaml"}, {"scheduler"}} {
		result := dagu.RunWithEnv(env, args...)
		result.ExpectNonZeroExitCode()
		result.ExpectStderrContains(overlap)
		result.ExpectStderrContains(fix)
	}

	moved := append(slices.Clone(env), "DAGU_NAMESPACES_DIR="+filepath.Join(t.TempDir(), "namespaces"))
	dagu.RunWithEnv(moved, "validate", "noop.yaml").ExpectExitCode(0)

	legacy := append(slices.Clone(env), "DAGU_PROJECTS_DIR="+filepath.Join(t.TempDir(), "projects"))
	result := dagu.RunWithEnv(legacy, "validate", "noop.yaml")
	result.ExpectExitCode(0)
	result.ExpectStderrContains("DAGU_PROJECTS_DIR is read as paths.namespaces_dir until v3.1; rename it")
}
