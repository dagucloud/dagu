// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"encoding/json"
	"fmt"

	"github.com/dagucloud/dagu/v3/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/google/jsonschema-go/jsonschema"
)

// DeclaredOutputText returns the text a Spec 012 value output publishes for
// value. A json output publishes any value as its JSON text, so a string
// becomes a JSON string. Any other output publishes a string as written.
func DeclaredOutputText(value any, asJSON bool) (string, error) {
	if text, ok := value.(string); ok && !asJSON {
		return text, nil
	}
	data, err := jsonutil.MarshalUnescaped(value)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// CheckDeclaredOutputSchema checks the text of a value output against its
// schema. A json output is checked as its decoded value. The error names the
// output and never holds its value.
func CheckDeclaredOutputSchema(declaration ir.StepOutputDeclaration, value string) error {
	if declaration.Schema == nil {
		return nil
	}
	data, err := json.Marshal(declaration.Schema)
	if err != nil {
		return fmt.Errorf("failed to marshal schema of step output %q: %w", declaration.Name, err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		return fmt.Errorf("failed to parse schema of step output %q: %w", declaration.Name, err)
	}
	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		return fmt.Errorf("failed to resolve schema of step output %q: %w", declaration.Name, err)
	}
	var instance any = value
	if declaration.Type == ir.StepDeclaredOutputTypeJSON {
		if err := json.Unmarshal([]byte(value), &instance); err != nil {
			return fmt.Errorf("step output %q is not valid JSON", declaration.Name)
		}
	}
	if err := resolved.Validate(instance); err != nil {
		return fmt.Errorf("step output %q does not match its schema", declaration.Name)
	}
	return nil
}

// DeclaredOutputMatches reports whether value, published as declaration's
// output, matches declaration's schema. It converts and checks the value as a
// run does, so validation and a run agree on which values match.
func DeclaredOutputMatches(declaration ir.StepOutputDeclaration, value any) bool {
	if declaration.Schema == nil {
		return true
	}
	text, err := DeclaredOutputText(value, declaration.Type == ir.StepDeclaredOutputTypeJSON)
	if err != nil {
		return false
	}
	return CheckDeclaredOutputSchema(declaration, text) == nil
}
