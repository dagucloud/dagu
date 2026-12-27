// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
)

const (
	credentialFieldSecret = "secret"
	credentialFieldFile   = "file"
)

// parseCredential returns the literal or the secret ref of a credential.
func parseCredential(field string, raw any, allowFile bool) (string, string, error) {
	var fields map[string]any
	switch v := raw.(type) {
	case nil:
		return "", "", nil
	case string:
		return v, "", nil
	case map[string]any:
		fields = v
	case map[any]any:
		fields = make(map[string]any, len(v))
		for k, val := range v {
			fields[fmt.Sprint(k)] = val
		}
	default:
		return "", "", NewValidationError(field, nil, errors.New(credentialFormHint(allowFile)))
	}

	allowed := []string{credentialFieldSecret}
	if allowFile {
		allowed = append(allowed, credentialFieldFile)
	}
	for name := range fields {
		if !slices.Contains(allowed, name) {
			return "", "", NewValidationError(field, nil,
				fmt.Errorf("unknown field %q; use %s", name, strings.Join(allowed, " or ")))
		}
	}

	secret, hasSecret := fields[credentialFieldSecret]
	file, hasFile := fields[credentialFieldFile]
	switch {
	case hasSecret && hasFile:
		return "", "", NewValidationError(field, nil, errors.New("set either secret or file, not both"))
	case hasFile:
		path, ok := file.(string)
		if !ok || path == "" {
			return "", "", NewValidationError(field+".file", nil, errors.New("must be a non-empty path"))
		}
		return path, "", nil
	case hasSecret:
		ref, ok := secret.(string)
		if !ok || ref == "" {
			return "", "", NewValidationError(field+".secret", nil, errors.New("must be a non-empty secret ref"))
		}
		if strings.Contains(ref, "${") {
			return "", "", NewValidationError(field+".secret", ref,
				errors.New("secret ref must be literal; ${...} is not resolved"))
		}
		if err := secretpkg.ValidateRef(ref); err != nil {
			return "", "", NewValidationError(field+".secret", ref, err)
		}
		return "", ref, nil
	default:
		return "", "", NewValidationError(field, nil, errors.New(credentialFormHint(allowFile)))
	}
}

func credentialFormHint(allowFile bool) string {
	if allowFile {
		return "must be a path, {file: <path>}, or {secret: <ref>}"
	}
	return "must be a string or {secret: <ref>}"
}
