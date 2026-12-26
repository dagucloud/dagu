// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package image

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/containerd/platforms"
	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// Media types of Docker's image format, which registries serve beside OCI's.
const (
	mediaTypeDockerManifest     = "application/vnd.docker.distribution.manifest.v2+json"
	mediaTypeDockerManifestList = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaTypeDockerConfig       = "application/vnd.docker.container.image.v1+json"
)

// Bounds of what a pull reads from a registry into memory.
const (
	maxManifestSize = 4 << 20
	maxConfigSize   = 4 << 20
	maxTokenSize    = 1 << 20
	maxErrorSize    = 4 << 10
)

// maxRedirects is how many redirects a request follows, as many as Go's
// client follows by default.
const maxRedirects = 10

// dockerHub is the host of Docker Hub's registry, which references name
// docker.io.
const dockerHub = "registry-1.docker.io"

var manifestTypes = []string{
	ocispec.MediaTypeImageIndex,
	ocispec.MediaTypeImageManifest,
	mediaTypeDockerManifestList,
	mediaTypeDockerManifest,
}

// registryTransport reaches registries over HTTP/1.1, so that each layer of
// those that download at once has a connection of its own. Over HTTP/2, they
// share one, which makes them together as slow as one of them where the speed
// of a connection is limited. It is made when a pull first needs it: a clone
// changes http.DefaultTransport, which belongs to a program that embeds Dagu.
var registryTransport = sync.OnceValue(func() http.RoundTripper {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	t = t.Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	// The configuration of a clone offers HTTP/2, whatever Protocols holds.
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	return t
})

// remoteImage is an image that a registry serves, as far as a pull needs it.
type remoteImage struct {
	// digest is the digest of the manifest for the host's platform.
	digest digest.Digest
	layers []ocispec.Descriptor
	config ocispec.Image
}

// registry reads the repository of a reference from its registry.
type registry struct {
	client *http.Client
	scheme string
	host   string
	repo   string
	login  Login
	// auth is the Authorization header that the registry asked for, a
	// string. Downloads that run at once share it.
	auth atomic.Value
}

// connect returns the registry of named, which it reaches through
// transport. A registry on the loopback interface is reached over HTTPS, or
// over HTTP when it answers HTTPS in plain HTTP; others only over HTTPS.
func connect(ctx context.Context, named reference.Named, login Login, transport http.RoundTripper) (*registry, error) {
	host := reference.Domain(named)
	if host == "docker.io" {
		host = dockerHub
	}
	loopback := isLoopback(host)
	plainHost := ""
	if loopback {
		plainHost = host
	}
	r := &registry{
		client: &http.Client{
			Transport:     httpsOnly{next: transport, plainHost: plainHost},
			CheckRedirect: checkRedirect,
		},
		scheme: "https",
		host:   host,
		repo:   reference.Path(named),
		login:  login,
	}
	if !loopback {
		return r, nil
	}
	// Any answer of the registry's version check tells the scheme.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.endpoint("/v2/"), nil) //nolint:gosec // the registry is the one that the image reference names
	if err != nil {
		return nil, err
	}
	resp, err := r.do(req)
	switch {
	case errors.Is(err, http.ErrSchemeMismatch):
		r.scheme = "http"
	case err != nil:
		return nil, err
	default:
		discard(resp)
	}
	return r, nil
}

// endpoint returns the URL of a path on the registry.
func (r *registry) endpoint(path string) string {
	return r.scheme + "://" + r.host + path
}

// hostPlatform is the platform of the images that sandboxes run.
func hostPlatform() ocispec.Platform {
	return platforms.Normalize(ocispec.Platform{OS: "linux", Architecture: runtime.GOARCH})
}

// resolve finds the image of named for the host's platform, and reads its
// config. It checks both against their digests.
func (r *registry) resolve(ctx context.Context, named reference.Named) (*remoteImage, error) {
	want := ocispec.Descriptor{Size: -1}
	var ref string
	if d, ok := named.(reference.Digested); ok {
		want.Digest, ref = d.Digest(), d.Digest().String()
	} else {
		ref = reference.TagNameOnly(named).(reference.Tagged).Tag()
	}
	fetched, err := r.manifest(ctx, ref, want)
	if err != nil {
		return nil, err
	}
	if fetched.mediaType == ocispec.MediaTypeImageIndex || fetched.mediaType == mediaTypeDockerManifestList {
		desc, err := pickPlatform(fetched.body)
		if err != nil {
			return nil, err
		}
		if fetched, err = r.manifest(ctx, desc.Digest.String(), desc); err != nil {
			return nil, err
		}
	}
	if fetched.mediaType != ocispec.MediaTypeImageManifest && fetched.mediaType != mediaTypeDockerManifest {
		return nil, fmt.Errorf("the manifest type %q is not an image", fetched.mediaType)
	}

	var m ocispec.Manifest
	if err := json.Unmarshal(fetched.body, &m); err != nil {
		return nil, fmt.Errorf("read the manifest: %w", err)
	}
	if m.Config.MediaType != ocispec.MediaTypeImageConfig && m.Config.MediaType != mediaTypeDockerConfig {
		return nil, fmt.Errorf("the config type %q is not an image's", m.Config.MediaType)
	}
	if err := checkDescriptor(m.Config); err != nil {
		return nil, fmt.Errorf("the config: %w", err)
	}
	if m.Config.Size > maxConfigSize {
		return nil, fmt.Errorf("the config has %d bytes, more than %d", m.Config.Size, maxConfigSize)
	}
	for i, l := range m.Layers {
		if _, ok := decompressors[l.MediaType]; !ok {
			return nil, fmt.Errorf("layer %d: the layer type %q is not supported", i+1, l.MediaType)
		}
		if err := checkDescriptor(l); err != nil {
			return nil, fmt.Errorf("layer %d: %w", i+1, err)
		}
	}

	var buf bytes.Buffer
	if err := r.blob(ctx, m.Config, &buf); err != nil {
		return nil, fmt.Errorf("the config: %w", err)
	}
	var config ocispec.Image
	if err := json.Unmarshal(buf.Bytes(), &config); err != nil {
		return nil, fmt.Errorf("read the config: %w", err)
	}
	if !platforms.OnlyStrict(hostPlatform()).Match(config.Platform) {
		return nil, fmt.Errorf("the image is for %s, not %s", platforms.Format(config.Platform), platforms.Format(hostPlatform()))
	}
	if config.RootFS.Type != "layers" {
		return nil, fmt.Errorf("the config's root file system has the type %q, not layers", config.RootFS.Type)
	}
	if len(config.RootFS.DiffIDs) != len(m.Layers) {
		return nil, fmt.Errorf("the config has %d diff IDs for %d layers", len(config.RootFS.DiffIDs), len(m.Layers))
	}
	for i, d := range config.RootFS.DiffIDs {
		if err := d.Validate(); err != nil {
			return nil, fmt.Errorf("the diff ID of layer %d: %w", i+1, err)
		}
	}
	return &remoteImage{digest: fetched.digest, layers: m.Layers, config: config}, nil
}

// pickPlatform returns the manifest of an index for the host's platform.
func pickPlatform(index []byte) (ocispec.Descriptor, error) {
	var idx ocispec.Index
	if err := json.Unmarshal(index, &idx); err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("read the index: %w", err)
	}
	host := platforms.OnlyStrict(hostPlatform())
	for _, m := range idx.Manifests {
		if m.Platform == nil || !host.Match(*m.Platform) {
			continue
		}
		if m.MediaType != ocispec.MediaTypeImageManifest && m.MediaType != mediaTypeDockerManifest {
			continue
		}
		return m, checkDescriptor(m)
	}
	return ocispec.Descriptor{}, fmt.Errorf("the image has no build for %s", platforms.Format(hostPlatform()))
}

func checkDescriptor(d ocispec.Descriptor) error {
	if err := d.Digest.Validate(); err != nil {
		return err
	}
	if d.Size < 0 {
		return fmt.Errorf("the size %d is negative", d.Size)
	}
	return nil
}

// fetchedManifest is a manifest as a registry sent it.
type fetchedManifest struct {
	body      []byte
	mediaType string
	digest    digest.Digest
}

// manifest fetches the manifest that ref names. When want names a digest,
// the manifest must match it, and its size when want has one; otherwise its
// digest is the SHA-256 of what the registry sent.
func (r *registry) manifest(ctx context.Context, ref string, want ocispec.Descriptor) (fetchedManifest, error) {
	resp, err := r.get(ctx, "/manifests/"+ref, strings.Join(manifestTypes, ", "))
	if err != nil {
		return fetchedManifest{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestSize+1))
	if err != nil {
		return fetchedManifest{}, fmt.Errorf("read the manifest: %w", err)
	}
	if len(body) > maxManifestSize {
		return fetchedManifest{}, fmt.Errorf("the manifest has more than %d bytes", maxManifestSize)
	}
	m := fetchedManifest{body: body, digest: digest.FromBytes(body)}
	if want.Digest != "" {
		if want.Size >= 0 && int64(len(body)) != want.Size {
			return fetchedManifest{}, fmt.Errorf("the manifest %s has %d bytes, not %d", want.Digest, len(body), want.Size)
		}
		if want.Digest.Algorithm().FromBytes(body) != want.Digest {
			return fetchedManifest{}, fmt.Errorf("the manifest does not match its digest %s", want.Digest)
		}
		m.digest = want.Digest
	}

	// A manifest names its own type, and the registry's header tells the
	// type of one that does not.
	var probe struct {
		MediaType string `json:"mediaType"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return fetchedManifest{}, fmt.Errorf("read the manifest: %w", err)
	}
	m.mediaType = probe.MediaType
	if m.mediaType == "" {
		m.mediaType, _, _ = mime.ParseMediaType(resp.Header.Get("Content-Type"))
	}
	if !slices.Contains(manifestTypes, m.mediaType) {
		return fetchedManifest{}, fmt.Errorf("the manifest type %q is not supported", m.mediaType)
	}
	return m, nil
}

// blob writes the blob that d describes to w, and checks its size and
// digest.
func (r *registry) blob(ctx context.Context, d ocispec.Descriptor, w io.Writer) error {
	resp, err := r.get(ctx, "/blobs/"+d.Digest.String(), "")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	verifier := d.Digest.Verifier()
	n, err := io.Copy(io.MultiWriter(w, verifier), io.LimitReader(resp.Body, d.Size+1))
	if err != nil {
		return err
	}
	if n != d.Size {
		return fmt.Errorf("the registry sent %d bytes of %d", n, d.Size)
	}
	if !verifier.Verified() {
		return fmt.Errorf("the content does not match its digest %s", d.Digest)
	}
	return nil
}

// get sends a GET for a path of the repository. When the registry asks for
// authentication, get authenticates and sends the request once more, which
// also renews a token that expired during a long pull. A server that the
// registry redirects to gets no answer to its challenge, as the login is
// not for it.
func (r *registry) get(ctx context.Context, path, accept string) (*http.Response, error) {
	target := r.endpoint("/v2/" + r.repo + path)
	resp, err := r.send(ctx, target, accept)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && sameOrigin(resp.Request.URL, &url.URL{Scheme: r.scheme, Host: r.host}) {
		challenge := resp.Header.Get("WWW-Authenticate")
		discard(resp)
		if err := r.authorize(ctx, challenge); err != nil {
			return nil, err
		}
		if resp, err = r.send(ctx, target, accept); err != nil {
			return nil, err
		}
	}
	if resp.StatusCode != http.StatusOK {
		defer discard(resp)
		return nil, statusError(resp)
	}
	return resp, nil
}

func (r *registry) send(ctx context.Context, target, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil) //nolint:gosec // the registry is the one that the image reference names
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if auth, ok := r.auth.Load().(string); ok {
		req.Header.Set("Authorization", auth)
	}
	return r.do(req)
}

// do sends req. Its error names the URL that failed by location, as a URL
// that a registry redirects to can hold a credential in its query.
func (r *registry) do(req *http.Request) (*http.Response, error) {
	resp, err := r.client.Do(req) //nolint:gosec // the registry is the one that the image reference names
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return resp, err
	}
	failed, parseErr := url.Parse(urlErr.URL)
	if parseErr != nil {
		return nil, fmt.Errorf("GET: %w", urlErr.Err)
	}
	return nil, fmt.Errorf("GET %s: %w", location(failed), urlErr.Err)
}

// authorize answers the challenge of a registry's WWW-Authenticate header.
func (r *registry) authorize(ctx context.Context, challenge string) error {
	scheme, params := parseChallenge(challenge)
	switch strings.ToLower(scheme) {
	case "bearer":
		token, err := r.token(ctx, params["realm"], params["service"])
		if err != nil {
			return err
		}
		r.auth.Store("Bearer " + token)
	case "basic":
		if r.login == (Login{}) {
			return errors.New("the registry asks for a login")
		}
		r.auth.Store("Basic " + base64.StdEncoding.EncodeToString([]byte(r.login.Username+":"+r.login.Password)))
	default:
		return fmt.Errorf("the registry asks for authentication %q, which is not supported", challenge)
	}
	return nil
}

// token gets a token to pull the repository from the token service of the
// registry, with the login if there is one.
func (r *registry) token(ctx context.Context, realm, service string) (string, error) {
	u, err := url.Parse(realm)
	if err != nil || !u.IsAbs() {
		return "", fmt.Errorf("the registry names the token service %q, which is not a URL", realm)
	}
	q := u.Query()
	if service != "" {
		q.Set("service", service)
	}
	q.Set("scope", "repository:"+r.repo+":pull")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	if r.login != (Login{}) {
		req.SetBasicAuth(r.login.Username, r.login.Password)
	}
	resp, err := r.do(req)
	if err != nil {
		return "", err
	}
	defer discard(resp)
	if resp.StatusCode != http.StatusOK {
		return "", statusError(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenSize+1))
	if err != nil {
		return "", fmt.Errorf("read the token: %w", err)
	}
	if len(data) > maxTokenSize {
		return "", fmt.Errorf("the token service sent more than %d bytes", maxTokenSize)
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return "", fmt.Errorf("read the token: %w", err)
	}
	token := cmp.Or(body.Token, body.AccessToken)
	if token == "" {
		return "", errors.New("the token service sent no token")
	}
	return token, nil
}

// parseChallenge parses a WWW-Authenticate header with one challenge, such
// as `Bearer realm="https://auth.docker.io/token",service="registry.docker.io"`.
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for {
		rest = strings.TrimLeft(rest, " ,")
		key, value, ok := strings.Cut(rest, "=")
		if !ok {
			return scheme, params
		}
		key = strings.ToLower(strings.TrimSpace(key))
		if !strings.HasPrefix(value, `"`) {
			value, rest, _ = strings.Cut(value, ",")
			params[key] = strings.TrimSpace(value)
			continue
		}
		var b strings.Builder
		i := 1
		for ; i < len(value) && value[i] != '"'; i++ {
			if value[i] == '\\' && i+1 < len(value) {
				i++
			}
			b.WriteByte(value[i])
		}
		params[key] = b.String()
		rest = value[min(i+1, len(value)):]
	}
}

// statusError describes a response that failed, with the error that the
// registry sent, if any.
func statusError(resp *http.Response) error {
	msg := resp.Status
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorSize))
	var answer struct {
		Errors []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err == nil && json.Unmarshal(body, &answer) == nil && len(answer.Errors) > 0 {
		msg += ": " + answer.Errors[0].Code + ": " + answer.Errors[0].Message
	}
	return fmt.Errorf("GET %s: %s", location(resp.Request.URL), msg)
}

// location names u in an error, without its query and user, which can hold
// a credential, as a signed URL that a registry redirects to does.
func location(u *url.URL) string {
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

// discard reads a little of a response that is not used, so that its
// connection can serve another request, and closes it.
func discard(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorSize))
	_ = resp.Body.Close()
}

// checkRedirect follows a redirect, without the Authorization header when it
// leads to another origin than the first request. Go's client keeps the
// header for another port of the host and for a subdomain, which another
// party can serve.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	if !sameOrigin(req.URL, via[0].URL) {
		req.Header.Del("Authorization")
	}
	return nil
}

// sameOrigin reports whether a and b have the same scheme, host, and port.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// port returns the port of u, or the default port of its scheme when u
// names none.
func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch u.Scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// httpsOnly refuses requests that are not HTTPS, but for those to a registry
// on the loopback interface, plainHost, which may serve plain HTTP.
type httpsOnly struct {
	next      http.RoundTripper
	plainHost string
}

func (t httpsOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	plain := t.plainHost != "" && req.URL.Scheme == "http" && req.URL.Host == t.plainHost
	if req.URL.Scheme != "https" && !plain {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errors.New("registries are reached over HTTPS")
	}
	return t.next.RoundTrip(req)
}

// isLoopback reports whether a registry host, with or without a port, is
// the loopback interface.
func isLoopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
