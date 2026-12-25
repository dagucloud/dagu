// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsarn "github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/runtime/identityenv"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

const awsSecretsManagerProvider = "aws"

func init() {
	registerResolver(awsSecretsManagerProvider, func(_ []string) Resolver {
		return &awsSecretsManagerResolver{}
	})
}

type awsSecretsManagerResolver struct {
	mu            sync.Mutex
	clientFactory func(context.Context) (awsSecretsManagerClient, error)
	client        awsSecretsManagerClient
}

type awsSecretReference struct {
	key    string
	region string
}

func (r *awsSecretsManagerResolver) Name() string {
	return awsSecretsManagerProvider
}

func (r *awsSecretsManagerResolver) Validate(ref secretref.Ref) error {
	_, err := parseAWSSecretReference(ref)
	return err
}

func parseAWSSecretReference(ref secretref.Ref) (awsSecretReference, error) {
	key := strings.TrimSpace(ref.Key)
	if key == "" {
		return awsSecretReference{}, fmt.Errorf("key (AWS Secrets Manager secret name or ARN) is required")
	}
	parsed, isARN, err := parseAWSSecretsManagerARN(key)
	if err != nil {
		return awsSecretReference{}, err
	}
	region := strings.TrimSpace(ref.Options["region"])
	if isARN && region != "" && region != parsed.Region {
		return awsSecretReference{}, fmt.Errorf("options.region %q conflicts with AWS Secrets Manager ARN region %q", region, parsed.Region)
	}
	if isARN {
		region = parsed.Region
	}
	for option := range ref.Options {
		switch option {
		case "field", "region", "version_id", "version_stage":
		default:
			return awsSecretReference{}, fmt.Errorf("unsupported option %q", option)
		}
	}
	return awsSecretReference{key: key, region: region}, nil
}

func (r *awsSecretsManagerResolver) CheckCapability(secretref.Ref) CheckCapability {
	return CheckCapabilityRequiresValueRead
}

func (r *awsSecretsManagerResolver) Resolve(ctx context.Context, ref secretref.Ref) (string, error) {
	parsed, err := parseAWSSecretReference(ref)
	if err != nil {
		return "", err
	}
	client, err := r.getClient(ctx)
	if err != nil {
		return "", err
	}
	region := cmp.Or(parsed.region, configuredAWSRegion(ctx))
	return readAWSSecret(ctx, client, parsed.key, region, ref.Options)
}

func (r *awsSecretsManagerResolver) resolveAs(ctx context.Context, token *identity.Token, ref secretref.Ref) (string, error) {
	parsed, err := parseAWSSecretReference(ref)
	if err != nil {
		return "", err
	}
	region := cmp.Or(token.Target.AWS.Region, configuredAWSRegion(ctx))
	// The role's account need not have the region of a secret that another
	// account shares, so the trade prefers its own.
	client, err := newAWSIdentityClient(ctx, cmp.Or(region, parsed.region), token)
	if err != nil {
		return "", err
	}
	return readAWSSecret(ctx, client, parsed.key, cmp.Or(parsed.region, region), ref.Options)
}

// configuredAWSRegion returns the setting secrets.aws.region.
func configuredAWSRegion(ctx context.Context) string {
	return strings.TrimSpace(config.GetConfig(ctx).Secrets.AWS.Region)
}

// readAWSSecret returns the value of the secret key as options select it. An
// empty region leaves the client its own.
func readAWSSecret(ctx context.Context, client awsSecretsManagerClient, key, region string, options map[string]string) (string, error) {
	input := &secretsmanager.GetSecretValueInput{SecretId: aws.String(key)}
	if versionID := options["version_id"]; versionID != "" {
		input.VersionId = aws.String(versionID)
	}
	if versionStage := options["version_stage"]; versionStage != "" {
		input.VersionStage = aws.String(versionStage)
	}
	var requestOptions []func(*secretsmanager.Options)
	if region != "" {
		requestOptions = append(requestOptions, func(options *secretsmanager.Options) {
			options.Region = region
		})
	}
	output, err := client.GetSecretValue(ctx, input, requestOptions...)
	if err != nil {
		if _, ok := errors.AsType[*types.ResourceNotFoundException](err); ok {
			return "", fmt.Errorf("AWS Secrets Manager secret %q was not found: %w", key, err)
		}
		return "", fmt.Errorf("failed to read AWS Secrets Manager secret %q: %w", key, err)
	}
	if output == nil {
		return "", fmt.Errorf("AWS Secrets Manager returned no result for secret %q", key)
	}

	var value string
	switch {
	case output.SecretString != nil:
		value = *output.SecretString
	case output.SecretBinary != nil:
		value = base64.StdEncoding.EncodeToString(output.SecretBinary)
	default:
		return "", fmt.Errorf("AWS Secrets Manager secret %q has no value", key)
	}
	return selectJSONField(value, options["field"])
}

func (r *awsSecretsManagerResolver) CheckAccessibility(ctx context.Context, ref secretref.Ref) error {
	_, err := r.Resolve(ctx, ref)
	return err
}

func (r *awsSecretsManagerResolver) getClient(ctx context.Context) (awsSecretsManagerClient, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client != nil {
		return r.client, nil
	}

	factory := r.clientFactory
	if factory == nil {
		factory = newAWSSecretsManagerClient
	}
	client, err := factory(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create AWS Secrets Manager client: %w", err)
	}
	r.client = client
	return r.client, nil
}

func parseAWSSecretsManagerARN(key string) (awsarn.ARN, bool, error) {
	if !strings.HasPrefix(key, "arn:") {
		return awsarn.ARN{}, false, nil
	}
	parsed, err := awsarn.Parse(key)
	if err != nil {
		return awsarn.ARN{}, true, fmt.Errorf("invalid AWS Secrets Manager ARN: %w", err)
	}
	if parsed.Service != "secretsmanager" || parsed.Region == "" || parsed.AccountID == "" || !strings.HasPrefix(parsed.Resource, "secret:") {
		return awsarn.ARN{}, true, fmt.Errorf("ARN must identify an AWS Secrets Manager secret")
	}
	return parsed, true, nil
}

type awsSecretsManagerClient interface {
	GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

func newAWSSecretsManagerClient(ctx context.Context) (awsSecretsManagerClient, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	return secretsmanager.NewFromConfig(cfg), nil
}

// newAWSIdentityClient returns a client with the credentials of the role that
// token assumes. An empty region means that of the process. The endpoints and
// other settings are those of the process too, but none of its credentials.
func newAWSIdentityClient(ctx context.Context, region string, token *identity.Token) (awsSecretsManagerClient, error) {
	dag, runID, err := token.DAGRun()
	if err != nil {
		return nil, err
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(region),
		// It keeps the SDK from looking for the credentials of the process.
		awsconfig.WithCredentialsProvider(aws.AnonymousCredentials{}),
	)
	if err != nil {
		return nil, fmt.Errorf("load the AWS settings: %w", err)
	}
	if cfg.Region == "" {
		return nil, errors.New("no AWS region is set; set options.region of the secret or region of the identity")
	}
	cfg.Credentials = aws.NewCredentialsCache(stscreds.NewWebIdentityRoleProvider(
		sts.NewFromConfig(cfg), token.Target.AWS.RoleARN, awsIdentityToken(token.Value),
		func(options *stscreds.WebIdentityRoleOptions) {
			options.RoleSessionName = identityenv.AWSSessionName(dag, runID)
		},
	))
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		return nil, refusal(token, err)
	}
	return secretsmanager.NewFromConfig(cfg), nil
}

// awsIdentityToken gives the SDK an identity token from memory.
type awsIdentityToken string

func (t awsIdentityToken) GetIdentityToken() ([]byte, error) {
	return []byte(t), nil
}
