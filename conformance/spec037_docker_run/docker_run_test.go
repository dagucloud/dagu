// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec037_docker_run_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// Configuration checks run without a container daemon or image downloads.
func TestDockerConfig(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		file      string
		command   string
		wantError string
	}{
		{"create_basic.yaml", "validate", ""},
		{"missing_target.yaml", "validate", "image"},
		{"missing_target_bare.yaml", "start", "docker step configuration is required"},
		{"exec_without_container_name.yaml", "validate", "container_name"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run(tc.command, tc.file)
			if tc.wantError == "" {
				result.ExpectExitCode(0)
			} else {
				result.ExpectNonZeroExitCode()
				result.ExpectStderrContains(tc.wantError)
			}
		})
	}
}

// A step without a target only warns, since a DAG may never reach it.
func TestDockerMissingTargetWarning(t *testing.T) {
	t.Parallel()

	const warning = "with has no image or container_name, and neither the step nor the DAG has a container"

	result := harness.NewRunner(t).Run("validate", "missing_target_bare.yaml")
	result.ExpectExitCode(0)
	result.ExpectStderrContains(warning)

	result = harness.NewRunner(t).Run("validate", "dag_container.yaml")
	result.ExpectExitCode(0)
	result.ExpectStderrNotContains(warning)
}

// An unknown field only warns, since a DAG that carries one still runs.
func TestDockerUnknownField(t *testing.T) {
	t.Parallel()

	result := harness.NewRunner(t).Run("validate", "unknown_field.yaml")
	result.ExpectExitCode(0)
	result.ExpectStderrContains(
		`step "steps.build": unknown setting "volume" in with is ignored; did you mean "volumes"?`,
		`step "steps.build": unknown setting "env" in with is ignored`,
	)
}
