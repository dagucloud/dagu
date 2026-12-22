// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

func TestSecretErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		file  string
		parts []string
	}{
		{"invalid_secret_provider.yaml", []string{`secret "DB_PASSWORD": options.identity`, "a secret of env cannot be read with an identity"}},
		{"invalid_secret_identity.yaml", []string{`secret "DB_PASSWORD": options.identity`, `the connection name "Backup_S3"`, `"none" reads the secret without an identity`}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			result := harness.NewRunner(t).RunWithEnv([]string{switchOn}, "validate", tc.file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.parts...)
		})
	}
}

// identity: none reads with the credentials of the process, whatever identity
// the DAG has.
func TestSecretNone(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "secretsmanager.GetSecretValue", r.Header.Get("X-Amz-Target"))
		assert.Contains(t, r.Header.Get("Authorization"), "Credential=process-key/")
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		_, _ = io.WriteString(w, `{"SecretString": "aws-secret-value"}`)
	}))
	t.Cleanup(server.Close)
	env := []string{
		"AWS_ENDPOINT_URL=" + server.URL, "AWS_REGION=us-east-1", "AWS_PROFILE=",
		"AWS_CONFIG_FILE=" + os.DevNull, "AWS_SHARED_CREDENTIALS_FILE=" + os.DevNull,
		"AWS_ACCESS_KEY_ID=process-key", "AWS_SECRET_ACCESS_KEY=process-secret", "AWS_SESSION_TOKEN=",
	}

	result := harness.NewRunner(t).RunWithEnv(append(env, switchOn), "start", "secret_none.yaml")
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), "value is *******")
}

// With the switch off, the provider refuses the option as any it does not have.
func TestSecretSwitchOff(t *testing.T) {
	t.Parallel()

	result := harness.NewRunner(t).Run("start", "invalid_secret_identity.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`unsupported option "identity"`)
}
