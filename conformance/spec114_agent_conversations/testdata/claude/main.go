// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Command claude is a fake Claude Code for chat steps. It runs a turn of the
// session of --session-id, or of --resume, which needs the transcript of
// the earlier turns where Claude Code reads it. It appends its prompt, its
// stdin after -p, to the transcript and writes the file of a tool result, then
// answers "reply <n>", n being the number of turns of the transcript. The
// first prompt "hang" writes $MARK_DIR/hanging and waits to be killed. A
// prompt "ask:<question>" asks the question through the tool ask_user of the
// MCP server dagu of --mcp-config before it answers.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	args := os.Args[1:]
	if slices.Contains(args, "--no-session-persistence") {
		fail("a turn of a chat step keeps its session")
	}
	if !slices.Contains(args, "-p") {
		fail("no -p")
	}
	data, err := io.ReadAll(os.Stdin)
	check(err)
	prompt := string(data)
	if prompt == "" {
		fail("no prompt on stdin")
	}
	id, resume := value(args, "--resume"), true
	if id == "" {
		id, resume = value(args, "--session-id"), false
	}
	if id == "" {
		fail("no session ID")
	}
	config := configDir()
	dir := filepath.Join(config, "projects", projectFolder())
	transcript := filepath.Join(dir, id+".jsonl")
	_, err = os.Stat(transcript)
	switch {
	case resume && err != nil:
		fail("no transcript to resume: " + err.Error())
	case !resume && err == nil:
		fail("a new session has a transcript")
	}
	check(os.MkdirAll(filepath.Join(dir, id, "tool-results"), 0o700))
	// Claude Code keeps state of the session beside its transcript.
	for _, state := range []string{"session-env", "file-history"} {
		check(os.MkdirAll(filepath.Join(config, state, id), 0o700))
		check(os.WriteFile(filepath.Join(config, state, id, "state"), []byte(prompt), 0o600))
	}
	file, err := os.OpenFile(transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	check(err)
	_, err = fmt.Fprintf(file, "%q\n", prompt)
	check(err)
	check(file.Close())
	data, err = os.ReadFile(transcript)
	check(err)
	turns := bytes.Count(data, []byte("\n"))
	check(os.WriteFile(filepath.Join(dir, id, "tool-results", strconv.Itoa(turns)+".txt"), []byte(prompt), 0o600))
	if mark := filepath.Join(os.Getenv("MARK_DIR"), "hanging"); prompt == "hang" && !exists(mark) {
		check(os.WriteFile(mark, nil, 0o600))
		time.Sleep(time.Hour)
	}
	servers := mcpServers(value(args, "--mcp-config"))
	if question, ok := strings.CutPrefix(prompt, "ask:"); ok {
		askUser(servers["dagu"], question)
	}
	connected := []map[string]string{}
	for name := range servers {
		connected = append(connected, map[string]string{"name": name, "status": "connected"})
	}
	line, err := json.Marshal(map[string]any{"type": "system", "subtype": "init", "session_id": id, "model": "sonnet", "mcp_servers": connected})
	check(err)
	fmt.Println(string(line))
	fmt.Printf(`{"type":"result","subtype":"success","session_id":%q,"is_error":false,"num_turns":1,"result":"reply %d"}`+"\n", id, turns)
}

// mcpServer is a server of the MCP config of Claude Code.
type mcpServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// mcpServers returns the servers of the MCP config at path, or none.
func mcpServers(path string) map[string]mcpServer {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	check(err)
	var config struct {
		MCPServers map[string]mcpServer `json:"mcpServers"`
	}
	check(json.Unmarshal(data, &config))
	return config.MCPServers
}

// askUser calls the tool ask_user of server with question.
func askUser(server mcpServer, question string) {
	if server.URL == "" {
		fail("no MCP server dagu to ask through")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "claude", Version: "fake"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint: server.URL, HTTPClient: &http.Client{Transport: headers(server.Headers)},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	check(err)
	defer func() { _ = session.Close() }()
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "ask_user", Arguments: map[string]any{"question": question}})
	check(err)
	if result.IsError {
		fail("ask_user failed")
	}
}

// headers sends each request with the headers of an MCP server.
type headers map[string]string

func (h headers) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for key, value := range h {
		req.Header.Set(key, value)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// configDir returns the config directory of Claude Code: CLAUDE_CONFIG_DIR,
// or .claude in the home directory.
func configDir() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	check(err)
	return filepath.Join(home, ".claude")
}

// projectFolder returns the folder of the sessions of the working
// directory, as Claude Code names it: the directory with every link
// resolved and each character that is no ASCII letter or digit as "-".
func projectFolder() string {
	cwd, err := os.Getwd()
	check(err)
	cwd, err = filepath.EvalSymlinks(cwd)
	check(err)
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return '-'
	}, cwd)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// value returns the argument after flag, or "".
func value(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func check(err error) {
	if err != nil {
		fail(err.Error())
	}
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, "fake claude:", message)
	os.Exit(2)
}
