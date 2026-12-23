// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// An s3 step has AWS credentials of its own or an aws identity, not both.
func TestS3Credentials(t *testing.T) {
	t.Parallel()

	const identity = "identity: {aws: 'arn:aws:iam::111122223333:role/dagu-backup'}\n"
	for _, tc := range []struct {
		name string
		base string
		file string
		// settings are those that the error names, or empty when the DAG is
		// valid.
		settings string
	}{
		{"keys of the step", "", "invalid_s3_keys.yaml", "with.access_key_id and with.secret_access_key"},
		{"s3 block of the DAG", "", "invalid_s3_block.yaml", "s3.profile"},
		{"identity of the base config", identity, "s3_block.yaml", "s3.access_key_id and s3.secret_access_key"},
		{"no identity", "", "s3_block.yaml", ""},
		{"overridden and opted out", "", "valid_s3.yaml", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			home := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(home, "base.yaml"), []byte(tc.base), 0o600))
			result := harness.NewRunner(t).RunWithEnv([]string{switchOn, "DAGU_HOME=" + home}, "validate", tc.file)
			if tc.settings == "" {
				result.ExpectExitCode(0)
				return
			}
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(`step "upload" gets an aws identity, so it cannot also have ` + tc.settings)
		})
	}
}
