// Command standin serves the D4 probe endpoints on a Unix socket and
// proxies every other path to a running Dagu over TCP. Spike code only.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type closeRecord struct {
	Kind string `json:"kind"`
	At   int64  `json:"at"`
}

type tracker struct {
	mu     sync.Mutex
	sse    int
	ws     int
	closes []closeRecord
}

func (t *tracker) open(kind string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if kind == "sse" {
		t.sse++
	} else {
		t.ws++
	}
}

func (t *tracker) close(kind string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if kind == "sse" {
		t.sse--
	} else {
		t.ws--
	}
	t.closes = append(t.closes, closeRecord{Kind: kind, At: time.Now().UnixMicro()})
	log.Printf("%s stream closed", kind)
}

func (t *tracker) snapshot() map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	return map[string]any{
		"sseOpen": t.sse,
		"wsOpen":  t.ws,
		"closes":  append([]closeRecord(nil), t.closes...),
		"now":     time.Now().UnixMicro(),
	}
}

func main() {
	sock := flag.String("sock", "", "Unix socket path")
	upstream := flag.String("upstream", "", "Dagu base URL to proxy to")
	flag.Parse()

	_ = os.Remove(*sock)
	ln, err := net.Listen("unix", *sock)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on %s", *sock)

	tr := &tracker{}
	mux := http.NewServeMux()
	mux.HandleFunc("/__probe/echo", echo)
	mux.HandleFunc("/__probe/blob", blob)
	mux.HandleFunc("/__probe/slow", slow)
	mux.HandleFunc("/__probe/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/__probe/echo?redirected=1", http.StatusFound)
	})
	mux.HandleFunc("/__probe/sse", tr.sseHandler)
	mux.HandleFunc("/__probe/ws", tr.wsEcho)
	mux.HandleFunc("/__probe/ws-burst", tr.wsBurst)
	mux.HandleFunc("/__probe/stats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, tr.snapshot())
	})
	if *upstream != "" {
		target, err := url.Parse(*upstream)
		if err != nil {
			log.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.FlushInterval = -1
		mux.Handle("/", proxy)
	}

	srv := &http.Server{Handler: logRequests(mux), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(ln))
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s len=%d", r.Method, r.URL.RequestURI(), r.ContentLength)
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Probe", "1")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fnv32(b []byte) uint32 {
	h := fnv.New32a()
	_, _ = h.Write(b)
	return h.Sum32()
}

// echo reports what arrived: method, body length and checksum, and each
// multipart part.
func echo(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"method":      r.Method,
		"contentType": r.Header.Get("Content-Type"),
		"query":       r.URL.RawQuery,
		"now":         time.Now().UnixMicro(),
	}
	ct := r.Header.Get("Content-Type")
	if len(ct) >= 19 && ct[:19] == "multipart/form-data" {
		mr, err := r.MultipartReader()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		var parts []map[string]any
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			b, _ := io.ReadAll(p)
			parts = append(parts, map[string]any{"name": p.FormName(), "len": len(b), "fnv": fnv32(b)})
		}
		out["parts"] = parts
	} else {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		out["len"] = len(b)
		out["fnv"] = fnv32(b)
	}
	status := http.StatusOK
	if s, err := strconv.Atoi(r.URL.Query().Get("status")); err == nil {
		status = s
	}
	writeJSON(w, status, out)
}

// pattern fills b with the bytes the page generates for the same size.
func pattern(b []byte) {
	for i := range b {
		b[i] = byte(i*31 + 7)
	}
}

func blob(w http.ResponseWriter, r *http.Request) {
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	b := make([]byte, size)
	pattern(b)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(size))
	_, _ = w.Write(b)
}

func slow(w http.ResponseWriter, r *http.Request) {
	chunks, _ := strconv.Atoi(r.URL.Query().Get("chunks"))
	interval, _ := strconv.Atoi(r.URL.Query().Get("interval"))
	w.Header().Set("Content-Type", "text/plain")
	fl := w.(http.Flusher)
	for i := 0; i < chunks; i++ {
		if i > 0 {
			time.Sleep(time.Duration(interval) * time.Millisecond)
		}
		_, _ = fmt.Fprintf(w, "chunk %d\n", i)
		fl.Flush()
	}
}

// sseHandler sends count events (forever when count is 0), each stamped
// with the server's Unix time in microseconds.
func (t *tracker) sseHandler(w http.ResponseWriter, r *http.Request) {
	count, _ := strconv.Atoi(r.URL.Query().Get("count"))
	interval, _ := strconv.Atoi(r.URL.Query().Get("interval"))
	t.open("sse")
	defer t.close("sse")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fl := w.(http.Flusher)
	fl.Flush()
	tick := time.NewTicker(time.Duration(interval) * time.Millisecond)
	defer tick.Stop()
	for i := 0; count == 0 || i < count; i++ {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
		if _, err := fmt.Fprintf(w, "id: %d\ndata: {\"i\":%d,\"t\":%d}\n\n", i, i, time.Now().UnixMicro()); err != nil {
			return
		}
		fl.Flush()
	}
	_, _ = fmt.Fprint(w, "event: end\ndata: {}\n\n")
	fl.Flush()
}

func (t *tracker) wsEcho(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	t.open("ws")
	defer t.close("ws")
	defer c.CloseNow()
	ctx := context.Background()
	for {
		typ, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		if err := c.Write(ctx, typ, b); err != nil {
			return
		}
	}
}

// wsBurst sends n text messages of size bytes, as a busy terminal would.
func (t *tracker) wsBurst(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	t.open("ws")
	defer t.close("ws")
	defer c.CloseNow()
	raw := make([]byte, size/2)
	_, _ = rand.Read(raw)
	msg := []byte(fmt.Sprintf("%x", raw))
	ctx := context.Background()
	for i := 0; i < n; i++ {
		if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
			return
		}
	}
	_ = c.Close(websocket.StatusNormalClosure, "done")
}
