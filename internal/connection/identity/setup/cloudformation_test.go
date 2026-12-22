// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup_test

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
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
		// The partition does not have the default region, so the AWS CLI's applies.
		assert.NotContains(t, got.CloudFormation.CLI, "--region")
	})
}

// The stack trusts what the CLI form trusts, whether it creates the OIDC
// provider or uses one.
func TestStackTrustPolicy(t *testing.T) {
	t.Parallel()
	odd, err := setup.AWS(setup.Trust{Issuer: oddIssuer, Subject: dagSubject, Audience: awsAudience},
		setup.AWSTarget{RoleARN: roleARN})
	require.NoError(t, err)
	for name, got := range map[string]*setup.Setup{
		"NewProvider":      caseNamed(t, "aws"),
		"ExistingProvider": caseNamed(t, "aws-existing-provider"),
		"OddIssuer":        odd,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := runScript(t, got.CLI)
			require.Len(t, calls, 2)

			stackCalls := runScript(t, got.CloudFormation.CLI)
			created := createdStack(t, got.CloudFormation, stackCalls)

			provider := created.template.Resources["OIDCProvider"]
			if created.resolve(t, created.template.Conditions[provider.Condition]).(bool) {
				var registered struct {
					URL          string `json:"Url"`
					ClientIDList []string
				}
				require.NoError(t, json.Unmarshal([]byte(calls[0].args[4]), &registered))
				assert.Equal(t, registered.URL, created.resolve(t, provider.Properties["Url"]))
				clientIDs := provider.Properties["ClientIdList"].([]any)
				require.Len(t, clientIDs, 1)
				assert.Equal(t, registered.ClientIDList, []string{created.resolve(t, clientIDs[0]).(string)})
			} else {
				// Both forms add the audience to the provider that exists.
				assert.Contains(t, calls[0].args, "add-client-id-to-open-id-connect-provider")
				assert.Equal(t, calls[0], stackCalls[0])
			}

			role := created.template.Resources["Role"].Properties
			assert.JSONEq(t, calls[1].flag(t, "--assume-role-policy-document"),
				created.resolve(t, role["AssumeRolePolicyDocument"]).(string))
			assert.Equal(t, calls[1].flag(t, "--role-name"), created.resolve(t, role["RoleName"]))
			assert.Equal(t, calls[1].flag(t, "--path"), created.resolve(t, role["Path"]))
		})
	}
}

// Roles of other stacks may use the provider, so it goes only with the failed
// creation of its own stack.
func TestStackKeepsProvider(t *testing.T) {
	t.Parallel()
	provider := parseTemplate(t, caseNamed(t, "aws").CloudFormation.Template).Resources["OIDCProvider"]
	assert.Equal(t, "RetainExceptOnCreate", provider.DeletionPolicy)
	assert.Equal(t, "Retain", provider.UpdateReplacePolicy)
}

// An update of the stack of another setup would hand its role, with the role's
// permissions, to this sub.
func TestStackIsOnlyCreated(t *testing.T) {
	t.Parallel()
	script := caseNamed(t, "aws").CloudFormation.CLI
	calls := runScript(t, script)
	require.Len(t, calls, 2)
	assert.Equal(t, []string{"aws", "cloudformation", "create-stack"}, calls[0].args[:3])
	assert.Equal(t, []string{"aws", "cloudformation", "wait", "stack-create-complete"}, calls[1].args[:4])
	for _, name := range []string{"--stack-name", "--region"} {
		assert.Equal(t, calls[0].flag(t, name), calls[1].flag(t, name))
	}
	assert.Len(t, failingScript(t, script, "STUB_FAILS=1"), 1)
}

// The script and the link name the same stack, which no other role has.
func TestStackNames(t *testing.T) {
	t.Parallel()
	roles := map[string]string{}
	for _, role := range []string{"etl-prod", "etl_prod", "etl.prod"} {
		got, err := setup.AWS(
			setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: awsAudience},
			setup.AWSTarget{RoleARN: "arn:aws:iam::111122223333:role/" + role, TemplateURL: templateURL},
		)
		require.NoError(t, err)
		call := runScript(t, got.CloudFormation.CLI)[0]
		name := call.flag(t, "--stack-name")
		assert.Regexp(t, `^dagu-identity-etl-prod(-[0-9a-f]{8})?$`, name)
		assert.NotContains(t, roles, name, "%s and %s", role, roles[name])
		roles[name] = role

		assert.Equal(t, name, linkParameters(t, got.CloudFormation.QuickCreateLink).Get("stackName"))
		assert.Equal(t, "us-east-1", call.flag(t, "--region"))
		assert.Contains(t, got.CloudFormation.QuickCreateLink, "https://us-east-1.console.aws.amazon.com/")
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
	assert.Contains(t, parsed.Description, identity.TrustBoundary)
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
	Condition           string         `yaml:"Condition"`
	DeletionPolicy      string         `yaml:"DeletionPolicy"`
	UpdateReplacePolicy string         `yaml:"UpdateReplacePolicy"`
	Properties          map[string]any `yaml:"Properties"`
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

// createdStack returns the stack that the calls of a script create.
func createdStack(t *testing.T, got *setup.CloudFormation, calls []cliCall) stack {
	t.Helper()
	index := slices.IndexFunc(calls, func(call cliCall) bool { return slices.Contains(call.args, "create-stack") })
	require.GreaterOrEqual(t, index, 0)
	assert.Equal(t, "file://"+setup.TemplateFile, calls[index].flag(t, "--template-body"))

	var parameters []struct{ ParameterKey, ParameterValue string }
	require.NoError(t, json.Unmarshal([]byte(calls[index].flag(t, "--parameters")), &parameters))
	created := stack{template: parseTemplate(t, got.Template), parameters: map[string]string{}}
	require.Len(t, parameters, len(created.template.Parameters))
	for _, parameter := range parameters {
		require.Contains(t, created.template.Parameters, parameter.ParameterKey)
		assertAllowed(t, created.template, parameter.ParameterKey, parameter.ParameterValue)
		created.parameters[parameter.ParameterKey] = parameter.ParameterValue
	}
	return created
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
