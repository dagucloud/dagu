// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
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
	// The create and change of a connection, whose body can hold a key, are
	// closed too, with a limit of 1 MiB.
	longKey := strings.Repeat("k", maxConnectionRequestBodyBytes)
	for _, req := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/v1/connections", `{"name":"main","key":"` + longKey + `"}`, http.StatusRequestEntityTooLarge},
		{http.MethodPatch, "/api/v1/connections/main", `{"key":"` + longKey + `"}`, http.StatusRequestEntityTooLarge},
		{http.MethodPost, "/api/v1/connections", `{"name":"main","keys":"` + value + `"}`, http.StatusBadRequest},
		{http.MethodPatch, "/api/v1/connections/main", `{"key":"x","provider":"` + value + `"}`, http.StatusBadRequest},
	} {
		w := send(req.method, req.path, "application/json", req.body)
		assert.Equal(t, req.status, w.Code, "%s %s", req.method, req.path)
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

// A connection write that sends a credential with the wrong JSON type, such
// as a number out of range where a string is expected, is refused without
// the value in the answer, by the body check of the connection routes and
// by the strict request validation. The strict validation still checks
// every other route as before, so a skills write without a Content-Type is
// refused.
func TestConnectionWriteErrorsHoldNoValue(t *testing.T) {
	t.Parallel()
	base, err := loadBaseOpenAPISpec()
	require.NoError(t, err)
	swagger := *base
	swagger.Servers = openapi3.Servers{&openapi3.Server{URL: "/api/v1"}}
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	strict := (&API{}).strictValidatorMiddleware(&swagger, "/api/v1")(next)
	send := func(handler http.Handler, method, path, contentType, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	const value = "123456789123456789"
	number := value + "e400"
	for name, handler := range map[string]http.Handler{
		"ClosedBody": closedBodyMiddleware(&swagger, "/api/v1")(next),
		"Strict":     strict,
	} {
		for _, req := range []struct{ method, path, body string }{
			{http.MethodPost, "/api/v1/connections", `{"name":"docs","grant":"static","resource":"https://docs.example.com/mcp","token":` + number + `}`},
			{http.MethodPost, "/api/v1/connections", `{"name":"docs","grant":"static","resource":"https://docs.example.com/mcp","headers":{"x-api-key":` + number + `}}`},
			{http.MethodPatch, "/api/v1/connections/docs", `{"token":` + number + `}`},
			{http.MethodPost, "/api/v1/connections", `{"name":"main","provider":"model","preset":"anthropic","key":` + number + `}`},
			{http.MethodPatch, "/api/v1/connections/main", `{"key":` + number + `}`},
		} {
			w := send(handler, req.method, req.path, "application/json", req.body)
			assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, req.body)
			assert.NotContains(t, w.Body.String(), value, "%s: %s", name, req.body)
		}
	}
	w := send(strict, http.MethodPatch, "/api/v1/connections/docs", "application/json", `{"token":`+number+`}`)
	assert.Contains(t, w.Body.String(), `field "/token"`, "the answer names the field")

	w = send(strict, http.MethodPut, "/api/v1/skills/demo", "", `{"content":"x"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, "a skills write without a Content-Type is refused")
}
