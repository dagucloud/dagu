// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

var (
	connectionPresetFlag = commandLineFlag{
		name:  "preset",
		usage: "The model provider's preset, such as anthropic, openai, or ollama, or custom",
	}
	connectionBaseURLFlag = commandLineFlag{
		name:          "base-url",
		usage:         "A protocol's base URL, as PROTOCOL=URL (e.g., openai-chat=https://llm.example.com/v1); repeat for each",
		isStringArray: true,
	}
	connectionAuthFlag = commandLineFlag{
		name:          "auth",
		usage:         "How a protocol sends the key, as PROTOCOL=x-api-key or PROTOCOL=bearer; repeat for each",
		isStringArray: true,
	}
	connectionAllowedModelFlag = commandLineFlag{
		name:          "allowed-model",
		usage:         "A model ID that requests may name; repeat for each (default: every model)",
		isStringArray: true,
	}
	connectionKeyStdinFlag = commandLineFlag{
		name:   "key-stdin",
		usage:  "Read the API key from the first line of stdin",
		isBool: true,
	}
	connectionNoKeyFlag = commandLineFlag{
		name:   "no-key",
		usage:  "Hold no key, for a local-model preset such as ollama",
		isBool: true,
	}
	modelKeyInput = secretInput{prompt: "API key", name: "API key", stdinFlag: connectionKeyStdinFlag}
)

func connectionAddModelCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "model [name]",
		Short: "Add a connection that holds a model provider's API key",
		Long: `Add a model connection: a model provider's API key, which model steps
use without seeing it.

--preset names the provider. The connection serves every protocol of the
preset with the preset's base URL and auth form. --base-url and --auth,
each PROTOCOL=VALUE and repeated, set a protocol's base URL or auth form,
x-api-key, x-goog-api-key, or bearer. Once either names a protocol, the
connection serves only the protocols they name, and each takes the
preset's default for what is not set. The protocols are
anthropic-messages, openai-chat, openai-responses, and
gemini-generate-content.

The key is read from the first line of stdin with --key-stdin, or asked
for without echo on a terminal. No flag takes the key as a value. --no-key
holds no key, for a local-model preset. --allowed-model limits the model
IDs that requests may name; without it, every model is allowed.

No command prints the key. 'dagu connection rotate' replaces it.`,
		Example: `  dagu connection add model anthropic-main --preset anthropic --key-stdin < key.txt
  dagu connection add model local --preset ollama --no-key
  dagu connection add model gateway --preset custom --base-url openai-chat=https://llm.example.com/v1 \
      --auth openai-chat=bearer --allowed-model gpt-5 --key-stdin < key.txt`,
		Args: cobra.MaximumNArgs(1),
	}, []commandLineFlag{
		connectionPresetFlag, connectionBaseURLFlag, connectionAuthFlag, connectionAllowedModelFlag,
		connectionKeyStdinFlag, connectionNoKeyFlag, connectionWorkspaceFlag,
	}, func(ctx *Context, c *connectionCLI, args []string) error {
		req, err := modelAddRequestOf(ctx, args)
		if err != nil {
			return err
		}
		return c.addModel(ctx, req)
	})
}

// modelAddRequest is what 'connection add model' was given.
type modelAddRequest struct {
	name   string
	preset string
	// baseURLs and auths map a protocol to the base URL and auth form that
	// --base-url and --auth set for it.
	baseURLs      map[string]string
	auths         map[string]api.ModelAuth
	allowedModels []string
	keyStdin      bool
	noKey         bool
}

func modelAddRequestOf(ctx *Context, args []string) (modelAddRequest, error) {
	req := modelAddRequest{}
	if len(args) > 0 {
		req.name = args[0]
	}
	flags := ctx.Command.Flags()
	preset, err := ctx.StringParam(connectionPresetFlag.name)
	if err != nil {
		return req, err
	}
	req.preset = strings.TrimSpace(preset)
	if req.baseURLs, err = flagPairs(ctx.Command, connectionBaseURLFlag, "PROTOCOL=URL"); err != nil {
		return req, err
	}
	auths, err := flagPairs(ctx.Command, connectionAuthFlag, "PROTOCOL=FORM")
	if err != nil {
		return req, err
	}
	req.auths = make(map[string]api.ModelAuth, len(auths))
	for protocol, form := range auths {
		auth := api.ModelAuth(strings.TrimSpace(form))
		if !auth.Valid() {
			return req, fmt.Errorf("--%s %s: the form must be %s, %s, or %s", connectionAuthFlag.name, protocol,
				api.ModelAuthXApiKey, api.ModelAuthXGoogApiKey, api.ModelAuthBearer)
		}
		req.auths[protocol] = auth
	}
	if req.allowedModels, err = flags.GetStringArray(connectionAllowedModelFlag.name); err != nil {
		return req, err
	}
	if req.keyStdin, err = flags.GetBool(connectionKeyStdinFlag.name); err != nil {
		return req, err
	}
	if req.noKey, err = flags.GetBool(connectionNoKeyFlag.name); err != nil {
		return req, err
	}
	if req.keyStdin && req.noKey {
		return req, fmt.Errorf("pass --%s or --%s, not both", connectionKeyStdinFlag.name, connectionNoKeyFlag.name)
	}
	return req, nil
}

// protocols returns the protocols that --base-url and --auth name, or nil
// for every protocol of the preset with its defaults.
func (r modelAddRequest) protocols() *map[string]api.ModelProtocolRequest {
	if len(r.baseURLs) == 0 && len(r.auths) == 0 {
		return nil
	}
	out := make(map[string]api.ModelProtocolRequest)
	for protocol, baseURL := range r.baseURLs {
		p := out[protocol]
		p.BaseUrl = &baseURL
		out[protocol] = p
	}
	for protocol, auth := range r.auths {
		p := out[protocol]
		p.Auth = &auth
		out[protocol] = p
	}
	return &out
}

// addModel creates a model connection with the key it reads, or with no
// key for --no-key, and prints what the server stored.
func (c *connectionCLI) addModel(ctx context.Context, req modelAddRequest) error {
	if err := c.completeModelRequest(ctx, &req); err != nil {
		return err
	}
	body := api.CreateConnectionRequest{
		Name:     req.name,
		Provider: new(api.CreateConnectionRequestProviderModel),
		Preset:   &req.preset,
		// The API refuses a null services list.
		Services:  []api.ConnectionServiceRequest{},
		Protocols: req.protocols(),
	}
	if len(req.allowedModels) > 0 {
		body.AllowedModels = &req.allowedModels
	}
	if req.noKey {
		body.Grant = new(api.CreateConnectionRequestGrantNone)
	} else {
		key, err := c.readSecretInput(ctx, modelKeyInput, req.keyStdin)
		if err != nil {
			return err
		}
		body.Grant, body.Key = new(api.CreateConnectionRequestGrantApiKey), &key
	}
	conn, err := c.client.createConnection(ctx, c.owner, body)
	if err != nil {
		return err
	}
	c.term.printf("Added model connection %s.\n", conn.Name)
	printLabeled(c.term.out, "", modelRows(conn))
	return nil
}

// completeModelRequest asks on a terminal for the name and the preset when
// they are missing. Without a terminal, it fails naming what is missing,
// the key included.
func (c *connectionCLI) completeModelRequest(ctx context.Context, req *modelAddRequest) error {
	if c.term.interactive {
		return c.askMissing(ctx, []missingAnswer{{&req.name, "Connection name"}, {&req.preset, "Preset, such as anthropic, openai, or ollama"}})
	}
	var missing []string
	if req.name == "" {
		missing = append(missing, "a connection name")
	}
	if req.preset == "" {
		missing = append(missing, "--"+connectionPresetFlag.name)
	}
	if !req.keyStdin && !req.noKey {
		missing = append(missing, fmt.Sprintf("--%s with the API key on stdin, or --%s for a local model", connectionKeyStdinFlag.name, connectionNoKeyFlag.name))
	}
	if len(missing) > 0 {
		return fmt.Errorf("pass %s, or run the command on a terminal to be asked for them", strings.Join(missing, ", "))
	}
	return nil
}

// modelRows returns what a model connection shows: its preset, each
// protocol's origin and auth form, its allowed models, and when its key
// was set. No row holds the key.
func modelRows(conn *api.Connection) []labeledValue {
	rows := []labeledValue{{"Preset", derefString(conn.Preset)}}
	var protocols map[string]api.ModelProtocol
	if conn.Protocols != nil {
		protocols = *conn.Protocols
	}
	for _, name := range slices.Sorted(maps.Keys(protocols)) {
		p := protocols[name]
		rows = append(rows, labeledValue{"Protocol " + name, fmt.Sprintf("%s (%s)", p.Origin, p.Auth)})
	}
	return append(rows,
		labeledValue{"Allowed models", allowedModels(conn)},
		labeledValue{"Key", modelKeyState(conn)},
	)
}

// allowedModels lists the model IDs that requests may name.
func allowedModels(conn *api.Connection) string {
	if conn.AllowedModels == nil || len(*conn.AllowedModels) == 0 {
		return "every model"
	}
	return strings.Join(*conn.AllowedModels, ", ")
}

// modelKeyState says whether a model connection holds a key, or uses a
// shared key, and when it was set.
func modelKeyState(conn *api.Connection) string {
	switch {
	case conn.Grant == api.ConnectionGrantNone:
		return "none, for a local model"
	case conn.SharedKey != nil && conn.KeyUpdatedAt != nil:
		return fmt.Sprintf("shared key %s, set at %s", *conn.SharedKey, formatConnectionTime(conn.KeyUpdatedAt))
	case conn.SharedKey != nil:
		return "shared key " + *conn.SharedKey
	case conn.KeySet == nil || !*conn.KeySet:
		return "not set"
	case conn.KeyUpdatedAt == nil:
		return "set"
	default:
		return "set at " + formatConnectionTime(conn.KeyUpdatedAt)
	}
}
