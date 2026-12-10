// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// rawToolServer answers initialize and tools/call with fixed bodies, so
// that it allocates almost nothing per call and the client's memory shows
// alone. result is the JSON of the tools/call result, sent as one
// server-sent event when sse is set.
func rawToolServer(b *testing.B, result string, sse bool) *httptest.Server {
	b.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if req.Method == "initialize" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+
				`,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"raw","version":"1"}}}`)
			return
		}
		if req.Method != "tools/call" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"error":{"code":-32601,"message":"method not found"}}`)
			return
		}
		if sse {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: ")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`)
		_, _ = w.Write(req.ID)
		_, _ = io.WriteString(w, `,"result":`)
		_, _ = io.WriteString(w, result)
		_, _ = io.WriteString(w, "}")
		if sse {
			_, _ = io.WriteString(w, "\n\n")
		}
	}))
	b.Cleanup(srv.Close)
	return srv
}

// peakHeap runs f and returns how far the heap grew above where it
// started, sampled every 100 µs, and the bytes f allocated.
func peakHeap(f func()) (peak, allocated uint64) {
	runtime.GC()
	var start runtime.MemStats
	runtime.ReadMemStats(&start)
	var top atomic.Uint64
	done := make(chan struct{})
	go func() {
		var m runtime.MemStats
		ticker := time.NewTicker(100 * time.Microsecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > top.Load() {
					top.Store(m.HeapAlloc)
				}
			}
		}
	}()
	f()
	close(done)
	var end runtime.MemStats
	runtime.ReadMemStats(&end)
	if end.HeapAlloc > top.Load() {
		top.Store(end.HeapAlloc)
	}
	return top.Load() - min(top.Load(), start.HeapAlloc), end.TotalAlloc - start.TotalAlloc
}

// BenchmarkToolCallMemory reports the peak heap growth of one Try it call
// whose responses fill Try it's 192 KiB response budget, through to the
// encoded API response, as JSON and as server-sent events. The cases cover
// plain text, text with escapes, which takes the redaction pass, JSON text,
// which is output twice, and structured content made of many small values.
// An output over Try it's 128 KiB output bound is still built in full
// before the API turns it into too_large, so these sizes are the worst.
func BenchmarkToolCallMemory(b *testing.B) {
	const (
		budget = 192 << 10
		size   = budget - 4<<10
	)
	text, _ := json.Marshal(strings.Repeat("x", size))
	escaped, _ := json.Marshal(strings.Repeat(strings.Repeat("x", 62)+"\n", size/64))
	jsonText, _ := json.Marshal("[" + strings.Repeat("1,", size/2-1) + "1]")
	quoted, _ := json.Marshal("[" + strings.Repeat(`"a",`, size/6-1) + `"a"]`)
	objects := "[" + strings.Repeat("{},", size/3-1) + "{}]"
	results := []struct{ name, result string }{
		{"empty", `{"content":[]}`},
		{"text", `{"content":[{"type":"text","text":` + string(text) + `}]}`},
		{"escaped-text", `{"content":[{"type":"text","text":` + string(escaped) + `}]}`},
		{"json-text", `{"content":[{"type":"text","text":` + string(jsonText) + `}]}`},
		{"quoted-json-text", `{"content":[{"type":"text","text":` + string(quoted) + `}]}`},
		{"structured", `{"content":[],"structuredContent":{"items":` + objects + `}}`},
	}
	for _, sse := range []bool{false, true} {
		for _, tc := range results {
			name := tc.name
			if sse {
				name += "-sse"
			}
			b.Run(name, func(b *testing.B) {
				srv := rawToolServer(b, tc.result, sse)
				conn := &connection.Connection{Name: "work", Provider: connection.ProviderMCP, Resource: srv.URL}
				var peak, allocated, out uint64
				for b.Loop() {
					p, a := peakHeap(func() {
						res, _ := ToolCall{Source: &tokenSource{conn: conn}, Connection: conn, Tool: "t", MaxResponseBytes: budget}.Run(b.Context())
						resp, _ := json.Marshal(struct {
							Output json.RawMessage `json:"output"`
						}{res})
						out = uint64(len(resp))
					})
					peak, allocated = max(peak, p), max(allocated, a)
				}
				b.ReportMetric(float64(peak)/(1<<20), "peak-MiB")
				b.ReportMetric(float64(allocated)/(1<<20), "alloc-MiB")
				b.ReportMetric(float64(out)/(1<<10), "out-KiB")
			})
		}
	}
}
