// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// AWSTarget is the IAM role that a DAG assumes.
type AWSTarget struct {
	// RoleARN names the role to create.
	RoleARN string
	// Region is where the CloudFormation stack goes. IAM is global, so any
	// region of the role's partition will do. An empty Region is us-east-1,
	// or outside the partition aws, the region that the AWS CLI uses.
	Region string
	// TemplateURL is the S3 URL of the published CloudFormation template.
	// Without it, the setup has no quick-create link.
	TemplateURL string
}

var (
	// roleARNPattern captures the partition, the account, the path, and the
	// name. A path holds any printable ASCII character, as IAM allows.
	roleARNPattern = regexp.MustCompile(
		`^arn:(aws[a-z-]*):iam::([0-9]{12}):role(/(?:[!-~]+/)?)([A-Za-z0-9_+=,.@-]{1,64})$`)
	regionPattern = regexp.MustCompile(`^(?:[a-z]+(?:-[a-z]+)+-[0-9]+)?$`)
)

type awsData struct {
	Trust
	// ProviderID is the issuer as IAM names it in ARNs and condition keys.
	ProviderID string
	// ProviderInput is the JSON input of the AWS CLI for the provider.
	ProviderInput any
	Account       string
	// TerraformName follows the role, so an edit of the trust keeps it.
	TerraformName string
	RolePath      string
	RoleName      string
	Policy        iamPolicy

	Partition    string
	Region       string
	TemplateURL  string
	TemplateFile string
	// SavedTemplate is the template that the CloudFormation script saves, or
	// empty when the admin does.
	SavedTemplate string
	StackName     string
	Parameters    []stackParameter
}

type iamPolicy struct {
	Version   string
	Statement []iamStatement
}

type iamStatement struct {
	Effect    string
	Principal map[string]string
	Action    string
	Condition map[string]map[string]string
}

// AWS returns the setup of an IAM OIDC provider for the trust's issuer, and
// of a role that a token with its subject and audience may assume.
func AWS(trust Trust, target AWSTarget) (*Setup, error) {
	data, err := newAWSData(trust, target)
	if err != nil {
		return nil, err
	}
	got, err := renderSetup("aws", data)
	if err != nil {
		return nil, err
	}
	if got.CloudFormation, err = newCloudFormation(data); err != nil {
		return nil, err
	}
	return got, nil
}

func newAWSData(trust Trust, target AWSTarget) (*awsData, error) {
	if err := trust.validate(); err != nil {
		return nil, err
	}
	if err := checkAWSTrust(trust); err != nil {
		return nil, err
	}
	role := roleARNPattern.FindStringSubmatch(target.RoleARN)
	if role == nil {
		return nil, fmt.Errorf("role_arn %q must be arn:aws:iam::<account>:role/<name>", target.RoleARN)
	}
	if err := checkSettings(
		setting{"region", target.Region, regionPattern, "empty or an AWS region, such as us-east-1"},
		setting{"template URL", target.TemplateURL, templateURLPattern, "empty or the https URL of an S3 object"},
	); err != nil {
		return nil, err
	}

	partition, account, path, name := role[1], role[2], role[3], role[4]
	region := target.Region
	if region == "" && partition == publicPartition {
		region = defaultStackRegion
	}
	providerID := strings.TrimPrefix(trust.Issuer, "https://")
	providerARN := fmt.Sprintf("arn:%s:iam::%s:oidc-provider/%s", partition, account, providerID)
	providerInput := map[string]any{"Url": trust.Issuer, "ClientIDList": []string{trust.Audience}}
	if trust.ProviderExists {
		providerInput = map[string]any{"OpenIDConnectProviderArn": providerARN, "ClientID": trust.Audience}
	}
	data := &awsData{
		Trust:         trust,
		ProviderID:    providerID,
		ProviderInput: providerInput,
		Account:       account,
		TerraformName: terraformName(name, account, name),
		RolePath:      path,
		RoleName:      name,
		Policy: iamPolicy{
			Version: "2012-10-17",
			Statement: []iamStatement{{
				Effect:    "Allow",
				Principal: map[string]string{"Federated": providerARN},
				Action:    "sts:AssumeRoleWithWebIdentity",
				Condition: map[string]map[string]string{"StringEquals": {
					providerID + ":aud": trust.Audience,
					providerID + ":sub": trust.Subject,
				}},
			}},
		},
		Partition:    partition,
		Region:       region,
		TemplateURL:  target.TemplateURL,
		TemplateFile: TemplateFile,
		StackName:    stackName(name),
	}
	data.Parameters = stackParameters(data)
	return data, nil
}

// checkAWSTrust refuses what IAM does not take as it is.
func checkAWSTrust(trust Trust) error {
	issuer, err := url.Parse(trust.Issuer)
	if err != nil {
		return fmt.Errorf("issuer: %w", err)
	}
	if strings.ContainsAny(issuer.Host, ":[") {
		return fmt.Errorf("issuer %q: AWS accepts no issuer with a port or an IPv6 address", trust.Issuer)
	}
	// The issuer is part of the principal's ARN, in which IAM reads a wildcard.
	if strings.Contains(trust.Issuer, "*") {
		return fmt.Errorf("issuer %q: AWS accepts no issuer with a wildcard", trust.Issuer)
	}
	return nil
}
