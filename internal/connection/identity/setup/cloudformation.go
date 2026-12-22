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
	// CLI is a POSIX shell script that deploys Template, saved as
	// TemplateFile in the working directory, with this trust's parameters.
	CLI string
	// QuickCreateLink opens the AWS console with the published template and
	// this trust's parameters filled in. It is empty without a published
	// template, and outside the partition aws, whose S3 objects the other
	// partitions do not read.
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
	Name  string
	Value string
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

// stackName returns a stack name for the role. A stack name takes fewer
// characters than a role name.
func stackName(roleName string) string {
	return stackNamePrefix + notStackNameChars.ReplaceAllString(roleName, "-")
}

func newCloudFormation(data *awsData) (*CloudFormation, error) {
	cli, err := render("aws-cloudformation.sh.tmpl", data)
	if err != nil {
		return nil, err
	}
	return &CloudFormation{
		Template:        stackTemplate,
		CLI:             cli,
		QuickCreateLink: quickCreateLink(data),
	}, nil
}

func quickCreateLink(data *awsData) string {
	if data.TemplateURL == "" || data.Partition != publicPartition {
		return ""
	}
	region := data.Region
	if region == "" {
		region = defaultStackRegion
	}
	var link strings.Builder
	link.WriteString("https://" + region + ".console.aws.amazon.com/cloudformation/home?region=" + region +
		"#/stacks/create/review")
	link.WriteString("?templateURL=" + url.QueryEscape(data.TemplateURL))
	link.WriteString("&stackName=" + url.QueryEscape(data.StackName))
	for _, parameter := range data.Parameters {
		link.WriteString("&param_" + parameter.Name + "=" + url.QueryEscape(parameter.Value))
	}
	return link.String()
}
