// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package image

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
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

// A pull reaches a registry only over HTTPS, but for one on the loopback
// interface, also when the registry sends it elsewhere.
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
				http.Redirect(w, r, "http://cdn.example.com"+r.URL.Path, http.StatusTemporaryRedirect)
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
		})
	}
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

// A pull stores nothing that does not match the digests that name it.
func TestDigests(t *testing.T) {
	tests := []struct {
		name string
		// tamper changes what the registry sends for a pushed image.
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
			image := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
			tt.tamper(reg, image)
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
