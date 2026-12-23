// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	_ "embed"
	"regexp"
	"strconv"
)

// TemplateFile is the file name that the CLI of a [CloudFormation] setup
// saves the template as.
const TemplateFile = "dagu-identity-aws.yaml"

// CloudFormation is the AWS setup as a CloudFormation stack.
type CloudFormation struct {
	// Template is the stack's template. It is the same for every server and
	// role, which its parameters name.
	Template string
	// CLI is a POSIX shell script that saves Template as TemplateFile in the
	// working directory, and creates a stack from it with this trust's
	// parameters. It creates none when it cannot save the template, and
	// fails when the role's stack exists.
	CLI string
	// Account is the ID of the role's AWS account.
	Account string
}

const (
	publicPartition    = "aws"
	defaultStackRegion = "us-east-1"
	stackNamePrefix    = "dagu-identity-"
)

//go:embed dagu-identity-aws.yaml
var stackTemplate string

var notStackNameChars = regexp.MustCompile(`[^A-Za-z0-9-]`)

// stackParameter is a value for a parameter of the template.
type stackParameter struct {
	Name  string `json:"ParameterKey"`
	Value string `json:"ParameterValue"`
}

func stackParameters(data *awsData) []stackParameter {
	return []stackParameter{
		{Name: "Issuer", Value: data.Issuer},
		{Name: "Subject", Value: data.Subject},
		{Name: "Audience", Value: data.Audience},
		{Name: "RoleName", Value: data.RoleName},
		{Name: "RolePath", Value: data.RolePath},
		{Name: "CreateOIDCProvider", Value: strconv.FormatBool(!data.ProviderExists)},
	}
}

// stackName returns a stack name that no other role has. A stack name takes
// fewer characters than a role name, so a hash tells apart the roles whose
// names differ only in the others.
func stackName(roleName string) string {
	name := notStackNameChars.ReplaceAllString(roleName, "-")
	if name != roleName {
		name += "-" + shortHash(roleName)
	}
	return stackNamePrefix + name
}

func newCloudFormation(data *awsData) (*CloudFormation, error) {
	cli, err := render("aws-cloudformation.sh.tmpl", data)
	if err != nil {
		return nil, err
	}
	return &CloudFormation{
		Template: stackTemplate,
		CLI:      cli,
		Account:  data.Account,
	}, nil
}
