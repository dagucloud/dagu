// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup_test

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
)

func TestQuickCreateLink(t *testing.T) {
	t.Parallel()
	got := caseNamed(t, "aws").CloudFormation
	template := parseTemplate(t, got.Template)

	page, _, _ := strings.Cut(got.QuickCreateLink, "#")
	assert.Equal(t, "https://ap-northeast-1.console.aws.amazon.com/cloudformation/home?region=ap-northeast-1", page)

	sent := linkParameters(t, got.QuickCreateLink)
	assert.Equal(t, templateURL, sent.Get("templateURL"))
	assert.Equal(t, "dagu-identity-dagu-backup", sent.Get("stackName"))
	assert.Equal(t, cloudIssuer, sent.Get("param_Issuer"))
	assert.Equal(t, dagSubject, sent.Get("param_Subject"))
	assert.Equal(t, awsAudience, sent.Get("param_Audience"))
	assert.Equal(t, "dagu-backup", sent.Get("param_RoleName"))
	assert.Equal(t, "true", sent.Get("param_CreateOIDCProvider"))

	// The console ignores a parameter that the template does not have, and
	// refuses a value that its pattern does not match.
	for name := range sent {
		if parameter, ok := strings.CutPrefix(name, "param_"); ok {
			require.Contains(t, template.Parameters, parameter)
			assertAllowed(t, template, parameter, sent.Get(name))
		}
	}
	for name := range template.Parameters {
		assert.True(t, sent.Has("param_"+name), name)
	}
}

func TestNoQuickCreateLink(t *testing.T) {
	t.Parallel()
	trust := setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: awsAudience}

	t.Run("NoPublishedTemplate", func(t *testing.T) {
		t.Parallel()
		got, err := setup.AWS(trust, setup.AWSTarget{RoleARN: roleARN})
		require.NoError(t, err)
		assert.Empty(t, got.CloudFormation.QuickCreateLink)
		assert.NotEmpty(t, got.CloudFormation.CLI)
	})
	// Other partitions have consoles and S3 buckets of their own.
	t.Run("OtherPartition", func(t *testing.T) {
		t.Parallel()
		got, err := setup.AWS(trust, setup.AWSTarget{
			RoleARN:     "arn:aws-cn:iam::111122223333:role/dagu-backup",
			TemplateURL: templateURL,
		})
		require.NoError(t, err)
		assert.Empty(t, got.CloudFormation.QuickCreateLink)
		assert.Contains(t, got.CLI, "arn:aws-cn:iam::111122223333:oidc-provider/")
	})
}

// The stack's role trusts what the role of the CLI form trusts, whether the
// stack creates the OIDC provider or uses one.
func TestStackTrustPolicy(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"aws", "aws-existing-provider"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := caseNamed(t, name)
			calls := runScript(t, got.CLI)
			require.Len(t, calls, 2)

			deploy := runScript(t, got.CloudFormation.CLI)
			require.Len(t, deploy, 1)
			assert.Equal(t, setup.TemplateFile, deploy[0].flag(t, "--template-file"))
			deployed := stack{template: parseTemplate(t, got.CloudFormation.Template), parameters: map[string]string{}}
			for parameter := range deployed.template.Parameters {
				value := deploy[0].flag(t, parameter)
				assertAllowed(t, deployed.template, parameter, value)
				deployed.parameters[parameter] = value
			}

			role := deployed.template.Resources["Role"].Properties
			assert.JSONEq(t, calls[1].flag(t, "--assume-role-policy-document"),
				deployed.resolve(t, role["AssumeRolePolicyDocument"]).(string))
			assert.Equal(t, calls[1].flag(t, "--role-name"), deployed.resolve(t, role["RoleName"]))
			assert.Equal(t, calls[1].flag(t, "--path"), deployed.resolve(t, role["Path"]))
		})
	}
}

// The template is published once for every server.
func TestTemplateNamesNoServer(t *testing.T) {
	t.Parallel()
	withoutSteps, withSteps := caseNamed(t, "aws-existing-provider"), caseNamed(t, "aws")
	template := withSteps.CloudFormation.Template
	assert.Equal(t, withoutSteps.CloudFormation.Template, template)
	assert.NotContains(t, template, serverID)
	assert.NotContains(t, template, "111122223333")

	parsed := parseTemplate(t, template)
	assert.Contains(t, parsed.Description, setup.TrustBoundary)
	// CloudFormation refuses a longer description.
	assert.LessOrEqual(t, len(parsed.Description), 1024)
}

// Fn::Sub writes these parameters into the JSON of the trust policy.
func TestTemplateRefusesPolicySyntax(t *testing.T) {
	t.Parallel()
	template := parseTemplate(t, caseNamed(t, "aws").CloudFormation.Template)
	valid := map[string]string{"Issuer": cloudIssuer, "Subject": dagSubject, "Audience": awsAudience}
	for parameter, value := range valid {
		pattern := regexp.MustCompile(template.Parameters[parameter].AllowedPattern)
		require.True(t, pattern.MatchString(value), parameter)
		for _, syntax := range []string{`"`, `\`, "${aws:username}", "*", "?", "\n", " "} {
			assert.False(t, pattern.MatchString(value+syntax), "%s with %q", parameter, syntax)
		}
	}
}

type stackTemplate struct {
	Description string                       `yaml:"Description"`
	Parameters  map[string]templateParameter `yaml:"Parameters"`
	Conditions  map[string]any               `yaml:"Conditions"`
	Resources   map[string]templateResource  `yaml:"Resources"`
}

type templateParameter struct {
	AllowedPattern string   `yaml:"AllowedPattern"`
	AllowedValues  []string `yaml:"AllowedValues"`
}

type templateResource struct {
	Properties map[string]any `yaml:"Properties"`
}

func parseTemplate(t *testing.T, text string) stackTemplate {
	t.Helper()
	var template stackTemplate
	require.NoError(t, yaml.Unmarshal([]byte(text), &template))
	return template
}

func assertAllowed(t *testing.T, template stackTemplate, name, value string) {
	t.Helper()
	parameter := template.Parameters[name]
	if len(parameter.AllowedValues) > 0 {
		assert.Contains(t, parameter.AllowedValues, value, name)
		return
	}
	assert.Regexp(t, parameter.AllowedPattern, value, name)
}

// stack evaluates the intrinsic functions that the template uses.
type stack struct {
	template   stackTemplate
	parameters map[string]string
}

var subVariable = regexp.MustCompile(`\$\{([^}]+)\}`)

func (s stack) resolve(t *testing.T, value any) any {
	t.Helper()
	function, ok := value.(map[string]any)
	if !ok {
		return value
	}
	require.Len(t, function, 1)
	for name, argument := range function {
		if name == "Ref" {
			return s.ref(t, argument.(string))
		}
		arguments, ok := argument.([]any)
		require.True(t, ok, name)
		switch name {
		case "Fn::Equals":
			return s.resolve(t, arguments[0]) == s.resolve(t, arguments[1])
		case "Fn::If":
			if s.resolve(t, s.template.Conditions[arguments[0].(string)]).(bool) {
				return s.resolve(t, arguments[1])
			}
			return s.resolve(t, arguments[2])
		case "Fn::Split":
			return strings.Split(s.resolve(t, arguments[1]).(string), arguments[0].(string))
		case "Fn::Select":
			return s.resolve(t, arguments[1]).([]string)[arguments[0].(uint64)]
		case "Fn::Sub":
			variables := arguments[1].(map[string]any)
			return subVariable.ReplaceAllStringFunc(arguments[0].(string), func(match string) string {
				variable := subVariable.FindStringSubmatch(match)[1]
				if value, ok := variables[variable]; ok {
					return s.resolve(t, value).(string)
				}
				return s.ref(t, variable)
			})
		}
		t.Fatalf("function %s is not known", name)
	}
	return nil
}

func (s stack) ref(t *testing.T, name string) string {
	t.Helper()
	switch name {
	case "AWS::Partition":
		return "aws"
	case "AWS::AccountId":
		return "111122223333"
	case "OIDCProvider":
		return "arn:aws:iam::111122223333:oidc-provider/" + strings.TrimPrefix(s.parameters["Issuer"], "https://")
	}
	require.Contains(t, s.parameters, name)
	return s.parameters[name]
}

// linkParameters returns the query of a quick-create link, which is a part of
// the URL's fragment.
func linkParameters(t *testing.T, link string) url.Values {
	t.Helper()
	_, query, found := strings.Cut(link, "#/stacks/create/review?")
	require.True(t, found, link)
	parameters, err := url.ParseQuery(query)
	require.NoError(t, err)
	return parameters
}
