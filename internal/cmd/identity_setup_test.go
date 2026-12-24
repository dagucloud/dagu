// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// newIdentityHome is newNamespacesHome with workload identity on, whose server
// is connected to test.CloudURL.
func newIdentityHome(t *testing.T, namespaces bool) namespacesHome {
	t.Helper()
	return newConnectedHome(t, namespaces, test.CloudURL)
}

func newConnectedHome(t *testing.T, namespaces bool, cloudURL string) namespacesHome {
	t.Helper()
	h := newNamespacesHome(t, namespaces)
	h.configure(t, identityConfig(cloudURL))
	test.ConnectToCloud(t, &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(h.home, "data")}})
	return h
}

// identityConfig returns the lines of a configuration file that turn workload
// identity on, with the Dagu Cloud at cloudURL.
func identityConfig(cloudURL string) string {
	return "experimental_workload_identity: true\nlicense: {cloud_url: '" + cloudURL + "'}\n"
}

// configure adds text to the home's configuration file.
func (h namespacesHome) configure(t *testing.T, text string) {
	t.Helper()
	f, err := os.OpenFile(h.config, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// identityServer is a home whose commands ask a server that answers as fake
// does.
type identityServer struct {
	namespacesHome
	fake *fakeConnectionAPI
}

func newIdentityServer(t *testing.T, replies map[string]any) identityServer {
	t.Helper()
	fake, _ := newFakeConnectionAPI(t, replies)
	server := httptest.NewServer(http.StripPrefix("/api/v1", http.HandlerFunc(fake.serve)))
	t.Cleanup(server.Close)
	address, err := url.Parse(server.URL)
	require.NoError(t, err)
	h := newNamespacesHome(t, false)
	h.configure(t, "experimental_workload_identity: true\nport: "+address.Port()+"\nhost: "+address.Hostname()+"\n")
	return identityServer{h, fake}
}

func (s identityServer) run(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	return s.runDagu(t, []*cobra.Command{Identity()}, append([]string{"identity"}, args...)...)
}

func testIdentitySetup() api.IdentitySetup {
	return api.IdentitySetup{
		Provider: api.ConnectionProviderNameAws, Identity: api.ConnectionIdentity{RoleArn: new(testRoleARN), Audience: new("sts.amazonaws.com")},
		Issuer: new("https://console.example.com/oidc/servers/1"), Subject: new("server:1:namespace:default:dag:etl"),
		Cli: new("aws iam create-role\n"), Terraform: new("resource {}\n"),
		Notes: []api.IdentitySetupNote{{Message: "Know this."}},
	}
}

// Stdout holds the document alone, so that a shell can run it. What the tokens
// name and the next command go to stderr.
func TestIdentitySetupCommand(t *testing.T) {
	t.Parallel()
	s := newIdentityServer(t, map[string]any{"POST /identity/setup": testIdentitySetup()})
	stdout, stderr, err := s.run(t, "setup", "etl")
	require.NoError(t, err)
	assert.Equal(t, "aws iam create-role\n", stdout)
	assert.Regexp(t, `Subject: +server:1:namespace:default:dag:etl\n`, stderr)
	assert.Regexp(t, `Role ARN: +`+testRoleARN+`\n`, stderr)
	assert.Contains(t, stderr, "Know this.")
	assert.Contains(t, stderr, "'dagu identity setup etl | sh'")
	assert.Contains(t, stderr, "Then run 'dagu identity test etl'.")
	var body api.IdentityRequest
	s.fake.body(t, "POST /identity/setup", &body)
	assert.Equal(t, api.IdentityRequest{Dag: new("etl")}, body)

	stdout, stderr, err = s.run(t, "setup", "etl", "--identity=warehouse", "--library", "--workspace=ops", "--format=terraform")
	require.NoError(t, err)
	assert.Equal(t, "resource {}\n", stdout)
	assert.Contains(t, stderr, "'dagu identity test etl --identity warehouse --library --workspace ops'")
	s.fake.body(t, "POST /identity/setup", &body)
	assert.Equal(t, api.IdentityRequest{Dag: new("etl"), Identity: new("warehouse")}, body)
	assert.Equal(t, "POST /identity/setup?library=true&workspace=ops", s.fake.sent()[1])

	// Without a document, the relying party states its trust in its own way.
	setup := testIdentitySetup()
	setup.Cli, setup.Terraform = nil, nil
	s.fake.set("POST /identity/setup", setup)
	stdout, stderr, err = s.run(t, "setup", "etl")
	require.NoError(t, err)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "accept only this issuer, subject, and audience")

	// A script that is piped into a shell must not look like a success.
	setup.Error = new("this server cannot sign identity tokens")
	s.fake.set("POST /identity/setup", setup)
	stdout, stderr, err = s.run(t, "setup", "etl")
	require.EqualError(t, err, *setup.Error)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "server:1:namespace:default:dag:etl")
}

func TestIdentityTestCommand(t *testing.T) {
	t.Parallel()
	tested := api.IdentityTest{
		Ok: true, Issuer: "https://console.example.com/oidc/servers/1", Subject: "server:1:namespace:default:dag:etl", Audience: "sts.amazonaws.com",
		Principal: new("arn:aws:sts::111122223333:assumed-role/dagu-backup/test"), Trust: "The trust policy must accept it.", Notes: []string{},
	}
	s := newIdentityServer(t, map[string]any{"POST /identity/test": tested})
	stdout, _, err := s.run(t, "test", "etl")
	require.NoError(t, err)
	assert.Equal(t, `Issuer:       https://console.example.com/oidc/servers/1
Subject:      server:1:namespace:default:dag:etl
Audience:     sts.amazonaws.com
Accepted as:  arn:aws:sts::111122223333:assumed-role/dagu-backup/test
`, stdout)
	var body api.IdentityRequest
	s.fake.body(t, "POST /identity/test", &body)
	assert.Equal(t, api.IdentityRequest{Dag: new("etl")}, body)

	// Without a principal, a pass doesn't look like access.
	open := tested
	open.Principal, open.Notes = nil, []string{"It does not look at roles."}
	s.fake.set("POST /identity/test", open)
	stdout, _, err = s.run(t, "test", "etl")
	require.NoError(t, err)
	assert.NotContains(t, stdout, "Accepted")
	assert.Regexp(t, `Not tested: +whether a run gets access\n\nThe trust policy must accept it\.\n\nIt does not look at roles\.\n$`, stdout)

	// A refusal comes with the provider's words, whose control characters are
	// dropped, the trust that is needed, and the command that prints it.
	tested.Ok, tested.Principal, tested.Error = false, nil, new("AccessDenied: \x1b[31mNot authorized")
	tested.Notes = []string{"The key is new."}
	s.fake.set("POST /identity/test", tested)
	stdout, _, err = s.run(t, "test", "etl", "--identity=warehouse")
	require.ErrorContains(t, err, "run 'dagu identity setup etl --identity warehouse'")
	assert.Regexp(t, `Failed: +AccessDenied: \[31mNot authorized\n\nThe trust policy must accept it\.\n\nThe key is new\.\n$`, stdout)
}

// Each wrong turn says what to run or to write next.
func TestIdentityCommandErrors(t *testing.T) {
	t.Parallel()
	s := newIdentityServer(t, map[string]any{
		"POST /identity/setup": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"There is no DAG etl"}`))
		}),
	})
	for name, tt := range map[string]struct {
		args []string
		want string
	}{
		"NoDAG":      {[]string{"test"}, "name a DAG\nUsage: dagu identity test <dag>"},
		"Path":       {[]string{"setup", "./dags/etl.yaml"}, "Run 'dagu identity setup etl.yaml'"},
		"Format":     {[]string{"setup", "etl", "--format=json"}, "--format must be cli, terraform, or keys"},
		"MissingDAG": {[]string{"setup", "etl"}, "There is no DAG etl"},
		// The fake serves no such path, as a server with the switch off.
		"SwitchOff": {[]string{"test", "etl"}, "experimental_workload_identity is off there"},
	} {
		stdout, _, err := s.run(t, tt.args...)
		require.ErrorContains(t, err, tt.want, name)
		assert.Empty(t, stdout, name)
	}

	// Nothing listens on port 1, as nettest.RefusedAddr says.
	stopped := newNamespacesHome(t, false)
	stopped.configure(t, "experimental_workload_identity: true\nhost: 127.0.0.1\nport: 1\n")
	_, _, err := stopped.runDagu(t, []*cobra.Command{Identity()}, "identity", "setup", "etl")
	require.ErrorContains(t, err, "Start it with 'dagu start-all'")
}
