// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package exchange_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity/exchange"
)

const (
	identityToken = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJzZXJ2ZXI6MSJ9.c2lnbmF0dXJl"

	roleARN    = "arn:aws:iam::111122223333:role/dagu-backup"
	sessionARN = "arn:aws:sts::111122223333:assumed-role/dagu-backup/dagu-identity-test"
	awsKeyID   = "ASIAEXAMPLEKEYID"
	awsKey     = "wJalrXUtnFEMI/K7MDENG+EXAMPLE"
	awsSession = "AQoDYXdzEE0a8ANX+IEXAMPLE/session=="

	poolProvider   = "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka"
	serviceAccount = "loader@example-plant.iam.gserviceaccount.com"
	federatedToken = "federated-access-token"
	accountToken   = "service-account-access-token"

	tenantID   = "aaaabbbb-0000-cccc-1111-dddd2222eeee"
	clientID   = "00001111-aaaa-2222-bbbb-3333cccc4444"
	entraToken = "entra-access-token"
)

// answer is a fake cloud's response to one call.
type answer struct {
	status int
	body   string
}

// request is a call that a fake cloud received.
type request struct {
	url    string
	header http.Header
	body   string
	form   url.Values
}

// fakeCloud answers each request with the next of its answers, whatever
// host the request names, and records it.
type fakeCloud struct {
	t        *testing.T
	answers  []answer
	requests []request
}

func (f *fakeCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	assert.NoError(f.t, err)
	form, _ := url.ParseQuery(string(body))
	f.requests = append(f.requests, request{url: r.URL.String(), header: r.Header, body: string(body), form: form})
	if !assert.NotEmpty(f.t, f.answers, "unexpected request to %s", r.URL) {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	next := f.answers[0]
	f.answers = f.answers[1:]
	if next.status == http.StatusTemporaryRedirect {
		w.Header().Set("Location", "https://elsewhere.example.com/")
	}
	w.WriteHeader(next.status)
	_, _ = io.WriteString(w, next.body)
}

func (f *fakeCloud) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	resp := w.Result()
	resp.Request = r
	return resp, nil
}

// newFake returns a client whose requests to the clouds' public endpoints
// reach a fake that gives answers in turn.
func newFake(t *testing.T, answers ...answer) (exchange.Client, *fakeCloud) {
	t.Helper()
	fake := &fakeCloud{t: t, answers: answers}
	return exchange.WithTransport(exchange.Client{}, fake), fake
}

func ok(body string) answer { return answer{http.StatusOK, body} }

var (
	assumedRole = ok(`<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleWithWebIdentityResult>
    <AssumedRoleUser><Arn>` + sessionARN + `</Arn><AssumedRoleId>AROAEXAMPLE:dagu-identity-test</AssumedRoleId></AssumedRoleUser>
    <Credentials>
      <SessionToken>` + awsSession + `</SessionToken>
      <SecretAccessKey>` + awsKey + `</SecretAccessKey>
      <Expiration>2099-10-24T23:00:23Z</Expiration>
      <AccessKeyId>` + awsKeyID + `</AccessKeyId>
    </Credentials>
  </AssumeRoleWithWebIdentityResult>
</AssumeRoleWithWebIdentityResponse>`)
	callerIdentity = ok(`<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <GetCallerIdentityResult>
    <Arn>` + sessionARN + `</Arn><UserId>AROAEXAMPLE:dagu-identity-test</UserId><Account>111122223333</Account>
  </GetCallerIdentityResult>
</GetCallerIdentityResponse>`)
	federated    = ok(`{"access_token":"` + federatedToken + `","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"Bearer","expires_in":3599}`)
	impersonated = ok(`{"accessToken":"` + accountToken + `","expireTime":"2099-10-24T23:00:23Z"}`)
	entraGranted = ok(`{"token_type":"Bearer","expires_in":3599,"access_token":"` + entraToken + `"}`)
	webPage      = "<html>" + identityToken + "</html>"
)

func awsRefusal(status int, code, message string) answer {
	return answer{status, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type><Code>` +
		code + `</Code><Message>` + message + `</Message></Error><RequestId>1</RequestId></ErrorResponse>`}
}

func TestAWS(t *testing.T) {
	for name, tc := range map[string]struct {
		target exchange.AWSTarget
		url    string
	}{
		"default": {exchange.AWSTarget{RoleARN: roleARN}, "https://sts.us-east-1.amazonaws.com/"},
		"region":  {exchange.AWSTarget{RoleARN: roleARN, Region: "eu-west-1"}, "https://sts.eu-west-1.amazonaws.com/"},
		"china":   {exchange.AWSTarget{RoleARN: "arn:aws-cn:iam::111122223333:role/r"}, "https://sts.cn-north-1.amazonaws.com.cn/"},
		"us-gov":  {exchange.AWSTarget{RoleARN: "arn:aws-us-gov:iam::111122223333:role/r"}, "https://sts.us-gov-west-1.amazonaws.com/"},
	} {
		t.Run(name, func(t *testing.T) {
			client, fake := newFake(t, assumedRole, callerIdentity)
			identity, err := client.AWS(t.Context(), tc.target, identityToken)
			require.NoError(t, err)
			assert.Equal(t, sessionARN, identity)

			require.Len(t, fake.requests, 2)
			assume, caller := fake.requests[0], fake.requests[1]
			assert.Equal(t, tc.url, assume.url)
			assert.Equal(t, url.Values{
				"Action":           {"AssumeRoleWithWebIdentity"},
				"Version":          {"2011-06-15"},
				"RoleArn":          {tc.target.RoleARN},
				"RoleSessionName":  {"dagu-identity-test"},
				"DurationSeconds":  {"900"},
				"WebIdentityToken": {identityToken},
			}, assume.form)
			assert.Empty(t, assume.header.Get("Authorization"), "the call needs no AWS credentials")

			assert.Equal(t, tc.url, caller.url)
			assert.Equal(t, "GetCallerIdentity", caller.form.Get("Action"))
			assert.Contains(t, caller.header.Get("Authorization"), "Credential="+awsKeyID+"/")
			assert.Equal(t, awsSession, caller.header.Get("X-Amz-Security-Token"))
		})
	}
}

func TestAWSNeedsRegion(t *testing.T) {
	client, _ := newFake(t)
	_, err := client.AWS(t.Context(), exchange.AWSTarget{RoleARN: "arn:aws-iso:iam::111122223333:role/r"}, identityToken)
	assert.ErrorContains(t, err, `set a region for the partition "aws-iso"`)
	_, err = client.AWS(t.Context(), exchange.AWSTarget{RoleARN: "dagu-backup"}, identityToken)
	assert.ErrorContains(t, err, `role ARN "dagu-backup"`)
}

func TestGCP(t *testing.T) {
	client, fake := newFake(t, federated)
	identity, err := client.GCP(t.Context(), exchange.GCPTarget{PoolProvider: poolProvider}, identityToken)
	require.NoError(t, err)
	assert.Equal(t, poolProvider, identity)

	require.Len(t, fake.requests, 1)
	assert.Equal(t, "https://sts.googleapis.com/v1/token", fake.requests[0].url)
	assert.Empty(t, fake.requests[0].header.Get("Authorization"), "Google STS may refuse the header")
	assert.Equal(t, url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"audience":             {"//iam.googleapis.com/" + poolProvider},
		"scope":                {"https://www.googleapis.com/auth/cloud-platform"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:jwt"},
		"subject_token":        {identityToken},
	}, fake.requests[0].form)
}

func TestGCPServiceAccount(t *testing.T) {
	client, fake := newFake(t, federated, impersonated)
	identity, err := client.GCP(t.Context(), exchange.GCPTarget{PoolProvider: poolProvider, ServiceAccount: serviceAccount}, identityToken)
	require.NoError(t, err)
	assert.Equal(t, serviceAccount, identity)

	require.Len(t, fake.requests, 2)
	impersonate := fake.requests[1]
	assert.Equal(t, "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/"+serviceAccount+":generateAccessToken", impersonate.url)
	assert.Equal(t, "Bearer "+federatedToken, impersonate.header.Get("Authorization"))
	assert.Equal(t, "application/json", impersonate.header.Get("Content-Type"))
	assert.JSONEq(t, `{"scope":["https://www.googleapis.com/auth/cloud-platform"]}`, impersonate.body)
}

func TestAzure(t *testing.T) {
	for name, tc := range map[string]struct{ authority, host, scope string }{
		"global": {"", "login.microsoftonline.com", "https://graph.microsoft.com/.default"},
		"slash":  {"https://login.microsoftonline.com/", "login.microsoftonline.com", "https://graph.microsoft.com/.default"},
		"us-gov": {"https://login.microsoftonline.us", "login.microsoftonline.us", "https://graph.microsoft.us/.default"},
		"china":  {"https://login.partner.microsoftonline.cn", "login.partner.microsoftonline.cn", "https://microsoftgraph.chinacloudapi.cn/.default"},
	} {
		t.Run(name, func(t *testing.T) {
			client, fake := newFake(t, entraGranted)
			target := exchange.AzureTarget{TenantID: tenantID, ClientID: clientID, AuthorityHost: tc.authority}
			identity, err := client.Azure(t.Context(), target, identityToken)
			require.NoError(t, err)
			assert.Equal(t, clientID, identity)

			require.Len(t, fake.requests, 1)
			assert.Equal(t, "https://"+tc.host+"/"+tenantID+"/oauth2/v2.0/token", fake.requests[0].url)
			assert.Equal(t, url.Values{
				"grant_type":            {"client_credentials"},
				"client_id":             {clientID},
				"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
				"client_assertion":      {identityToken},
				"scope":                 {tc.scope},
			}, fake.requests[0].form)
		})
	}
}

// The token is never sent in the clear. Azure's client libraries refuse such
// an authority host too, so a step could not use it.
func TestAzureNeedsHTTPS(t *testing.T) {
	for name, authority := range map[string]string{
		"http":      "http://login.microsoftonline.com",
		"no scheme": "login.microsoftonline.us",
		"no host":   "https:///",
	} {
		t.Run(name, func(t *testing.T) {
			client, fake := newFake(t, entraGranted)
			target := exchange.AzureTarget{TenantID: tenantID, ClientID: clientID, AuthorityHost: authority}
			identity, err := client.Azure(t.Context(), target, identityToken)
			assert.EqualError(t, err, `authority host "`+authority+`": it must be an HTTPS URL`)
			assert.Empty(t, identity)
			assert.Empty(t, fake.requests)
		})
	}
}

// The trades of each cloud, for the tests of what they have in common.
var (
	aws = func(ctx context.Context, c exchange.Client) (string, error) {
		return c.AWS(ctx, exchange.AWSTarget{RoleARN: roleARN}, identityToken)
	}
	gcp = func(ctx context.Context, c exchange.Client) (string, error) {
		return c.GCP(ctx, exchange.GCPTarget{PoolProvider: poolProvider, ServiceAccount: serviceAccount}, identityToken)
	}
	azure = func(ctx context.Context, c exchange.Client) (string, error) {
		return c.Azure(ctx, exchange.AzureTarget{TenantID: tenantID, ClientID: clientID}, identityToken)
	}
)

// A failed trade gives the cloud's error, and never the token or a
// credential, even when the cloud quotes them.
func TestRefused(t *testing.T) {
	const mask = "*******"
	for name, tc := range map[string]struct {
		trade   func(context.Context, exchange.Client) (string, error)
		answers []answer
		want    string
	}{
		"aws trust": {
			aws, []answer{awsRefusal(403, "AccessDenied", "Not authorized to perform sts:AssumeRoleWithWebIdentity")},
			"AWS STS AssumeRoleWithWebIdentity: AccessDenied: Not authorized to perform sts:AssumeRoleWithWebIdentity",
		},
		"aws quotes the token": {
			aws, []answer{awsRefusal(400, "ValidationError", "Value '"+identityToken+"' at 'webIdentityToken' failed")},
			"AWS STS AssumeRoleWithWebIdentity: ValidationError: Value '" + mask + "' at 'webIdentityToken' failed",
		},
		"aws quotes the credentials": {
			aws, []answer{assumedRole, awsRefusal(403, "SignatureDoesNotMatch", "The Canonical String should have been\n'x-amz-security-token:"+awsSession+"'")},
			"AWS STS GetCallerIdentity: SignatureDoesNotMatch: The Canonical String should have been 'x-amz-security-token:" + mask + "'",
		},
		"gcp trust": {
			gcp, []answer{{400, `{"error":"invalid_grant","error_description":"The audience in ID Token does not match."}`}},
			"Google STS token exchange: invalid_grant: The audience in ID Token does not match.",
		},
		"gcp quotes the token": {
			gcp, []answer{{400, `{"error":"invalid_request","error_description":"Invalid token ` + identityToken + `"}`}},
			"Google STS token exchange: invalid_request: Invalid token " + mask,
		},
		"gcp service account": {
			gcp, []answer{federated, {403, `{"error":{"code":403,"message":"Permission 'iam.serviceAccounts.getAccessToken' denied for ` + federatedToken + `","status":"PERMISSION_DENIED"}}`}},
			"Google IAM generateAccessToken: PERMISSION_DENIED: Permission 'iam.serviceAccounts.getAccessToken' denied for " + mask,
		},
		"azure trust": {
			azure, []answer{{401, `{"error":"invalid_client","error_description":"AADSTS700213: No matching federated identity record found.\r\nTrace ID: 1","error_codes":[700213]}`}},
			"Microsoft Entra ID token request: invalid_client: AADSTS700213: No matching federated identity record found. Trace ID: 1",
		},
		"azure without a description": {
			azure, []answer{{400, `{"error":"invalid_request"}`}},
			"Microsoft Entra ID token request: invalid_request",
		},
		"error page":          {azure, []answer{{502, webPage}}, "Microsoft Entra ID token request: HTTP status 502"},
		"aws error page":      {aws, []answer{{502, webPage}}, "AWS STS AssumeRoleWithWebIdentity: HTTP status 502"},
		"redirect":            {azure, []answer{{307, ""}}, "Microsoft Entra ID token request: HTTP status 307"},
		"aws redirect":        {aws, []answer{{307, ""}}, "AWS STS AssumeRoleWithWebIdentity: HTTP status 307"},
		"not JSON":            {azure, []answer{ok(webPage)}, "Microsoft Entra ID token request: the response is not the expected JSON"},
		"gcp no token":        {gcp, []answer{ok("{}")}, "Google STS token exchange: the response holds no access token"},
		"gcp no account":      {gcp, []answer{federated, ok("{}")}, "Google IAM generateAccessToken: the response holds no access token"},
		"aws web page":        {aws, []answer{ok(webPage)}, "AWS STS AssumeRoleWithWebIdentity: the response is not the expected XML"},
		"aws caller web page": {aws, []answer{assumedRole, ok(webPage)}, "AWS STS GetCallerIdentity: the response is not the expected XML"},
		"aws no credential":   {aws, []answer{ok("<R><AssumeRoleWithWebIdentityResult/></R>")}, "AWS STS AssumeRoleWithWebIdentity: the response holds no credentials"},
		"aws no ARN":          {aws, []answer{assumedRole, ok("<R><GetCallerIdentityResult/></R>")}, "AWS STS GetCallerIdentity: the response holds no ARN"},
	} {
		t.Run(name, func(t *testing.T) {
			client, fake := newFake(t, tc.answers...)
			identity, err := tc.trade(t.Context(), client)
			assert.EqualError(t, err, tc.want)
			assert.Empty(t, identity)
			assert.Empty(t, fake.answers, "every answer is used")
		})
	}
}

// A canceled trade reports the cancellation, so a caller can tell it from
// the cloud's refusal.
func TestCanceled(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, trade := range map[string]func(context.Context, exchange.Client) (string, error){"aws": aws, "gcp": gcp, "azure": azure} {
		t.Run(name, func(t *testing.T) {
			_, err := trade(ctx, exchange.Client{Endpoints: exchange.Endpoints{
				AWSSTS: server.URL, GoogleSTS: server.URL, Entra: server.URL,
			}})
			require.ErrorIs(t, err, context.Canceled)
			assert.NotContains(t, err.Error(), identityToken)
		})
	}
}

func TestEndpoints(t *testing.T) {
	for name, tc := range map[string]struct {
		trade   func(context.Context, exchange.Client) (string, error)
		answers []answer
		paths   []string
	}{
		"aws":   {aws, []answer{assumedRole, callerIdentity}, []string{"/", "/"}},
		"gcp":   {gcp, []answer{federated, impersonated}, []string{"/v1/token", "/v1/projects/-/serviceAccounts/" + serviceAccount + ":generateAccessToken"}},
		"azure": {azure, []answer{entraGranted}, []string{"/" + tenantID + "/oauth2/v2.0/token"}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeCloud{t: t, answers: tc.answers}
			server := httptest.NewServer(fake)
			defer server.Close()
			_, err := tc.trade(t.Context(), exchange.Client{Endpoints: exchange.Endpoints{
				AWSSTS: server.URL, GoogleSTS: server.URL, GoogleIAMCredentials: server.URL, Entra: server.URL,
			}})
			require.NoError(t, err)
			var paths []string
			for _, r := range fake.requests {
				paths = append(paths, strings.TrimPrefix(r.url, server.URL))
			}
			assert.Equal(t, tc.paths, paths)
		})
	}
}
