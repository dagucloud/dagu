// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"encoding/json"
	"encoding/pem"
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

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
)

// Spec 116 "Runs": a run that can get no token of an identity fails before its
// first step and says why.
func TestRunAdmission(t *testing.T) {
	t.Parallel()

	const (
		oidc = "{oidc: https://api.example.com}"
		gcp  = "{gcp: projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka}"
		role = "arn:aws:iam::111122223333:role/"
	)
	for _, tt := range []struct {
		name, file, identity string
		// connections are the names of the aws connections to create.
		connections []string
		// disconnected takes the license from the server.
		disconnected bool
		// want is empty for a run that starts its step.
		want []string
	}{
		{name: "Admitted", identity: oidc},
		{name: "NotConnected", identity: oidc, disconnected: true, want: []string{
			"not connected to Dagu Cloud", "dagu license activate", "A free license is enough; an offline license does not connect a server",
		}},
		{name: "OneConnection", identity: "aws-a", connections: []string{"aws-a"}},
		{
			name: "SameProvider", identity: "[aws-a, aws-b]", connections: []string{"aws-a", "aws-b"},
			want: []string{`two identities of the provider aws, connection "aws-a" and connection "aws-b"`},
		},
		{name: "GoogleLimit", file: strings.Repeat("daily-", 12), identity: gcp, want: []string{"the inline gcp identity", "127"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, dir := newIssuerServer(t), t.TempDir()
			s.env = append(s.env, "DAGU_DAGS_DIR="+dir)
			if tt.disconnected {
				require.NoError(t, os.RemoveAll(filepath.Join(s.home, "data", "license")))
			}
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

			result := s.runner.RunWithEnv(s.env, "start", path)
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
		})
	}
}

// verifier returns what verifies a token for an audience with the server's
// public key, which it creates.
func (s *issuerServer) verifier(t *testing.T) func(token, audience string) (jwt.MapClaims, error) {
	t.Helper()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(s.home, "data")}}
	keys, err := identity.EnsureKeys(t.Context(), file.NewServerStores(cfg).IdentityKeyStore(), time.Now())
	require.NoError(t, err)
	require.Len(t, keys, 1)
	return func(token, audience string) (jwt.MapClaims, error) {
		claims := jwt.MapClaims{}
		_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
			return keys[0].Public, nil
		}, jwt.WithIssuer(s.issuer), jwt.WithAudience(audience), jwt.WithExpirationRequired())
		return claims, err
	}
}

// fakeAWS is AWS STS and an S3 bucket. It gives the credentials role-key for a
// token that verify accepts.
type fakeAWS struct {
	verify func(token, audience string) (jwt.MapClaims, error)

	mu sync.Mutex
	// claims are those of the last token.
	claims jwt.MapClaims
	// uploads holds the access key that signed each upload, by its path.
	uploads map[string]string
}

func (f *fakeAWS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodPut {
		_, credential, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		f.uploads[r.URL.Path], _, _ = strings.Cut(credential, "/")
		w.Header().Set("ETag", `"etag"`)
		return
	}
	claims, err := f.verify(r.FormValue("WebIdentityToken"), "sts.amazonaws.com")
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	f.claims = claims
	w.Header().Set("Content-Type", "text/xml")
	_, _ = io.WriteString(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleWithWebIdentityResult><Credentials>
    <AccessKeyId>role-key</AccessKeyId><SecretAccessKey>role-secret</SecretAccessKey>
    <SessionToken>role-session</SessionToken><Expiration>2100-01-01T00:00:00Z</Expiration>
  </Credentials></AssumeRoleWithWebIdentityResult>
</AssumeRoleWithWebIdentityResponse>`)
}

// Spec 116 "Runs", "Step Attempts", and "S3 Actions": the process of a step
// reads a token, and an s3 step trades one, that the server's public key
// verifies. Each names the step and its run, whether `dagu start` runs the DAG or
// the scheduler of `start-all` does.
func TestStepsUseTokens(t *testing.T) {
	t.Parallel()

	s, dags, out := newIssuerServer(t), t.TempDir(), t.TempDir()
	s.env = append(s.env, "DAGU_DAGS_DIR="+dags)
	aws := &fakeAWS{verify: s.verifier(t), uploads: map[string]string{}}
	awsServer := httptest.NewServer(aws)
	t.Cleanup(awsServer.Close)
	require.NoError(t, os.WriteFile(filepath.Join(out, "app.dump"), []byte("dump"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dags, "etl.yaml"), fmt.Appendf(nil, `
name: nightly
working_dir: %[1]q
env:
  - AWS_ENDPOINT_URL_STS: %[2]q
s3: {endpoint: %[2]q, force_path_style: true, bucket: backups}
steps:
  - id: call
    identity: {oidc: inventory}
    run: cp "$DAG_RUN_IDENTITY_TOKEN_FILE" "$DAG_RUN_ID"
  - id: upload
    identity: {aws: arn:aws:iam::111122223333:role/backup}
    action: s3.upload
    with: {key: "${DAG_RUN_ID}", source: app.dump}
`, out, awsServer.URL), 0o600))

	checkClaims := func(claims jwt.MapClaims, runID, step string) {
		t.Helper()
		subject, _ := claims["sub"].(string)
		assert.True(t, strings.HasSuffix(subject, ":namespace:default:dag:etl"), subject)
		for claim, want := range map[string]string{
			"dag": "dag:etl", "root_dag": "dag:etl", "run_id": runID, "root_run_id": runID, "step": step,
		} {
			assert.Equal(t, want, claims[claim], claim)
		}
		assert.NotEmpty(t, claims["attempt_id"])
	}
	check := func(runID string) {
		t.Helper()
		token, err := os.ReadFile(filepath.Join(out, runID))
		require.NoError(t, err)
		claims, err := aws.verify(string(token), "inventory")
		require.NoError(t, err)
		checkClaims(claims, runID, "call")
		aws.mu.Lock()
		defer aws.mu.Unlock()
		checkClaims(aws.claims, runID, "upload")
		assert.Equal(t, "role-key", aws.uploads["/backups/"+runID])
	}

	s.runner.RunWithEnv(s.env, "start", "--run-id=started", "etl").ExpectExitCode(0)
	check("started")

	s.server = startService(t, "start-all", append(s.env, "DAGU_COORDINATOR_ENABLED=false",
		fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t)))...)
	code, body := s.do(t, http.MethodPost, "/dags/etl/enqueue", `{"dagRunId":"queued"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Eventually(t, func() bool {
		_, body = s.do(t, http.MethodGet, "/dag-runs/nightly/queued", "")
		// Each step has a status label too, and the steps run side by side.
		var run struct {
			Details struct {
				StatusLabel string `json:"statusLabel"`
			} `json:"dagRunDetails"`
		}
		return json.Unmarshal([]byte(body), &run) == nil && run.Details.StatusLabel == "succeeded"
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the queued run did not succeed")
	check("queued")
}

// Spec 116 "Identities in the details of a run": the API shows whom a step acted
// as, with the IDs of the tokens of its latest attempt, and nothing for a step
// without an identity.
func TestRunShowsIdentities(t *testing.T) {
	t.Parallel()

	s, dags, out := newIssuerServer(t), t.TempDir(), t.TempDir()
	s.env = append(s.env, "DAGU_DAGS_DIR="+dags)
	require.NoError(t, os.WriteFile(filepath.Join(dags, "etl.yaml"), fmt.Appendf(nil, `
working_dir: %q
steps:
  - id: load
    identity: {aws: arn:aws:iam::111122223333:role/etl, oidc: inventory}
    run: |
      cp "$AWS_WEB_IDENTITY_TOKEN_FILE" aws
      cp "$DAG_RUN_IDENTITY_TOKEN_FILE" oidc
  - id: notify
    depends: load
    run: echo loaded
`, out), 0o600))
	claims := func(name string) map[string]any {
		token, err := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, err)
		return claimsOf(string(token))
	}

	s.runner.RunWithEnv(s.env, "start", "--run-id=run-1", "etl").ExpectExitCode(0)
	first := claims("oidc")
	s.runner.RunWithEnv(s.env, "retry", "--run-id=run-1", "--step=load", "etl").ExpectExitCode(0)
	aws, oidc := claims("aws"), claims("oidc")
	require.NotEqual(t, first["jti"], oidc["jti"])

	s.start(t)
	code, body := s.do(t, http.MethodGet, "/dag-runs/etl/run-1", "")
	require.Equal(t, http.StatusOK, code, body)
	var run struct {
		Details struct {
			Nodes []struct {
				Identities json.RawMessage `json:"identities"`
			} `json:"nodes"`
		} `json:"dagRunDetails"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &run))
	require.Len(t, run.Details.Nodes, 2)
	assert.JSONEq(t, fmt.Sprintf(`[
		{"provider": "aws", "target": "arn:aws:iam::111122223333:role/etl", "subject": %[1]q, "tokenId": %[2]q, "tokens": 1},
		{"provider": "oidc", "target": "inventory", "subject": %[1]q, "tokenId": %[3]q, "tokens": 1}
	]`, oidc["sub"], aws["jti"], oidc["jti"]), string(run.Details.Nodes[0].Identities))
	assert.Empty(t, run.Details.Nodes[1].Identities)
}

// Spec 116 "Runs" and "Secrets": a run on the server's host reads a secret with
// a token that the server's public key verifies, and that names the run's own
// DAG and no step.
func TestRunReadsSecret(t *testing.T) {
	t.Parallel()

	s, dags := newIssuerServer(t), t.TempDir()
	s.env = append(s.env, "DAGU_DAGS_DIR="+dags)
	verify := s.verifier(t)

	var claims jwt.MapClaims
	vault := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/jwt/login":
			var login struct{ JWT string }
			_ = json.NewDecoder(r.Body).Decode(&login)
			var err error
			if claims, err = verify(login.JWT, "vault"); !assert.NoError(t, err) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, `{"auth": {"client_token": "session"}}`)
		case "/v1/auth/token/revoke-self":
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, `{"data": {"data": {"password": "db-password"}}}`)
		}
	}))
	t.Cleanup(vault.Close)
	caCert := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: vault.Certificate().Raw}), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dags, "etl.yaml"), fmt.Appendf(nil, `
name: nightly
identity:
  vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
secrets:
  - {name: DB_PASSWORD, provider: vault, key: kv/data/db/password}
steps:
  - identity: false
    run: echo "password ${DB_PASSWORD}"
`, vault.URL, caCert), 0o600))

	result := s.runner.RunWithEnv(s.env, "start", "--run-id=run-1", "etl")
	result.ExpectExitCode(0)
	assert.Contains(t, result.Stdout(), "password *******")
	subject, _ := claims["sub"].(string)
	assert.True(t, strings.HasSuffix(subject, ":namespace:default:dag:etl"), subject)
	assert.Equal(t, "dag:etl", claims["root_dag"])
	assert.Equal(t, "run-1", claims["run_id"])
	assert.Empty(t, claims["step"])
}
