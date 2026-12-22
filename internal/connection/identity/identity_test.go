// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity_test

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	serverID     = "01900000-0000-7000-8000-000000000042"
	cloudIssuer  = "https://console.dagu.sh/oidc/servers/" + serverID
	publicURL    = "https://dagu.example.com/base"
	serverIssuer = publicURL + "/oidc"
	staticIssuer = "https://keys.s3.amazonaws.com/dagu"
)

func TestKeyStoreFake(t *testing.T) {
	t.Parallel()
	identitytest.RunKeyStoreContract(t, func(*testing.T) func() identity.KeyStore {
		store := &identitytest.KeyStore{}
		return func() identity.KeyStore { return store }
	})
}

// A token carries the claims of its request, and verifies with the published
// JWKS and with the PEM keys.
func TestMint(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &identitytest.KeyStore{}
		minter := identity.NewMinter(store, identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)})
		time.Sleep(300 * time.Millisecond)
		issuedAt := time.Now().Truncate(time.Second)

		token, err := minter.Mint(t.Context(), stepRequest())
		require.NoError(t, err)
		assert.Equal(t, 15*time.Minute-300*time.Millisecond, token.Lifetime)
		assert.Equal(t, serverIssuer, token.Issuer)
		assert.Equal(t, "sts.amazonaws.com", token.Audience)
		subject := "server:" + serverID + ":namespace:ops:dag:etl/daily"
		assert.Equal(t, subject, token.Subject)
		assert.Equal(t, awsTarget().WithDefaults(), token.Target)

		keys, err := store.Keys(t.Context())
		require.NoError(t, err)
		payload := verify(t, keys, token.Value)
		assert.Equal(t, map[string]any{
			"iss":         serverIssuer,
			"sub":         subject,
			"aud":         "sts.amazonaws.com",
			"iat":         float64(issuedAt.Unix()),
			"nbf":         float64(issuedAt.Add(-time.Minute).Unix()),
			"exp":         float64(issuedAt.Add(15 * time.Minute).Unix()),
			"jti":         token.ID,
			"server_id":   serverID,
			"namespace":   "ops",
			"dag":         "etl/daily",
			"dag_source":  "dag",
			"run_id":      "run-1",
			"attempt_id":  "attempt-1",
			"root_dag":    "library:nightly",
			"root_run_id": "root-1",
			"step":        "upload",
			"step_retry":  float64(2),
			"identity":    "aws",
		}, payload)
		assert.ElementsMatch(t, identity.NewDiscovery(serverIssuer).Claims, slices.Collect(maps.Keys(payload)))

		id, err := uuid.Parse(token.ID)
		require.NoError(t, err)
		assert.EqualValues(t, 7, id.Version())
		again, err := minter.Mint(t.Context(), stepRequest())
		require.NoError(t, err)
		assert.NotEqual(t, token.ID, again.ID)
	})
}

// A secret's token names no step, and a DAG without a namespace is in the
// default one. Both claims are still present, and so are those of the DAG,
// which a wider scope leaves out of the subject.
func TestMintWithoutStep(t *testing.T) {
	t.Parallel()
	store := &identitytest.KeyStore{}
	req := stepRequest()
	req.Namespace, req.Step, req.StepRetry, req.Target.Scope = "", "", 0, ir.IdentityScopeServer
	token, err := identity.NewMinter(store, identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)}).Mint(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, "server:"+serverID, token.Subject)

	keys, err := store.Keys(t.Context())
	require.NoError(t, err)
	payload := verify(t, keys, token.Value)
	assert.Equal(t, "default", payload["namespace"])
	assert.Equal(t, "etl/daily", payload["dag"])
	assert.Equal(t, "", payload["step"])
	assert.Equal(t, float64(0), payload["step_retry"])
}

// slowSigner signs after a delay, as a key service elsewhere would.
type slowSigner struct {
	crypto.Signer
	delay time.Duration
}

func (s slowSigner) Sign(random io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	time.Sleep(s.delay)
	return s.Signer.Sign(random, digest, opts)
}

// The time that signing takes is not left of the token's lifetime.
func TestMintLifetime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const delay = 2 * time.Second
		keys, err := identity.NewKeySet(time.Now())
		require.NoError(t, err)
		keys[0].Signer = slowSigner{keys[0].Signer, delay}
		store := &identitytest.KeyStore{}
		_, err = store.CreateKeys(t.Context(), keys)
		require.NoError(t, err)

		server := identity.Server{ID: serverID, IssuerSetting: identity.IssuerServer, PublicURL: publicURL}
		token, err := identity.NewMinter(store, server).Mint(t.Context(), stepRequest())
		require.NoError(t, err)
		assert.Equal(t, 15*time.Minute-delay, token.Lifetime)
	})
}

// A request that gets no token leaves the server without keys and pin, and
// Check refuses it for the same reason.
func TestMintRefused(t *testing.T) {
	t.Parallel()
	server := identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)}
	for name, test := range map[string]struct {
		change func(*identity.Server, *identity.MintRequest)
		want   string
	}{
		"NoAudience": {func(_ *identity.Server, r *identity.MintRequest) {
			r.Target = ir.IdentityTarget{Provider: ir.IdentityProviderOIDC}
		}, "needs an audience"},
		"UnknownScope":     {func(_ *identity.Server, r *identity.MintRequest) { r.Target.Scope = "step" }, `the identity scope "step"`},
		"UnknownSource":    {func(_ *identity.Server, r *identity.MintRequest) { r.DAG.Source = "git" }, `unknown DAG source "git"`},
		"ColonInDAG":       {func(_ *identity.Server, r *identity.MintRequest) { r.DAG.Path = "a:dag:b" }, `the DAG "a:dag:b"`},
		"WildcardInDAG":    {func(_ *identity.Server, r *identity.MintRequest) { r.DAG.Path = "etl/*" }, `the DAG "etl/*"`},
		"EmptyDAG":         {func(_ *identity.Server, r *identity.MintRequest) { r.DAG.Path = "" }, `the DAG ""`},
		"ColonInNamespace": {func(_ *identity.Server, r *identity.MintRequest) { r.Namespace = "a:b" }, `the namespace name "a:b"`},
		// The claims name the DAG for every scope.
		"WiderScope": {func(_ *identity.Server, r *identity.MintRequest) {
			r.Target.Scope, r.DAG.Path = ir.IdentityScopeServer, "日次"
		}, `the DAG "日次"`},
		"LongGoogleSubject": {func(_ *identity.Server, r *identity.MintRequest) {
			r.Target = ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{PoolProvider: "projects/1/x"}}
			r.DAG.Path = strings.Repeat("a", 127)
		}, "more than the 127 that Google Cloud accepts"},
		"NoIssuer": {func(s *identity.Server, _ *identity.MintRequest) { s.PublicURL = "" }, "dagu identity export --issuer"},
		"ServerID": {func(s *identity.Server, _ *identity.MintRequest) { s.ID = "urn:uuid:" + serverID }, "is not a UUID"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &identitytest.KeyStore{}
			server, req := server, stepRequest()
			test.change(&server, &req)
			minter := identity.NewMinter(store, server)
			_, err := minter.Mint(t.Context(), req)
			require.ErrorContains(t, err, test.want)
			require.EqualError(t, minter.Check(t.Context(), req), err.Error())

			_, err = store.Keys(t.Context())
			require.ErrorIs(t, err, identity.ErrNoKeySet)
			issuer, err := store.Issuer(t.Context())
			require.NoError(t, err)
			assert.Empty(t, issuer)
		})
	}
}

// A check passes for a request that gets a token, and leaves the server
// without keys and pin.
func TestCheck(t *testing.T) {
	t.Parallel()
	store := &identitytest.KeyStore{}
	minter := identity.NewMinter(store, identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)})
	require.NoError(t, minter.Check(t.Context(), stepRequest()))

	_, err := store.Keys(t.Context())
	require.ErrorIs(t, err, identity.ErrNoKeySet)
	issuer, err := store.Issuer(t.Context())
	require.NoError(t, err)
	assert.Empty(t, issuer)
}

// The first token pins the issuer. A license added later does not move the
// pin, and a configured issuer that differs from it fails every token.
func TestMintPinsIssuer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := &identitytest.KeyStore{}
	server := identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)}
	issuer, err := identity.NewMinter(store, server).Issuer(ctx)
	require.NoError(t, err)
	assert.Equal(t, serverIssuer, issuer)
	pinned, err := store.Issuer(ctx)
	require.NoError(t, err)
	require.Empty(t, pinned, "asking for the issuer pinned it")

	_, err = identity.NewMinter(store, server).Mint(ctx, stepRequest())
	require.NoError(t, err)
	server.Licensed = licensed(true)
	token, err := identity.NewMinter(store, server).Mint(ctx, stepRequest())
	require.NoError(t, err)
	assert.Equal(t, serverIssuer, token.Issuer)

	server.IssuerSetting = identity.IssuerCloud
	_, err = identity.NewMinter(store, server).Mint(ctx, stepRequest())
	require.ErrorIs(t, err, identity.ErrIssuerMismatch)
	assert.ErrorContains(t, err, serverIssuer)
	assert.ErrorContains(t, err, cloudIssuer)
	pinned, err = store.Issuer(ctx)
	require.NoError(t, err)
	assert.Equal(t, serverIssuer, pinned)
}

func TestChooseIssuer(t *testing.T) {
	t.Parallel()
	unknown := errors.New("license unreadable")
	for name, test := range map[string]struct {
		server identity.Server
		pinned string
		want   string
		err    error
		errMsg string
	}{
		"License":             {server: identity.Server{Licensed: licensed(true), PublicURL: publicURL}, want: cloudIssuer},
		"PublicURL":           {server: identity.Server{Licensed: licensed(false), PublicURL: publicURL}, want: serverIssuer},
		"Nothing":             {server: identity.Server{Licensed: licensed(false)}, err: identity.ErrNoIssuer, errMsg: "dagu identity export --issuer"},
		"Pinned":              {server: identity.Server{Licensed: licensed(true)}, pinned: staticIssuer, want: staticIssuer},
		"ConfiguredCloud":     {server: identity.Server{IssuerSetting: "cloud", Licensed: licensed(true)}, want: cloudIssuer},
		"ConfiguredServer":    {server: identity.Server{IssuerSetting: "server", Licensed: licensed(true), PublicURL: publicURL}, want: serverIssuer},
		"ConfiguredURL":       {server: identity.Server{IssuerSetting: staticIssuer + "/", Licensed: licensed(true)}, want: staticIssuer},
		"ConfiguredAsPinned":  {server: identity.Server{IssuerSetting: "cloud"}, pinned: cloudIssuer, want: cloudIssuer},
		"ConfiguredElse":      {server: identity.Server{IssuerSetting: staticIssuer}, pinned: serverIssuer, err: identity.ErrIssuerMismatch, errMsg: serverIssuer},
		"CloudWithoutLicense": {server: identity.Server{IssuerSetting: "cloud", Licensed: licensed(false)}, err: identity.ErrNoIssuer, errMsg: "has no license"},
		"ServerWithoutURL":    {server: identity.Server{IssuerSetting: "server"}, err: identity.ErrNoIssuer, errMsg: "public_url is not set"},
		// Clouds refuse an issuer without HTTPS, and every token shows its
		// issuer.
		"PublicURLWithoutTLS": {
			server: identity.Server{PublicURL: "http://dagu.example.com", Licensed: licensed(false)},
			err:    identity.ErrNoIssuer, errMsg: "public_url must be an HTTPS URL",
		},
		"PublicURLWithPassword": {
			server: identity.Server{PublicURL: "https://admin:s3cret@dagu.example.com", Licensed: licensed(false)},
			err:    identity.ErrNoIssuer, errMsg: "public_url must be an HTTPS URL",
		},
		"ConfiguredServerWithoutTLS": {
			server: identity.Server{IssuerSetting: "server", PublicURL: "http://dagu.example.com"},
			err:    identity.ErrNoIssuer, errMsg: "public_url must be an HTTPS URL",
		},
		"PublicURLWithoutHost": {
			server: identity.Server{PublicURL: "https://:8443", Licensed: licensed(false)},
			err:    identity.ErrNoIssuer, errMsg: "public_url must be an HTTPS URL",
		},
		// A wrong issuer would stay pinned, so an unknown license is no
		// missing license.
		"UnknownLicense": {
			server: identity.Server{PublicURL: publicURL, Licensed: func(context.Context) (bool, error) { return false, unknown }},
			err:    unknown,
		},
		"MissingLicenseCheck": {server: identity.Server{PublicURL: publicURL}, errMsg: "whether the server has a license"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.server.ID = serverID
			issuer, err := test.server.ChooseIssuer(t.Context(), test.pinned)
			if test.err == nil && test.errMsg == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			if test.err != nil {
				require.ErrorIs(t, err, test.err)
			}
			if test.errMsg != "" {
				require.ErrorContains(t, err, test.errMsg)
			}
			assert.Equal(t, test.want, issuer)
			if err != nil {
				assert.NotContains(t, err.Error(), "s3cret")
			}
		})
	}
}

func TestIssuerURL(t *testing.T) {
	t.Parallel()
	server := identity.Server{ID: serverID, CloudURL: "https://cloud.example.com/", PublicURL: publicURL + "/"}
	for value, want := range map[string]string{
		"cloud":                       "https://cloud.example.com/oidc/servers/" + serverID,
		"server":                      serverIssuer,
		"https://keys.example.com/a/": "https://keys.example.com/a",
	} {
		issuer, err := server.IssuerURL(value)
		require.NoError(t, err, value)
		assert.Equal(t, want, issuer)
	}
	for _, value := range []string{
		"", "Cloud", "keys.example.com", "http://keys.example.com", "https://", "https://u@keys.example.com",
		"https://keys.example.com?a=b", "https://keys.example.com/?", "https://keys.example.com#a",
	} {
		_, err := server.IssuerURL(value)
		assert.Error(t, err, value)
	}
}

// Each scope's subject starts with the subject of the wider one.
func TestSubject(t *testing.T) {
	t.Parallel()
	server := identity.Server{ID: serverID}
	dag := identity.DAGRef{Source: identity.DAGSourceLibrary, Path: "etl/daily"}
	for scope, want := range map[ir.IdentityScope]string{
		ir.IdentityScopeServer:    "server:" + serverID,
		ir.IdentityScopeNamespace: "server:" + serverID + ":namespace:ops",
		ir.IdentityScopeDAG:       "server:" + serverID + ":namespace:ops:library:etl/daily",
	} {
		subject, err := server.Subject(scope, "ops", dag)
		require.NoError(t, err)
		assert.Equal(t, want, subject)
	}

	// A scope needs only the segments it names.
	subject, err := server.Subject(ir.IdentityScopeNamespace, "", identity.DAGRef{})
	require.NoError(t, err)
	assert.Equal(t, "server:"+serverID+":namespace:default", subject)
	_, err = server.Subject(ir.IdentityScopeDAG, "ops", identity.DAGRef{})
	require.Error(t, err)
}

func TestDAGFileRef(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	for name, test := range map[string]struct {
		file identity.DAGFile
		want string
	}{
		"Namespace":        {identity.DAGFile{Path: path("dags/etl/daily.yaml"), DAGsDir: path("dags"), LibraryDir: path("library")}, "dag:etl/daily"},
		"Library":          {identity.DAGFile{Path: path("library/daily.yaml"), DAGsDir: path("dags"), LibraryDir: path("library")}, "library:daily"},
		"InlineSpec":       {identity.DAGFile{DAGsDir: path("dags"), LibraryDir: path("library")}, "inline:deploy-prod"},
		"OutsideBoth":      {identity.DAGFile{Path: path("tmp/daily.yaml"), DAGsDir: path("dags"), LibraryDir: path("library")}, "inline:deploy-prod"},
		"SiblingOfDir":     {identity.DAGFile{Path: path("dags-old/daily.yaml"), DAGsDir: path("dags")}, "inline:deploy-prod"},
		"LibraryInDAGsDir": {identity.DAGFile{Path: path("dags/shared/daily.yaml"), DAGsDir: path("dags"), LibraryDir: path("dags/shared")}, "library:daily"},
		"DAGsDirInLibrary": {identity.DAGFile{Path: path("library/ops/daily.yaml"), DAGsDir: path("library/ops"), LibraryDir: path("library")}, "dag:daily"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.file.Name = "deploy-prod"
			assert.Equal(t, test.want, test.file.Ref().String())
		})
	}
}

// Files whose names differ only in the extension can all run, so each gets
// its own reference. Otherwise a new daily.yml would get what a trust policy
// allows daily.yaml.
func TestDAGFileRefUnique(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for file, want := range map[string]string{
		"daily.yaml":      "dag:daily",
		"daily.yml":       "dag:daily.yml",
		"daily.YAML":      "dag:daily.YAML",
		"daily.yml.yaml":  "dag:daily.yml.yaml",
		"daily.YAML.yaml": "dag:daily.YAML.yaml",
		"daily.v1.yaml":   "dag:daily.v1",
		"daily.v1":        "inline:deploy-prod",
		"daily":           "inline:deploy-prod",
	} {
		ref := identity.DAGFile{Path: filepath.Join(dir, file), Name: "deploy-prod", DAGsDir: dir}.Ref()
		assert.Equal(t, want, ref.String(), file)
	}
}

// A DAG file is found in its directory whichever of the two a link leads to,
// also once the file is gone. A link in the directory to a file elsewhere gives
// that file no path of the directory.
func TestDAGFileResolved(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, dir := range []string{"real", "elsewhere"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, dir), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(root, dir, "daily.yaml"), nil, 0o600))
	}
	link := func(target, name string) {
		if err := os.Symlink(filepath.Join(root, target), filepath.Join(root, name)); err != nil {
			t.Skipf("links are not available: %v", err)
		}
	}
	link("real", "dags")
	link("elsewhere/daily.yaml", "real/linked.yaml")

	for path, want := range map[string]string{
		"real/daily.yaml":  "dag:daily",
		"dags/daily.yaml":  "dag:daily",
		"real/gone.yaml":   "dag:gone",
		"dags/linked.yaml": "inline:deploy-prod",
	} {
		file, err := identity.DAGFile{
			Path: filepath.Join(root, filepath.FromSlash(path)), Name: "deploy-prod", DAGsDir: filepath.Join(root, "dags"),
		}.Resolved()
		require.NoError(t, err)
		assert.Equal(t, want, file.Ref().String(), path)
	}
}

func TestCheckGoogleSubject(t *testing.T) {
	t.Parallel()
	require.NoError(t, identity.CheckGoogleSubject(strings.Repeat("a", 127)))
	require.ErrorContains(t, identity.CheckGoogleSubject(strings.Repeat("a", 128)), "127")
}

// Rotation publishes the next key before it signs, and keeps the retired one
// published until the tokens it signed have expired.
func TestRotation(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 22, 9, 0, 0, 0, time.UTC)
	set, err := identity.NewKeySet(start)
	require.NoError(t, err)
	first := set[0].ID
	_, err = set.ActivateNext(start, 0)
	require.ErrorIs(t, err, identity.ErrRotationRefused)

	withNext, err := set.AddNext(start)
	require.NoError(t, err)
	assert.Equal(t, []identity.KeyState{identity.KeyCurrent}, states(set), "AddNext changed its receiver")
	assert.Equal(t, []identity.KeyState{identity.KeyCurrent, identity.KeyNext}, states(withNext))
	second := withNext[1].ID
	assert.Equal(t, []string{first, second}, publishedIDs(withNext, start))
	_, err = withNext.AddNext(start)
	require.ErrorIs(t, err, identity.ErrRotationRefused)

	_, err = withNext.ActivateNext(start.Add(time.Hour-time.Second), time.Hour)
	require.ErrorIs(t, err, identity.ErrRotationRefused)
	assert.ErrorContains(t, err, "2026-12-22T10:00:00Z")
	activated := start.Add(time.Hour)
	rotated, err := withNext.ActivateNext(activated, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, []identity.KeyState{identity.KeyCurrent, identity.KeyNext}, states(withNext), "ActivateNext changed its receiver")
	assert.Equal(t, []identity.KeyState{identity.KeyRetired, identity.KeyCurrent}, states(rotated))

	gone := activated.Add(20 * time.Minute)
	assert.Equal(t, []string{first, second}, publishedIDs(rotated, gone.Add(-time.Second)))
	assert.Equal(t, []string{second}, publishedIDs(rotated, gone))
	// The next change of the set forgets the private key.
	pruned, err := rotated.AddNext(gone)
	require.NoError(t, err)
	assert.Equal(t, []identity.KeyState{identity.KeyCurrent, identity.KeyNext}, states(pruned))
	assert.Equal(t, second, pruned[0].ID)
}

// A set never outgrows the three keys that Dagu Cloud accepts, however often
// it is rotated within the 20 minutes of a retired key.
func TestRotationKeepsThreeKeys(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 22, 9, 0, 0, 0, time.UTC)
	set, err := identity.NewKeySet(now)
	require.NoError(t, err)
	first := set[0].ID
	for range 2 {
		now = now.Add(time.Minute)
		set, err = set.AddNext(now)
		require.NoError(t, err)
		set, err = set.ActivateNext(now, 0)
		require.NoError(t, err)
	}
	require.Contains(t, publishedIDs(set, now), first)

	set, err = set.AddNext(now)
	require.NoError(t, err)
	assert.Equal(t, []identity.KeyState{identity.KeyRetired, identity.KeyCurrent, identity.KeyNext}, states(set))
	assert.NotContains(t, publishedIDs(set, now), first)
}

// After a leak, only the new key is published: an upload that held the leaked
// key would keep a verifier trusting it. The next and the retired key may have
// leaked with it.
func TestReplaceCurrent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 22, 9, 0, 0, 0, time.UTC)
	set, err := identity.NewKeySet(now)
	require.NoError(t, err)
	for _, change := range []func() (identity.KeySet, error){
		func() (identity.KeySet, error) { return set.AddNext(now) },
		func() (identity.KeySet, error) { return set.ActivateNext(now, 0) },
		func() (identity.KeySet, error) { return set.AddNext(now) },
	} {
		set, err = change()
		require.NoError(t, err)
	}
	old := publishedIDs(set, now)
	require.Len(t, old, 3)

	set, err = set.ReplaceCurrent(now)
	require.NoError(t, err)
	assert.Equal(t, []identity.KeyState{identity.KeyCurrent}, states(set))
	assert.NotContains(t, old, set[0].ID)
}

// A token stays valid through a rotation, and the next one names the new key.
func TestMintAfterRotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := &identitytest.KeyStore{}
	minter := identity.NewMinter(store, identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)})
	before, err := minter.Mint(ctx, stepRequest())
	require.NoError(t, err)
	_, err = store.UpdateKeys(ctx, func(set identity.KeySet) (identity.KeySet, error) {
		return set.AddNext(time.Now())
	})
	require.NoError(t, err)
	keys, err := store.UpdateKeys(ctx, func(set identity.KeySet) (identity.KeySet, error) {
		return set.ActivateNext(time.Now(), 0)
	})
	require.NoError(t, err)
	after, err := minter.Mint(ctx, stepRequest())
	require.NoError(t, err)

	assert.Equal(t, keys[0].ID, keyID(t, before.Value))
	assert.Equal(t, keys[1].ID, keyID(t, after.Value))
	verify(t, keys, before.Value)
	verify(t, keys, after.Value)
}

// A key's ID is its RFC 7638 thumbprint, here that of the RFC's example, and
// its public form holds what Entra ID and Dagu Cloud require and nothing of
// the private key.
func TestPublicDocuments(t *testing.T) {
	t.Parallel()
	const modulus = "0vx7agoebGcQSuuPiLJXZptN9nndrQmbXEps2aiAFbWhM78LhWx4cbbfAAtVT86zwu1RK7aPFFxuhDR1L6tSoc_BJECPebWKRXjBZCiFV4n3oknjhMstn64tZ_2W" +
		"-5JsGY4Hc5n9yBXArwl93lqt7_RN5w6Cf0h4QyQ5v-65YGjQR0_FDW2QvzqY368QQMicAtaSqzs8KJZgnYb9c7d0zgdAZHzu6qMQvRL5hajrn1n91CbOpbISD08qNLyrdkt" +
		"-bFTWhAI4vMQFh6WeZu0fM4lFd2NcRwr3XPksINHaQ-G_xBniIqbw0Ls1jF44-csFCur-kEgU8awapJzKnqDKgw"
	n, err := base64.RawURLEncoding.DecodeString(modulus)
	require.NoError(t, err)
	key, err := identity.NewKey(publicOnly{&rsa.PublicKey{N: new(big.Int).SetBytes(n), E: 65537}})
	require.NoError(t, err)
	key.State = identity.KeyCurrent

	now := time.Now()
	document, err := json.Marshal(identity.KeySet{key}.JWKS(now))
	require.NoError(t, err)
	assert.JSONEq(t, `{"keys": [{
		"kty": "RSA", "use": "sig", "alg": "RS256", "e": "AQAB",
		"kid": "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs",
		"n": "`+modulus+`"}]}`, string(document))

	blocks, err := identity.KeySet{key}.PublicKeyPEMs(now)
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	block, rest := pem.Decode([]byte(blocks[0]))
	require.NotNil(t, block)
	assert.Empty(t, rest)
	assert.Equal(t, "PUBLIC KEY", block.Type)

	document, err = json.Marshal(identity.NewDiscovery(staticIssuer))
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"issuer": "https://keys.s3.amazonaws.com/dagu",
		"jwks_uri": "https://keys.s3.amazonaws.com/dagu/jwks.json",
		"id_token_signing_alg_values_supported": ["RS256"],
		"response_types_supported": ["id_token"],
		"subject_types_supported": ["public"],
		"claims_supported": ["iss", "sub", "aud", "iat", "nbf", "exp", "jti", "server_id", "namespace", "dag", "dag_source",
			"run_id", "attempt_id", "root_dag", "root_run_id", "step", "step_retry", "identity"]
	}`, string(document))
}

// publicOnly is a signer whose private key is kept elsewhere.
type publicOnly struct{ public *rsa.PublicKey }

func (s publicOnly) Public() crypto.PublicKey { return s.public }

func (publicOnly) Sign(io.Reader, []byte, crypto.SignerOpts) ([]byte, error) {
	return nil, errors.New("no private key")
}

func stepRequest() identity.MintRequest {
	return identity.MintRequest{
		Target:    awsTarget(),
		Identity:  "aws",
		Namespace: "ops",
		DAG:       identity.DAGRef{Source: identity.DAGSourceFile, Path: "etl/daily"},
		RunID:     "run-1",
		AttemptID: "attempt-1",
		RootDAG:   identity.DAGRef{Source: identity.DAGSourceLibrary, Path: "nightly"},
		RootRunID: "root-1",
		Step:      "upload",
		StepRetry: 2,
	}
}

// awsTarget is an identity that leaves the scope and the audience to their
// defaults.
func awsTarget() ir.IdentityTarget {
	return ir.IdentityTarget{
		Provider: ir.IdentityProviderAWS,
		AWS:      &ir.AWSIdentity{RoleARN: "arn:aws:iam::111122223333:role/etl"},
	}
}

func licensed(licensed bool) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return licensed, nil }
}

// verify checks token as a verifier does, once with the key that the set's
// JWKS holds under the token's kid and once with the set's PEM keys, and
// returns its claims.
func verify(t *testing.T, set identity.KeySet, token string) map[string]any {
	t.Helper()
	now := time.Now()
	document, err := json.Marshal(set.JWKS(now))
	require.NoError(t, err)
	var jwks struct {
		Keys []struct{ Kid, N, E string }
	}
	require.NoError(t, json.Unmarshal(document, &jwks))
	number := func(encoded string) *big.Int {
		data, err := base64.RawURLEncoding.DecodeString(encoded)
		require.NoError(t, err)
		return new(big.Int).SetBytes(data)
	}
	fromJWKS := func(token *jwt.Token) (any, error) {
		for _, key := range jwks.Keys {
			if key.Kid == token.Header["kid"] {
				return &rsa.PublicKey{N: number(key.N), E: int(number(key.E).Int64())}, nil
			}
		}
		return nil, errors.New("no such key")
	}
	blocks, err := set.PublicKeyPEMs(now)
	require.NoError(t, err)
	var fromPEM jwt.VerificationKeySet
	for _, text := range blocks {
		block, _ := pem.Decode([]byte(text))
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		require.NoError(t, err)
		fromPEM.Keys = append(fromPEM.Keys, key)
	}

	claims := jwt.MapClaims{}
	for _, keys := range []jwt.Keyfunc{fromJWKS, func(*jwt.Token) (any, error) { return fromPEM, nil }} {
		_, err := jwt.ParseWithClaims(token, claims, keys, jwt.WithValidMethods([]string{"RS256"}), jwt.WithExpirationRequired())
		require.NoError(t, err)
	}
	return claims
}

func keyID(t *testing.T, token string) string {
	t.Helper()
	parsed, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{})
	require.NoError(t, err)
	return parsed.Header["kid"].(string)
}

func states(set identity.KeySet) []identity.KeyState {
	states := make([]identity.KeyState, len(set))
	for i, key := range set {
		states[i] = key.State
	}
	return states
}

func publishedIDs(set identity.KeySet, now time.Time) []string {
	jwks := set.JWKS(now)
	ids := make([]string, len(jwks.Keys))
	for i, key := range jwks.Keys {
		ids[i] = key.ID
	}
	return ids
}
