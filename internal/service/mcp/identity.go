// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	daguapi "github.com/dagucloud/dagu/v3/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	executeActionSetupIdentity = "setup_identity"
	executeActionTestIdentity  = "test_identity"

	executeFieldIdentity = "identity"
	executeFieldFormat   = "format"

	// The documents of a setup, as format names them.
	identityFormatCLI       = "cli"
	identityFormatTerraform = "terraform"
	identityFormatKeys      = "keys"
)

// isIdentityAction reports whether action is about a workload identity.
func isIdentityAction(action string) bool {
	return action == executeActionSetupIdentity || action == executeActionTestIdentity
}

func validateIdentityInput(input *executeInput, provided map[string]bool) *executeToolError {
	allowed := []string{executeFieldAction, executeFieldName, executeFieldIdentity, fieldNamespace, fieldLibrary}
	if input.Action == executeActionSetupIdentity {
		allowed = append(allowed, executeFieldFormat)
	}
	for _, field := range slices.Sorted(maps.Keys(provided)) {
		if !slices.Contains(allowed, field) {
			return executeInputError(fmt.Sprintf("The %s field is not valid for %s.", field, input.Action), field)
		}
	}
	if input.Name == "" && input.Identity == "" {
		return executeInputError("The name field is required, unless identity names an identity connection whose scope is namespace or server.", executeFieldName)
	}
	switch input.Format {
	case "", identityFormatCLI, identityFormatTerraform, identityFormatKeys:
		return nil
	}
	return executeInputError("The format field must be cli, terraform, or keys.", executeFieldFormat)
}

// setUpIdentity returns what the provider of an identity must trust, and the
// document that makes it do so in the format that the call names. It changes
// nothing at the provider.
func (svc *Service) setUpIdentity(ctx context.Context, input executeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	resp, err := svc.apiIn(ctx).GetIdentitySetup(ctx, daguapi.GetIdentitySetupRequestObject{Body: input.identityRequest()})
	if err != nil {
		return nil, nil, err
	}
	answer, ok := resp.(daguapi.GetIdentitySetup200JSONResponse)
	if !ok {
		return nil, nil, fmt.Errorf("unexpected identity setup response %T", resp)
	}
	setup := daguapi.IdentitySetup(answer)
	format := cmp.Or(input.Format, identityFormatCLI)
	var document *string
	switch format {
	case identityFormatCLI:
		document, setup.Terraform, setup.Keys = setup.Cli, nil, nil
	case identityFormatTerraform:
		document, setup.Cli, setup.Keys = setup.Terraform, nil, nil
	case identityFormatKeys:
		document, setup.Cli, setup.Terraform = setup.Keys, nil, nil
	}

	var message string
	switch {
	case setup.Error != nil:
		message = "There is no setup: " + *setup.Error
	case document != nil:
		message = "setup." + format + " changes the user's cloud account once it is run or applied. Dagu has not done that. Show it to the user, " +
			"and run or apply it only when the user asks for that, signed in as an admin of the provider. Then call test_identity."
	case format == identityFormatKeys:
		return nil, nil, executeInputError(fmt.Sprintf("The provider %s holds no keys of this server, so there are none to send.", setup.Provider), executeFieldFormat)
	default:
		message = "This provider has no script. The service that takes the tokens must accept only the issuer, the subject, and the audience in setup. " +
			"Show them to the user. Then call test_identity."
	}
	return resultWithLinks(message), input.identityOutput("setup", setup), nil
}

// testIdentity returns what the provider of an identity answers to the token of
// a run. A token that the provider refuses is a result, and no error.
func (svc *Service) testIdentity(ctx context.Context, input executeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	resp, err := svc.apiIn(ctx).TestIdentity(ctx, daguapi.TestIdentityRequestObject{Body: input.identityRequest()})
	if err != nil {
		return nil, nil, err
	}
	answer, ok := resp.(daguapi.TestIdentity200JSONResponse)
	if !ok {
		return nil, nil, fmt.Errorf("unexpected identity test response %T", resp)
	}
	tested := daguapi.IdentityTest(answer)

	var message string
	switch {
	case !tested.Ok:
		message = "The test failed: " + *tested.Error +
			"\nIf the provider does not hold what test.trust says, call setup_identity for what makes it do so. test.notes can name another cause."
	case tested.Principal == nil:
		message = "The test cannot tell whether a run gets access. test.trust says what the provider must hold, and test.notes what is left to check."
	default:
		message = "The provider accepted the token as " + *tested.Principal + ". The test does not show what this identity may do there."
	}
	return resultWithLinks(message), input.identityOutput("test", tested), nil
}

// identityRequest returns the API request about the identity that input names.
func (input executeInput) identityRequest() *daguapi.IdentityRequest {
	return &daguapi.IdentityRequest{Dag: &input.Name, Identity: &input.Identity}
}

// identityOutput returns the output of an identity action, with answer, that of
// the API, under key.
func (input executeInput) identityOutput(key string, answer any) map[string]any {
	output := map[string]any{
		"action":     input.Action,
		key:          answer,
		"references": defaultReferenceURIs(),
	}
	if input.Name != "" {
		output["dagName"] = input.Name
	}
	return output
}

func identityAuditMetadata(input executeInput) toolAuditMetadata {
	attrs := map[string]any{"action": input.Action}
	if input.Name != "" {
		attrs["dag_name"] = input.Name
	}
	if input.Identity != "" {
		attrs["identity"] = input.Identity
	}
	return toolAuditMetadata{
		Action:       input.Action,
		ResourceType: "identity",
		ResourceID:   cmp.Or(input.Name, input.Identity),
		Attributes:   attrs,
	}
}
