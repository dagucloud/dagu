// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// testModelKey is the API key of the model tests. No output may show it.
const testModelKey = "sk-ant-test-key"

var testKeyUpdatedAt = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func testModelConnection() api.Connection {
	return api.Connection{
		Name: "anthropic-main", Namespace: "ops", Provider: api.ConnectionProviderNameModel, Grant: api.ConnectionGrantApiKey,
		Status: api.ConnectionStatusConnected, Preset: new("anthropic"),
		Protocols: &map[string]api.ModelProtocol{
			"anthropic-messages": {Origin: "https://api.anthropic.com", Auth: api.ModelAuthXApiKey},
		},
		AllowedModels: &[]string{}, KeySet: new(true), KeyUpdatedAt: &testKeyUpdatedAt,
		Services: []api.ConnectionService{}, Scopes: []string{}, BoundHosts: []string{}, GrantedScopes: []string{},
	}
}

// add model sends the key read from stdin with the preset, the protocols
// that --base-url and --auth name, and the allowed models, and an empty
// services list, which the API takes where it refuses null. It prints
// what the server stored, and never the key.
func TestConnectionAddModel(t *testing.T) {
	t.Parallel()
	created := testModelConnection()
	created.Protocols = &map[string]api.ModelProtocol{"anthropic-messages": {Origin: "https://proxy.example.com", Auth: api.ModelAuthBearer}}
	created.AllowedModels = &[]string{"claude-sonnet-4-6"}
	fake, client := newFakeConnectionAPI(t, map[string]any{"POST /connections": created})
	c, out := testConnectionCLI(client, strings.NewReader(testModelKey+"\n"), nil)

	err := c.addModel(context.Background(), modelAddRequest{
		name: "anthropic-main", preset: "anthropic",
		baseURLs:      map[string]string{"anthropic-messages": "https://proxy.example.com/anthropic"},
		auths:         map[string]api.ModelAuth{"anthropic-messages": api.ModelAuthBearer},
		allowedModels: []string{"claude-sonnet-4-6"}, keyStdin: true,
	})

	require.NoError(t, err, out.String())
	assert.Contains(t, fake.sent(), "POST /connections?namespace=ops&project=ops")
	var raw map[string]json.RawMessage
	fake.body(t, "POST /connections", &raw)
	assert.JSONEq(t, `[]`, string(raw["services"]))
	var body api.CreateConnectionRequest
	fake.body(t, "POST /connections", &body)
	assert.Equal(t, api.CreateConnectionRequestProviderModel, *body.Provider)
	assert.Equal(t, api.CreateConnectionRequestGrantApiKey, *body.Grant)
	assert.Equal(t, "anthropic", *body.Preset)
	assert.Equal(t, testModelKey, *body.Key)
	assert.Equal(t, map[string]api.ModelProtocolRequest{
		"anthropic-messages": {BaseUrl: new("https://proxy.example.com/anthropic"), Auth: new(api.ModelAuthBearer)},
	}, *body.Protocols)
	assert.Equal(t, []string{"claude-sonnet-4-6"}, *body.AllowedModels)
	printed := out.String()
	assert.Contains(t, printed, "Added model connection anthropic-main.\n")
	assert.Regexp(t, `Preset:\s+anthropic\n`, printed)
	assert.Regexp(t, `Protocol anthropic-messages:\s+https://proxy.example.com \(bearer\)\n`, printed)
	assert.Regexp(t, `Allowed models:\s+claude-sonnet-4-6\n`, printed)
	assert.Regexp(t, `Key:\s+set at `+regexp.QuoteMeta(formatConnectionTime(&testKeyUpdatedAt))+`\n`, printed)
	assert.NotContains(t, printed, testModelKey)
}

// --no-key creates a connection of the none grant without reading a key,
// and without protocols the server fills every protocol of the preset.
func TestConnectionAddModelNoKey(t *testing.T) {
	t.Parallel()
	created := testModelConnection()
	created.Name, created.Preset, created.Grant, created.KeySet, created.KeyUpdatedAt = "local", new("ollama"), api.ConnectionGrantNone, new(false), nil
	fake, client := newFakeConnectionAPI(t, map[string]any{"POST /connections": created})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.NoError(t, c.addModel(context.Background(), modelAddRequest{name: "local", preset: "ollama", noKey: true}))

	var body api.CreateConnectionRequest
	fake.body(t, "POST /connections", &body)
	assert.Equal(t, api.CreateConnectionRequestGrantNone, *body.Grant)
	assert.Nil(t, body.Key)
	assert.Nil(t, body.Protocols)
	assert.Nil(t, body.AllowedModels)
	assert.Regexp(t, `Key:\s+none, for a local model\n`, out.String())
}

// On a terminal, add model asks for the name and the preset, and reads
// the key without echo, also with --key-stdin.
func TestConnectionAddModelTerminal(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{"POST /connections": testModelConnection()})
	c, out := testConnectionCLI(client, strings.NewReader("anthropic-main\nanthropic\n"), nil)
	c.term.interactive = true
	c.term.readSecret = func(context.Context) (string, error) { return testModelKey, nil }

	require.NoError(t, c.addModel(context.Background(), modelAddRequest{keyStdin: true}))

	var body api.CreateConnectionRequest
	fake.body(t, "POST /connections", &body)
	assert.Equal(t, "anthropic-main", body.Name)
	assert.Equal(t, "anthropic", *body.Preset)
	assert.Equal(t, testModelKey, *body.Key)
	assert.Contains(t, out.String(), "API key, not shown: ")
	assert.NotContains(t, out.String(), testModelKey)
}

// Ctrl-C at the key prompt cancels the key entry, which is no sign-in,
// and sends nothing.
func TestConnectionKeyPromptCancelled(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{})
	c, _ := testConnectionCLI(client, strings.NewReader(""), nil)
	c.term.interactive = true
	c.term.readSecret = func(context.Context) (string, error) { return "", errSignInCancelled }

	err := c.addModel(context.Background(), modelAddRequest{name: "anthropic-main", preset: "anthropic"})

	require.EqualError(t, err, "API key entry cancelled")
	assert.Empty(t, fake.sent())
}

// Without a terminal, add model fails before any request when it has no
// way to get the key, naming the flags, or when stdin holds no key.
func TestConnectionAddModelRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		req     modelAddRequest
		stdin   string
		wantErr string
	}{
		{
			name:    "NoKeyFlag",
			req:     modelAddRequest{name: "anthropic-main", preset: "anthropic"},
			wantErr: "pass --key-stdin with the API key on stdin, or --no-key for a local model, or run the command on a terminal",
		},
		{
			name:    "NoPreset",
			req:     modelAddRequest{name: "anthropic-main", keyStdin: true},
			stdin:   testModelKey + "\n",
			wantErr: "pass --preset, or run the command on a terminal",
		},
		{
			name:    "EmptyKey",
			req:     modelAddRequest{name: "anthropic-main", preset: "anthropic", keyStdin: true},
			stdin:   "\n",
			wantErr: "the API key is empty",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake, client := newFakeConnectionAPI(t, map[string]any{})
			c, _ := testConnectionCLI(client, strings.NewReader(tt.stdin), nil)

			require.ErrorContains(t, c.addModel(context.Background(), tt.req), tt.wantErr)
			assert.Empty(t, fake.sent())
		})
	}
}

// The add model flags: --base-url and --auth take PROTOCOL=VALUE, once
// per protocol, --auth only a known form, and --key-stdin and --no-key
// exclude each other.
func TestConnectionModelFlags(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    []string
		want    modelAddRequest
		wantErr string
	}{
		{
			name: "Valid",
			args: []string{
				"anthropic-main", "--preset", "anthropic", "--base-url", "anthropic-messages=https://proxy.example.com/a?b=c",
				"--auth", "openai-chat=bearer", "--allowed-model", "a", "--allowed-model", "b", "--key-stdin",
			},
			want: modelAddRequest{
				name: "anthropic-main", preset: "anthropic",
				baseURLs:      map[string]string{"anthropic-messages": "https://proxy.example.com/a?b=c"},
				auths:         map[string]api.ModelAuth{"openai-chat": api.ModelAuthBearer},
				allowedModels: []string{"a", "b"}, keyStdin: true,
			},
		},
		{name: "BothKeyFlags", args: []string{"--key-stdin", "--no-key"}, wantErr: "pass --key-stdin or --no-key, not both"},
		{name: "BadAuth", args: []string{"--auth", "openai-chat=basic"}, wantErr: "--auth openai-chat: the form must be x-api-key, x-goog-api-key, or bearer"},
		{name: "NoEquals", args: []string{"--base-url", "https://proxy.example.com"}, wantErr: `--base-url "https://proxy.example.com" must be PROTOCOL=URL`},
		{name: "Twice", args: []string{"--auth", "openai-chat=bearer", "--auth", "openai-chat=x-api-key"}, wantErr: "--auth openai-chat is given more than once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := connectionAddModelCommand()
			require.NoError(t, cmd.ParseFlags(tt.args))

			req, err := modelAddRequestOf(&Context{Command: cmd}, cmd.Flags().Args())

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, req)
		})
	}
}
