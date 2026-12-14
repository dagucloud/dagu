package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// claude is a fake Claude Code CLI for an agent.run step. It refuses an
// ANTHROPIC_BASE_URL that is not a loopback relay, so that no test reaches a
// real model. It writes its arguments to cli.txt in its working directory, writes the user it runs as
// and its prompt to stderr, does what its prompt asks (see act), sends one
// message request with the model of --model to ANTHROPIC_BASE_URL, with
// ANTHROPIC_API_KEY as its key, and prints a stream that starts with the
// event system/init and ends with the answer as its result message. It exits
// 1 when the answer is not 200.
func main() {
	baseURL := os.Getenv("ANTHROPIC_BASE_URL")
	if err := requireLoopback(baseURL); err != nil {
		fail(err)
	}
	if err := os.WriteFile("cli.txt", []byte("args="+strings.Join(os.Args[1:], " ")+"\n"), 0o600); err != nil {
		fail(err)
	}
	fmt.Println(`{"type":"system","subtype":"init","mcp_servers":[]}`)

	prompt := flag("-p")
	fmt.Fprintf(os.Stderr, "fake claude ran as user %d for %q\n", os.Getuid(), prompt)
	if err := act(prompt); err != nil {
		fail(err)
	}

	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/messages",
		strings.NewReader(`{"model":"`+flag("--model")+`","max_tokens":16,"messages":[{"role":"user","content":"Review."}]}`))
	if err != nil {
		fail(err)
	}
	req.Header.Set("X-Api-Key", os.Getenv("ANTHROPIC_API_KEY"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fail(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		fail(err)
	}

	result := map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": string(body)}
	if resp.StatusCode != http.StatusOK {
		result["is_error"], result["api_error_status"] = true, resp.StatusCode
	}
	line, err := json.Marshal(result)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
	if resp.StatusCode != http.StatusOK {
		os.Exit(1)
	}
}

// act does what prompt asks, and nothing for another prompt:
//
//   - "meet <dir> ...": marks the user in dir, then waits until two users
//     marked it.
//   - "hold <dir>": marks the user in dir, then waits until dir holds the
//     file release.
//   - "deep": makes a tree of 300 folders in the working directory.
func act(prompt string) error {
	fields := strings.Fields(prompt)
	switch {
	case len(fields) >= 2 && fields[0] == "meet":
		return markAndWait(fields[1], func() bool {
			entries, err := os.ReadDir(fields[1])
			return err == nil && len(entries) >= 2
		})
	case len(fields) == 2 && fields[0] == "hold":
		return markAndWait(fields[1], func() bool {
			_, err := os.Stat(filepath.Join(fields[1], "release"))
			return err == nil
		})
	case prompt == "deep":
		return os.MkdirAll(strings.Repeat("d"+string(filepath.Separator), 300), 0o700)
	}
	return nil
}

// markAndWait writes an empty file named after the user in dir, then waits
// until done reports true, for three minutes at most.
func markAndWait(dir string, done func() bool) error {
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getuid())), nil, 0o600); err != nil {
		return err
	}
	for deadline := time.Now().Add(3 * time.Minute); !done(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			return errors.New("the wait of the prompt did not end")
		}
	}
	return nil
}

// requireLoopback fails unless raw is a URL of a loopback host.
func requireLoopback(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("ANTHROPIC_BASE_URL %q is not a loopback relay", raw)
	}
	return nil
}

// flag returns the value of the flag name, or "" without it.
func flag(name string) string {
	for i, arg := range os.Args {
		if arg == name && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
	}
	return ""
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
