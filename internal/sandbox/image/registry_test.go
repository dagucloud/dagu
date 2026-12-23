// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package image

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A registry that wants a login gets it, by a token as Docker Hub asks or
// by Basic authentication.
func TestLogin(t *testing.T) {
	login := Login{Username: "user", Password: "secret"}
	tests := []struct {
		name string
		// guard rejects a request without the right login, or answers it.
		guard func(reg *testRegistry) func(http.ResponseWriter, *http.Request) bool
	}{
		{name: "token", guard: tokenGuard(login)},
		{name: "basic", guard: func(*testRegistry) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, r *http.Request) bool {
				if user, pass, ok := r.BasicAuth(); ok && (Login{user, pass}) == login {
					return false
				}
				w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
				w.WriteHeader(http.StatusUnauthorized)
				return true
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			desc := reg.push("private/app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
			reg.setIntercept(tt.guard(reg))
			s, dir := openStore(t, 1<<30)

			for _, wrong := range []Login{{}, {Username: "user", Password: "wrong"}} {
				_, err := s.Get(context.Background(), reg.ref("private/app:1"), PullOptions{Login: wrong})
				require.Error(t, err)
				assert.Regexp(t, "401 Unauthorized|the registry asks for a login", err.Error())
			}
			assert.Zero(t, storedBytes(t, dir))

			img, err := s.Get(context.Background(), reg.ref("private/app:1"), PullOptions{Login: login})
			require.NoError(t, err)
			assert.Equal(t, desc.Digest, img.Digest)
		})
	}
}

// tokenGuard returns a guard that sends a client to a token service on the
// registry, as Docker Hub does, which grants a token for login.
func tokenGuard(login Login) func(*testRegistry) func(http.ResponseWriter, *http.Request) bool {
	const token = "granted"
	return func(reg *testRegistry) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/token" {
				user, pass, _ := r.BasicAuth()
				q := r.URL.Query()
				if (Login{user, pass}) != login || q.Get("service") != "test" || q.Get("scope") != "repository:private/app:pull" {
					w.WriteHeader(http.StatusUnauthorized)
					return true
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"access_token": token})
				return true
			}
			if r.Header.Get("Authorization") == "Bearer "+token {
				return false
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+reg.server.URL+`/token",service="test",scope="repository:private/app:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
	}
}

// The login goes only to the registry and the token service that it names.
// A server that the registry redirects to gets no credential, also on
// another port of the registry's host, and its challenge is not answered.
func TestLoginOrigin(t *testing.T) {
	login := Login{Username: "user", Password: "secret"}
	tests := []struct {
		name string
		// path is where on the other server the registry redirects a
		// layer to.
		path string
		err  string
	}{
		{name: "redirect", path: "/blob"},
		{name: "challenge", path: "/challenge", err: "401 Unauthorized"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			desc := reg.push("private/app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
			layer := reg.layers(desc)[0].Digest
			var mu sync.Mutex
			var leaked []string
			other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if auth := r.Header.Get("Authorization"); auth != "" {
					mu.Lock()
					leaked = append(leaked, r.URL.Path+": "+auth)
					mu.Unlock()
				}
				if r.URL.Path == "/blob" {
					_, _ = w.Write(reg.blob(layer))
					return
				}
				w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+r.Host+`/token"`)
				w.WriteHeader(http.StatusUnauthorized)
			}))
			t.Cleanup(other.Close)
			reg.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if user, pass, ok := r.BasicAuth(); !ok || (Login{user, pass}) != login {
					w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
					w.WriteHeader(http.StatusUnauthorized)
					return true
				}
				if strings.HasSuffix(r.URL.Path, layer.String()) {
					http.Redirect(w, r, other.URL+tt.path, http.StatusTemporaryRedirect)
					return true
				}
				return false
			})
			s, _ := openStore(t, 1<<30)
			s.transport = other.Client().Transport

			_, err := s.Get(context.Background(), reg.ref("private/app:1"), PullOptions{Login: login})
			if tt.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.err)
			}
			mu.Lock()
			defer mu.Unlock()
			assert.Empty(t, leaked)
		})
	}
}

// The login follows a redirect only to the registry's own scheme, host, and
// port, which a URL may name with or without the default port.
func TestSameOrigin(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"https://r.example/v2/", "https://r.example/blob", true},
		{"https://r.example/", "https://R.EXAMPLE:443/", true},
		{"http://localhost/", "http://localhost:80/", true},
		{"https://[::1]:5000/", "https://[::1]:5000/x", true},
		{"https://r.example/", "https://r.example:8443/", false},
		{"https://r.example/", "http://r.example/", false},
		{"https://r.example/", "https://cdn.r.example/", false},
	}
	for _, tt := range tests {
		a, err := url.Parse(tt.a)
		require.NoError(t, err)
		b, err := url.Parse(tt.b)
		require.NoError(t, err)
		assert.Equal(t, tt.want, sameOrigin(a, b), "%s and %s", tt.a, tt.b)
	}
}

// A registry on the loopback interface is reached over HTTPS, or over HTTP
// when it serves plain HTTP.
func TestLoopback(t *testing.T) {
	for name, start := range map[string]func(*testing.T) *testRegistry{"https": newTLSRegistry, "http": newTestRegistry} {
		t.Run(name, func(t *testing.T) {
			reg := start(t)
			desc := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
			s, _ := openStore(t, 1<<30)
			s.transport = reg.server.Client().Transport
			assert.Equal(t, desc.Digest, get(t, s, reg.ref("app:1")).Digest)
		})
	}
}

// A pull reaches a registry only over HTTPS, but for one on the loopback
// interface, also when the registry sends it elsewhere. An error names a
// URL without its user and query, which can hold a credential.
func TestHTTPSOnly(t *testing.T) {
	tests := []struct {
		name      string
		intercept func(reg *testRegistry) func(http.ResponseWriter, *http.Request) bool
	}{
		{name: "token service", intercept: func(*testRegistry) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, _ *http.Request) bool {
				w.Header().Set("WWW-Authenticate", `Bearer realm="http://auth.example.com/token"`)
				w.WriteHeader(http.StatusUnauthorized)
				return true
			}
		}},
		{name: "redirect", intercept: func(*testRegistry) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.Contains(r.URL.Path, "/blobs/") {
					return false
				}
				http.Redirect(w, r, "http://alice:hunter2@cdn.example.com"+r.URL.Path+"?X-Amz-Signature=SECRET", http.StatusTemporaryRedirect)
				return true
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
			reg.setIntercept(tt.intercept(reg))
			s, _ := openStore(t, 1<<30)
			_, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
			require.ErrorContains(t, err, "registries are reached over HTTPS")
			for _, secret := range []string{"alice", "hunter2", "SECRET"} {
				assert.NotContains(t, err.Error(), secret)
			}
		})
	}
}

// A registry that is not on the loopback interface is reached only over
// HTTPS: one that serves plain HTTP gets no request, and a redirect to plain
// HTTP on the registry's own host is refused.
func TestRemoteHTTPS(t *testing.T) {
	t.Run("plain registry", func(t *testing.T) {
		reg := newTestRegistry(t)
		require.ErrorIs(t, getRemote(t, reg), http.ErrSchemeMismatch)
		assert.Zero(t, reg.count("/"), "requests in plain HTTP")
	})
	t.Run("redirect", func(t *testing.T) {
		reg := newTLSRegistry(t)
		reg.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.Contains(r.URL.Path, "/blobs/") {
				return false
			}
			http.Redirect(w, r, "http://"+r.Host+r.URL.Path, http.StatusTemporaryRedirect)
			return true
		})
		require.ErrorContains(t, getRemote(t, reg), "registries are reached over HTTPS")
	})
}

// getRemote pulls an image from reg by the host example.com, which is not on
// the loopback interface, and which the certificate of a TLS registry names.
func getRemote(t *testing.T, reg *testRegistry) error {
	t.Helper()
	reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
	transport := reg.server.Client().Transport.(*http.Transport).Clone()
	addr := reg.server.Listener.Addr().String()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	s, _ := openStore(t, 1<<30)
	s.transport = transport
	_, err := s.Get(context.Background(), "example.com/app:1", PullOptions{})
	return err
}

func TestIsLoopback(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost:5000":    true,
		"127.0.0.1:5000":    true,
		"127.1.2.3":         true,
		"[::1]:5000":        true,
		"registry.local":    false,
		"10.0.0.1:5000":     false,
		"localhost.example": false,
		"docker.io":         false,
	} {
		assert.Equal(t, want, isLoopback(host), host)
	}
}

// A pull takes the image for Linux on the host's CPU architecture.
func TestPlatform(t *testing.T) {
	other := ocispec.Platform{OS: "windows", Architecture: runtime.GOARCH}
	reg := newTestRegistry(t)
	elsewhere := reg.push("app", "", testImage{platform: &other, layers: []testLayer{layerOf(file("f", "windows"))}})
	here := reg.push("app", "", testImage{layers: []testLayer{layerOf(file("f", "linux"))}})
	reg.pushIndex("app", "multi", elsewhere, here)
	reg.pushIndex("app", "foreign", elsewhere)
	reg.addManifest("app", "single", ocispec.MediaTypeImageManifest, reg.manifestBody(elsewhere))
	s, _ := openStore(t, 1<<30)

	assert.Equal(t, here.Digest, get(t, s, reg.ref("app:multi")).Digest)
	_, err := s.Get(context.Background(), reg.ref("app:foreign"), PullOptions{})
	require.ErrorContains(t, err, "the image has no build for linux/")
	_, err = s.Get(context.Background(), reg.ref("app:single"), PullOptions{})
	require.ErrorContains(t, err, "the image is for windows/")
}

// A pull stores nothing that does not match the descriptors that name it,
// by digest and size.
func TestDigests(t *testing.T) {
	tests := []struct {
		name string
		// editManifest, when set, changes the manifest before the push.
		editManifest func(*ocispec.Manifest)
		// tamper, when set, changes what the registry sends for the image.
		tamper func(reg *testRegistry, image ocispec.Descriptor)
		ref    func(image ocispec.Descriptor) string
		err    string
	}{
		{
			name: "layer",
			tamper: func(reg *testRegistry, image ocispec.Descriptor) {
				l := reg.layers(image)[0]
				b := reg.blob(l.Digest)
				b[0] ^= 0xff
				reg.serveBlob(l.Digest, b)
			},
			err: "does not match its digest",
		},
		{
			name: "layer size",
			tamper: func(reg *testRegistry, image ocispec.Descriptor) {
				l := reg.layers(image)[0]
				reg.serveBlob(l.Digest, append(reg.blob(l.Digest), 0))
			},
			err: "the registry sent",
		},
		{
			name: "config",
			tamper: func(reg *testRegistry, image ocispec.Descriptor) {
				c := reg.manifest(image).Config
				reg.serveBlob(c.Digest, []byte(strings.Replace(string(reg.blob(c.Digest)), "layers", "LAYERS", 1)))
			},
			err: "does not match its digest",
		},
		{
			name:         "negative size",
			editManifest: func(m *ocispec.Manifest) { m.Layers[0].Size = -1 },
			err:          "the size -1 is negative",
		},
		{
			name: "pinned manifest",
			tamper: func(reg *testRegistry, image ocispec.Descriptor) {
				reg.serveManifest("app", image.Digest, append(reg.manifestBody(image), ' '))
			},
			ref: func(image ocispec.Descriptor) string { return "app@" + image.Digest.String() },
			err: "does not match its digest",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			image := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}, editManifest: tt.editManifest})
			if tt.tamper != nil {
				tt.tamper(reg, image)
			}
			ref := "app:1"
			if tt.ref != nil {
				ref = tt.ref(image)
			}
			s, dir := openStore(t, 1<<30)
			_, err := s.Get(context.Background(), reg.ref(ref), PullOptions{})
			require.ErrorContains(t, err, tt.err)
			assert.Zero(t, storedBytes(t, dir))
		})
	}
}

// A layer must hold the tar that the config names by its diff ID.
func TestDiffID(t *testing.T) {
	reg := newTestRegistry(t)
	reg.push("app", "1", testImage{
		layers:     []testLayer{layerOf(file("f", "f"))},
		editConfig: func(c *ocispec.Image) { c.RootFS.DiffIDs[0] = digest.FromString("another layer") },
	})
	s, dir := openStore(t, 1<<30)
	_, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
	require.ErrorContains(t, err, "the layer does not match its diff ID")
	assert.Zero(t, storedBytes(t, dir))
}
