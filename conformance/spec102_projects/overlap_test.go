// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec102_projects_test holds black-box conformance tests for
// Spec 102: Projects.
package spec102_projects_test

import (
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// TestOverlappingPathsRefuseStart proves Spec 102 "Overlapping Paths". The
// install keeps paths.data_dir at its Dagu home, as the Helm chart does, so
// the default paths.projects_dir is <data_dir>/projects, which holds project
// state. A CLI command and the scheduler refuse to start, name both paths,
// and name the setting that ends the overlap. Moving paths.projects_dir
// lets the command start.
func TestOverlappingPathsRefuseStart(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	env := []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + home}
	overlap := "paths.projects_dir " + strconv.Quote(filepath.Join(home, "projects")) + " is <data_dir>/projects"
	fix := "Set paths.projects_dir (DAGU_PROJECTS_DIR) to a directory apart from state"

	for _, args := range [][]string{{"validate", "noop.yaml"}, {"scheduler"}} {
		result := dagu.RunWithEnv(env, args...)
		result.ExpectNonZeroExitCode()
		result.ExpectStderrContains(overlap)
		result.ExpectStderrContains(fix)
	}

	moved := append(slices.Clone(env), "DAGU_PROJECTS_DIR="+filepath.Join(t.TempDir(), "projects"))
	dagu.RunWithEnv(moved, "validate", "noop.yaml").ExpectExitCode(0)
}
