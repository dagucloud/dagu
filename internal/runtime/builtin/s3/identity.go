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

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
)

// The variables that give a step its aws identity (Spec 116), as the AWS SDKs
// name them.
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
	// tokenFile holds the identity's token. Dagu replaces its content while the
	// step runs.
	tokenFile   string
	roleARN     string
	sessionName string
	// region is the region that the identity sets, or empty.
	region string
	// stsEndpoint replaces the STS endpoint of the region, or is empty.
	stsEndpoint string
}

// stepWebIdentity returns the aws identity of step, or nil when it has none.
// A step that has one but did not get its variables fails, so that the
// credentials of the Dagu process never take the place of the identity.
func stepWebIdentity(ctx context.Context, step ir.Step) (*webIdentity, error) {
	env := runtimepkg.GetEnv(ctx)
	hasAWS, err := namesAWS(ctx, env.Connections, env.DAG.IdentitiesOf(step))
	if err != nil || !hasAWS {
		return nil, err
	}
	identity := &webIdentity{
		tokenFile:   identityVariable(env.Scope, envTokenFile),
		roleARN:     identityVariable(env.Scope, envRoleARN),
		sessionName: identityVariable(env.Scope, envRoleSessionName),
		region:      identityVariable(env.Scope, envRegion),
	}
	if identity.tokenFile == "" || identity.roleARN == "" {
		return nil, fmt.Errorf("the step has an aws identity, but got no %s and %s for it", envTokenFile, envRoleARN)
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

// identityVariable returns the variable key of the step's environment. A
// variable of the Dagu process does not count: it can hold an identity of the
// process, such as the role of a Kubernetes service account.
func identityVariable(scope *cmnvalue.EnvScope, key string) string {
	entry, ok := scope.GetEntry(key)
	if !ok || entry.Source == cmnvalue.EnvSourceOS {
		return ""
	}
	return entry.Value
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
	return stscreds.NewWebIdentityRoleProvider(sts.New(options), i.roleARN, stscreds.IdentityTokenFile(i.tokenFile),
		func(o *stscreds.WebIdentityRoleOptions) { o.RoleSessionName = i.sessionName })
}
