// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// awsIdentitySource mints the unsigned token value for the aws identity of the
// step upload, and nothing else.
type awsIdentitySource struct {
	value  string
	target ir.IdentityTarget
}

func (s awsIdentitySource) Token(_ context.Context, req identity.TokenRequest) (*identity.Token, error) {
	if req != (identity.TokenRequest{Provider: "aws", Step: "upload"}) {
		return nil, fmt.Errorf("unexpected request %+v", req)
	}
	return &identity.Token{Value: s.value, Lifetime: 15 * time.Minute, ID: "jti", Target: s.target}, nil
}

// An s3 step works with the role of the DAG's aws identity, and one that opts
// out with its own keys (Spec 116, "S3 Actions").
func TestAgentS3UsesDAGIdentity(t *testing.T) {
	t.Parallel()

	encode := base64.RawURLEncoding.EncodeToString
	token := encode([]byte(`{"alg":"RS256"}`)) + "." + encode([]byte(`{"dag":"dag:nightly","run_id":"run-1"}`)) + ".c2ln"
	var mu sync.Mutex
	signedBy := make(map[string]string)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			_, credential, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
			key, _, _ := strings.Cut(credential, "/")
			mu.Lock()
			defer mu.Unlock()
			signedBy[r.URL.Path] = key
			w.Header().Set("ETag", `"etag"`)
			return
		}
		if r.FormValue("WebIdentityToken") != token || r.FormValue("RoleSessionName") != "dagu-nightly-run-1" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		_, _ = io.WriteString(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleWithWebIdentityResult><Credentials>
    <AccessKeyId>role-key</AccessKeyId><SecretAccessKey>role-secret</SecretAccessKey>
    <SessionToken>role-session</SessionToken><Expiration>2100-01-01T00:00:00Z</Expiration>
  </Credentials></AssumeRoleWithWebIdentityResult>
</AssumeRoleWithWebIdentityResponse>`)
	}))
	t.Cleanup(server.Close)

	th := test.Setup(t, test.WithConfigMutator(func(cfg *config.Config) { cfg.WorkloadIdentityEnabled = true }))
	source := filepath.Join(t.TempDir(), "source.txt")
	require.NoError(t, os.WriteFile(source, []byte("dump"), 0o600))
	dag := th.DAG(t, fmt.Sprintf(`
identity:
  aws: arn:aws:iam::111122223333:role/backup
env:
  - AWS_ENDPOINT_URL_STS: %[1]q
s3: {endpoint: %[1]q, force_path_style: true, bucket: backups}
steps:
  - name: upload
    action: s3.upload
    with: {key: role.dump, source: %[2]q}
  - name: own_keys
    identity: false
    action: s3.upload
    with: {key: own.dump, source: %[2]q, access_key_id: own-key, secret_access_key: own-secret}
`, server.URL, source))
	dag.Agent(test.WithAgentOptions(agent.Options{
		IdentitySource: awsIdentitySource{value: token, target: *dag.Identities[0].Target},
	})).RunSuccess(t)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, signedBy, 2)
	assert.Equal(t, "role-key", signedBy["/backups/role.dump"])
	assert.Equal(t, "own-key", signedBy["/backups/own.dump"])
}
