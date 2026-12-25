// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testRoleARN     = "arn:aws:iam::111122223333:role/backup"
	testSessionName = "dagu-nightly-run-1"
)

// fakeAWS is an STS and an S3 endpoint.
type fakeAWS struct {
	url string
	// lifetime is that of the credentials that STS grants.
	lifetime time.Duration
	// assumed holds the form of each AssumeRoleWithWebIdentity request, and
	// uploads the headers of each upload.
	assumed []url.Values
	uploads []http.Header
}

// newFakeAWS starts the endpoints. The credentials that STS grants name the
// token they were traded for.
func newFakeAWS(t *testing.T) *fakeAWS {
	t.Helper()
	fake := &fakeAWS{lifetime: time.Hour}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			fake.uploads = append(fake.uploads, r.Header.Clone())
			w.Header().Set("ETag", `"etag"`)
			return
		}
		assert.NoError(t, r.ParseForm())
		fake.assumed = append(fake.assumed, r.PostForm)
		w.Header().Set("Content-Type", "text/xml")
		_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleWithWebIdentityResult><Credentials>
    <AccessKeyId>role-key</AccessKeyId><SecretAccessKey>role-secret</SecretAccessKey>
    <SessionToken>session-of-%s</SessionToken><Expiration>%s</Expiration>
  </Credentials></AssumeRoleWithWebIdentityResult>
</AssumeRoleWithWebIdentityResponse>`, r.PostForm.Get("WebIdentityToken"), time.Now().Add(fake.lifetime).UTC().Format(time.RFC3339))
	}))
	t.Cleanup(server.Close)
	fake.url = server.URL
	return fake
}

// providerConnections answers a connection of the provider that each name
// maps to.
type providerConnections struct {
	runtimepkg.Connections
	providers map[string]connection.Provider
}

func (c providerConnections) Connection(_ context.Context, name string) (*connection.Connection, error) {
	provider, ok := c.providers[name]
	if !ok {
		return nil, errors.New("connection not found: " + name)
	}
	return &connection.Connection{Name: name, Provider: provider}, nil
}

// identityUpload is an s3.upload step of a DAG, and what the step gets.
type identityUpload struct {
	// dag holds the identities that the step inherits, and step its own.
	dag, step []ir.Identity
	// identity are the variables that the step gets for its identity, or nil
	// when it gets none. env are those of its own.
	identity, env map[string]string
	config        map[string]any
}

// newExecutor builds the step's executor, whose endpoints are those of fake.
func (u identityUpload) newExecutor(t *testing.T, fake *fakeAWS) (*executorImpl, error) {
	t.Helper()
	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "app.dump"), []byte("dump"), 0o600))
	config := map[string]any{"endpoint": fake.url, "force_path_style": true, "bucket": "backups", "key": "app.dump", "source": "app.dump"}
	maps.Copy(config, u.config)
	step := ir.Step{
		Name:             "upload",
		Commands:         []ir.CommandEntry{{Command: opUpload}},
		ExecutorConfig:   ir.ExecutorConfig{Type: executorType, Config: config},
		Identities:       u.step,
		InheritsIdentity: len(u.dag) > 0 && u.step == nil,
	}
	dag := &ir.DAG{Name: "nightly", WorkingDir: workDir, WorkingDirExplicit: true, Identities: u.dag}
	ctx := runtimepkg.NewContext(t.Context(), dag, "run-1", "", runtimepkg.WithConnections(providerConnections{
		providers: map[string]connection.Provider{"backup-s3": connection.ProviderAWS, "warehouse": connection.ProviderGCP},
	}))
	env := runtimepkg.NewEnv(ctx, step)
	env.Scope = env.Scope.WithEntries(u.env, cmnvalue.EnvSourceStepEnv).
		WithEntries(u.identity, cmnvalue.EnvSourceStepEnv).
		WithEntry("AWS_ENDPOINT_URL_STS", fake.url, cmnvalue.EnvSourceStepEnv)
	if u.identity != nil {
		env.Identity = &runtimepkg.StepIdentity{Env: u.identity}
	}
	exec, err := newExecutor(runtimepkg.WithEnv(ctx, env), step)
	if err != nil {
		return nil, err
	}
	impl := exec.(*executorImpl)
	impl.SetStdout(&bytes.Buffer{})
	return impl, nil
}

// awsIdentity returns an inline aws identity.
func awsIdentity() []ir.Identity {
	return []ir.Identity{{Target: &ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: testRoleARN}}}}
}

// writeToken writes a token file and returns its path.
func writeToken(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte(token), 0o600))
	return path
}

// identityEnv returns the variables that a step gets for an aws identity.
func identityEnv(tokenFile string) map[string]string {
	return map[string]string{
		"AWS_WEB_IDENTITY_TOKEN_FILE": tokenFile,
		"AWS_ROLE_ARN":                testRoleARN,
		"AWS_ROLE_SESSION_NAME":       testSessionName,
	}
}

// setProcessCredentials gives the Dagu process AWS credentials of every kind:
// keys, a profile in ~/.aws, and a web identity of its own.
func setProcessCredentials(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	profile := "[default]\naws_access_key_id = file-key\naws_secret_access_key = file-secret\nregion = eu-north-1\n"
	for name, value := range map[string]string{
		"AWS_SHARED_CREDENTIALS_FILE": filepath.Join(dir, "credentials"),
		"AWS_CONFIG_FILE":             filepath.Join(dir, "config"),
	} {
		require.NoError(t, os.WriteFile(value, []byte(profile), 0o600))
		t.Setenv(name, value)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "process-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "process-secret")
	t.Setenv("AWS_SESSION_TOKEN", "process-session")
	t.Setenv("AWS_PROFILE", "default")
	t.Setenv("AWS_REGION", "eu-north-1")
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", writeToken(t, "process-token"))
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::111122223333:role/dagu-server")
}

// A step with an aws identity signs with the credentials of its role, whatever
// credentials the Dagu process has.
func TestIdentity_UsesRole(t *testing.T) {
	setProcessCredentials(t)

	for _, tc := range []struct {
		name   string
		upload identityUpload
	}{
		{"of the DAG", identityUpload{dag: awsIdentity()}},
		{"of the step", identityUpload{step: awsIdentity()}},
		{"of a connection", identityUpload{step: []ir.Identity{{Connection: "warehouse"}, {Connection: "backup-s3"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeAWS(t)
			tc.upload.identity = identityEnv(writeToken(t, "step-token"))
			exec, err := tc.upload.newExecutor(t, fake)
			require.NoError(t, err)
			require.NoError(t, exec.Run(t.Context()))

			require.Len(t, fake.assumed, 1)
			assert.Equal(t, "AssumeRoleWithWebIdentity", fake.assumed[0].Get("Action"))
			assert.Equal(t, "step-token", fake.assumed[0].Get("WebIdentityToken"))
			assert.Equal(t, testRoleARN, fake.assumed[0].Get("RoleArn"))
			assert.Equal(t, testSessionName, fake.assumed[0].Get("RoleSessionName"))
			require.Len(t, fake.uploads, 1)
			assert.Contains(t, fake.uploads[0].Get("Authorization"), "Credential=role-key/")
			assert.Equal(t, "session-of-step-token", fake.uploads[0].Get("X-Amz-Security-Token"))
		})
	}
}

// The credentials of a role that is about to end its session are traded for
// again, with the token that the file holds then.
func TestIdentity_ReadsRefreshedToken(t *testing.T) {
	t.Parallel()

	fake := newFakeAWS(t)
	fake.lifetime = roleExpiryWindow - time.Minute
	tokenFile := writeToken(t, "first")
	exec, err := identityUpload{dag: awsIdentity(), identity: identityEnv(tokenFile)}.newExecutor(t, fake)
	require.NoError(t, err)
	require.NoError(t, exec.Run(t.Context()))
	require.NoError(t, os.WriteFile(tokenFile, []byte("second"), 0o600))
	require.NoError(t, exec.Run(t.Context()))

	require.Len(t, fake.uploads, 2)
	assert.Equal(t, "session-of-first", fake.uploads[0].Get("X-Amz-Security-Token"))
	assert.Equal(t, "session-of-second", fake.uploads[1].Get("X-Amz-Security-Token"))
}

// The bucket's region is that of the step or the s3 block, else that of the
// identity, and never that of the Dagu process.
func TestIdentity_Region(t *testing.T) {
	setProcessCredentials(t)

	for _, tc := range []struct {
		name             string
		identity, config string
		want             string
	}{
		{"of the step", "eu-west-1", "ap-northeast-1", "ap-northeast-1"},
		{"of the identity", "eu-west-1", "", "eu-west-1"},
		{"default", "", "", "us-east-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeAWS(t)
			upload := identityUpload{dag: awsIdentity(), identity: identityEnv(writeToken(t, "step-token")), config: map[string]any{"region": tc.config}}
			if tc.identity != "" {
				upload.identity["AWS_REGION"] = tc.identity
			}
			exec, err := upload.newExecutor(t, fake)
			require.NoError(t, err)
			require.NoError(t, exec.Run(t.Context()))
			assert.Contains(t, fake.uploads[0].Get("Authorization"), "/"+tc.want+"/s3/aws4_request")
		})
	}
}

// A step without an aws identity keeps the credentials of the Dagu process.
func TestIdentity_None(t *testing.T) {
	setProcessCredentials(t)

	for name, upload := range map[string]identityUpload{
		"no identity":               {},
		"opt-out":                   {dag: awsIdentity(), step: []ir.Identity{}},
		"identity of another cloud": {dag: awsIdentity(), step: []ir.Identity{{Connection: "warehouse"}}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeAWS(t)
			exec, err := upload.newExecutor(t, fake)
			require.NoError(t, err)
			require.NoError(t, exec.Run(t.Context()))
			assert.Empty(t, fake.assumed)
			assert.Contains(t, fake.uploads[0].Get("Authorization"), "Credential=process-key/")
		})
	}
}

// A step whose aws identity gave it no token fails before any request, and
// never falls back to the credentials of the Dagu process, nor to a web
// identity of that process that the DAG forwards in its env.
func TestIdentity_FailsWithoutToken(t *testing.T) {
	setProcessCredentials(t)
	forwarded := map[string]string{
		"AWS_WEB_IDENTITY_TOKEN_FILE": os.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE"),
		"AWS_ROLE_ARN":                os.Getenv("AWS_ROLE_ARN"),
	}

	for name, tc := range map[string]struct {
		upload identityUpload
		want   string
	}{
		"inline":             {identityUpload{step: awsIdentity()}, "AWS_WEB_IDENTITY_TOKEN_FILE"},
		"connection":         {identityUpload{step: []ir.Identity{{Connection: "backup-s3"}}}, "AWS_WEB_IDENTITY_TOKEN_FILE"},
		"unknown connection": {identityUpload{step: []ir.Identity{{Connection: "absent"}}}, "absent"},
		"forwarded":          {identityUpload{step: awsIdentity(), env: forwarded}, "AWS_WEB_IDENTITY_TOKEN_FILE"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeAWS(t)
			_, err := tc.upload.newExecutor(t, fake)
			require.ErrorContains(t, err, tc.want)
			assert.Empty(t, fake.uploads)
		})
	}
}
