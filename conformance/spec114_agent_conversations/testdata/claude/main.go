// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Command claude is a fake Claude Code for chat steps. It runs a turn of the
// session of --session-id, or of --resume, which needs the transcript of
// the earlier turns where Claude Code reads it. It appends its prompt, the
// value of -p, to the transcript and writes the file of a tool result, then
// answers "reply <n>", n being the number of turns of the transcript. The
// first prompt "hang" writes $MARK_DIR/hanging and waits to be killed.
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
)

func main() {
	args := os.Args[1:]
	if slices.Contains(args, "--no-session-persistence") {
		fail("a turn of a chat step keeps its session")
	}
	prompt := value(args, "-p")
	id, resume := value(args, "--resume"), true
	if id == "" {
		id, resume = value(args, "--session-id"), false
	}
	if id == "" {
		fail("no session ID")
	}
	cli, _ := agentcli.Lookup("claude")
	cwd, err := os.Getwd()
	check(err)
	placement, err := cli.Conversation.Place(os.Environ(), cwd)
	check(err)
	transcript := filepath.Join(placement.Dir, id+".jsonl")
	_, err = os.Stat(transcript)
	switch {
	case resume && err != nil:
		fail("no transcript to resume: " + err.Error())
	case !resume && err == nil:
		fail("a new session has a transcript")
	}
	check(os.MkdirAll(filepath.Join(placement.Dir, id, "tool-results"), 0o700))
	file, err := os.OpenFile(transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	check(err)
	_, err = fmt.Fprintf(file, "%q\n", prompt)
	check(err)
	check(file.Close())
	data, err := os.ReadFile(transcript)
	check(err)
	turns := bytes.Count(data, []byte("\n"))
	check(os.WriteFile(filepath.Join(placement.Dir, id, "tool-results", strconv.Itoa(turns)+".txt"), []byte(prompt), 0o600))
	if mark := filepath.Join(os.Getenv("MARK_DIR"), "hanging"); prompt == "hang" && !exists(mark) {
		check(os.WriteFile(mark, nil, 0o600))
		time.Sleep(time.Hour)
	}
	fmt.Println(`{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[]}`)
	fmt.Printf(`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"reply %d"}`+"\n", turns)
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
