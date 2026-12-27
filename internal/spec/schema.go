// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/jsonschema-go/jsonschema"
)

const schemaHTTPTimeout = 30 * time.Second

// schemaMaxResponseBytes bounds a downloaded schema. JSON schemas are small
// documents, so a generous cap still prevents unbounded memory use.
const schemaMaxResponseBytes = 10 << 20 // 10 MiB

// schemaMaxRedirects keeps the net/http default, which a custom CheckRedirect
// replaces.
const schemaMaxRedirects = 10

// errSchemaUnavailable marks a remote schema that could not be fetched, as
// opposed to one that was fetched but is invalid.
var errSchemaUnavailable = errors.New("schema source unavailable")

// resolveSchemaFromParams extracts a schema declaration from params and resolves it.
// Returns (nil, nil) if no schema is declared.
func resolveSchemaFromParams(params any, workingDir, dagLocation string) (*jsonschema.Resolved, error) {
	schemaDecl, ok := extractParamsSchemaDeclaration(params)
	if !ok {
		return nil, nil
	}
	return resolveSchemaDeclaration(schemaDecl, workingDir, dagLocation)
}

// resolveSchemaDeclaration resolves a schema declaration.
// A declaration can be a path/URL string, an inline JSON Schema object, or a boolean schema.
func resolveSchemaDeclaration(schemaDecl any, workingDir, dagLocation string) (*jsonschema.Resolved, error) {
	switch v := schemaDecl.(type) {
	case nil:
		return nil, nil

	case string:
		schemaRef := strings.TrimSpace(v)
		if schemaRef == "" {
			return nil, fmt.Errorf("schema reference cannot be empty")
		}
		return getSchemaFromRef(workingDir, dagLocation, schemaRef)

	case map[string]any, bool:
		data, err := json.Marshal(schemaDecl)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal inline schema: %w", err)
		}
		return resolveSchemaData(data)

	default:
		return nil, fmt.Errorf("schema must be a string, object, or boolean, got %T", schemaDecl)
	}
}

func resolveSchemaData(schemaData []byte) (*jsonschema.Resolved, error) {
	var schema jsonschema.Schema
	if err := json.Unmarshal(schemaData, &schema); err != nil {
		return nil, fmt.Errorf("failed to parse schema JSON: %w", err)
	}

	resolvedSchema, err := schema.Resolve(&jsonschema.ResolveOptions{
		ValidateDefaults: true,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to resolve schema: %w", err)
	}
	keepExactEnums(resolvedSchema.Schema(), schemaData)

	return resolvedSchema, nil
}

// Schema Ref can be a local file (relative or absolute paths), or a remote URL
func getSchemaFromRef(workingDir string, dagLocation string, schemaRef string) (*jsonschema.Resolved, error) {
	var schemaData []byte
	var err error
	source := schemaRef

	// Check if it's a URL or file path. URL schemes are case-insensitive.
	lowerRef := strings.ToLower(schemaRef)
	if strings.HasPrefix(lowerRef, "http://") || strings.HasPrefix(lowerRef, "https://") {
		source = redactURLUserinfo(schemaRef)
		schemaData, err = loadSchemaFromURL(schemaRef)
	} else {
		schemaData, err = loadSchemaFromFile(workingDir, dagLocation, schemaRef)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to load schema from %s: %w", source, err)
	}

	resolvedSchema, err := resolveSchemaData(schemaData)
	if err != nil {
		return nil, err
	}

	return resolvedSchema, nil
}

// loadSchemaFromURL loads a JSON schema from a URL.
func loadSchemaFromURL(schemaURL string) (data []byte, err error) {
	// Validate URL to prevent potential security issues (and satisfy linter :P)
	parsedURL, err := url.Parse(schemaURL)
	if err != nil {
		// The *url.Error repeats the raw URL, which may carry credentials.
		return nil, fmt.Errorf("invalid URL: %w", errors.Unwrap(err))
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return nil, fmt.Errorf("unsupported URL scheme: %s", parsedURL.Scheme)
	}

	req, err := http.NewRequest("GET", schemaURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	client := newSchemaHTTPClient()
	defer closeSchemaHTTPClient(client)

	resp, err := client.Do(req)
	if err != nil {
		// net/http masks only the password, not a token passed as the user.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			urlErr.URL = redactURLUserinfo(urlErr.URL)
		}
		return nil, fmt.Errorf("%w: %w", errSchemaUnavailable, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("%w: %w", errSchemaUnavailable, closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d: %s", errSchemaUnavailable, resp.StatusCode, resp.Status)
	}

	data, err = io.ReadAll(io.LimitReader(resp.Body, schemaMaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSchemaUnavailable, err)
	}
	if len(data) > schemaMaxResponseBytes {
		return nil, fmt.Errorf("schema exceeds the %d MiB size limit", schemaMaxResponseBytes/(1<<20))
	}
	return data, nil
}

// redactURLUserinfo returns rawURL with any user info masked, for use in
// messages.
func redactURLUserinfo(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "<invalid URL>"
	}
	if u.User != nil {
		u.User = url.User("xxxxx")
	}
	return u.String()
}

func newSchemaHTTPClient() *http.Client {
	transport := http.DefaultTransport
	if baseTransport, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = baseTransport.Clone()
	}

	return &http.Client{
		Timeout:       schemaHTTPTimeout,
		Transport:     transport,
		CheckRedirect: checkSchemaRedirect,
	}
}

// checkSchemaRedirect refuses redirects that would fetch a schema requested
// over HTTPS through plain HTTP.
func checkSchemaRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= schemaMaxRedirects {
		return fmt.Errorf("stopped after %d redirects", schemaMaxRedirects)
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("refusing redirect from https to http")
	}
	return nil
}

func closeSchemaHTTPClient(client *http.Client) {
	if client == nil || client.Transport == nil {
		return
	}
	if transport, ok := client.Transport.(interface{ CloseIdleConnections() }); ok {
		transport.CloseIdleConnections()
	}
}

// loadSchemaFromFile loads a JSON schema from a file path.
func loadSchemaFromFile(workingDir string, dagLocation string, filePath string) ([]byte, error) {
	// Try to resolve the schema file path in the following order:
	// 1) Current working directory (default ResolvePath behavior)
	// 2) DAG's workingDir value
	// 3) Directory of the DAG file (where it was loaded from)

	var tried []string
	var causes []error

	// Attempts a candidate by joining base and filePath (if base provided),
	// resolving env/tilde + absolute path, checking existence, and reading.
	tryCandidate := func(label, base string) ([]byte, string, error) {
		var candidate string
		if strings.TrimSpace(base) == "" {
			candidate = filePath
		} else {
			candidate = filepath.Join(base, filePath)
		}
		resolved, err := cmnvalue.ResolvePath(candidate)
		if err != nil {
			tried = append(tried, fmt.Sprintf("%s: resolve error: %v", label, err))
			causes = append(causes, fmt.Errorf("%s: %w", label, err))
			return nil, "", err
		}
		if !fileutil.FileExists(resolved) {
			tried = append(tried, fmt.Sprintf("%s: %s", label, resolved))
			causes = append(causes, fmt.Errorf("%s: %s: %w", label, resolved, os.ErrNotExist))
			return nil, resolved, os.ErrNotExist
		}
		data, err := fileutil.ReadFile(resolved)
		if err != nil {
			tried = append(tried, fmt.Sprintf("%s: %s (read error: %v)", label, resolved, err))
			causes = append(causes, fmt.Errorf("%s: %s: %w", label, resolved, err))
			return nil, resolved, err
		}
		return data, resolved, nil
	}

	// 1) As provided (CWD/env/tilde expansion handled by ResolvePath)
	if data, _, err := tryCandidate("cwd", ""); err == nil {
		return data, nil
	}

	// 2) From DAG's workingDir value if present
	if wd := strings.TrimSpace(workingDir); wd != "" {
		if data, _, err := tryCandidate(fmt.Sprintf("workingDir(%s)", wd), wd); err == nil {
			return data, nil
		}
	}

	// 3) From the directory of the DAG file used to build
	if dagLocation != "" {
		base := filepath.Dir(dagLocation)
		if data, _, err := tryCandidate(fmt.Sprintf("dagDir(%s)", base), base); err == nil {
			return data, nil
		}
	}

	if len(causes) == 0 {
		return nil, fmt.Errorf("failed to resolve schema file path: %s (no candidates)", filePath)
	}

	// A candidate that failed for a reason other than absence is reported as a
	// load failure carrying only those causes, so that absence of the earlier
	// candidates cannot mask it.
	var blocking []error
	for _, cause := range causes {
		if !errors.Is(cause, os.ErrNotExist) {
			blocking = append(blocking, cause)
		}
	}
	if len(blocking) > 0 {
		return nil, fmt.Errorf("failed to load schema file %q; tried %s: %w",
			filePath, strings.Join(tried, ", "), errors.Join(blocking...))
	}

	return nil, &ir.ValidationError{
		Field: "schema",
		Value: filePath,
		Err: fmt.Errorf("schema file not found for %q; tried %s: %w",
			filePath, strings.Join(tried, ", "), errors.Join(causes...)),
		Located: true,
	}
}

// extractParamsSchemaDeclaration extracts the schema declaration from a params map.
// Returns the raw declaration and true if the params object is in schema-backed mode.
func extractParamsSchemaDeclaration(params any) (any, bool) {
	paramsMap, ok := params.(map[string]any)
	if !ok {
		return nil, false
	}
	if !isSchemaBackedParamsMap(paramsMap) {
		return nil, false
	}

	schemaDecl, hasSchema := paramsMap["schema"]
	if !hasSchema {
		return nil, false
	}

	return schemaDecl, true
}

// isSchemaBackedParamsMap reports whether a top-level params map should be
// interpreted as schema-backed params mode rather than as a legacy named-param map.
// The rules intentionally preserve legacy compatibility for maps like:
//
//	params: { schema: prod }
//	params: { schema: true }
func isSchemaBackedParamsMap(paramsMap map[string]any) bool {
	schemaDecl, hasSchema := paramsMap["schema"]
	if !hasSchema {
		return false
	}

	for key := range paramsMap {
		switch key {
		case "schema", "values":
		default:
			return false
		}
	}

	_, hasValues := paramsMap["values"]

	switch v := schemaDecl.(type) {
	case map[string]any:
		// Inline object schemas are unambiguous because legacy maps only allow scalar values.
		return true

	case bool:
		// Boolean schemas require explicit values to avoid stealing legacy maps like {schema: true}.
		return hasValues

	case string:
		if hasValues {
			return true
		}
		return looksLikeSchemaReference(v)

	default:
		return false
	}
}

func looksLikeSchemaReference(schemaRef string) bool {
	schemaRef = strings.TrimSpace(schemaRef)
	if schemaRef == "" {
		return false
	}

	return strings.Contains(schemaRef, "://") ||
		strings.Contains(schemaRef, "/") ||
		strings.Contains(schemaRef, `\`) ||
		strings.Contains(schemaRef, ".")
}
