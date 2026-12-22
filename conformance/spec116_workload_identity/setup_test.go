// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// identitySetup is what the setup API answers.
type identitySetup struct {
	Identity       map[string]string `json:"identity"`
	Issuer         string            `json:"issuer"`
	Subject        string            `json:"subject"`
	Terraform      string            `json:"terraform"`
	CLI            string            `json:"cli"`
	CloudFormation *struct {
		CLI     string `json:"cli"`
		Account string `json:"account"`
	} `json:"cloudFormation"`
	Error string `json:"error"`
}

func (s server) setup(t *testing.T, body string) identitySetup {
	t.Helper()
	status, answer := s.do(t, http.MethodPost, "/identity/setup", body)
	require.Equal(t, http.StatusOK, status, answer)
	var setup identitySetup
	require.NoError(t, json.Unmarshal([]byte(answer), &setup))
	return setup
}

// Setup API: the setup names the claims that the server's tokens have, and
// every form of a DAG's setup pins them.
func TestSetupAPI(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s := newIssuerServer(t)
	s.env = append(s.env, "DAGU_HOME="+home, "DAGU_IDENTITY_ISSUER="+staticIssuer)
	dags := filepath.Join(home, "dags")
	require.NoError(t, os.MkdirAll(dags, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dags, "nightly.yaml"), []byte(
		"identity: {aws: \"arn:aws:iam::111122223333:role/dagu-etl\"}\n"+
			"secrets:\n  - {name: DB_PASSWORD, provider: aws, key: etl/db-password}\nsteps:\n  - id: load\n    run: \"true\"\n"), 0o600))
	s.start(t)

	status, answer := s.do(t, http.MethodPost, "/connections",
		`{"name": "partner", "provider": "oidc", "services": [], "identity": {"audience": "https://api.example.com", "scope": "namespace"}}`)
	require.Equal(t, http.StatusCreated, status, answer)
	setup := s.setup(t, `{"connection": "partner"}`)
	assert.Empty(t, setup.Error)
	assert.Empty(t, setup.CLI)

	status, answer = s.do(t, http.MethodPost, "/connections/partner/test", "")
	require.Equal(t, http.StatusOK, status, answer)
	var tested struct {
		Identity struct{ Issuer, Subject, Audience string } `json:"identity"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &tested))
	assert.Equal(t, tested.Identity.Issuer, setup.Issuer)
	assert.Equal(t, tested.Identity.Subject, setup.Subject)
	assert.Equal(t, tested.Identity.Audience, setup.Identity["audience"])

	status, answer = s.do(t, http.MethodGet, "/dags/nightly", "")
	require.Equal(t, http.StatusOK, status, answer)
	var details struct {
		DAG struct {
			Identities []struct {
				Provider string          `json:"provider"`
				Identity json.RawMessage `json:"identity"`
				Steps    []string        `json:"steps"`
				Secrets  []string        `json:"secrets"`
			} `json:"identities"`
		} `json:"dag"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &details))
	require.Len(t, details.DAG.Identities, 1)
	named := details.DAG.Identities[0]
	assert.Equal(t, []string{"load"}, named.Steps)
	assert.Equal(t, []string{"DB_PASSWORD"}, named.Secrets)
	aws := s.setup(t, `{"dag": "nightly", "provider": "`+named.Provider+`", "identity": `+string(named.Identity)+`}`)
	assert.Equal(t, setup.Subject+":dag:nightly", aws.Subject)
	require.NotNil(t, aws.CloudFormation)
	assert.Equal(t, "111122223333", aws.CloudFormation.Account)
	for form, document := range map[string]string{"terraform": aws.Terraform, "cli": aws.CLI, "cloudFormation": aws.CloudFormation.CLI} {
		for _, pinned := range []string{strings.TrimPrefix(staticIssuer, "https://"), aws.Subject, "sts.amazonaws.com"} {
			assert.Contains(t, document, pinned, form)
		}
	}

	status, _ = startServer(t).do(t, http.MethodPost, "/identity/setup", `{"connection": "partner"}`)
	assert.Equal(t, http.StatusNotFound, status, "with the switch off")
}
