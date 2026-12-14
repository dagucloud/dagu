package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of goose. Its prompt is the prompt of the recipe of
// --recipe.
var cli dialect = &goose{}

// goose is the dialect of goose: the recipe of --recipe holds the prompt and
// the MCP servers, the relay is ANTHROPIC_HOST of the provider anthropic, the
// first protocol of the adapter, with the key ANTHROPIC_API_KEY, and the
// stream is that of --output-format stream-json.
type goose struct {
	recipe gooseRecipe
}

// gooseRecipe is the part of a recipe that the fake reads.
type gooseRecipe struct {
	Prompt     string `json:"prompt"`
	Extensions []struct {
		Type    string  `json:"type"`
		Name    string  `json:"name"`
		URI     string  `json:"uri"`
		Headers headers `json:"headers"`
	} `json:"extensions"`
}

func (g *goose) start(int) string {
	data, err := fileutil.ReadFile(argValue("--recipe"))
	check(err)
	check(json.Unmarshal(data, &g.recipe))
	return g.recipe.Prompt
}

func (g *goose) server(name string) (string, headers) {
	for _, extension := range g.recipe.Extensions {
		if extension.Type == "streamable_http" && extension.Name == name {
			return extension.URI, extension.Headers
		}
	}
	check(fmt.Errorf("the recipe has no MCP server %q", name))
	return "", nil
}

func (*goose) send() int {
	if provider := os.Getenv("GOOSE_PROVIDER"); provider != "anthropic" {
		check(fmt.Errorf("the fake speaks no provider %q", provider))
	}
	header := http.Header{}
	header.Set("X-Api-Key", os.Getenv("ANTHROPIC_API_KEY"))
	header.Set("Anthropic-Version", "2023-06-01")
	return post(os.Getenv("ANTHROPIC_HOST")+"/v1/messages", header, map[string]any{
		"model": argValue("--model"), "max_tokens": 16,
		"messages": []map[string]string{{"role": "user", "content": "contract"}},
	})
}

func (*goose) answer(text string, calls []toolCall) {
	fmt.Println(banner)
	for n, call := range calls {
		id := fmt.Sprintf("call_%d", n)
		fmt.Println(`{"type":"message","message":{"id":"msg_` + id + `","role":"assistant","created":1797256143,"content":[{"type":"toolRequest","id":"` + id +
			`","toolCall":{"status":"success","value":{"name":"` + call.server + "__" + call.tool + `","arguments":{}}},"_meta":{"goose_extension":"` + call.server + `"}}],` + inference + `}}`)
		fmt.Println(`{"type":"message","message":{"id":"msg_response_` + id + `","role":"user","created":1797256143,"content":[{"type":"toolResponse","id":"` + id +
			`","toolResult":{"status":"success","value":{"content":[{"type":"text","text":"done"}],"isError":false}}}],"metadata":{"userVisible":true,"agentVisible":true}}}`)
	}
	data, err := json.Marshal(text)
	check(err)
	emit(0, `{"type":"message","message":{"id":"msg_answer","role":"assistant","created":1797256143,"content":[{"type":"text","text":`+string(data)+`}],`+inference+`}}`,
		complete)
}

func (*goose) failed(status int) {
	kind := "other"
	if status == http.StatusUnauthorized {
		kind = "authentication"
	}
	message := fmt.Sprintf("Ran into this error: Request failed with status %d.", status)
	fmt.Fprintln(os.Stderr, "Error: "+message)
	emit(1, banner,
		`{"type":"message","message":{"id":"msg_error","role":"assistant","created":1797256158,"content":[{"type":"error","kind":"`+kind+`","message":"`+message+`"}],"metadata":{"userVisible":true,"agentVisible":false}}}`,
		`{"type":"error","error":"`+message+`"}`)
}

// turns ends the attempt as goose does past the limit of --max-turns.
func (*goose) turns() {
	if argValue("--max-turns") == "" {
		check(fmt.Errorf("no --max-turns in %q", os.Args[1:]))
	}
	const message = "I've reached the maximum number of actions I can do without user input. Would you like me to continue?"
	emit(1, banner,
		`{"type":"message","message":{"id":"msg_turns","role":"assistant","created":1797256418,"content":[{"type":"error","kind":"resourceExhausted","message":"`+message+`"}],"metadata":{"userVisible":true,"agentVisible":false}}}`,
		`{"type":"error","error":"`+message+`"}`)
}

func (*goose) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// Parts of the stream.
const (
	banner    = "    __( O)>  ● new session · anthropic contract-model"
	inference = `"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"anthropic","requestedModel":"contract-model"}}`
	complete  = `{"type":"complete","total_tokens":350,"input_tokens":260,"output_tokens":90,"cache_read_input_tokens":14,"cache_write_input_tokens":0}`
)
