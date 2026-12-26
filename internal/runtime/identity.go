// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
	"github.com/dagucloud/dagu/v2/internal/connection/vaultauth"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/identityenv"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

const (
	// identityRefreshMargin is the lifetime that a token has left when a new
	// one replaces it.
	identityRefreshMargin = 5 * time.Minute
	// azureRefreshMargin is that of an azure identity. Azure's client
	// libraries use a token for ten minutes after they read it, so the file
	// must never hold one with less left. The rest is time to mint.
	azureRefreshMargin = 11 * time.Minute
	// identityRetryInterval is the wait after a refresh that failed, and the
	// shortest wait before one.
	identityRetryInterval = 30 * time.Second
	// identityRequestTimeout bounds the wait for one token, so that a source
	// that does not answer is asked again before the last token expires.
	identityRequestTimeout = 30 * time.Second
	// vaultRevokeTimeout bounds how long the end of an attempt waits for
	// Vault.
	vaultRevokeTimeout = 10 * time.Second
)

// StepIdentity is what the process of a step needs to use the step's
// identities (Spec 116). The step's scope already has the variables, for a
// process on this host. An executor that starts the process in a container
// mounts Dir there, sets Env, and removes Unset, or refuses to run.
type StepIdentity struct {
	// Dir holds the files that Env names.
	Dir *IdentityDir
	// AttemptDir is the directory in Dir with the files of this attempt.
	AttemptDir string
	// InDAGContainer reports that the container of the DAG has Dir mounted.
	InDAGContainer bool
	// ConfigDir is where a tool of the step keeps its login, below
	// Dir.ConfigPath. It need not exist, and is empty when no tool has one.
	ConfigDir string
	Env       map[string]string
	// Unset names the variables through which the process would use other
	// credentials.
	Unset []string

	tokens *identityTokenMask
}

// MaskTokens makes masker also mask each token of the identities, those
// minted while the step runs included. A nil StepIdentity has none.
func (s *StepIdentity) MaskTokens(masker *masking.Masker) {
	if s != nil {
		s.tokens.feedAttempt(masker)
	}
}

// IdentityDir is a directory for the files of identities, readable by the
// Dagu user only. A container gets it at the same path.
type IdentityDir struct{ path string }

// NewIdentityDir creates a directory below the system's temporary directory.
func NewIdentityDir() (*IdentityDir, error) {
	path, err := os.MkdirTemp("", "dagu-identity-")
	if err != nil {
		return nil, fmt.Errorf("create the directory of an identity: %w", err)
	}
	dir := &IdentityDir{path: path}
	if dir.path, err = filepath.Abs(path); err == nil {
		err = fileutil.MkdirPrivate(dir.path)
	}
	if err == nil {
		err = fileutil.MkdirPrivate(dir.ConfigPath())
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create the directory of an identity: %w", err), dir.Remove())
	}
	return dir, nil
}

// Path returns the directory. A process only reads what is there.
func (d *IdentityDir) Path() string { return d.path }

// ConfigPath returns the directory in Path where a process may write.
func (d *IdentityDir) ConfigPath() string { return filepath.Join(d.path, "config") }

// Remove deletes the directory and all it holds.
func (d *IdentityDir) Remove() error { return fileutil.RemoveAll(d.path) }

type identityDirKey struct{}

// WithIdentityDir returns ctx for the steps of a DAG with a container, which
// has dir mounted. A nil dir says that the container has none.
func WithIdentityDir(ctx context.Context, dir *IdentityDir) context.Context {
	return context.WithValue(ctx, identityDirKey{}, dir)
}

// identityAttempt holds the credentials of a step's identities for one attempt
// of the step. Its close must run however the attempt ends.
type identityAttempt struct {
	node   *Node
	source identity.Source
	uses   []*identityUse
	setup  *StepIdentity
	// files is the attempt's own directory in setup.Dir.
	files string
	// ready reports that the process got every credential.
	ready       bool
	stopRefresh func()
}

// identityUse is one identity of an attempt.
type identityUse struct {
	request identity.TokenRequest
	// first is the first token, or nil before it.
	first *identity.Token
	// tokens counts the tokens minted.
	tokens int
	// file holds the latest token. It is empty for Vault, whose own token the
	// process gets instead.
	file      string
	refreshAt time.Time
	vault     *vaultauth.Session
}

func (u *identityUse) name() string {
	if u.request.Connection != "" {
		return u.request.Connection
	}
	return u.request.Provider
}

// startIdentities gets the credentials of the step's identities, and returns
// ctx for a process that uses them. The attempt is nil for a step without one,
// and for a step whose action override replaces. It is not nil on an error
// that leaves something to close.
func startIdentities(ctx context.Context, node *Node, override ExecutorOverride) (context.Context, *identityAttempt, error) {
	rCtx, _ := LookupDAGContext(ctx)
	identities := rCtx.DAG.IdentitiesOf(node.Step())
	if len(identities) == 0 {
		return ctx, nil, nil
	}
	if _, replaced := replacementExecutor(ctx, override, node.Step()); replaced {
		return ctx, nil, nil
	}
	if rCtx.IdentitySource == nil {
		return ctx, nil, errors.New("the step has an identity, but no signer is configured")
	}
	a := &identityAttempt{node: node, source: rCtx.IdentitySource, stopRefresh: func() {}}
	for _, id := range identities {
		request := identity.TokenRequest{Connection: id.Connection, Step: node.Name(), StepRetry: node.GetRetryCount()}
		if id.Target != nil {
			request.Provider = string(id.Target.Provider)
		}
		a.uses = append(a.uses, &identityUse{request: request})
	}
	if err := a.start(ctx); err != nil {
		return ctx, a, err
	}
	return a.withEnv(ctx), a, nil
}

func (a *identityAttempt) start(ctx context.Context) error {
	if err := a.makeDir(ctx); err != nil {
		return err
	}
	providers := make(map[ir.IdentityProvider]string)
	for _, use := range a.uses {
		token, err := a.mint(ctx, use)
		if err != nil {
			return err
		}
		provider := token.Target.Provider
		if other, taken := providers[provider]; taken {
			return fmt.Errorf("the identities %s and %s both have the provider %s: a step has one per provider", other, use.name(), provider)
		}
		providers[provider] = use.name()
		if err := a.setUp(ctx, use); err != nil {
			return fmt.Errorf("set up the identity %s: %w", use.name(), err)
		}
	}
	a.ready = true

	// The process can go on after ctx ends, until its grace period is over.
	refreshCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var refresh sync.WaitGroup
	refresh.Go(func() { a.refresh(refreshCtx) })
	a.stopRefresh = func() {
		cancel()
		refresh.Wait()
	}
	return nil
}

// makeDir creates the directories of the attempt. A step in the container of
// the DAG shares the one that the container has mounted. Every other step gets
// its own, which that container cannot read.
func (a *identityAttempt) makeDir(ctx context.Context) error {
	a.setup = &StepIdentity{Env: make(map[string]string), tokens: &a.node.outputs.identityTokens}
	var err error
	if shared, _ := ctx.Value(identityDirKey{}).(*IdentityDir); shared != nil && runsInDAGContainer(GetDAGContext(ctx).DAG, a.node.Step()) {
		a.setup.Dir, a.setup.InDAGContainer = shared, true
	} else if a.setup.Dir, err = NewIdentityDir(); err != nil {
		return err
	}
	if a.files, err = os.MkdirTemp(a.setup.Dir.Path(), "step-"); err != nil {
		return fmt.Errorf("create the directory of an identity: %w", err)
	}
	a.setup.AttemptDir = a.files
	return nil
}

// DAGContainerNeedsIdentity reports whether a step of dag, or a handler, uses
// an identity in the container that dag names, which then mounts an
// IdentityDir. Any other container of a DAG gets none, since the mount can
// fail, such as when Dagu itself runs in a container.
func DAGContainerNeedsIdentity(dag *ir.DAG) bool {
	return slices.ContainsFunc(dag.IdentitySteps(), func(step ir.Step) bool { return runsInDAGContainer(dag, step) })
}

// runsInDAGContainer reports whether the process of step runs in the container
// that the DAG names, as the docker and harness executors decide it.
func runsInDAGContainer(dag *ir.DAG, step ir.Step) bool {
	if dag == nil || dag.Container == nil || step.Container != nil {
		return false
	}
	switch step.ExecutorConfig.Type {
	case "docker", "container":
		return len(step.ExecutorConfig.Config) == 0
	case "harness":
		return true
	default:
		return false
	}
}

// mint gets a new token of use, which the step's output masks from now on.
func (a *identityAttempt) mint(ctx context.Context, use *identityUse) (*identity.Token, error) {
	asked := time.Now()
	requestCtx, cancel := context.WithTimeout(ctx, identityRequestTimeout)
	defer cancel()
	token, err := a.source.Token(requestCtx, use.request)
	if err != nil && requestCtx.Err() != nil && ctx.Err() == nil {
		// The runner would take the timeout for one of the step or of the run.
		err = fmt.Errorf("no answer within %s", identityRequestTimeout)
	}
	if err != nil {
		return nil, fmt.Errorf("get a token of the identity %s: %w", use.name(), err)
	}
	var useless time.Time
	if use.first == nil {
		use.first = token
	} else {
		// Twice the lifetime covers every clock that runs behind.
		useless = asked.Add(2 * token.Lifetime)
	}
	a.setup.tokens.add(token.Value, useless)
	// The rest of a token is claims that the records of the run tell too, so
	// its signature alone is as good as the token.
	a.setup.tokens.add(token.Value[strings.LastIndexByte(token.Value, '.')+1:], useless)
	use.tokens++
	use.refreshAt = asked.Add(refreshDelay(token.Target.Provider, token.Lifetime))
	a.record()
	return token, nil
}

// refreshDelay returns when after a token was minted a new one replaces it.
func refreshDelay(provider ir.IdentityProvider, lifetime time.Duration) time.Duration {
	margin := identityRefreshMargin
	if provider == ir.IdentityProviderAzure {
		margin = azureRefreshMargin
	}
	return max(lifetime-margin, lifetime/4, identityRetryInterval)
}

// record puts the identities that got a token in the node's state.
func (a *identityAttempt) record() {
	var records []ir.NodeIdentity
	for _, use := range a.uses {
		if use.first == nil {
			continue
		}
		records = append(records, ir.NodeIdentity{
			Provider: use.first.Target.Provider,
			Target:   use.first.Target.Name(),
			Subject:  use.first.Subject,
			TokenID:  use.first.ID,
			Tokens:   use.tokens,
		})
	}
	a.node.setIdentities(records)
}

// setUp writes the files of use and adds its variables to the setup.
func (a *identityAttempt) setUp(ctx context.Context, use *identityUse) error {
	token := use.first
	if token.Target.Provider != ir.IdentityProviderVault {
		use.file = filepath.Join(a.files, string(token.Target.Provider)+"-token")
		if err := writeIdentityFile(use.file, []byte(token.Value), identityFileMode); err != nil {
			return err
		}
	}
	setup, err := a.providerSetup(ctx, use, identityenv.Attempt{
		Dir:       a.files,
		ConfigDir: filepath.Join(a.setup.Dir.ConfigPath(), filepath.Base(a.files)),
		TokenFile: use.file,
	})
	if err != nil {
		return err
	}
	for _, file := range setup.Files {
		if err := writeIdentityFile(file.Path, file.Content, file.Mode); err != nil {
			return err
		}
	}
	maps.Copy(a.setup.Env, setup.Env)
	a.setup.Unset = append(a.setup.Unset, setup.Unset...)
	return nil
}

func (a *identityAttempt) providerSetup(ctx context.Context, use *identityUse, attempt identityenv.Attempt) (identityenv.Setup, error) {
	switch target := use.first.Target; target.Provider {
	case ir.IdentityProviderAWS:
		dag, runID, err := use.first.DAGRun()
		if err != nil {
			return identityenv.Setup{}, err
		}
		return identityenv.AWS(attempt, identityenv.AWSTarget{
			RoleARN: target.AWS.RoleARN, Region: target.AWS.Region, SessionName: identityenv.AWSSessionName(dag, runID),
		}), nil
	case ir.IdentityProviderGCP:
		return identityenv.GCP(attempt, identityenv.GCPTarget{
			PoolProvider: target.GCP.PoolProvider, ServiceAccount: target.GCP.ServiceAccount, Project: target.GCP.Project,
		})
	case ir.IdentityProviderAzure:
		a.setup.ConfigDir = attempt.ConfigDir
		return identityenv.Azure(attempt, identityenv.AzureTarget{
			TenantID: target.Azure.TenantID, ClientID: target.Azure.ClientID, AuthorityHost: target.Azure.AuthorityHost,
		}), nil
	case ir.IdentityProviderVault:
		return a.loginToVault(ctx, use, vaultauth.Target{
			Address: target.Vault.Address, Mount: target.Vault.Mount, Role: target.Vault.Role,
			Namespace: target.Vault.Namespace, CACert: target.Vault.CACert,
		})
	case ir.IdentityProviderOIDC:
		return identityenv.OIDC(attempt), nil
	default:
		return identityenv.Setup{}, fmt.Errorf("unknown provider %q", target.Provider)
	}
}

// loginToVault trades the token of use for a Vault token, which the attempt
// revokes at its end.
func (a *identityAttempt) loginToVault(ctx context.Context, use *identityUse, target vaultauth.Target) (identityenv.Setup, error) {
	session, err := vaultauth.Login(ctx, target, use.first.Value)
	if err != nil {
		a.explain(ctx, use)
		return identityenv.Setup{}, err
	}
	use.vault = session
	a.setup.tokens.add(session.Token(), time.Time{})
	if target.CACert == "" {
		return identityenv.Vault(target, session.Token()), nil
	}
	// A container has no other file of the host than those of the attempt.
	authority, err := os.ReadFile(target.CACert)
	if err != nil {
		return identityenv.Setup{}, fmt.Errorf("read ca_cert: %w", err)
	}
	target.CACert = filepath.Join(a.files, "vault-ca.pem")
	setup := identityenv.Vault(target, session.Token())
	setup.Files = append(setup.Files, identityenv.File{Path: target.CACert, Content: authority, Mode: identityFileMode})
	return setup, nil
}

// identityFileMode lets only the Dagu user read a file.
const identityFileMode fs.FileMode = 0o600

// writeIdentityFile replaces the file at path in one step, so a process that
// reads it never sees part of it.
func writeIdentityFile(path string, content []byte, mode fs.FileMode) error {
	return fileutil.WriteFileAtomicNoDirSync(path, content, mode, os.CreateTemp)
}

// withEnv returns ctx for a process that uses the identities: its scope has
// their variables, and none through which it would use other credentials. The
// logger masks their tokens, since an executor logs what it runs.
func (a *identityAttempt) withEnv(ctx context.Context) context.Context {
	env := GetEnv(ctx)
	env.Scope = env.Scope.Without(func(entry cmnvalue.EnvEntry) bool {
		return slices.ContainsFunc(a.setup.Unset, func(name string) bool { return sameEnvName(name, entry.Key) })
	}).WithEntries(a.setup.Env, cmnvalue.EnvSourceStepEnv)
	env.Identity = a.setup
	return logger.WithMasking(WithEnv(ctx, env), a.node.outputs.captureMasker().MaskString)
}

// sameEnvName reports whether a and b name one environment variable of this
// host.
func sameEnvName(a, b string) bool {
	return a == b || goruntime.GOOS == "windows" && strings.EqualFold(a, b)
}

// refresh replaces the token of each file before it expires, until ctx ends.
// When the source fails, the file keeps its token, and refresh tries again.
func (a *identityAttempt) refresh(ctx context.Context) {
	uses := slices.DeleteFunc(slices.Clone(a.uses), func(use *identityUse) bool { return use.file == "" })
	for len(uses) > 0 {
		next := slices.MinFunc(uses, func(x, y *identityUse) int { return x.refreshAt.Compare(y.refreshAt) })
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next.refreshAt)):
		}
		token, err := a.mint(ctx, next)
		if err == nil {
			err = writeIdentityFile(next.file, []byte(token.Value), identityFileMode)
		}
		if err != nil && ctx.Err() == nil {
			logger.Warn(ctx, "Failed to refresh an identity token; the step keeps the one it has",
				tag.Step(a.node.Name()), tag.Error(err))
			next.refreshAt = time.Now().Add(identityRetryInterval)
		}
	}
}

// close ends the credentials of the attempt, which failed with err unless that
// is nil. A nil attempt has none.
func (a *identityAttempt) close(ctx context.Context, err error) {
	if a == nil {
		return
	}
	a.stopRefresh()
	if err != nil && a.ready && a.node.Status() != ir.NodeAborted {
		a.explain(ctx, a.uses...)
	}
	for _, use := range a.uses {
		if use.vault == nil {
			continue
		}
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), vaultRevokeTimeout)
		if err := use.vault.Revoke(revokeCtx); err != nil {
			logger.Warn(ctx, "Failed to revoke the Vault token of a step", tag.Step(a.node.Name()), tag.Error(err))
		}
		cancel()
	}
	if err := a.removeFiles(); err != nil {
		logger.Error(ctx, "Failed to remove the identity files of a step", tag.Step(a.node.Name()), tag.Error(err))
	}
	a.setup.tokens.endAttempt(time.Now().Add(a.longestLifetime()))
}

func (a *identityAttempt) removeFiles() error {
	switch {
	case a.setup.Dir == nil:
		return nil
	case a.setup.InDAGContainer && a.files == "":
		return nil
	case a.setup.InDAGContainer:
		return errors.Join(fileutil.RemoveAll(a.files), fileutil.RemoveAll(filepath.Join(a.setup.Dir.ConfigPath(), filepath.Base(a.files))))
	case a.node.Step().Sandboxed():
		// The sandbox shares directories of Dir, and a program of it can put
		// symbolic links there.
		return sandbox.RemoveAll(a.setup.Dir.Path())
	default:
		return a.setup.Dir.Remove()
	}
}

// longestLifetime returns the lifetime of the token that lives longest.
func (a *identityAttempt) longestLifetime() time.Duration {
	var longest time.Duration
	for _, use := range a.uses {
		if use.first != nil {
			longest = max(longest, use.first.Lifetime)
		}
	}
	return longest
}

// explain writes a line to the step's log for each of uses, with the claims
// that its target checks and what the target must hold, and another one when
// Dagu Cloud lacked the key that the target checks. Dagu does not see why the
// process failed, so no line says that the target refused.
func (a *identityAttempt) explain(ctx context.Context, uses ...*identityUse) {
	var lines strings.Builder
	for _, use := range uses {
		token := use.first
		fmt.Fprintf(&lines, "identity: %s %s got a token with iss=%s sub=%s aud=%s. If it was refused: %s\n",
			token.Target.Provider, token.Target.Name(), token.Issuer, token.Subject, token.Audience, token.RequiredTrust())
		if token.CloudLacksKey && !setup.HoldsKeys(token.Target.Provider) {
			fmt.Fprintf(&lines, "identity: Dagu Cloud did not have the key that signed this token, so %s could not check it. "+
				"That is the likely cause if it was refused. An admin finds the reason with 'dagu identity show'.\n", token.Target.Provider)
		}
	}
	if err := a.node.outputs.writeStderr(lines.String()); err != nil {
		logger.Warn(ctx, "Failed to write the claims of an identity to the step's log", tag.Step(a.node.Name()), tag.Error(err))
	}
}

// identityTokenMask gives the maskers of a step the tokens of its identities.
// It drops a token once no verifier accepts it, so that a step that runs or
// repeats for months does not keep them all.
type identityTokenMask struct {
	mu     sync.Mutex
	tokens []maskedToken
	// step holds the maskers of the step's output, and attempt those of the
	// executor of the current attempt.
	step, attempt []*masking.Masker
}

type maskedToken struct {
	value string
	// useless is when the token can be dropped. It is zero while the attempt
	// runs for a token that a resolved field of the step can hold.
	useless time.Time
}

// feed makes maskers, in place of those of an earlier call, mask the tokens of
// the step.
func (m *identityTokenMask) feed(maskers ...*masking.Masker) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.step = maskers
	m.addAll(maskers)
}

// feedAttempt makes masker mask them too, until the attempt ends.
func (m *identityTokenMask) feedAttempt(masker *masking.Masker) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempt = append(m.attempt, masker)
	m.addAll([]*masking.Masker{masker})
}

func (m *identityTokenMask) addAll(maskers []*masking.Masker) {
	values := make([]string, len(m.tokens))
	for i, token := range m.tokens {
		values[i] = token.value
	}
	for _, masker := range maskers {
		masker.Add(values...)
	}
}

func (m *identityTokenMask) add(value string, useless time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	var dropped []string
	m.tokens = slices.DeleteFunc(m.tokens, func(token maskedToken) bool {
		drop := !token.useless.IsZero() && now.After(token.useless)
		if drop {
			dropped = append(dropped, token.value)
		}
		return drop
	})
	m.tokens = append(m.tokens, maskedToken{value: value, useless: useless})
	for _, masker := range slices.Concat(m.step, m.attempt) {
		masker.Add(value)
		masker.Remove(dropped...)
	}
}

// endAttempt lets the tokens of the attempt go after useless, and forgets the
// maskers of its executor.
func (m *identityTokenMask) endAttempt(useless time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempt = nil
	for i := range m.tokens {
		if m.tokens[i].useless.IsZero() {
			m.tokens[i].useless = useless
		}
	}
}
