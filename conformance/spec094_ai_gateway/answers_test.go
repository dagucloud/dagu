// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// sseDelta returns one server-sent event of anthropic-messages that adds
// text to the answer. text is written as it stands in the JSON string.
func sseDelta(text string) string {
	return "event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text + `"}}` + "\n\n"
}

// sseStop is the event that ends an answer of anthropic-messages.
const sseStop = "event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"

// streamAnswer returns an answer that writes each chunk as a server-sent
// event stream and flushes it alone.
func streamAnswer(chunks []string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, chunk := range chunks {
			_, _ = fmt.Fprint(w, chunk)
			flusher.Flush()
		}
	}
}

// ackWait bounds how long a held stream waits for the fake claude to
// acknowledge a ping event.
const ackWait = 30 * time.Second

// ssePing is an event of anthropic-messages that carries no content. The fake
// claude acknowledges each one that reaches it.
const ssePing = "event: ping\n" + `data: {"type":"ping"}` + "\n\n"

// heldStream is an answer that writes its chunks in order and, after each
// ssePing, holds back the rest until the fake claude in dir acknowledges that
// ping, or until ackWait ends. An answer that the gateway or the relay holds
// back until its end leaves acked below the number of pings.
type heldStream struct {
	dir    string
	chunks []string
	acked  atomic.Int32
}

func (s *heldStream) serve(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher := w.(http.Flusher)
	pings := 0
	for _, chunk := range s.chunks {
		_, _ = fmt.Fprint(w, chunk)
		flusher.Flush()
		if chunk != ssePing {
			continue
		}
		pings++
		ack := filepath.Join(s.dir, fmt.Sprintf("ping-%d.txt", pings))
		for deadline := time.Now().Add(ackWait); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(ack); err == nil {
				s.acked.Add(1)
				break
			}
		}
	}
}

// expectAnswer fails unless answer.txt, the stdout of the step, is want, the
// whole answer of the provider as the CLI read it, once. want ends with a line
// end, so the reply gets none more.
func expectAnswer(t *testing.T, dagu *harness.Runner, want string) {
	t.Helper()
	data, err := fileutil.ReadFile(dagu.ProjectPath("answer.txt"))
	require.NoError(t, err)
	// A plain comparison keeps a failure from printing megabytes of diff.
	require.True(t, string(data) == want,
		"answer.txt holds %d bytes, not the %d bytes of the answer in order", len(data), len(want))
}

// With allowed_models, a body that repeats the top-level key model, or has a
// key that differs from it only in letter case, can select a model that the
// gateway does not read. The step fails with model_not_allowed, and the
// provider gets no request (Spec 094 §Allowed Requests).
func TestAllowedModelsBodyKeys(t *testing.T) {
	t.Parallel()
	const messages = `"max_tokens":16,"messages":[{"role":"user","content":"Review."}]}`
	for _, tc := range []struct {
		name, body, want string
	}{
		{
			name: "repeated",
			body: `{"model":"claude-sonnet-4-6","model":"claude-opus-4-6",` + messages,
			want: "the body repeats a top-level key",
		},
		{
			name: "case-variant",
			body: `{"model":"claude-sonnet-4-6","Model":"claude-opus-4-6",` + messages,
			want: `the body has a key that differs from "model" only in letter case`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &provider{}
			env, _, _ := gatewayHome(t, fake.start(t), "claude-sonnet-4-6")
			dagu := harness.NewRunner(t)
			dagu.WriteFile("body.json", tc.body)
			result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "claude.yaml")
			result.ExpectNonZeroExitCode()
			require.Contains(t, result.Stdout()+result.Stderr(),
				`connection "anthropic-main": model_not_allowed: connection "anthropic-main" has allowed_models, and `+tc.want)
			require.Empty(t, fake.requests())
		})
	}
}

// A 2xx answer that echoes the key JSON-escaped, in a JSON string and in a
// JSON string inside another one, reaches the step with each escaped copy
// masked byte for byte, so the step's decoded text holds no form of the key
// (Spec 094 §Answers).
func TestEscapedKeyMasked(t *testing.T) {
	t.Parallel()
	// Hex digits of either case escape the same character.
	escaped := strings.ReplaceAll(modelKey, "-", `\u002D`)
	nested := strings.ReplaceAll(modelKey, "-", `\\u002d`)
	fake := &provider{answer: streamAnswer([]string{sseDelta("done " + escaped + " " + nested), sseStop})}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, "start", "chat.yaml")
	result.ExpectExitCode(0)

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	dagu.ExpectTextFileContent("answer.txt",
		"done "+strings.Repeat("*", len(escaped))+" "+strings.Repeat("*", len(nested))+"\n")
	require.NotContains(t, result.Stdout()+result.Stderr(), modelKey)
	expectNoKey(t, dagu.ProjectPath("."), strings.TrimPrefix(env[0], "DAGU_HOME="))
}

// The gateway asks the provider for an answer with no content encoding, and
// an answer with another encoding, which it could not mask, fails the step
// with upstream_error and reaches no client (Spec 094 §Allowed Requests,
// §Answers).
func TestEncodedAnswer(t *testing.T) {
	t.Parallel()
	var acceptEncoding atomic.Value
	fake := &provider{answer: func(w http.ResponseWriter, r *http.Request) {
		acceptEncoding.Store(r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = fmt.Fprint(zw, sseDelta("done "+modelKey)+sseStop)
		_ = zw.Close()
	}}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "claude.yaml")
	result.ExpectNonZeroExitCode()

	const reason = "upstream_error: the provider answered with a content encoding other than identity, which the gateway does not take"
	require.Contains(t, result.Stdout()+result.Stderr(), `connection "anthropic-main": `+reason)
	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	require.Equal(t, "identity", acceptEncoding.Load())
	// The CLI read a whole 502 refusal of the gateway, with no byte of the
	// provider's answer.
	data, err := fileutil.ReadFile(dagu.ProjectPath("refusal.txt"))
	require.NoError(t, err)
	status, body, _ := strings.Cut(string(data), "\n")
	require.Equal(t, "502", status)
	require.JSONEq(t, `{"type":"error","error":{"type":"dagu_relay_error","message":"`+reason+`"}}`, body)
	expectNoKey(t, dagu.ProjectPath("."), strings.TrimPrefix(env[0], "DAGU_HOME="))
}

// The gateway follows no redirect: a 3xx answer fails the step with
// upstream_error, and the target of the redirect gets no request (Spec 094
// §Answers).
func TestRedirectRefused(t *testing.T) {
	t.Parallel()
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
		http.Error(w, "unexpected request", http.StatusTeapot)
	}))
	t.Cleanup(target.Close)
	fake := &provider{answer: func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "claude.yaml")
	result.ExpectNonZeroExitCode()

	require.Contains(t, result.Stdout()+result.Stderr(),
		`connection "anthropic-main": upstream_error: the provider answered with the redirect status 307, which the gateway does not follow`)
	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	require.Zero(t, redirected.Load(), "the gateway followed the redirect")
}

// An answer whose one event is far larger than a chunk of the gateway and a
// message of the relay reaches the CLI before the provider ends the answer,
// and whole and in order, at the default limits (Spec 094 §Limits and
// Timeouts, §Stream, Cancel, and Backpressure).
func TestLargeChunk(t *testing.T) {
	t.Parallel()
	// About 3 MiB of numbered words, so a lost or reordered part shows.
	var text strings.Builder
	for i := range 400_000 {
		fmt.Fprintf(&text, "%07d ", i)
	}
	dagu := harness.NewRunner(t)
	held := &heldStream{dir: dagu.ProjectPath("."), chunks: []string{sseDelta(text.String()), ssePing, sseStop}}
	fake := &provider{answer: held.serve}
	env, _, _ := gatewayHome(t, fake.start(t))
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "claude.yaml")
	result.ExpectExitCode(0)

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	require.Equal(t, int32(1), held.acked.Load(), "the event reached the CLI only with the end of the answer")
	expectAnswer(t, dagu, strings.Join(held.chunks, ""))
}

// An answer of many small events, each flushed alone, with the key split
// over as many flushes as it has bytes, reaches the CLI as it arrives, and
// whole and in order, with the key masked. A ping after the first event and
// one after the split key, each acknowledged before the provider goes on,
// show that neither part waits for the end of the answer (Spec 094
// §Answers, §Stream, Cancel, and Backpressure).
func TestManyChunks(t *testing.T) {
	t.Parallel()
	chunks := func(key string) []string {
		out := []string{sseDelta("00000 "), ssePing}
		for i := 1; i < 5000; i++ {
			out = append(out, sseDelta(fmt.Sprintf("%05d ", i)))
		}
		out = append(out, "event: content_block_delta\n"+
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done `)
		for _, b := range []byte(key) {
			out = append(out, string(b))
		}
		return append(out, `"}}`+"\n\n", ssePing, sseStop)
	}
	dagu := harness.NewRunner(t)
	held := &heldStream{dir: dagu.ProjectPath("."), chunks: chunks(modelKey)}
	fake := &provider{answer: held.serve}
	env, _, _ := gatewayHome(t, fake.start(t))
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "claude.yaml")
	result.ExpectExitCode(0)

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	require.Equal(t, int32(2), held.acked.Load(), "an event reached the CLI only with the end of the answer")
	expectAnswer(t, dagu, strings.Join(chunks(strings.Repeat("*", len(modelKey))), ""))
	expectNoKey(t, dagu.ProjectPath("."), strings.TrimPrefix(env[0], "DAGU_HOME="))
}
