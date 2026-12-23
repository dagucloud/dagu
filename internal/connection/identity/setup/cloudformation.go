// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	_ "embed"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// TemplateFile is the file name that the CLI of a [CloudFormation] setup
// reads the template from.
const TemplateFile = "dagu-identity-aws.yaml"

// CloudFormation is the AWS setup as a CloudFormation stack.
type CloudFormation struct {
	// Template is the stack's template. It is the same for every server and
	// role, which its parameters name.
	Template string
	// CLI is a POSIX shell script that creates a stack from Template, saved
	// as TemplateFile in the working directory, with this trust's
	// parameters. It fails when the role's stack exists.
	CLI string
	// Script is CLI, except that it saves Template itself. It creates no
	// stack when it cannot.
	Script string
	// QuickCreateLink opens the AWS console with the published template and
	// this trust's parameters filled in. It is empty without a published
	// template, and outside the partition aws, whose S3 objects the other
	// partitions do not read.
	//
	// Unlike the other forms, the link does not check that the browser is
	// signed in to the role's account, or that an existing OIDC provider
	// lists the audience. Whoever shows the link says so.
	QuickCreateLink string
}

const (
	publicPartition    = "aws"
	defaultStackRegion = "us-east-1"
	stackNamePrefix    = "dagu-identity-"
)

//go:embed dagu-identity-aws.yaml
var stackTemplate string

var (
	// templateURLPattern matches the S3 URLs that a quick-create link takes:
	// path style and virtual-hosted style, both with a region.
	templateURLPattern = regexp.MustCompile(
		`^(?:https://(?:[a-z0-9.-]+\.)?s3[.-][a-z0-9-]+\.amazonaws\.com(?:/[A-Za-z0-9._~%-]+)+)?$`)
	notStackNameChars = regexp.MustCompile(`[^A-Za-z0-9-]`)
)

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
	saving := *data
	saving.SavedTemplate = stackTemplate
	script, err := render("aws-cloudformation.sh.tmpl", &saving)
	if err != nil {
		return nil, err
	}
	return &CloudFormation{
		Template:        stackTemplate,
		CLI:             cli,
		Script:          script,
		QuickCreateLink: quickCreateLink(data),
	}, nil
}

func quickCreateLink(data *awsData) string {
	if data.TemplateURL == "" || data.Partition != publicPartition {
		return ""
	}
	var link strings.Builder
	link.WriteString("https://" + data.Region + ".console.aws.amazon.com/cloudformation/home?region=" + data.Region +
		"#/stacks/create/review")
	link.WriteString("?templateURL=" + url.QueryEscape(data.TemplateURL))
	link.WriteString("&stackName=" + url.QueryEscape(data.StackName))
	for _, parameter := range data.Parameters {
		link.WriteString("&param_" + parameter.Name + "=" + url.QueryEscape(parameter.Value))
	}
	return link.String()
}
