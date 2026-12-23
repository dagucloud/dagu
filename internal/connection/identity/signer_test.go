// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/command" // Lets a step have a command.
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// oidcStep is a DAG with one step that has an inline identity.
const oidcStep = `
steps:
  - id: call
    identity: {oidc: inventory}
    run: ./call.sh
`

// signerFixture is a server with a DAG directory and a library.
type signerFixture struct {
	identity.Signer
	store *identitytest.KeyStore
	// connections are the targets of the identity connections.
	connections map[connection.Key]ir.IdentityTarget
	// runs are the DAGs that root runs recorded, by run ID.
	runs map[string]*ir.DAG
}

func newSigner(t *testing.T) *signerFixture {
	t.Helper()
	root := t.TempDir()
	f := &signerFixture{store: &identitytest.KeyStore{}, connections: map[connection.Key]ir.IdentityTarget{}, runs: map[string]*ir.DAG{}}
	server := identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)}
	f.Signer = identity.Signer{
		DAGsDir:    filepath.Join(root, "dags"),
		LibraryDir: filepath.Join(root, "library"),
		Minter:     func() (*identity.Minter, error) { return identity.NewMinter(f.store, server), nil },
		Connection: func(_ context.Context, key connection.Key) (*connection.Connection, error) {
			if target, ok := f.connections[key]; ok {
				return &connection.Connection{Workspace: key.Workspace, Name: key.Name, Identity: &target}, nil
			}
			return nil, connection.ErrNotFound
		},
		ReadDAG: func(_ context.Context, run ir.DAGRunRef) (*ir.DAG, error) {
			if dag, ok := f.runs[run.ID]; ok {
				return dag, nil
			}
			return nil, os.ErrNotExist
		},
	}
	return f
}

// subject returns the sub of the token that the step call of dag gets.
func (f *signerFixture) subject(t *testing.T, dag *ir.DAG) string {
	t.Helper()
	token, err := f.token(t, identity.Run{DAG: dag, ID: "run-1", AttemptID: "attempt-1"}, identity.TokenRequest{Provider: "oidc", Step: "call"})
	require.NoError(t, err)
	return strings.TrimPrefix(token.Subject, "server:"+serverID+":")
}

func (f *signerFixture) token(t *testing.T, run identity.Run, req identity.TokenRequest) (*identity.Token, error) {
	t.Helper()
	return f.Source(run).Token(t.Context(), req)
}

func (f *signerFixture) admit(t *testing.T, dag *ir.DAG) error {
	t.Helper()
	source, ok := f.Source(identity.Run{DAG: dag, ID: "run-1"}).(identity.Admission)
	require.True(t, ok)
	return source.Admit(t.Context(), "attempt-1")
}

// load loads a DAG that was written at path, or an inline spec without one.
func load(t *testing.T, path, yaml string, opts ...spec.LoadOption) *ir.DAG {
	t.Helper()
	ctx := config.WithConfig(t.Context(), &config.Config{WorkloadIdentityEnabled: true})
	if path == "" {
		dag, err := spec.LoadYAML(ctx, []byte(yaml), opts...)
		require.NoError(t, err)
		return dag
	}
	dag, err := spec.LoadYAMLAt(ctx, []byte(yaml), path, opts...)
	require.NoError(t, err)
	return dag
}

// The path of a DAG's file names it in the subject. A name, which an inline
// spec or any file can take, names no other DAG.
func TestSignerSubject(t *testing.T) {
	t.Parallel()

	f := newSigner(t)
	inDAGs := func(rel string) string { return filepath.Join(f.DAGsDir, filepath.FromSlash(rel)) }
	named := "name: deploy-prod\n" + oidcStep
	for name, tt := range map[string]struct{ path, yaml, want string }{
		"Nested":         {inDAGs("etl/daily.yaml"), oidcStep, "namespace:default:dag:etl/daily"},
		"Library":        {filepath.Join(f.LibraryDir, "daily.yaml"), oidcStep, "namespace:default:library:daily"},
		"InlineSpec":     {"", named, "namespace:default:inline:deploy-prod"},
		"NameOfAnother":  {inDAGs("other.yaml"), named, "namespace:default:dag:other"},
		"OtherDirectory": {filepath.Join(filepath.Dir(f.DAGsDir), "work", "deploy-prod.yaml"), named, "namespace:default:inline:deploy-prod"},
		"WorkingDir":     {"", "working_dir: " + f.DAGsDir + "\n" + named, "namespace:default:inline:deploy-prod"},
		"Workspace":      {inDAGs("daily.yaml"), "labels: {workspace: ops}\n" + oidcStep, "namespace:ops:dag:daily"},
		"NamespaceScope": {inDAGs("daily.yaml"), strings.Replace(oidcStep, "inventory}", "{audience: inventory, scope: namespace}}", 1), "namespace:default"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, f.subject(t, load(t, tt.path, tt.yaml)))
		})
	}
}

// A DAG directory behind a link holds the file that Dagu recorded with its
// links resolved. A link to the file from elsewhere makes it no DAG of the
// directory: it could lead to another file by the time of the token.
func TestSignerLinks(t *testing.T) {
	t.Parallel()

	f := newSigner(t)
	root, err := filepath.EvalSymlinks(filepath.Dir(f.DAGsDir))
	require.NoError(t, err)
	repo := filepath.Join(root, "repo")
	require.NoError(t, os.MkdirAll(repo, 0o750))
	link := filepath.Join(root, "link")
	for _, name := range []string{f.DAGsDir, link} {
		if err := os.Symlink(repo, name); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
	}

	assert.Equal(t, "namespace:default:dag:deploy-prod", f.subject(t, load(t, filepath.Join(repo, "deploy-prod.yaml"), oidcStep)))
	assert.Equal(t, "namespace:default:dag:deploy-prod", f.subject(t, load(t, filepath.Join(f.DAGsDir, "deploy-prod.yaml"), oidcStep)))
	assert.Equal(t, "namespace:default:inline:deploy-prod", f.subject(t, load(t, filepath.Join(link, "deploy-prod.yaml"), oidcStep, spec.WithName("deploy-prod"))))
}

// The workspace of a file is that of its first DAG. A DAG that is defined later
// in the file has it too, and none when its own label names another.
func TestSignerFileWorkspace(t *testing.T) {
	t.Parallel()

	f := newSigner(t)
	for name, tt := range map[string]struct{ file, child, want string }{
		"Inherited":   {"labels: {workspace: ops}\n", "", "namespace:ops:dag:daily"},
		"Same":        {"labels: {workspace: ops}\n", "labels: {workspace: ops}\n", "namespace:ops:dag:daily"},
		"Other":       {"labels: {workspace: ops}\n", "labels: {workspace: payments}\n", ""},
		"NoWorkspace": {"", "labels: {workspace: payments}\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := load(t, filepath.Join(f.DAGsDir, "daily.yaml"), tt.file+oidcStep+"---\nname: child\n"+tt.child+oidcStep)
			child, ok := file.LocalDAG("child")
			require.True(t, ok)
			if tt.want == "" {
				require.ErrorContains(t, f.admit(t, child), "workspace=payments")
				return
			}
			assert.Equal(t, tt.want, f.subject(t, child))
		})
	}
}

// A label that the start of a run adds chooses no workspace, and a record that
// names none gets no token.
func TestSignerRunLabel(t *testing.T) {
	t.Parallel()

	f := newSigner(t)
	refused := func(dag *ir.DAG, want string) {
		t.Helper()
		require.ErrorContains(t, f.admit(t, dag), want)
		_, err := f.token(t, identity.Run{DAG: dag, ID: "run-1", AttemptID: "attempt-1"}, identity.TokenRequest{Provider: "oidc", Step: "call"})
		require.ErrorContains(t, err, want)
	}
	path := filepath.Join(f.DAGsDir, "daily.yaml")
	payments := ir.NewLabels([]string{"workspace=payments"})
	for _, yaml := range []string{oidcStep, "labels: {workspace: ops}\n" + oidcStep} {
		dag := load(t, path, yaml)
		dag.Labels = append(dag.Labels, payments...)
		refused(dag, "workspace")
	}
	refused(load(t, path, "labels: [workspace=ops, workspace=payments]\n"+oidcStep), "no single valid workspace")
	dag := load(t, path, oidcStep)
	dag.IdentityWorkspace = nil
	refused(dag, "start a new run")

	// In a namespace, neither chooses anything.
	f.Namespace = "ops"
	dag.Labels = payments
	assert.Equal(t, "namespace:ops:dag:daily", f.subject(t, dag))
}

func TestSignerClaims(t *testing.T) {
	t.Parallel()

	f := newSigner(t)
	f.connections[connection.Key{Workspace: ".global", Name: "warehouse"}] = awsTarget()
	dag := load(t, filepath.Join(f.DAGsDir, "etl", "daily.yaml"), "identity: warehouse\nsteps:\n  - id: call\n    run: ./call.sh\n")
	f.runs["library-root"] = load(t, filepath.Join(f.LibraryDir, "nightly.yaml"), oidcStep)
	f.runs["inline-root"] = load(t, "", "name: deploy-prod\n"+oidcStep)

	for root, want := range map[string]struct{ dag, id string }{
		"":             {"dag:etl/daily", "run-1"},
		"run-1":        {"dag:etl/daily", "run-1"},
		"library-root": {"library:nightly", "library-root"},
		"inline-root":  {"inline:deploy-prod", "inline-root"},
	} {
		run := identity.Run{DAG: dag, ID: "run-1", AttemptID: "attempt-1"}
		if root != "" {
			run.Root = ir.NewDAGRunRef("root", root)
		}
		token, err := f.token(t, run, identity.TokenRequest{Connection: "warehouse", Step: "call", StepRetry: 2})
		require.NoError(t, err, root)
		assert.Equal(t, awsTarget().WithDefaults(), token.Target)

		set, err := f.store.Keys(t.Context())
		require.NoError(t, err)
		claims := verify(t, set, token.Value)
		for claim, value := range map[string]any{
			"sub":    "server:" + serverID + ":namespace:default:dag:etl/daily",
			"run_id": "run-1", "attempt_id": "attempt-1", "root_dag": want.dag, "root_run_id": want.id,
			"step": "call", "step_retry": float64(2), "identity": "warehouse",
		} {
			assert.Equal(t, value, claims[claim], "%s of root %q", claim, root)
		}
	}

	// Without the root's record, nothing tells who called the DAG.
	_, err := f.token(t, identity.Run{DAG: dag, ID: "run-1", AttemptID: "attempt-1", Root: ir.NewDAGRunRef("root", "gone")},
		identity.TokenRequest{Connection: "warehouse", Step: "call"})
	require.ErrorIs(t, err, os.ErrNotExist)
}

// A step or a secret gets only an identity that the DAG names for it.
func TestSignerRequests(t *testing.T) {
	t.Parallel()

	f := newSigner(t)
	for _, name := range []string{"dag-aws", "step-aws", "secret-aws", "other-aws"} {
		f.connections[connection.Key{Workspace: ".global", Name: name}] = awsTarget()
	}
	dag := load(t, filepath.Join(f.DAGsDir, "daily.yaml"), `
identity: [dag-aws, {oidc: inventory}]
secrets:
  - {name: DB, provider: aws, key: db, options: {identity: secret-aws}}
  - {name: KEY, provider: vault, key: kv/key}
steps:
  - {id: inherits, run: ls}
  - {id: replaces, run: ls, identity: step-aws}
  - {id: none, run: ls, identity: false}
handler_on:
  failure: {run: ls, identity: step-aws}
`)
	run := identity.Run{DAG: dag, ID: "run-1", AttemptID: "attempt-1"}
	for _, tt := range []struct {
		req  identity.TokenRequest
		want bool
	}{
		{identity.TokenRequest{Step: "inherits", Connection: "dag-aws"}, true},
		{identity.TokenRequest{Step: "inherits", Provider: "oidc"}, true},
		{identity.TokenRequest{Step: "inherits", Provider: "aws"}, false},
		{identity.TokenRequest{Step: "inherits", Connection: "step-aws"}, false},
		{identity.TokenRequest{Step: "inherits", Connection: "secret-aws"}, false},
		{identity.TokenRequest{Step: "replaces", Connection: "step-aws"}, true},
		{identity.TokenRequest{Step: "replaces", Connection: "dag-aws"}, false},
		{identity.TokenRequest{Step: "none", Connection: "dag-aws"}, false},
		{identity.TokenRequest{Step: dag.HandlerOn.Failure.Name, Connection: "step-aws"}, true},
		{identity.TokenRequest{Step: "missing", Connection: "dag-aws"}, false},
		{identity.TokenRequest{Connection: "dag-aws"}, true},
		{identity.TokenRequest{Connection: "secret-aws"}, true},
		{identity.TokenRequest{Provider: "oidc"}, false},
		{identity.TokenRequest{Connection: "step-aws"}, false},
		{identity.TokenRequest{Connection: "other-aws"}, false},
		{identity.TokenRequest{}, false},
	} {
		target, checkErr := f.Check(t.Context(), run, tt.req)
		token, err := f.token(t, run, tt.req)
		if tt.want {
			require.NoError(t, checkErr, "%+v", tt.req)
			require.NoError(t, err, "%+v", tt.req)
			assert.Equal(t, target, token.Target)
		} else {
			require.ErrorIs(t, checkErr, identity.ErrNotNamed, "%+v", tt.req)
			require.ErrorIs(t, err, identity.ErrNotNamed, "%+v", tt.req)
		}
	}

	// The attempt is a claim of every token.
	run.AttemptID = ""
	_, err := f.token(t, run, identity.TokenRequest{Connection: "dag-aws"})
	require.ErrorContains(t, err, "no attempt")
	require.NotErrorIs(t, err, identity.ErrNotNamed)
}

func TestSignerAdmit(t *testing.T) {
	t.Parallel()

	const gcp = "{gcp: projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka}"
	long := strings.Repeat("daily-", 12) + ".yaml"
	for name, tt := range map[string]struct {
		file, yaml string
		// want is empty for a run that is admitted.
		want string
	}{
		"Admitted":      {"daily.yaml", "identity: [aws-a, {oidc: inventory}]\nsteps:\n  - {run: ls, identity: aws-b}\n", ""},
		"NoIdentity":    {"da ily.yaml", "steps:\n  - run: ls\n", ""},
		"Missing":       {"daily.yaml", "steps:\n  - {run: ls, identity: gone}\n", `connection "gone": connection not found`},
		"MissingSecret": {"daily.yaml", "secrets:\n  - {name: DB, provider: aws, key: db, options: {identity: gone}}\nsteps:\n  - run: ls\n", `connection "gone"`},
		"Inherited": {"daily.yaml", "identity: gone\nsteps:\n  - {run: ls, identity: aws-a}\n  - run: ls\n",
			`connection "gone": connection not found`},
		// Nothing uses the DAG's identities, so none of them is checked.
		"Unused": {"da ily.yaml", "identity: [gone, gone-too, {oidc: inventory}]\nsecrets:\n  - {name: DB, provider: aws, key: db, options: {identity: none}}\n" +
			"  - {name: HOME_DIR, provider: env, key: HOME}\nsteps:\n  - {run: ls, identity: false}\n", ""},
		"UnusedBesideUsed": {"daily.yaml", "identity: [gone, gone-too]\nsteps:\n  - {run: ls, identity: aws-a}\n", ""},
		"HandlerInherits": {"daily.yaml", "identity: gone\nsteps:\n  - {run: ls, identity: false}\nhandler_on:\n  exit: {run: ls}\n",
			`connection "gone": connection not found`},
		"SecretInherits": {"daily.yaml", "identity: gone\nsecrets:\n  - {name: DB, provider: aws, key: db}\nsteps:\n  - {run: ls, identity: false}\n",
			`connection "gone": connection not found`},
		"SameProviderDAG": {"daily.yaml", "identity: [aws-a, aws-b]\nsteps:\n  - run: ls\n",
			`the DAG has two identities of the provider aws, connection "aws-a" and connection "aws-b"`},
		"SameProviderStep": {"daily.yaml", "steps:\n  - {id: load, run: ls, identity: [aws-a, {aws: 'arn:aws:iam::111122223333:role/x'}]}\n",
			`step "load" has two identities of the provider aws, connection "aws-a" and the inline aws identity`},
		"GoogleLimit": {long, "identity: " + gcp + "\nsteps:\n  - run: ls\n", "more than the 127"},
		"OtherLimit":  {long, "identity: aws-a\nsteps:\n  - run: ls\n", ""},
		"Path":        {"da ily.yaml", "identity: aws-a\nsteps:\n  - run: ls\n", `the DAG "da ily"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSigner(t)
			for _, connName := range []string{"aws-a", "aws-b"} {
				f.connections[connection.Key{Workspace: ".global", Name: connName}] = awsTarget()
			}
			err := f.admit(t, load(t, filepath.Join(f.DAGsDir, tt.file), tt.yaml, spec.WithName("daily")))
			if tt.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.want)
			}
			pinned, err := f.store.Issuer(t.Context())
			require.NoError(t, err)
			assert.Empty(t, pinned, "only a token pins the issuer")
		})
	}
}

// fakeCloud is Dagu Cloud. It serves the keys that it is sent, or answers
// nothing while it hangs.
type fakeCloud struct {
	issuer string
	hang   bool
	got    []identity.JWKS
}

func (c *fakeCloud) LicenseID() string { return "license-1" }

func (c *fakeCloud) PublishIdentityKeys(ctx context.Context, keys identity.JWKS) (cloudconn.IdentityIssuer, error) {
	c.got = append(c.got, keys)
	if c.hang {
		<-ctx.Done()
		return cloudconn.IdentityIssuer{}, ctx.Err()
	}
	return cloudconn.IdentityIssuer{Issuer: c.issuer, JWKS: keys}, nil
}

// Dagu Cloud has the key of a run's first token before the run can mint it. A
// run goes on without Dagu Cloud, and one that is refused, or that uses no
// identity, sends nothing.
func TestSignerUploadsKeys(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		server := identity.Server{ID: serverID, CloudURL: "https://console.example.com", Licensed: licensed(true)}
		issuer, err := server.IssuerURL(identity.IssuerCloud)
		require.NoError(t, err)
		f, cloud := newSigner(t), &fakeCloud{issuer: issuer, hang: true}
		f.Minter = func() (*identity.Minter, error) { return identity.NewMinter(f.store, server), nil }
		f.UploadKeys = cloudidentity.New(cloudidentity.Config{
			Server: server, Keys: f.store, Cloud: cloud, State: filemonitor.NewStateStore(filepath.Join(t.TempDir(), "state.json")),
		}).UploadForRun
		path := filepath.Join(f.DAGsDir, "daily.yaml")

		require.Error(t, f.admit(t, load(t, path, "steps:\n  - {run: ls, identity: gone}\n")))
		require.NoError(t, f.admit(t, load(t, path, "steps:\n  - run: ls\n")))
		require.NoError(t, f.admit(t, load(t, path, "identity: {oidc: inventory}\nsteps:\n  - {run: ls, identity: false}\n")))
		assert.Empty(t, cloud.got)

		dag := load(t, path, oidcStep)
		started := time.Now()
		require.NoError(t, f.admit(t, dag))
		assert.Equal(t, 5*time.Second, time.Since(started))

		cloud.hang = false
		require.NoError(t, f.admit(t, dag))
		require.NoError(t, f.admit(t, dag))
		require.Len(t, cloud.got, 2, "accepted keys are not sent again")
		pinned, err := f.store.Issuer(t.Context())
		require.NoError(t, err)
		assert.Empty(t, pinned, "only a token pins the issuer")

		token, err := f.token(t, identity.Run{DAG: dag, ID: "run-1", AttemptID: "attempt-1"}, identity.TokenRequest{Provider: "oidc", Step: "call"})
		require.NoError(t, err)
		assert.Equal(t, issuer, token.Issuer)
		parsed, _, err := jwt.NewParser().ParseUnverified(token.Value, jwt.MapClaims{})
		require.NoError(t, err)
		assert.Equal(t, cloud.got[1].Keys[0].ID, parsed.Header["kid"])
	})
}

// The first token pins the issuer. A setting that differs from it then admits
// no run.
func TestSignerIssuer(t *testing.T) {
	t.Parallel()

	f := newSigner(t)
	dag := load(t, filepath.Join(f.DAGsDir, "daily.yaml"), oidcStep)
	require.NoError(t, f.admit(t, dag))
	f.subject(t, dag)
	pinned, err := f.store.Issuer(t.Context())
	require.NoError(t, err)
	assert.Equal(t, serverIssuer, pinned)

	f.Minter = func() (*identity.Minter, error) {
		return identity.NewMinter(f.store, identity.Server{ID: serverID, IssuerSetting: staticIssuer, Licensed: licensed(false)}), nil
	}
	require.ErrorIs(t, f.admit(t, dag), identity.ErrIssuerMismatch)
	f.Minter = func() (*identity.Minter, error) {
		return identity.NewMinter(&identitytest.KeyStore{}, identity.Server{ID: serverID, Licensed: licensed(false)}), nil
	}
	require.ErrorIs(t, f.admit(t, dag), identity.ErrNoIssuer)
}

// lostKeys is a key store whose key set cannot be read.
type lostKeys struct{ *identitytest.KeyStore }

func (lostKeys) Keys(context.Context) (identity.KeySet, error) {
	return nil, errors.New("cannot decrypt the key set")
}

// A run is refused at its start when the server's keys cannot sign its tokens.
func TestSignerKeys(t *testing.T) {
	t.Parallel()

	f := newSigner(t)
	f.Minter = func() (*identity.Minter, error) {
		return identity.NewMinter(lostKeys{f.store}, identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)}), nil
	}
	dag := load(t, filepath.Join(f.DAGsDir, "daily.yaml"), oidcStep)
	require.ErrorContains(t, f.admit(t, dag), "cannot decrypt the key set")
}
