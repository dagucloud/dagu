// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity_test

import (
	"context"
	"crypto"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"path/filepath"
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
	serverID = "01900000-0000-7000-8000-000000000042"
	issuer   = "https://console.dagu.sh/oidc/servers/" + serverID
)

func TestKeyStoreFake(t *testing.T) {
	t.Parallel()
	identitytest.RunKeyStoreContract(t, func(*testing.T) func() identity.KeyStore {
		store := &identitytest.KeyStore{}
		return func() identity.KeyStore { return store }
	})
}

// A token carries the claims of its request, and verifies with the published
// JWKS.
func TestMint(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &identitytest.KeyStore{}
		minter := identity.NewMinter(store, connectedServer())
		time.Sleep(300 * time.Millisecond)
		issuedAt := time.Now().Truncate(time.Second)

		token, err := minter.Mint(t.Context(), stepRequest())
		require.NoError(t, err)
		assert.Equal(t, 15*time.Minute-300*time.Millisecond, token.Lifetime)
		assert.Equal(t, issuer, token.Issuer)
		assert.Equal(t, "sts.amazonaws.com", token.Audience)
		subject := "server:" + serverID + ":namespace:ops:dag:etl/daily"
		assert.Equal(t, subject, token.Subject)
		assert.Equal(t, awsTarget().WithDefaults(), token.Target)
		dag, runID, err := token.DAGRun()
		require.NoError(t, err)
		assert.Equal(t, []string{"etl/daily", "run-1"}, []string{dag, runID})

		keys, err := store.Keys(t.Context())
		require.NoError(t, err)
		payload := verify(t, keys, token.Value)
		assert.Equal(t, map[string]any{
			"iss":         issuer,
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
	token, err := identity.NewMinter(store, connectedServer()).Mint(t.Context(), req)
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

		token, err := identity.NewMinter(store, connectedServer()).Mint(t.Context(), stepRequest())
		require.NoError(t, err)
		assert.Equal(t, 15*time.Minute-delay, token.Lifetime)
	})
}

// A request that gets no token leaves the server without keys.
func TestMintRefused(t *testing.T) {
	t.Parallel()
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
		"NotConnected": {func(s *identity.Server, _ *identity.MintRequest) { s.Licensed = licensed(false) }, "is not connected to Dagu Cloud"},
		"ServerID":     {func(s *identity.Server, _ *identity.MintRequest) { s.ID = "urn:uuid:" + serverID }, "is not a UUID"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &identitytest.KeyStore{}
			server, req := connectedServer(), stepRequest()
			test.change(&server, &req)
			_, err := identity.NewMinter(store, server).Mint(t.Context(), req)
			require.ErrorContains(t, err, test.want)

			_, err = store.Keys(t.Context())
			require.ErrorIs(t, err, identity.ErrNoKeySet)
		})
	}
}

func TestIssuer(t *testing.T) {
	t.Parallel()
	unknown := errors.New("license unreadable")
	for name, test := range map[string]struct {
		cloudURL string
		licensed func(context.Context) (bool, error)
		want     string
		err      error
		errMsg   string
	}{
		"Connected": {licensed: licensed(true), want: issuer},
		"CloudURL":  {cloudURL: "https://cloud.example.com/", licensed: licensed(true), want: "https://cloud.example.com/oidc/servers/" + serverID},
		// The error says how to connect the server.
		"NotConnected": {licensed: licensed(false), err: identity.ErrNotConnected, errMsg: "dagu license activate"},
		// Clouds refuse an issuer without HTTPS, and every token shows its
		// issuer.
		"WithoutTLS":   {cloudURL: "http://cloud.example.com", licensed: licensed(true), err: identity.ErrNoIssuer, errMsg: "license.cloud_url must be an HTTPS URL"},
		"WithPassword": {cloudURL: "https://admin:s3cret@cloud.example.com", licensed: licensed(true), err: identity.ErrNoIssuer, errMsg: "license.cloud_url must be an HTTPS URL"},
		"WithQuery":    {cloudURL: "https://cloud.example.com?a=b", licensed: licensed(true), err: identity.ErrNoIssuer, errMsg: "license.cloud_url must be an HTTPS URL"},
		"WithoutHost":  {cloudURL: "https://:8443", licensed: licensed(true), err: identity.ErrNoIssuer, errMsg: "license.cloud_url must be an HTTPS URL"},
		// A license that cannot be read is no missing one.
		"UnknownLicense":      {licensed: func(context.Context) (bool, error) { return false, unknown }, err: unknown},
		"MissingLicenseCheck": {errMsg: "whether the server is connected"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := identity.Server{ID: serverID, CloudURL: test.cloudURL, Licensed: test.licensed}.Issuer(t.Context())
			assert.Equal(t, test.want, got)
			if test.want != "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.errMsg)
			if test.err != nil {
				require.ErrorIs(t, err, test.err)
			}
			assert.NotContains(t, err.Error(), "s3cret")
		})
	}
}

// Dagu Cloud publishes no keys for another spelling of a server ID.
func TestIssuerServerID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{
		"", "01900000-ABCD-7000-8000-000000000042", "01900000abcd70008000000000000042",
		"{01900000-abcd-7000-8000-000000000042}", "urn:uuid:01900000-abcd-7000-8000-000000000042",
	} {
		_, err := identity.Server{ID: id, Licensed: licensed(true)}.Issuer(t.Context())
		require.ErrorIs(t, err, identity.ErrNoIssuer, id)
		require.ErrorContains(t, err, "license/server_id", id)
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
	assert.Zero(t, withNext.NextExpiry(start))
	assert.Equal(t, gone, rotated.NextExpiry(activated))
	assert.Zero(t, rotated.NextExpiry(gone))
	assert.Equal(t, []string{first, second}, publishedIDs(rotated, gone.Add(-time.Second)))
	assert.Equal(t, []string{second}, publishedIDs(rotated, gone))
	// Dagu Cloud may still have the key, so its private key goes only once Dagu
	// Cloud has others.
	added, err := rotated.AddNext(gone)
	require.NoError(t, err)
	assert.Equal(t, []identity.KeyState{identity.KeyRetired, identity.KeyCurrent}, states(rotated), "AddNext changed its receiver")
	assert.Equal(t, []identity.KeyState{identity.KeyWithdrawn, identity.KeyCurrent, identity.KeyNext}, states(added))
	third := added[2].ID
	assert.Equal(t, []string{second, third}, publishedIDs(added, gone))
	assert.Equal(t, added, added.DropUnpublished(gone, []string{first}))
	assert.Equal(t, added[1:], added.DropUnpublished(gone, []string{second, third}))
	assert.Equal(t, rotated[1:], rotated.DropUnpublished(gone, []string{second}))
	assert.Equal(t, rotated, rotated.DropUnpublished(activated, []string{second}), "a key that another process published since stays")
}

// A set never outgrows the three keys that Dagu Cloud accepts, however often
// it is rotated within the 20 minutes of a retired key.
func TestRotationKeepsThreeKeys(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 22, 9, 0, 0, 0, time.UTC)
	set, err := identity.NewKeySet(now)
	require.NoError(t, err)
	first := set[0].ID
	firstRetired := now.Add(time.Minute)
	for range 2 {
		now = now.Add(time.Minute)
		set, err = set.AddNext(now)
		require.NoError(t, err)
		set, err = set.ActivateNext(now, 0)
		require.NoError(t, err)
	}
	require.Contains(t, publishedIDs(set, now), first)
	assert.Equal(t, firstRetired.Add(20*time.Minute), set.NextExpiry(now), "the key that retired first")

	set, err = set.AddNext(now)
	require.NoError(t, err)
	assert.Equal(t, []identity.KeyState{identity.KeyWithdrawn, identity.KeyRetired, identity.KeyCurrent, identity.KeyNext}, states(set))
	assert.Equal(t, first, set[0].ID)
	assert.Len(t, publishedIDs(set, now), 3)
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

	replaced, err := set.ReplaceCurrent(now)
	require.NoError(t, err)
	assert.Equal(t, old, publishedIDs(set, now), "ReplaceCurrent changed its receiver")
	published := publishedIDs(replaced, now)
	require.Len(t, published, 1)
	assert.NotContains(t, old, published[0])
	assert.Equal(t, []identity.KeyState{identity.KeyWithdrawn, identity.KeyWithdrawn, identity.KeyWithdrawn, identity.KeyCurrent}, states(replaced))
	assert.Zero(t, replaced.NextExpiry(now))
}

// A proof is for one upload of one server. No cloud takes it for a token: it
// has another type, an issuer that is no URL, and an audience of its own.
func TestProveUpload(t *testing.T) {
	t.Parallel()
	now := time.Now()
	set, err := identity.NewKeySet(now)
	require.NoError(t, err)
	held := []string{"unknown", set[0].ID}
	set, err = set.ReplaceCurrent(now)
	require.NoError(t, err)
	set, err = set.AddNext(now)
	require.NoError(t, err)
	server := connectedServer()
	issuer, err := server.IssuerURL()
	require.NoError(t, err)

	proof, err := set.ProveUpload(server, held, set.JWKS(now), now)
	require.NoError(t, err)
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(proof, claims, func(*jwt.Token) (any, error) { return set[0].Public, nil },
		jwt.WithValidMethods([]string{"RS256"}))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"alg": "RS256", "typ": "dagu-identity-keys+jwt", "kid": set[0].ID}, parsed.Header)
	assert.Equal(t, jwt.MapClaims{
		"iss": server.ID, "sub": server.ID, "aud": issuer + "/keys", "iat": float64(now.Unix()), "exp": float64(now.Add(5 * time.Minute).Unix()),
		"keys": []any{set[1].ID, set[2].ID},
	}, claims)

	_, err = set.ProveUpload(server, []string{"unknown"}, set.JWKS(now), now)
	require.ErrorIs(t, err, identity.ErrKeysLost)
	server.CloudURL = "http://console.example.com"
	_, err = set.ProveUpload(server, held, set.JWKS(now), now)
	require.ErrorIs(t, err, identity.ErrNoIssuer)
}

// A token stays valid through a rotation, and the next one names the new key.
func TestMintAfterRotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := &identitytest.KeyStore{}
	minter := identity.NewMinter(store, connectedServer())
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
func TestJWKS(t *testing.T) {
	t.Parallel()
	const modulus = "0vx7agoebGcQSuuPiLJXZptN9nndrQmbXEps2aiAFbWhM78LhWx4cbbfAAtVT86zwu1RK7aPFFxuhDR1L6tSoc_BJECPebWKRXjBZCiFV4n3oknjhMstn64tZ_2W" +
		"-5JsGY4Hc5n9yBXArwl93lqt7_RN5w6Cf0h4QyQ5v-65YGjQR0_FDW2QvzqY368QQMicAtaSqzs8KJZgnYb9c7d0zgdAZHzu6qMQvRL5hajrn1n91CbOpbISD08qNLyrdkt" +
		"-bFTWhAI4vMQFh6WeZu0fM4lFd2NcRwr3XPksINHaQ-G_xBniIqbw0Ls1jF44-csFCur-kEgU8awapJzKnqDKgw"
	n, err := base64.RawURLEncoding.DecodeString(modulus)
	require.NoError(t, err)
	key, err := identity.NewKey(publicOnly{&rsa.PublicKey{N: new(big.Int).SetBytes(n), E: 65537}})
	require.NoError(t, err)
	key.State = identity.KeyCurrent

	document, err := json.Marshal(identity.KeySet{key}.JWKS(time.Now()))
	require.NoError(t, err)
	assert.JSONEq(t, `{"keys": [{
		"kty": "RSA", "use": "sig", "alg": "RS256", "e": "AQAB",
		"kid": "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs",
		"n": "`+modulus+`"}]}`, string(document))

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

// connectedServer is a server that is connected to Dagu Cloud.
func connectedServer() identity.Server {
	return identity.Server{ID: serverID, Licensed: licensed(true)}
}

func licensed(licensed bool) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return licensed, nil }
}

// verify checks token as a verifier does, with the key that the set's JWKS holds
// under the token's kid, and returns its claims.
func verify(t *testing.T, set identity.KeySet, token string) map[string]any {
	t.Helper()
	document, err := json.Marshal(set.JWKS(time.Now()))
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
	published := func(token *jwt.Token) (any, error) {
		for _, key := range jwks.Keys {
			if key.Kid == token.Header["kid"] {
				return &rsa.PublicKey{N: number(key.N), E: int(number(key.E).Int64())}, nil
			}
		}
		return nil, errors.New("no such key")
	}
	claims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(token, claims, published, jwt.WithValidMethods([]string{"RS256"}), jwt.WithExpirationRequired())
	require.NoError(t, err)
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
