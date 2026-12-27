// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package image

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
				_, _, err := s.Get(context.Background(), reg.ref("private/app:1"), PullOptions{Login: wrong})
				require.Error(t, err)
				assert.Regexp(t, "401 Unauthorized|the registry asks for a login", err.Error())
			}
			assert.Zero(t, storedBytes(t, dir))

			img, endTurn, err := s.Get(context.Background(), reg.ref("private/app:1"), PullOptions{Login: login})
			require.NoError(t, err)
			require.NoError(t, endTurn())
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
			s.transport = other.Client().Transport.(*http.Transport)

			_, endTurn, err := s.Get(context.Background(), reg.ref("private/app:1"), PullOptions{Login: login})
			if tt.err == "" {
				require.NoError(t, err)
				require.NoError(t, endTurn())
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
// when it answers in plain HTTP. No other failure of HTTPS selects HTTP: a
// certificate that the host does not trust fails the pull.
func TestLoopback(t *testing.T) {
	for name, start := range map[string]func(*testing.T) *testRegistry{"https": newTLSRegistry, "http": newTestRegistry} {
		t.Run(name, func(t *testing.T) {
			reg := start(t)
			desc := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
			s, _ := openStore(t, 1<<30)
			s.transport = reg.server.Client().Transport.(*http.Transport)
			assert.Equal(t, desc.Digest, get(t, s, reg.ref("app:1")).Digest)
		})
	}
	t.Run("untrusted certificate", func(t *testing.T) {
		reg := newTLSRegistry(t)
		reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
		s, _ := openStore(t, 1<<30)
		_, _, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
		var certErr *tls.CertificateVerificationError
		require.ErrorAs(t, err, &certErr)
	})
}

// A pull uses plain HTTP only with a registry on the loopback interface, and
// only on the registry's own host and port: a token service or a redirect
// that the registry names elsewhere must be HTTPS. An error names a URL
// without its user and query, which can hold a credential.
func TestHTTPSOnly(t *testing.T) {
	tests := []struct {
		name string
		// intercept sends the pull to plain HTTP elsewhere. other serves
		// plain HTTP on another port of the loopback interface.
		intercept func(other *testRegistry) func(http.ResponseWriter, *http.Request) bool
	}{
		{name: "token service", intercept: func(*testRegistry) func(http.ResponseWriter, *http.Request) bool {
			return func(w http.ResponseWriter, _ *http.Request) bool {
				w.Header().Set("WWW-Authenticate", `Bearer realm="http://auth.example.com/token"`)
				w.WriteHeader(http.StatusUnauthorized)
				return true
			}
		}},
		{name: "redirect", intercept: func(*testRegistry) func(http.ResponseWriter, *http.Request) bool {
			return redirectBlobs("http://alice:hunter2@cdn.example.com", "?X-Amz-Signature=SECRET")
		}},
		{name: "another port", intercept: func(other *testRegistry) func(http.ResponseWriter, *http.Request) bool {
			return redirectBlobs(other.server.URL, "")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			other := newTestRegistry(t)
			reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
			reg.setIntercept(tt.intercept(other))
			s, _ := openStore(t, 1<<30)
			_, _, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
			require.ErrorContains(t, err, "registries are reached over HTTPS")
			assert.Zero(t, other.count("/"), "requests to another port")
			for _, secret := range []string{"alice", "hunter2", "SECRET"} {
				assert.NotContains(t, err.Error(), secret)
			}
		})
	}
}

// redirectBlobs returns an intercept that redirects each request for a blob
// to its path on base, followed by query.
func redirectBlobs(base, query string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "/blobs/") {
			return false
		}
		http.Redirect(w, r, base+r.URL.Path+query, http.StatusTemporaryRedirect)
		return true
	}
}

// An error status names the URL that failed without its user and query, in
// which a signed URL that a registry redirects to holds a credential.
func TestSignedURL(t *testing.T) {
	reg := newTestRegistry(t)
	reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
	reg.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Query().Has("X-Amz-Signature"):
			http.Error(w, "expired", http.StatusForbidden)
		case strings.Contains(r.URL.Path, "/blobs/"):
			http.Redirect(w, r, "http://alice:hunter2@"+r.Host+"/signed"+r.URL.Path+"?X-Amz-Signature=SECRET", http.StatusTemporaryRedirect)
		default:
			return false
		}
		return true
	})
	s, _ := openStore(t, 1<<30)

	_, _, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
	require.ErrorContains(t, err, "/signed/v2/app/blobs/")
	require.ErrorContains(t, err, "403 Forbidden")
	for _, secret := range []string{"alice", "hunter2", "SECRET"} {
		assert.NotContains(t, err.Error(), secret)
	}
}

// A registry that is not on the loopback interface is reached only over
// HTTPS: one that serves plain HTTP gets no request, and a redirect to plain
// HTTP, on the registry's own host or on the loopback interface, is
// refused.
func TestRemoteHTTPS(t *testing.T) {
	t.Run("plain registry", func(t *testing.T) {
		reg := newTestRegistry(t)
		require.ErrorIs(t, getRemote(t, reg), http.ErrSchemeMismatch)
		assert.Zero(t, reg.count("/"), "requests in plain HTTP")
	})
	t.Run("redirect", func(t *testing.T) {
		reg := newTLSRegistry(t)
		reg.setIntercept(redirectBlobs("http://"+remoteHost, ""))
		require.ErrorContains(t, getRemote(t, reg), "registries are reached over HTTPS")
	})
	t.Run("redirect to the loopback interface", func(t *testing.T) {
		reg := newTLSRegistry(t)
		local := newTestRegistry(t)
		reg.setIntercept(redirectBlobs(local.server.URL, ""))
		require.ErrorContains(t, getRemote(t, reg), "registries are reached over HTTPS")
		assert.Zero(t, local.count("/"), "requests to the loopback interface")
	})
}

// remoteHost is a host that is not on the loopback interface, which the
// certificate of a TLS registry names.
const remoteHost = "example.com"

// getRemote pulls an image from reg by remoteHost. Requests to remoteHost
// reach reg, and others their own address.
func getRemote(t *testing.T, reg *testRegistry) error {
	t.Helper()
	reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
	transport := reg.server.Client().Transport.(*http.Transport).Clone()
	addr := reg.server.Listener.Addr().String()
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if host, _, _ := net.SplitHostPort(address); host == remoteHost {
			address = addr
		}
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	}
	s, _ := openStore(t, 1<<30)
	s.transport = transport
	_, _, err := s.Get(context.Background(), remoteHost+"/app:1", PullOptions{})
	return err
}

// A registry that sends nothing for the bound of the store fails the pull,
// whichever request waits for it: the token, the manifest, the config, or a
// layer, for the answer or within the layer. The registry gets that request
// once, so the pull waits for the bound once. The error names the registry,
// and the pull leaves nothing behind.
func TestSilentRegistry(t *testing.T) {
	const silence = 200 * time.Millisecond
	tests := []struct {
		name string
		// path is a part of the path of the request that gets no answer,
		// which the registry gets once the pull has its token.
		path func(reg *testRegistry, image ocispec.Descriptor) string
		// partial tells that the registry sends part of the body first.
		partial bool
	}{
		{name: "token", path: func(*testRegistry, ocispec.Descriptor) string { return "/token" }},
		{name: "manifest", path: func(*testRegistry, ocispec.Descriptor) string { return "/manifests/" }},
		{name: "config", path: func(reg *testRegistry, image ocispec.Descriptor) string {
			return reg.manifest(image).Config.Digest.String()
		}},
		{name: "layer", path: func(reg *testRegistry, image ocispec.Descriptor) string {
			return reg.layers(image)[0].Digest.String()
		}},
		{name: "within the layer", partial: true, path: func(reg *testRegistry, image ocispec.Descriptor) string {
			return reg.layers(image)[0].Digest.String()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			image := reg.push("private/app", "1", testImage{layers: []testLayer{layerOf(file("f", string(randomBytes(t, 100000))))}})
			silent, guard := tt.path(reg, image), tokenGuard(Login{})(reg)
			var unanswered atomic.Int32
			reg.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				granted := r.URL.Path == "/token" || r.Header.Get("Authorization") != ""
				if !granted || !strings.Contains(r.URL.Path, silent) {
					return guard(w, r)
				}
				unanswered.Add(1)
				if tt.partial {
					_, _ = w.Write(make([]byte, 1000))
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
				return true
			})
			s, dir := openStore(t, 1<<30)
			s.silence = silence

			_, _, err := s.Get(context.Background(), reg.ref("private/app:1"), PullOptions{})
			require.ErrorContains(t, err, reg.server.Listener.Addr().String()+" sent nothing for 200ms")
			assert.Equal(t, int32(1), unanswered.Load(), "requests that got no answer")
			assert.Zero(t, storedBytes(t, dir))
		})
	}
}

// A registry that sends a layer slowly, but never stays silent for the
// bound of the store, serves a pull that takes longer than the bound. The
// layer comes as one chunk of HTTP/1.1, which a read of the answer waits to
// fill: each byte within it counts.
func TestSlowRegistry(t *testing.T) {
	const silence = 200 * time.Millisecond
	reg := newTestRegistry(t)
	image := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", string(randomBytes(t, 100000))))}})
	layer := reg.layers(image)[0].Digest
	blob := reg.blob(layer)
	reg.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, layer.String()) {
			return false
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if !assert.NoError(t, err) {
			return true
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n", len(blob))
		const parts = 25
		for i := range parts {
			time.Sleep(silence / 5)
			_, _ = buf.Write(blob[i*len(blob)/parts : (i+1)*len(blob)/parts])
			_ = buf.Flush()
		}
		_, _ = buf.WriteString("\r\n0\r\n\r\n")
		_ = buf.Flush()
		return true
	})
	s, _ := openStore(t, 1<<30)
	s.silence = silence

	start := time.Now()
	img, endTurn, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
	require.NoError(t, err)
	require.NoError(t, endTurn())
	assert.Equal(t, image.Digest, img.Digest)
	assert.Greater(t, time.Since(start), 2*silence)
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
	_, _, err := s.Get(context.Background(), reg.ref("app:foreign"), PullOptions{})
	require.ErrorContains(t, err, "the image has no build for linux/")
	_, _, err = s.Get(context.Background(), reg.ref("app:single"), PullOptions{})
	require.ErrorContains(t, err, "the image is for windows/")
}

// unsupportedDigest is a well-formed digest of an algorithm that the store
// does not have.
var unsupportedDigest = digest.Digest("sha1:" + strings.Repeat("0", 40))

// A pull checks each descriptor that names a part of the image: the config
// must have the type of an image's config, and each part must match its
// digest and size. A digest of an algorithm that the store lacks fails the
// pull. A failed pull stores nothing.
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
			name:         "config type",
			editManifest: func(m *ocispec.Manifest) { m.Config.MediaType = "application/vnd.cncf.helm.config.v1+json" },
			err:          "is not an image's",
		},
		{
			name:         "config digest",
			editManifest: func(m *ocispec.Manifest) { m.Config.Digest = unsupportedDigest },
			err:          "the config: unsupported digest algorithm",
		},
		{
			name:         "layer digest",
			editManifest: func(m *ocispec.Manifest) { m.Layers[0].Digest = unsupportedDigest },
			err:          "layer 1: unsupported digest algorithm",
		},
		{
			name: "platform digest",
			tamper: func(reg *testRegistry, image ocispec.Descriptor) {
				image.Digest = unsupportedDigest
				reg.pushIndex("app", "multi", image)
			},
			ref: func(ocispec.Descriptor) string { return "app:multi" },
			err: "unsupported digest algorithm",
		},
		{
			name: "platform size",
			tamper: func(reg *testRegistry, image ocispec.Descriptor) {
				image.Size++
				reg.pushIndex("app", "multi", image)
			},
			ref: func(ocispec.Descriptor) string { return "app:multi" },
			err: "bytes, not",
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
			_, _, err := s.Get(context.Background(), reg.ref(ref), PullOptions{})
			require.ErrorContains(t, err, tt.err)
			assert.Zero(t, storedBytes(t, dir))
		})
	}
}

// A pull takes layers of each type that OCI and Docker images have. Each
// uncompressed layer must match its diff ID, so a pull that succeeds read
// each layer as its type says.
func TestLayerTypes(t *testing.T) {
	var layers []testLayer
	for i, mediaType := range []string{
		ocispec.MediaTypeImageLayer,
		ocispec.MediaTypeImageLayerGzip,
		ocispec.MediaTypeImageLayerZstd,
		mediaTypeDockerLayer,
		mediaTypeDockerLayerGzip,
		mediaTypeDockerLayerZstd,
	} {
		layers = append(layers, testLayer{mediaType: mediaType, entries: []entry{file(fmt.Sprintf("f%d", i), "x")}})
	}
	reg := newTestRegistry(t)
	desc := reg.push("app", "1", testImage{layers: layers})
	s, _ := openStore(t, 1<<30)
	assert.Equal(t, desc.Digest, get(t, s, reg.ref("app:1")).Digest)
}

// The config of an image must name the tar of each layer by a diff ID, of
// an algorithm that the store has, and each uncompressed layer must match
// its diff ID. The type of the root file system must be layers.
func TestDiffID(t *testing.T) {
	tests := []struct {
		name       string
		editConfig func(*ocispec.Image)
		err        string
	}{
		{
			name:       "mismatch",
			editConfig: func(c *ocispec.Image) { c.RootFS.DiffIDs[0] = digest.FromString("another layer") },
			err:        "the layer does not match its diff ID",
		},
		{
			name:       "missing",
			editConfig: func(c *ocispec.Image) { c.RootFS.DiffIDs = nil },
			err:        "the config has 0 diff IDs for 2 layers",
		},
		{
			name:       "unsupported",
			editConfig: func(c *ocispec.Image) { c.RootFS.DiffIDs[0] = unsupportedDigest },
			err:        "unsupported digest algorithm",
		},
		{
			name:       "root file system type",
			editConfig: func(c *ocispec.Image) { c.RootFS.Type = "other" },
			err:        `has the type "other"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			reg.push("app", "1", testImage{
				layers:     []testLayer{layerOf(file("a", "a")), layerOf(file("b", "b"))},
				editConfig: tt.editConfig,
			})
			s, dir := openStore(t, 1<<30)
			_, _, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
			require.ErrorContains(t, err, tt.err)
			assert.Zero(t, storedBytes(t, dir))
		})
	}
}
