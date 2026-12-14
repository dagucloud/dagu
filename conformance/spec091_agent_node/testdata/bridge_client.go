package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The MCP client of the tool bridge that each fake CLI runs for the bridge
// scenario, so that both providers make the same calls.

// bridgeCall is a call that a bridge scenario makes, with its arguments and
// its result.
type bridgeCall struct {
	Name    string         `json:"name"`
	Args    map[string]any `json:"args,omitempty"`
	IsError bool           `json:"isError"`
	Text    string         `json:"text"`
}

// bridgeCalls are the calls of the bridge scenario, in order.
var bridgeCalls = []bridgeCall{
	{Name: "lookup"},
	{Name: "broken"},
	{Name: "nothing"},
	{Name: "lookup"},
}

// callBridge connects to the bridge at url with header, lists its tools, and
// makes the calls of names. It calls started before each call and ended after
// it, and writes the tools and the calls to bridge.json.
func callBridge(url string, header headers, names []bridgeCall, started func(n int, name string), ended func(n int, call bridgeCall)) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "fake", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             url,
		HTTPClient:           &http.Client{Transport: header},
		DisableStandaloneSSE: true,
	}, nil)
	check(err)
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(ctx, nil)
	check(err)
	calls := make([]bridgeCall, 0, len(names))
	for n, call := range names {
		started(n, call.Name)
		params := &mcpsdk.CallToolParams{Name: call.Name}
		if call.Args != nil {
			params.Arguments = call.Args
		}
		result, err := session.CallTool(ctx, params)
		check(err)
		call.IsError = result.IsError
		for _, content := range result.Content {
			if part, ok := content.(*mcpsdk.TextContent); ok {
				call.Text += part.Text
			}
		}
		calls = append(calls, call)
		ended(n, call)
	}
	data, err := json.Marshal(map[string]any{"tools": tools.Tools, "calls": calls})
	check(err)
	check(os.WriteFile("bridge.json", data, 0o600))
}

// headers adds its headers to each request.
type headers map[string]string

func (h headers) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for name, value := range h {
		req.Header.Set(name, value)
	}
	return http.DefaultTransport.RoundTrip(req)
}
