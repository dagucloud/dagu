// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package s3

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
)

// The variables of an aws identity (Spec 116) and of the endpoints, as the AWS
// SDKs name them.
const (
	envTokenFile       = "AWS_WEB_IDENTITY_TOKEN_FILE" //nolint:gosec // the name of a variable
	envRoleARN         = "AWS_ROLE_ARN"
	envRoleSessionName = "AWS_ROLE_SESSION_NAME"
	envRegion          = "AWS_REGION"
	envSTSEndpoint     = "AWS_ENDPOINT_URL_STS"
	envEndpoint        = "AWS_ENDPOINT_URL"
)

// roleExpiryWindow is how long before their expiry the credentials of an
// identity's role are replaced, so that no request is sent with expired ones.
const roleExpiryWindow = 5 * time.Minute

// stsTimeout bounds each request to STS. The SDK's cache of credentials
// detaches the request from the step's context, so the end of the step does not
// stop it.
const stsTimeout = 30 * time.Second

// webIdentity is the aws identity of a step.
type webIdentity struct {
	tokenFile   tokenFile
	roleARN     string
	sessionName string
	// region is that of the identity, or else of the step's own environment, or
	// empty.
	region string
	// stsEndpoint replaces the STS endpoint of the region, or is empty.
	stsEndpoint string
}

// stepWebIdentity returns the aws identity of step, or nil when it has none.
// The token and the role are those that the run made for the step. A step that
// has the identity but got none of them fails: the same variables from anywhere
// else can hold an identity of the Dagu process, such as the role of a
// Kubernetes service account.
func stepWebIdentity(ctx context.Context, step ir.Step) (*webIdentity, error) {
	env := runtimepkg.GetEnv(ctx)
	hasAWS, err := namesAWS(ctx, env.Connections, env.DAG.IdentitiesOf(step))
	if err != nil || !hasAWS {
		return nil, err
	}
	var given map[string]string
	if env.Identity != nil {
		given = env.Identity.Env
	}
	identity := &webIdentity{
		tokenFile:   tokenFile(given[envTokenFile]),
		roleARN:     given[envRoleARN],
		sessionName: given[envRoleSessionName],
	}
	if identity.tokenFile == "" || identity.roleARN == "" {
		return nil, fmt.Errorf("the step has an aws identity, but got no %s and %s for it", envTokenFile, envRoleARN)
	}
	// The scope has the identity's region in place of one that the DAG sets.
	// That of the Dagu process is for the process's own account.
	if region, ok := env.Scope.GetEntry(envRegion); ok && region.Source != cmnvalue.EnvSourceOS {
		identity.region = region.Value
	}
	// As in a run step, the endpoint can also come from the Dagu process.
	stsEndpoint, _ := env.Scope.Get(envSTSEndpoint)
	endpoint, _ := env.Scope.Get(envEndpoint)
	identity.stsEndpoint = cmp.Or(stsEndpoint, endpoint)
	return identity, nil
}

// namesAWS reports whether one of identities is of the provider aws. conns
// tells the provider of a connection.
func namesAWS(ctx context.Context, conns runtimepkg.Connections, identities []ir.Identity) (bool, error) {
	for _, identity := range identities {
		if identity.Target != nil {
			if identity.Target.Provider == ir.IdentityProviderAWS {
				return true, nil
			}
			continue
		}
		if conns == nil {
			return false, fmt.Errorf("connection %q: connections are not available to this run", identity.Connection)
		}
		conn, err := conns.Connection(ctx, identity.Connection)
		if err != nil {
			return false, err
		}
		if conn.Provider == connection.ProviderAWS {
			return true, nil
		}
	}
	return false, nil
}

// tokenFile is the path of a token file, which Dagu replaces while the step
// runs.
type tokenFile string

func (f tokenFile) GetIdentityToken() ([]byte, error) {
	return fileutil.ReadFile(string(f))
}

// credentials returns a provider of credentials of the identity's role. It
// gets them from STS, in region unless the identity sets one, and reads the
// token file each time.
func (i *webIdentity) credentials(region string) aws.CredentialsProvider {
	options := sts.Options{
		Region:     cmp.Or(i.region, region),
		HTTPClient: awshttp.NewBuildableClient().WithTimeout(stsTimeout),
	}
	if i.stsEndpoint != "" {
		options.BaseEndpoint = aws.String(i.stsEndpoint)
	}
	return stscreds.NewWebIdentityRoleProvider(sts.New(options), i.roleARN, i.tokenFile,
		func(o *stscreds.WebIdentityRoleOptions) { o.RoleSessionName = i.sessionName })
}
