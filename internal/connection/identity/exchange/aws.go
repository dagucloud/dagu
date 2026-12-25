// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package exchange

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsarn "github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
)

const (
	callAssumeRole     = "AWS STS AssumeRoleWithWebIdentity"
	callCallerIdentity = "AWS STS GetCallerIdentity"

	// awsSessionName names the role session in CloudTrail and in the
	// assumed role's ARN.
	awsSessionName = "dagu-identity-test"
	// awsSessionSeconds is the shortest session that STS grants.
	awsSessionSeconds = 900
	// awsUnknownError is the SDK's code for an error response that is not
	// one of STS, such as a proxy's.
	awsUnknownError = "UnknownError"
)

// defaultRegions holds, by partition, the Region whose STS endpoint is
// called for a target without one. STS cannot be deactivated in us-east-1
// and cn-north-1.
var defaultRegions = map[string]string{
	"aws":        "us-east-1",
	"aws-cn":     "cn-north-1",
	"aws-us-gov": "us-gov-west-1",
}

// AWSTarget is an IAM role.
type AWSTarget struct {
	RoleARN string
	// Region is the Region whose STS endpoint is called. When empty, it is
	// one of the role's partition.
	Region string
}

// AWS assumes the target's role with token and returns the ARN that
// GetCallerIdentity gives for the role session.
func (c Client) AWS(ctx context.Context, target AWSTarget, token string) (string, error) {
	region, err := target.region()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, tradeTimeout)
	defer cancel()
	options := sts.Options{Region: region, HTTPClient: c.httpClient(), Retryer: aws.NopRetryer{}}
	if c.Endpoints.AWSSTS != "" {
		options.BaseEndpoint = aws.String(c.Endpoints.AWSSTS)
	}
	client := sts.New(options)
	secrets := masking.NewValueMasker([]string{token})

	role, err := client.AssumeRoleWithWebIdentity(ctx, &sts.AssumeRoleWithWebIdentityInput{
		RoleArn:          aws.String(target.RoleARN),
		RoleSessionName:  aws.String(awsSessionName),
		WebIdentityToken: aws.String(token),
		DurationSeconds:  aws.Int32(awsSessionSeconds),
	})
	if err != nil {
		return "", awsError(ctx, callAssumeRole, err, secrets)
	}
	if role.Credentials == nil {
		return "", errors.New(callAssumeRole + ": the response holds no credentials")
	}
	keyID, key, session := aws.ToString(role.Credentials.AccessKeyId),
		aws.ToString(role.Credentials.SecretAccessKey), aws.ToString(role.Credentials.SessionToken)
	secrets.Add(keyID, key, session)

	caller, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}, func(o *sts.Options) {
		o.Credentials = credentials.NewStaticCredentialsProvider(keyID, key, session)
	})
	if err != nil {
		return "", awsError(ctx, callCallerIdentity, err, secrets)
	}
	if aws.ToString(caller.Arn) == "" {
		return "", errors.New(callCallerIdentity + ": the response holds no ARN")
	}
	return *caller.Arn, nil
}

// Host returns the host that AWS sends the token to, or "" when the target has
// no Region to call.
func (t AWSTarget) Host() string {
	region, err := t.region()
	if err != nil {
		return ""
	}
	endpoint, err := sts.NewDefaultEndpointResolverV2().ResolveEndpoint(context.Background(), sts.EndpointParameters{Region: aws.String(region)})
	if err != nil {
		return ""
	}
	return endpoint.URI.Host
}

func (t AWSTarget) region() (string, error) {
	if t.Region != "" {
		return t.Region, nil
	}
	role, err := awsarn.Parse(t.RoleARN)
	if err != nil {
		return "", fmt.Errorf("role ARN %q: %w", t.RoleARN, err)
	}
	region, ok := defaultRegions[role.Partition]
	if !ok {
		return "", fmt.Errorf("role ARN %q: set a region for the partition %q", t.RoleARN, role.Partition)
	}
	return region, nil
}

// awsError returns the error of a failed STS call. Of the errors in err's
// chain, it keeps only one of the transport or of ctx: the SDK's own errors
// hold the request and the response.
func awsError(ctx context.Context, call string, err error, secrets *masking.Masker) error {
	resp, answered := errors.AsType[*smithyhttp.ResponseError](err)
	if refused, ok := errors.AsType[smithy.APIError](err); ok && answered && refused.ErrorCode() != awsUnknownError {
		return refusal(call, resp.HTTPStatusCode(), refused.ErrorCode(), refused.ErrorMessage(), secrets)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", call, ctx.Err())
	}
	if transport, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Errorf("%s: %w", call, transport)
	}
	if answered && resp.HTTPStatusCode() != http.StatusOK {
		return statusError(call, resp.HTTPStatusCode())
	}
	if _, ok := errors.AsType[*smithy.DeserializationError](err); ok {
		return fmt.Errorf("%s: the response is not the expected XML", call)
	}
	return fmt.Errorf("%s: %s", call, secrets.MaskString(err.Error()))
}
