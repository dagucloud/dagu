// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package identityenv decides the files and environment variables through
// which a step's process uses a workload identity (Spec 116 §Files and
// Variables). It writes no file and calls no provider.
package identityenv

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/connection/vaultauth"
)

// Setup is what a step's process needs to use one identity.
type Setup struct {
	// Files are the files to write before the process starts.
	Files []File
	// Env holds the variables to set. An empty value is set too: it overrides
	// the setting that a tool would otherwise read from its config file.
	Env map[string]string
	// Unset names the variables to remove from what the process would inherit.
	// Each would make a tool use other credentials than the identity's, or
	// send them to another server.
	Unset []string
}

// File is a file to write.
type File struct {
	Path    string
	Content []byte
	Mode    fs.FileMode
}

// fileMode is the mode of each file: only the Dagu user reads it.
const fileMode fs.FileMode = 0o600

// Attempt locates the files of one step attempt.
type Attempt struct {
	// Dir is the attempt's own directory, an absolute path. Each provider uses
	// different names in it, so the identities of a step can share it.
	Dir string
	// ConfigDir is the absolute path of a directory that a tool of the attempt
	// may create to keep its login. The tool must be able to write there, also
	// when Dir is read-only.
	ConfigDir string
	// TokenFile is the absolute path of the file with the identity's token.
	TokenFile string
}

// AWSTarget is an IAM role that trusts the token.
type AWSTarget struct {
	RoleARN string
	// Region may be empty.
	Region string
	// SessionName names the role session, as AWSSessionName builds it.
	SessionName string
}

// AWS returns the setup of an aws identity. The AWS CLI and SDKs call
// AssumeRoleWithWebIdentity themselves and read the token file on each call.
func AWS(attempt Attempt, target AWSTarget) Setup {
	credentials := File{Path: filepath.Join(attempt.Dir, "aws-credentials"), Mode: fileMode}
	setup := Setup{
		Files: []File{credentials},
		Env: map[string]string{
			"AWS_WEB_IDENTITY_TOKEN_FILE": attempt.TokenFile,
			"AWS_ROLE_ARN":                target.RoleARN,
			"AWS_ROLE_SESSION_NAME":       target.SessionName,
			// An empty file hides the keys in ~/.aws/credentials, which some
			// SDKs prefer to the token file.
			"AWS_SHARED_CREDENTIALS_FILE": credentials.Path,
		},
		Unset: []string{
			"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE",
			// Older names of the same settings, which some SDKs still read.
			"AWS_ACCESS_KEY", "AWS_SECRET_KEY", "AWS_DEFAULT_PROFILE",
			// An API key that Amazon Bedrock clients send instead of the role's
			// credentials.
			"AWS_BEARER_TOKEN_BEDROCK",
		},
	}
	if target.Region != "" {
		setup.Env["AWS_REGION"] = target.Region
		// Boto3 and the AWS CLI v1 read only this name.
		setup.Env["AWS_DEFAULT_REGION"] = target.Region
	}
	return setup
}

const (
	awsSessionNamePrefix = "dagu-"
	// awsSessionNameMax is the longest RoleSessionName that AWS STS accepts.
	awsSessionNameMax = 64
)

// AWSSessionName returns the role session name of a run, which CloudTrail
// shows on each call of the session: dagu-<dag>-<run ID>, at most 64
// characters. dag is the DAG's name or path. To fit, the end of dag is cut
// first, then the start of runID. Each "/", and any other character that AWS
// STS refuses in the name, becomes ".".
func AWSSessionName(dag, runID string) string {
	dag = strings.Map(awsSessionNameRune, dag)
	runID = strings.Map(awsSessionNameRune, runID)

	room := awsSessionNameMax - len(awsSessionNamePrefix)
	dagRoom := room - len("-") - len(runID)
	if dagRoom <= 0 {
		return awsSessionNamePrefix + runID[max(0, len(runID)-room):]
	}
	return awsSessionNamePrefix + dag[:min(len(dag), dagRoom)] + "-" + runID
}

// awsSessionNameRune maps r to itself when AWS STS accepts it in a role
// session name ([\w+=,.@-]), and to "." otherwise.
func awsSessionNameRune(r rune) rune {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9',
		strings.ContainsRune("_+=,.@-", r):
		return r
	default:
		return '.'
	}
}

// GCPTarget is a workload identity pool provider that trusts the token.
type GCPTarget struct {
	// PoolProvider is the provider's resource name, such as
	// projects/123/locations/global/workloadIdentityPools/p/providers/q.
	PoolProvider string
	// ServiceAccount is the email of the service account to impersonate. Empty
	// uses the pool's principal directly.
	ServiceAccount string
	// Project may be empty.
	Project string
}

// GCP returns the setup of a gcp identity. Google's client libraries, gcloud,
// and bq trade the token themselves, as the credential file tells them.
func GCP(attempt Attempt, target GCPTarget) (Setup, error) {
	credentials := gcpCredentials{ //nolint:gosec // fixed endpoints and a token type, not credentials
		Type:             "external_account",
		Audience:         "//iam.googleapis.com/" + target.PoolProvider,
		SubjectTokenType: "urn:ietf:params:oauth:token-type:jwt",
		TokenURL:         "https://sts.googleapis.com/v1/token",
		CredentialSource: gcpCredentialSource{File: attempt.TokenFile},
	}
	if target.ServiceAccount != "" {
		credentials.ServiceAccountImpersonationURL = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" +
			target.ServiceAccount + ":generateAccessToken"
	}
	content, err := json.MarshalIndent(credentials, "", "  ")
	if err != nil {
		return Setup{}, fmt.Errorf("encode the Google credential file: %w", err)
	}

	file := File{
		Path:    filepath.Join(attempt.Dir, "gcp-credentials.json"),
		Content: append(content, '\n'),
		Mode:    fileMode,
	}
	setup := Setup{
		Files: []File{file},
		Env: map[string]string{
			// Client libraries read the first, gcloud and bq the second.
			"GOOGLE_APPLICATION_CREDENTIALS":         file.Path,
			"CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE": file.Path,
			// gcloud prefers a token file to the credential file, and would act
			// as an account to impersonate. Empty values also override what
			// the Dagu user's gcloud config says.
			"CLOUDSDK_AUTH_ACCESS_TOKEN_FILE":           "",
			"CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT": "",
		},
		// gcloud prefers this token to the credential file.
		Unset: []string{"CLOUDSDK_AUTH_ACCESS_TOKEN"},
	}
	if target.Project != "" {
		setup.Env["GOOGLE_CLOUD_PROJECT"] = target.Project
		setup.Env["CLOUDSDK_CORE_PROJECT"] = target.Project
	}
	return setup, nil
}

// gcpCredentials is Google's external account credential file
// (https://google.aip.dev/auth/4117).
type gcpCredentials struct {
	Type                           string              `json:"type"`
	Audience                       string              `json:"audience"`
	SubjectTokenType               string              `json:"subject_token_type"`
	TokenURL                       string              `json:"token_url"`
	ServiceAccountImpersonationURL string              `json:"service_account_impersonation_url,omitempty"`
	CredentialSource               gcpCredentialSource `json:"credential_source"`
}

type gcpCredentialSource struct {
	File string `json:"file"`
}

// AzureTarget is a Microsoft Entra application or managed identity that trusts
// the token.
type AzureTarget struct {
	TenantID string
	ClientID string
	// AuthorityHost is the URL of the Entra authority. Empty means that of
	// Azure's public cloud.
	AuthorityHost string
}

// Azure returns the setup of an azure identity. The Azure client libraries
// trade the token themselves. The Azure CLI needs its own login, which it keeps
// in the attempt's config directory.
func Azure(attempt Attempt, target AzureTarget) Setup {
	setup := Setup{
		Env: map[string]string{
			"AZURE_FEDERATED_TOKEN_FILE": attempt.TokenFile,
			"AZURE_CLIENT_ID":            target.ClientID,
			"AZURE_TENANT_ID":            target.TenantID,
			// The Azure CLI creates the directory, and fails to start when it
			// cannot write there.
			"AZURE_CONFIG_DIR": attempt.ConfigDir,
		},
		Unset: []string{
			"AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH",
			"AZURE_USERNAME", "AZURE_PASSWORD",
			// It can make DefaultAzureCredential skip the token file.
			"AZURE_TOKEN_CREDENTIALS",
		},
	}
	if target.AuthorityHost != "" {
		setup.Env["AZURE_AUTHORITY_HOST"] = target.AuthorityHost
	} else {
		setup.Unset = append(setup.Unset, "AZURE_AUTHORITY_HOST")
	}
	return setup
}

// Vault returns the setup of a vault identity, for a process that uses token,
// the Vault token of a login to target.
func Vault(target vaultauth.Target, token string) Setup {
	setup := Setup{
		Env: map[string]string{
			"VAULT_ADDR":  target.Address,
			"VAULT_TOKEN": token,
		},
		Unset: []string{
			// Vault's tools prefer an agent's address to VAULT_ADDR, and would
			// send it the token.
			"VAULT_AGENT_ADDR",
			// The login verified the server, so the process can too.
			"VAULT_SKIP_VERIFY",
		},
	}
	if target.Namespace != "" {
		setup.Env["VAULT_NAMESPACE"] = target.Namespace
	} else {
		// The token belongs to the root namespace.
		setup.Unset = append(setup.Unset, "VAULT_NAMESPACE")
	}
	if target.CACert != "" {
		setup.Env["VAULT_CACERT"] = target.CACert
	}
	return setup
}

// OIDC returns the setup of an oidc identity, whose token the step's own code
// reads.
func OIDC(attempt Attempt) Setup {
	return Setup{Env: map[string]string{runenv.EnvKeyDAGRunIdentityTokenFile: attempt.TokenFile}}
}
