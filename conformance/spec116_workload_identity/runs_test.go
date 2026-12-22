// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Spec 116 "Runs": a run that can get no token of an identity fails before its
// first step and says why, and the check pins no issuer.
func TestRunAdmission(t *testing.T) {
	t.Parallel()

	const (
		oidc = "{oidc: https://api.example.com}"
		gcp  = "{gcp: projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka}"
		role = "arn:aws:iam::111122223333:role/"
	)
	issuer := "DAGU_IDENTITY_ISSUER=" + staticIssuer
	for _, tt := range []struct {
		name, file, identity string
		// connections are the names of the aws connections to create.
		connections []string
		env, args   []string
		// want is empty for a run that starts its step.
		want []string
	}{
		{name: "Admitted", identity: oidc, env: []string{issuer}},
		{name: "NoIssuer", identity: oidc, want: []string{"no identity issuer", "dagu identity export --issuer <url>"}},
		{name: "OneConnection", identity: "aws-a", connections: []string{"aws-a"}, env: []string{issuer}},
		{
			name: "SameProvider", identity: "[aws-a, aws-b]", connections: []string{"aws-a", "aws-b"}, env: []string{issuer},
			want: []string{`two identities of the provider aws, connection "aws-a" and connection "aws-b"`},
		},
		{name: "GoogleLimit", file: strings.Repeat("daily-", 12), identity: gcp, env: []string{issuer}, want: []string{"the inline gcp identity", "127"}},
		{name: "RunLabel", identity: oidc, env: []string{issuer}, args: []string{"--labels=workspace=payments"}, want: []string{"workspace=payments"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, dir := newIssuerServer(t), t.TempDir()
			dataDir := filepath.Join(dir, "data")
			s.env = append(s.env, "DAGU_DAGS_DIR="+dir, "DAGU_DATA_DIR="+dataDir)
			s.env = append(s.env, tt.env...)
			if len(tt.connections) > 0 {
				s.start(t)
			}
			for _, name := range tt.connections {
				code, body := s.do(t, http.MethodPost, "/connections",
					`{"name":"`+name+`","provider":"aws","identity":{"roleArn":"`+role+name+`"}}`)
				require.Equal(t, http.StatusCreated, code, body)
			}
			path := filepath.Join(dir, tt.file+"dag.yaml")
			require.NoError(t, os.WriteFile(path, []byte("name: daily\nsteps:\n  - run: echo step-ran\n    identity: "+tt.identity+"\n"), 0o600))

			result := s.runner.RunWithEnv(s.env, append(append([]string{"start"}, tt.args...), path)...)
			if len(tt.want) == 0 {
				result.ExpectExitCode(0)
				assert.Contains(t, result.Stdout(), "step-ran")
			} else {
				result.ExpectNonZeroExitCode()
				for _, want := range tt.want {
					assert.Contains(t, result.Stdout()+result.Stderr(), want)
				}
				assert.NotContains(t, result.Stdout(), "step-ran")
			}
			assert.NoFileExists(t, filepath.Join(dataDir, "identity", "issuer"))
		})
	}
}
