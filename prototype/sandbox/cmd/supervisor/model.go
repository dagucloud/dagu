package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
)

// modelHost is the name under which the guest reaches the model gateway. No
// DNS server knows it.
const modelHost = "models.dagu"

// gateway passes model requests of the guest to one server and adds the key,
// which the guest never holds.
type gateway struct{ conns chan net.Conn }

func newGateway(target, key string) (*gateway, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	g := &gateway{conns: make(chan net.Conn)}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(u)
		r.Out.Header.Del("X-Api-Key")
		r.Out.Header.Set("Authorization", "Bearer "+key)
	}}
	allowed := []string{"POST /v1/responses", "POST /v1/messages"}
	go func() {
		_ = http.Serve(g, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			call := r.Method + " " + r.URL.Path
			if !slices.Contains(allowed, call) {
				fmt.Fprintln(os.Stderr, "[host] model gateway refused", call)
				http.Error(w, "not a model request", http.StatusForbidden)
				return
			}
			fmt.Fprintln(os.Stderr, "[host] model request", call)
			proxy.ServeHTTP(w, r)
		}))
	}()
	return g, nil
}

func (g *gateway) Accept() (net.Conn, error) { return <-g.conns, nil }
func (g *gateway) Close() error              { return nil }
func (g *gateway) Addr() net.Addr            { return &net.UnixAddr{Name: modelHost} }
