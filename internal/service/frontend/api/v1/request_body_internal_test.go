// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	oapimiddleware "github.com/oapi-codegen/nethttp-middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A skills route, and a connection's create or change, refuses a JSON body
// with a field that the schema does not have, a value of the wrong type and
// a body over the limit, whatever its Content-Type: the generated handlers
// decode JSON whatever the header says.
// A JSON body with more than one value is refused too. The error never quotes
// a value of the body. Other routes, and a path or a method that the document
// does not have, pass unchanged.
func TestClosedBodyMiddleware(t *testing.T) {
	t.Parallel()
	base, err := loadBaseOpenAPISpec()
	require.NoError(t, err)
	swagger := *base
	swagger.Servers = openapi3.Servers{&openapi3.Server{URL: "/api/v1"}}
	var reached []string
	handler := closedBodyMiddleware(&swagger, "/api/v1")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reached = append(reached, string(body))
		w.WriteHeader(http.StatusNoContent)
	}))
	send := func(method, path, contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	const value = "secret-looking-value-0123456789"
	tooLarge := `{"content":"` + strings.Repeat("a", maxSkillsRequestBodyBytes) + `"}`

	for _, contentType := range []string{"application/json", "", "text/plain"} {
		for body, status := range map[string]int{
			`{"content":"x","contents":"` + value + `"}`: http.StatusBadRequest,
			`{"content":123,"other":"` + value + `"}`:    http.StatusBadRequest,
			`{}`:     http.StatusBadRequest,
			tooLarge: http.StatusRequestEntityTooLarge,
		} {
			w := send(http.MethodPut, "/api/v1/skills/demo", contentType, body)
			assert.Equal(t, status, w.Code, "Content-Type %q, body %.40s", contentType, body)
			assert.NotContains(t, w.Body.String(), value)
		}
	}
	// The download of several skills has a closed body too, and a skill named
	// download keeps the check of its update.
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/skills-download", `{"names":["demo"],"name":"` + value + `"}`},
		{http.MethodPost, "/api/v1/skills-download", `{"names":"demo"}`},
		{http.MethodPut, "/api/v1/skills/download", `{"content":"x","contents":"` + value + `"}`},
		// The handlers decode only the first JSON value, so a second one is refused.
		{http.MethodPost, "/api/v1/skills-download", "{\"names\":[\"demo\"]}\n{\"names\":[\"" + value + "\"]}"},
		{http.MethodPut, "/api/v1/skills/demo", `{"content":"x"} ` + value},
	} {
		w := send(req.method, req.path, "application/json", req.body)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s %s", req.method, req.body)
		assert.NotContains(t, w.Body.String(), value)
	}
	// A file route takes raw bytes as application/octet-stream only.
	const filePath = "/api/v1/skills/demo/files?path=assets/a.bin"
	for _, contentType := range []string{"application/json", "text/plain", ""} {
		w := send(http.MethodPut, filePath, contentType, "\xff\x00")
		assert.Equal(t, http.StatusBadRequest, w.Code, "Content-Type %q", contentType)
	}
	// The create and change of a connection or an OAuth app, whose body can
	// hold a key, and the share of a shared key are closed too, with a
	// limit of 1 MiB.
	longKey := strings.Repeat("k", maxConnectionRequestBodyBytes)
	const appPath = "/api/v1/oauth-apps/00000000-0000-4000-8000-000000000001"
	for _, req := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/v1/connections", `{"name":"main","key":"` + longKey + `"}`, http.StatusRequestEntityTooLarge},
		{http.MethodPatch, "/api/v1/connections/main", `{"key":"` + longKey + `"}`, http.StatusRequestEntityTooLarge},
		{http.MethodPost, "/api/v1/connections", `{"name":"main","keys":"` + value + `"}`, http.StatusBadRequest},
		{http.MethodPatch, "/api/v1/connections/main", `{"key":"x","provider":"` + value + `"}`, http.StatusBadRequest},
		{http.MethodPost, "/api/v1/oauth-apps", `{"name":"k","provider":"model","key":"` + longKey + `"}`, http.StatusRequestEntityTooLarge},
		{http.MethodPatch, appPath, `{"key":"` + longKey + `"}`, http.StatusRequestEntityTooLarge},
		{http.MethodPost, "/api/v1/oauth-apps", `{"name":"k","provider":"model","keys":"` + value + `"}`, http.StatusBadRequest},
		{http.MethodPatch, appPath, `{"key":"x","provider":"` + value + `"}`, http.StatusBadRequest},
		{http.MethodPost, appPath + "/shares", `{"all":true,"everyone":"` + value + `"}`, http.StatusBadRequest},
	} {
		w := send(req.method, req.path, "application/json", req.body)
		assert.Equal(t, req.status, w.Code, "%s %s", req.method, req.path)
		assert.NotContains(t, w.Body.String(), value)
	}
	// The save of a file of the DAG directory is closed too, with a limit of
	// 8 MiB.
	for body, status := range map[string]int{
		`{"content":"x","contents":"` + value + `"}`:                      http.StatusBadRequest,
		`{"content":"` + strings.Repeat("a", maxFileSaveBodyBytes) + `"}`: http.StatusRequestEntityTooLarge,
	} {
		w := send(http.MethodPut, "/api/v1/files/content?path=load.sh", "application/json", body)
		assert.Equal(t, status, w.Code, "%.40s", body)
		assert.NotContains(t, w.Body.String(), value)
	}
	require.Empty(t, reached, "a refused body never reaches the handler")

	good := `{"content":"` + value + `"}`
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/v1/skills/demo", good},
		{http.MethodPost, "/api/v1/other", `{"anything":1}`},
		{http.MethodPost, "/api/v1/auth/login", `{"username":"","password":""}`},
		{http.MethodPost, "/api/v1/skills/demo", `{"a":1}`},
		{http.MethodPut, "/api/v1/skills/demo/unknown", `{"b":2}`},
		{http.MethodPatch, "/api/v1/connections/main", `{"key":"` + value + `"}`},
	} {
		w := send(req.method, req.path, "application/json", req.body)
		assert.Equal(t, http.StatusNoContent, w.Code, "%s %s", req.method, req.path)
	}
	assert.Equal(t, []string{good, `{"anything":1}`, `{"username":"","password":""}`, `{"a":1}`, `{"b":2}`, `{"key":"` + value + `"}`}, reached, "the handler reads the whole body")

	w := send(http.MethodPut, "/api/v1/skills/demo/unknown", "application/json", tooLarge)
	assert.Equal(t, http.StatusNoContent, w.Code, "an unknown route gets no 413, whatever its body")

	reached = nil
	w = send(http.MethodPut, filePath, "application/octet-stream", "\xff\x00")
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, []string{"\xff\x00"}, reached, "a file reaches the handler as sent")
	w = send(http.MethodPut, filePath, "application/octet-stream", tooLarge)
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)

	// An empty file has no bytes to check, so it passes with any type or none.
	reached = nil
	for _, contentType := range []string{"application/octet-stream", ""} {
		w = send(http.MethodPut, filePath, contentType, "")
		assert.Equal(t, http.StatusNoContent, w.Code, "Content-Type %q", contentType)
	}
	assert.Equal(t, []string{"", ""}, reached)
}

// A connection or OAuth app write that sends a credential with the wrong
// JSON type, such as a number out of range where a string is expected, is
// refused without the value in the answer by the body check of the routes. The
// strict request validation still checks every other route as before, so a
// skills write without a Content-Type is refused.
func TestConnectionWriteErrorsHoldNoValue(t *testing.T) {
	t.Parallel()
	swagger := testSwagger(t)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	closed := closedBodyMiddleware(swagger, "/api/v1")(next)
	const value = "123456789123456789"
	number := value + "e400"
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/connections", `{"name":"docs","grant":"static","resource":"https://docs.example.com/mcp","token":` + number + `}`},
		{http.MethodPost, "/api/v1/connections", `{"name":"docs","grant":"static","resource":"https://docs.example.com/mcp","headers":{"x-api-key":` + number + `}}`},
		{http.MethodPatch, "/api/v1/connections/docs", `{"token":` + number + `}`},
		{http.MethodPost, "/api/v1/connections", `{"name":"main","provider":"model","preset":"anthropic","key":` + number + `}`},
		{http.MethodPatch, "/api/v1/connections/main", `{"key":` + number + `}`},
		{http.MethodPost, "/api/v1/oauth-apps", `{"name":"k","provider":"model","preset":"anthropic","key":` + number + `}`},
		{http.MethodPatch, "/api/v1/oauth-apps/00000000-0000-4000-8000-000000000001", `{"key":` + number + `}`},
	} {
		w := sendRequest(closed, req.method, req.path, "application/json", req.body)
		assert.Equal(t, http.StatusBadRequest, w.Code, req.body)
		assert.NotContains(t, w.Body.String(), value, req.body)
	}

	strict := (&API{}).createValidatorMiddleware(swagger)(next)
	w := sendRequest(strict, http.MethodPut, "/api/v1/skills/demo", "", `{"content":"x"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, "a skills write without a Content-Type is refused")
}

// For a connection's create or change, every request the router sends to
// those operations, also with an escaped character in the connection's
// name, gets a 400 from strict validation that holds no substring of the
// request body or of the path parameter: it names a field the schema
// declares and the keyword it broke, and says that an unknown field was
// sent without naming it.
func TestStrictValidationQuotesNoRequestText(t *testing.T) {
	t.Parallel()
	swagger := testSwagger(t)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	strict := (&API{}).createValidatorMiddleware(swagger)(next)
	const marker = "privatemarker"
	number := "987654321987654321e400"
	create := `"name":"docs","grant":"static","resource":"https://docs.example.com/mcp-` + marker + `"`
	for _, tt := range []struct {
		name, method, path, body, want string
		secrets                        []string
	}{
		{name: "TokenType", method: http.MethodPost, path: "/api/v1/connections",
			body: `{` + create + `,"token":` + number + `}`, want: `field "/token" breaks the schema rule "type"`,
			secrets: []string{"987654321987654321", marker}},
		{name: "HeaderType", method: http.MethodPost, path: "/api/v1/connections",
			body: `{` + create + `,"headers":{"x-` + marker + `":` + number + `}}`, want: `field "/headers" breaks the schema rule "type"`,
			secrets: []string{"987654321987654321", marker}},
		{name: "UnknownField", method: http.MethodPost, path: "/api/v1/connections",
			body: `{` + create + `,"secret_` + marker + `":"x"}`, want: "an unknown field was sent",
			secrets: []string{marker}},
		{name: "GrantEnum", method: http.MethodPost, path: "/api/v1/connections",
			body: `{"name":"docs","grant":"grant-` + marker + `"}`, want: `field "/grant" breaks the schema rule "enum"`,
			secrets: []string{marker}},
		{name: "ProviderEnum", method: http.MethodPost, path: "/api/v1/connections",
			body: `{"name":"docs","provider":"provider-` + marker + `"}`, want: `field "/provider" breaks the schema rule "enum"`,
			secrets: []string{marker}},
		{name: "ProtocolsKey", method: http.MethodPatch, path: "/api/v1/connections/docs",
			body: `{"protocols":{"p-` + marker + `":{"baseUrl":42}}}`, want: `field "/protocols" breaks the schema rule "type"`,
			secrets: []string{marker}},
		{name: "EscapedSlashInName", method: http.MethodPatch, path: "/api/v1/connections/docs%2F" + marker,
			body: `{"token":` + number + `}`, want: `field "/token"`,
			secrets: []string{"987654321987654321", marker}},
		{name: "EscapedSpaceInName", method: http.MethodPatch, path: "/api/v1/connections/docs%20" + marker,
			body: `{"token":` + number + `}`, want: `field "/token"`,
			secrets: []string{"987654321987654321", marker}},
		{name: "EscapedPercentInName", method: http.MethodPatch, path: "/api/v1/connections/docs%25" + marker,
			body: `{"token":` + number + `}`, want: `field "/token"`,
			secrets: []string{"987654321987654321", marker}},
	} {
		w := sendRequest(strict, tt.method, tt.path, "application/json", tt.body)
		assert.Equal(t, http.StatusBadRequest, w.Code, tt.name)
		assert.Contains(t, w.Body.String(), tt.want, tt.name)
		for _, secret := range tt.secrets {
			assert.NotContains(t, w.Body.String(), secret, tt.name)
		}
	}
}

// Every request that is not a connection's create or change gets the
// status and text of strict validation as on main, where the validator
// had no error handler.
func TestStrictValidationAnswersAsBefore(t *testing.T) {
	t.Parallel()
	swagger := testSwagger(t)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	strict := (&API{}).createValidatorMiddleware(swagger)(next)
	onMain := oapimiddleware.OapiRequestValidatorWithOptions(testSwagger(t), &oapimiddleware.Options{
		SilenceServersWarning: true,
		Options: openapi3filter.Options{
			AuthenticationFunc: func(context.Context, *openapi3filter.AuthenticationInput) error { return nil },
		},
	})(next)
	for _, req := range []struct{ method, path, contentType, body string }{
		{http.MethodPost, "/api/v1/skills-download", "application/json", `{"names":"demo"}`},
		{http.MethodPut, "/api/v1/skills/demo", "", `{"content":"x"}`},
		{http.MethodPost, "/api/v1/notification-settings/connection", "application/json", `{"app":42,"scopes":[],"boundHosts":[]}`},
		{http.MethodGet, "/api/v1/no-such-route", "", ""},
		{http.MethodDelete, "/api/v1/connection-providers", "", ""},
	} {
		got := sendRequest(strict, req.method, req.path, req.contentType, req.body)
		want := sendRequest(onMain, req.method, req.path, req.contentType, req.body)
		assert.Equal(t, want.Code, got.Code, "%s %s", req.method, req.path)
		assert.Equal(t, want.Body.String(), got.Body.String(), "%s %s", req.method, req.path)
		assert.NotEqual(t, http.StatusNoContent, got.Code, "%s %s is refused", req.method, req.path)
	}
}

func testSwagger(t *testing.T) *openapi3.T {
	t.Helper()
	base, err := loadBaseOpenAPISpec()
	require.NoError(t, err)
	swagger := *base
	swagger.Servers = openapi3.Servers{&openapi3.Server{URL: "/api/v1"}}
	return &swagger
}

func sendRequest(handler http.Handler, method, path, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}
