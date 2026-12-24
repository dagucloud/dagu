// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// roleARNPattern captures the partition, the account, the path, and the name.
// A path holds any printable ASCII character, as IAM allows.
var roleARNPattern = regexp.MustCompile(
	`^arn:(aws[a-z-]*):iam::([0-9]{12}):role(/(?:[!-~]+/)?)([A-Za-z0-9_+=,.@-]{1,64})$`)

type awsData struct {
	trust
	ir.AWSIdentity
	Account  string
	RolePath string
	RoleName string
	// ProviderARN names the IAM OIDC provider of the issuer.
	ProviderARN string
	// SubjectKey and AudienceKey are the condition keys of a token's claims.
	SubjectKey  string
	AudienceKey string
	// NewProvider and NewAudience are JSON inputs of the AWS CLI, which
	// fetches the value of a flag that is a URL.
	NewProvider any
	NewAudience any
	Policy      iamPolicy
	// TrustingQuery counts the statements of the role's policy that accept
	// the subject. MergeQuery returns the policy with the subject in the
	// statement that trusts this server: one per DAG would soon exceed the
	// length that IAM allows. Both are JMESPath, which the AWS CLI evaluates.
	TrustingQuery string
	MergeQuery    string
	// ServerName names the Terraform blocks that a server needs once in an
	// account. RoleBlock follows the role, so an edit of the trust keeps it.
	ServerName string
	RoleBlock  string
}

type iamPolicy struct {
	Version   string
	Statement []iamStatement
}

type iamStatement struct {
	Effect    string
	Principal map[string]string
	Action    string
	Condition map[string]map[string]any
}

// aws returns the setup of an IAM OIDC provider for the trust's issuer, and
// of a role that a token with its subject and audience may assume.
func aws(t trust, target ir.AWSIdentity) (*Setup, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	if err := checkAWSTrust(t); err != nil {
		return nil, err
	}
	role := roleARNPattern.FindStringSubmatch(target.RoleARN)
	if role == nil {
		return nil, fmt.Errorf("role_arn %q must be arn:aws:iam::<account>:role/<name>", target.RoleARN)
	}

	partition, account, path, name := role[1], role[2], role[3], role[4]
	// IAM names an issuer without its scheme in ARNs and condition keys.
	providerID := strings.TrimPrefix(t.Issuer, "https://")
	data := &awsData{
		trust:       t,
		AWSIdentity: target,
		Account:     account,
		RolePath:    path,
		RoleName:    name,
		ProviderARN: fmt.Sprintf("arn:%s:iam::%s:oidc-provider/%s", partition, account, providerID),
		SubjectKey:  providerID + ":sub",
		AudienceKey: providerID + ":aud",
		NewProvider: map[string]any{"Url": t.Issuer, "ClientIDList": []string{t.Audience}},
		ServerName:  terraformName("server", account, t.Issuer),
		RoleBlock:   terraformName(name, account, name),
	}
	data.NewAudience = map[string]string{"OpenIDConnectProviderArn": data.ProviderARN, "ClientID": t.Audience}
	const action = "sts:AssumeRoleWithWebIdentity"
	trusting := func(subject any) iamStatement {
		return iamStatement{
			Effect:    "Allow",
			Principal: map[string]string{"Federated": data.ProviderARN},
			Action:    action,
			Condition: map[string]map[string]any{"StringEquals": {data.AudienceKey: t.Audience, data.SubjectKey: subject}},
		}
	}
	data.Policy = iamPolicy{Version: "2012-10-17", Statement: []iamStatement{trusting(t.Subject)}}
	empty, err := compactJSON(trusting([]string{}))
	if err != nil {
		return nil, err
	}
	// IAM also takes a single statement, and a single value, without a list.
	// Flattening a list of either gives the same list for both.
	const statements = "Role.AssumeRolePolicyDocument | [Statement][]"
	data.TrustingQuery = fmt.Sprintf(`length(%s | [?Effect=='Allow' && contains([Condition.StringEquals."%s"][], '%s') && contains([Condition.StringEquals."%s"][], '%s')])`,
		statements, data.SubjectKey, t.Subject, data.AudienceKey, t.Audience)
	ofServer := fmt.Sprintf(`Effect=='Allow' && Principal.Federated=='%s' && Action=='%s' && contains([Condition.StringEquals."%s"][], '%s') && Condition.StringEquals."%s"`,
		data.ProviderARN, action, data.AudienceKey, t.Audience, data.SubjectKey)
	data.MergeQuery = fmt.Sprintf("Role.AssumeRolePolicyDocument"+
		" | {Policy: @, Own: ([Statement][] | [?%[1]s]) || `[%[2]s]`, Others: [Statement][] | [?!(%[1]s)]}"+
		" | merge(Policy, {Statement: [Others, Own[1:], merge(Own[0], {Condition: merge(Own[0].Condition,"+
		` {StringEquals: merge(Own[0].Condition.StringEquals, {"%[3]s": [[Own[0].Condition.StringEquals."%[3]s"][], '%[4]s'][]})})})][]})`,
		ofServer, empty, data.SubjectKey, t.Subject)
	return renderSetup("aws", data)
}

// checkAWSTrust refuses what IAM does not take as it is.
func checkAWSTrust(t trust) error {
	issuer, err := url.Parse(t.Issuer)
	if err != nil {
		return fmt.Errorf("issuer: %w", err)
	}
	if strings.ContainsAny(issuer.Host, ":[") {
		return fmt.Errorf("issuer %q: AWS accepts no issuer with a port or an IPv6 address", t.Issuer)
	}
	// The issuer is part of the principal's ARN, in which IAM reads a wildcard.
	if strings.Contains(t.Issuer, "*") {
		return fmt.Errorf("issuer %q: AWS accepts no issuer with a wildcard", t.Issuer)
	}
	return nil
}
