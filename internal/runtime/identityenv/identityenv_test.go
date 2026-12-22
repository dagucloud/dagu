// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identityenv_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/hashicorp/vault/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/dagucloud/dagu/v2/internal/connection/vaultauth"
	"github.com/dagucloud/dagu/v2/internal/runtime/identityenv"
)

const (
	testRoleARN      = "arn:aws:iam::111122223333:role/dagu-backup"
	testPoolProvider = "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka"
	testToken        = "header.payload.signature"
)

func TestAWS(t *testing.T) {
	t.Parallel()

	attempt := identityenv.Attempt{Dir: "/attempt", TokenFile: "/attempt/token"}
	credentials := filepath.Join("/attempt", "aws-credentials")
	want := identityenv.Setup{
		Files: []identityenv.File{{Path: credentials, Mode: 0o600}},
		Env: map[string]string{
			"AWS_WEB_IDENTITY_TOKEN_FILE": "/attempt/token",
			"AWS_ROLE_ARN":                testRoleARN,
			"AWS_ROLE_SESSION_NAME":       "dagu-backup-run1",
			"AWS_SHARED_CREDENTIALS_FILE": credentials,
		},
		Unset: []string{
			"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE",
			"AWS_ACCESS_KEY", "AWS_SECRET_KEY", "AWS_DEFAULT_PROFILE", "AWS_BEARER_TOKEN_BEDROCK",
		},
	}
	target := identityenv.AWSTarget{RoleARN: testRoleARN, SessionName: "dagu-backup-run1"}
	assert.Equal(t, want, identityenv.AWS(attempt, target))

	target.Region = "ap-northeast-1"
	want.Env["AWS_REGION"] = "ap-northeast-1"
	want.Env["AWS_DEFAULT_REGION"] = "ap-northeast-1"
	assert.Equal(t, want, identityenv.AWS(attempt, target))
}

func TestAWSSessionName(t *testing.T) {
	t.Parallel()

	const uuid = "0193f2a4-7c1e-7b52-9d3a-5f0e8c6b1a2d"
	for _, tt := range []struct {
		name, dag, runID, want string
	}{
		{"Fits", "nightly-backup", "01JFX3", "dagu-nightly-backup-01JFX3"},
		{"Path", "etl/daily/load", "01JFX3", "dagu-etl.daily.load-01JFX3"},
		{"RefusedCharacters", `a b:c\é`, "r", "dagu-a.b.c..-r"},
		{"CutsEndOfDAG", strings.Repeat("a", 22) + "XYZ", uuid, "dagu-" + strings.Repeat("a", 22) + "-" + uuid},
		{"DropsDAG", "backup", strings.Repeat("r", 58), "dagu-" + strings.Repeat("r", 58)},
		{"CutsStartOfRunID", "backup", "XYZ12" + strings.Repeat("r", 59), "dagu-" + strings.Repeat("r", 59)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := identityenv.AWSSessionName(tt.dag, tt.runID)
			assert.Equal(t, tt.want, got)
			assert.LessOrEqual(t, len(got), 64)
		})
	}
}

// The AWS SDK assumes the role with the token, whatever static credentials the
// process would inherit.
func TestAWSWithSDK(t *testing.T) {
	var form url.Values
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, r.ParseForm())
		form = r.PostForm
		w.Header().Set("Content-Type", "text/xml")
		_, _ = io.WriteString(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
<AssumeRoleWithWebIdentityResult><Credentials>
<AccessKeyId>ASIAROLE</AccessKeyId><SecretAccessKey>s</SecretAccessKey><SessionToken>t</SessionToken>
<Expiration>2099-01-01T00:00:00Z</Expiration>
</Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`)
	}))
	defer sts.Close()

	t.Setenv("AWS_ENDPOINT_URL_STS", sts.URL)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))
	for _, name := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE",
		"AWS_ACCESS_KEY", "AWS_SECRET_KEY", "AWS_DEFAULT_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION",
	} {
		t.Setenv(name, "inherited")
	}
	attempt := newAttempt(t)
	apply(t, identityenv.AWS(attempt, identityenv.AWSTarget{
		RoleARN: testRoleARN, Region: "ap-northeast-1", SessionName: "dagu-backup-run1",
	}))

	cfg, err := config.LoadDefaultConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "ap-northeast-1", cfg.Region)
	credentials, err := cfg.Credentials.Retrieve(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "ASIAROLE", credentials.AccessKeyID)
	assert.Equal(t, "AssumeRoleWithWebIdentity", form.Get("Action"))
	assert.Equal(t, testToken, form.Get("WebIdentityToken"))
	assert.Equal(t, testRoleARN, form.Get("RoleArn"))
	assert.Equal(t, "dagu-backup-run1", form.Get("RoleSessionName"))
}

func TestGCP(t *testing.T) {
	t.Parallel()

	attempt := identityenv.Attempt{Dir: "/attempt", TokenFile: "/attempt/token"}
	path := filepath.Join("/attempt", "gcp-credentials.json")
	for _, tt := range []struct {
		name    string
		target  identityenv.GCPTarget
		content string
		env     map[string]string
	}{
		{
			name:   "Pool",
			target: identityenv.GCPTarget{PoolProvider: testPoolProvider},
			content: `{
  "type": "external_account",
  "audience": "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka",
  "subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
  "token_url": "https://sts.googleapis.com/v1/token",
  "credential_source": {
    "file": "/attempt/token"
  }
}
`,
			env: map[string]string{},
		},
		{
			name: "ServiceAccountAndProject",
			target: identityenv.GCPTarget{
				PoolProvider: testPoolProvider, ServiceAccount: "etl@example.iam.gserviceaccount.com", Project: "example",
			},
			content: `{
  "type": "external_account",
  "audience": "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka",
  "subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
  "token_url": "https://sts.googleapis.com/v1/token",
  "service_account_impersonation_url": "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/etl@example.iam.gserviceaccount.com:generateAccessToken",
  "credential_source": {
    "file": "/attempt/token"
  }
}
`,
			env: map[string]string{"GOOGLE_CLOUD_PROJECT": "example", "CLOUDSDK_CORE_PROJECT": "example"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.env["GOOGLE_APPLICATION_CREDENTIALS"] = path
			tt.env["CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE"] = path
			tt.env["CLOUDSDK_AUTH_ACCESS_TOKEN_FILE"] = ""
			tt.env["CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT"] = ""

			setup, err := identityenv.GCP(attempt, tt.target)
			require.NoError(t, err)
			require.Len(t, setup.Files, 1)
			assert.Equal(t, tt.content, string(setup.Files[0].Content))
			assert.Equal(t, path, setup.Files[0].Path)
			assert.EqualValues(t, 0o600, setup.Files[0].Mode)
			assert.Equal(t, tt.env, setup.Env)
			assert.Equal(t, []string{"CLOUDSDK_AUTH_ACCESS_TOKEN"}, setup.Unset)
		})
	}
}

// Google's library loads the credential file, trades the token at Google's
// STS, and impersonates the service account.
func TestGCPWithSDK(t *testing.T) {
	attempt := newAttempt(t)
	setup, err := identityenv.GCP(attempt, identityenv.GCPTarget{
		PoolProvider: testPoolProvider, ServiceAccount: "etl@example.iam.gserviceaccount.com",
	})
	require.NoError(t, err)
	apply(t, setup)

	var trade url.Values
	client := &http.Client{Transport: roundTripper(func(r *http.Request) any {
		switch r.URL.String() {
		case "https://sts.googleapis.com/v1/token":
			assert.NoError(t, r.ParseForm())
			trade = r.PostForm
			return map[string]any{
				"access_token": "federated", "token_type": "Bearer", "expires_in": 3600,
				"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
			}
		case "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/etl@example.iam.gserviceaccount.com:generateAccessToken":
			assert.Equal(t, "Bearer federated", r.Header.Get("Authorization"))
			return map[string]any{"accessToken": "impersonated", "expireTime": "2099-01-01T00:00:00Z"}
		default:
			return nil
		}
	})}
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, client)

	credentials, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
	require.NoError(t, err)
	token, err := credentials.TokenSource.Token()
	require.NoError(t, err)
	assert.Equal(t, "impersonated", token.AccessToken)
	assert.Equal(t, testToken, trade.Get("subject_token"))
	assert.Equal(t, "//iam.googleapis.com/"+testPoolProvider, trade.Get("audience"))
}

func TestAzure(t *testing.T) {
	t.Parallel()

	attempt := identityenv.Attempt{Dir: "/attempt", TokenFile: "/attempt/token"}
	want := identityenv.Setup{
		Env: map[string]string{
			"AZURE_FEDERATED_TOKEN_FILE": "/attempt/token",
			"AZURE_CLIENT_ID":            "client",
			"AZURE_TENANT_ID":            "tenant",
			"AZURE_CONFIG_DIR":           filepath.Join("/attempt", "azure"),
		},
		Unset: []string{
			"AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH", "AZURE_USERNAME", "AZURE_PASSWORD",
			"AZURE_TOKEN_CREDENTIALS", "AZURE_AUTHORITY_HOST",
		},
	}
	target := identityenv.AzureTarget{TenantID: "tenant", ClientID: "client"}
	assert.Equal(t, want, identityenv.Azure(attempt, target))

	target.AuthorityHost = "https://login.microsoftonline.us"
	want.Env["AZURE_AUTHORITY_HOST"] = target.AuthorityHost
	want.Unset = want.Unset[:5]
	assert.Equal(t, want, identityenv.Azure(attempt, target))
}

// Azure's default credential trades the token at the identity's authority. It
// tries static secrets first, and AZURE_TOKEN_CREDENTIALS can make it skip the
// token, so neither may be inherited.
func TestAzureWithSDK(t *testing.T) {
	for _, name := range []string{
		"AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH", "AZURE_USERNAME", "AZURE_PASSWORD",
	} {
		t.Setenv(name, "inherited")
	}
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "ManagedIdentityCredential")
	apply(t, identityenv.Azure(newAttempt(t), identityenv.AzureTarget{
		TenantID: "tenant", ClientID: "client", AuthorityHost: "https://login.example.com",
	}))

	const authority = "https://login.example.com/tenant"
	var trade url.Values
	credential, err := azidentity.NewDefaultAzureCredential(&azidentity.DefaultAzureCredentialOptions{
		DisableInstanceDiscovery: true,
		ClientOptions: azcore.ClientOptions{Retry: policy.RetryOptions{MaxRetries: -1}, Transport: roundTripper(func(r *http.Request) any {
			switch r.URL.Scheme + "://" + r.URL.Host + r.URL.Path {
			case authority + "/v2.0/.well-known/openid-configuration":
				return map[string]any{
					"issuer":                 authority + "/v2.0",
					"authorization_endpoint": authority + "/oauth2/v2.0/authorize",
					"token_endpoint":         authority + "/oauth2/v2.0/token",
				}
			case authority + "/oauth2/v2.0/token":
				assert.NoError(t, r.ParseForm())
				trade = r.PostForm
				return map[string]any{"access_token": "access", "token_type": "Bearer", "expires_in": 3600}
			default:
				return nil
			}
		})},
	})
	require.NoError(t, err)
	token, err := credential.GetToken(t.Context(), policy.TokenRequestOptions{
		Scopes: []string{"https://storage.azure.com/.default"},
	})
	require.NoError(t, err)
	assert.Equal(t, "access", token.Token)
	assert.Equal(t, testToken, trade.Get("client_assertion"))
	assert.Equal(t, "client", trade.Get("client_id"))
}

func TestVault(t *testing.T) {
	t.Parallel()

	target := vaultauth.Target{Address: "https://vault.example.com:8200", Mount: "jwt", Role: "dagu"}
	assert.Equal(t, identityenv.Setup{
		Env:   map[string]string{"VAULT_ADDR": target.Address, "VAULT_TOKEN": "hvs.x"},
		Unset: []string{"VAULT_AGENT_ADDR", "VAULT_SKIP_VERIFY", "VAULT_NAMESPACE"},
	}, identityenv.Vault(target, "hvs.x"))

	target.Namespace = "team"
	target.CACert = "/etc/vault/ca.pem"
	assert.Equal(t, identityenv.Setup{
		Env: map[string]string{
			"VAULT_ADDR": target.Address, "VAULT_TOKEN": "hvs.x",
			"VAULT_NAMESPACE": "team", "VAULT_CACERT": "/etc/vault/ca.pem",
		},
		Unset: []string{"VAULT_AGENT_ADDR", "VAULT_SKIP_VERIFY"},
	}, identityenv.Vault(target, "hvs.x"))
}

// Vault's client, which the Vault CLI uses, reaches the identity's server and
// namespace with its token.
func TestVaultWithSDK(t *testing.T) {
	for _, name := range []string{"VAULT_ADDR", "VAULT_AGENT_ADDR"} {
		t.Setenv(name, "https://inherited.example.com")
	}
	t.Setenv("VAULT_TOKEN", "inherited")
	t.Setenv("VAULT_NAMESPACE", "inherited")
	apply(t, identityenv.Vault(vaultauth.Target{Address: "https://vault.example.com:8200"}, "hvs.x"))

	client, err := api.NewClient(nil)
	require.NoError(t, err)
	assert.Equal(t, "https://vault.example.com:8200", client.Address())
	assert.Equal(t, "hvs.x", client.Token())
	assert.Empty(t, client.Namespace())
}

func TestOIDC(t *testing.T) {
	t.Parallel()

	assert.Equal(t, identityenv.Setup{
		Env: map[string]string{"DAG_RUN_IDENTITY_TOKEN_FILE": "/attempt/token"},
	}, identityenv.OIDC(identityenv.Attempt{Dir: "/attempt", TokenFile: "/attempt/token"}))
}

// newAttempt returns an attempt whose token file holds testToken.
func newAttempt(t *testing.T) identityenv.Attempt {
	t.Helper()
	dir := t.TempDir()
	attempt := identityenv.Attempt{Dir: dir, TokenFile: filepath.Join(dir, "token")}
	require.NoError(t, os.WriteFile(attempt.TokenFile, []byte(testToken), 0o600))
	return attempt
}

// apply writes setup's files and changes the environment of the test as setup
// says.
func apply(t *testing.T, setup identityenv.Setup) {
	t.Helper()
	for _, file := range setup.Files {
		require.NoError(t, os.WriteFile(file.Path, file.Content, file.Mode))
	}
	for name, value := range setup.Env {
		t.Setenv(name, value)
	}
	for _, name := range setup.Unset {
		// Setenv restores the variable when the test ends.
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
}

// roundTripper answers each request with the JSON of what it returns, or fails
// the request when that is nil.
type roundTripper func(*http.Request) any

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	body := f(r)
	if body == nil {
		return nil, fmt.Errorf("unexpected request to %s", r.URL)
	}
	content, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(string(content))),
		Request:    r,
	}, nil
}

// Do makes roundTripper a transport of the Azure SDK.
func (f roundTripper) Do(r *http.Request) (*http.Response, error) { return f.RoundTrip(r) }
