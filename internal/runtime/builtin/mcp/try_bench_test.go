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
// alone. result is the JSON of the tools/call result.
func rawToolServer(b *testing.B, result string) *httptest.Server {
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
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`)
		_, _ = w.Write(req.ID)
		if req.Method == "initialize" {
			_, _ = io.WriteString(w, `,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"raw","version":"1"}}}`)
			return
		}
		_, _ = io.WriteString(w, `,"result":`+result+`}`)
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
// whose output is just under Try it's 192 KiB bound, through to the encoded
// API response, for plain text and for JSON made of many small values.
// JSON text is output twice, as text and as json, so it gets half.
func BenchmarkToolCallMemory(b *testing.B) {
	const size = 188 << 10
	text, _ := json.Marshal(strings.Repeat("x", size))
	jsonText, _ := json.Marshal("[" + strings.Repeat("1,", size/4-1) + "1]")
	objects := "[" + strings.Repeat("{},", size/3-1) + "{}]"
	for _, tc := range []struct{ name, result string }{
		{"empty", `{"content":[]}`},
		{"text", `{"content":[{"type":"text","text":` + string(text) + `}]}`},
		{"json-text", `{"content":[{"type":"text","text":` + string(jsonText) + `}]}`},
		{"structured", `{"content":[],"structuredContent":{"items":` + objects + `}}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			srv := rawToolServer(b, tc.result)
			conn := &connection.Connection{Name: "work", Provider: connection.ProviderMCP, Resource: srv.URL}
			var peak, allocated, out uint64
			for b.Loop() {
				p, a := peakHeap(func() {
					res := ToolCall{Source: &tokenSource{conn: conn}, Connection: conn, Tool: "t", MaxResponseBytes: 1 << 30}.Run(b.Context())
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
