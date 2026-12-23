// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// ErrNotNamed refuses a token request for an identity that the run's DAG does
// not name for the step, or for a secret.
var ErrNotNamed = errors.New("the DAG does not name this identity")

// Signer signs the tokens of the runs of one namespace, where the server's key
// set, its connections, and the records of the runs are. Every claim comes
// from those.
type Signer struct {
	// Namespace is the name of the namespace. It is empty while namespaces
	// are off, and each run then belongs to the workspace of its DAG's file.
	Namespace string
	// DAGsDir is the DAG directory of the namespace.
	DAGsDir string
	// LibraryDir is the library, or empty when there is none.
	LibraryDir string
	// Minter opens the minter of the server.
	Minter func() (*Minter, error)
	// Connection reads a connection, or fails with connection.ErrNotFound.
	Connection func(ctx context.Context, key connection.Key) (*connection.Connection, error)
	// ReadDAG returns the DAG that a root run recorded.
	ReadDAG func(ctx context.Context, run ir.DAGRunRef) (*ir.DAG, error)
	// UploadKeys, when set, sends the server's public keys to Dagu Cloud when
	// the tokens will name the issuer there. It returns within a few seconds
	// and logs a failure itself, since a run goes on without the upload.
	UploadKeys func(ctx context.Context)
}

// Run is a run that a source mints tokens for.
type Run struct {
	// DAG is the DAG that the run recorded. Its IdentityFile, or else its
	// SourceFile, decides the subject, and its IdentityWorkspace the
	// namespace while namespaces are off.
	DAG *ir.DAG
	ID  string
	// AttemptID is the attempt that uses the tokens. It may be empty until
	// Admission.Admit gives it.
	AttemptID string
	// Root is the root run. It is the run itself or zero unless the run is a
	// child run.
	Root ir.DAGRunRef
	// Calls lead to a child run in the process of a run from that run. They
	// are empty for any other run.
	Calls []ir.DAGCall
}

// Admission is a Source that checks the identities of its run before the
// run's first step.
type Admission interface {
	Source
	// Admit makes attemptID the attempt that uses the tokens, and fails when
	// the run cannot get a token of an identity that its DAG names. The
	// error names the connection, the setting, or the limit. Admit mints no
	// token and pins no issuer. Once the run is admitted, it sends the
	// server's public keys where the verifiers of its tokens fetch them.
	Admit(ctx context.Context, attemptID string) error
}

// Source returns the source of the tokens of run, an Admission. It reads
// nothing until it is used.
func (s *Signer) Source(run Run) Source {
	return &signerSource{signer: s, run: run}
}

// Check returns the settings of the identity that req names, with every default
// filled in, and fails as a token for req would: with ErrNotNamed, or with an
// error that names the connection, the setting, or the limit. It mints no token
// and pins no issuer, and needs no attempt.
func (s *Signer) Check(ctx context.Context, run Run, req TokenRequest) (ir.IdentityTarget, error) {
	identity, err := requested(run.DAG, req)
	if err != nil {
		return ir.IdentityTarget{}, err
	}
	source := &signerSource{signer: s, run: run}
	minter, records, err := source.prepare(ctx)
	if err != nil {
		return ir.IdentityTarget{}, err
	}
	return source.check(ctx, minter, records, identity)
}

// signerSource mints the tokens of one run with its signer.
type signerSource struct {
	signer *Signer

	// mu guards the fields below.
	mu  sync.Mutex
	run Run
	// records are what the run's records say, once read.
	records *runRecords
}

var _ Admission = (*signerSource)(nil)

// runRecords is what the records of a run say about each of its tokens.
type runRecords struct {
	namespace string
	dag       DAGRef
	rootDAG   DAGRef
	rootRunID string
}

func (s *signerSource) Token(ctx context.Context, req TokenRequest) (*Token, error) {
	identity, err := requested(s.run.DAG, req)
	if err != nil {
		return nil, err
	}
	token, err := s.mint(ctx, identity, req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe(identity), err)
	}
	return token, nil
}

func (s *signerSource) mint(ctx context.Context, identity ir.Identity, req TokenRequest) (*Token, error) {
	attemptID := s.attemptID()
	if attemptID == "" {
		return nil, errors.New("the run has no attempt yet that could use a token")
	}
	records, err := s.readRecords(ctx)
	if err != nil {
		return nil, err
	}
	target, err := s.signer.target(ctx, records.namespace, identity)
	if err != nil {
		return nil, err
	}
	minter, err := s.signer.Minter()
	if err != nil {
		return nil, err
	}
	return minter.Mint(ctx, MintRequest{
		Target:    target,
		Identity:  cmp.Or(identity.Connection, string(target.Provider)),
		Namespace: records.namespace,
		DAG:       records.dag,
		RunID:     s.run.ID,
		AttemptID: attemptID,
		RootDAG:   records.rootDAG,
		RootRunID: records.rootRunID,
		Step:      req.Step,
		StepRetry: req.StepRetry,
	})
}

func (s *signerSource) Admit(ctx context.Context, attemptID string) error {
	s.mu.Lock()
	s.run.AttemptID = attemptID
	s.mu.Unlock()

	if !s.run.DAG.NamesIdentity() {
		return nil
	}
	minter, records, err := s.prepare(ctx)
	if err != nil {
		return err
	}
	providers := make(map[string]ir.IdentityProvider)
	var errs []error
	for _, identity := range named(s.run.DAG) {
		target, err := s.check(ctx, minter, records, identity)
		if err != nil {
			errs = append(errs, err)
		}
		providers[identity.Connection] = target.Provider
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	err = CheckProviders(s.run.DAG, func(name string) (ir.IdentityProvider, error) {
		return providers[name], nil
	})
	if err == nil && s.signer.UploadKeys != nil {
		s.signer.UploadKeys(ctx)
	}
	return err
}

// prepare returns the minter and the records of the run, and fails when the
// minter could sign no token.
func (s *signerSource) prepare(ctx context.Context) (*Minter, runRecords, error) {
	records, err := s.readRecords(ctx)
	if err != nil {
		return nil, runRecords{}, err
	}
	minter, err := s.signer.Minter()
	if err != nil {
		return nil, runRecords{}, err
	}
	if err := minter.checkReady(ctx); err != nil {
		return nil, runRecords{}, err
	}
	return minter, records, nil
}

// check returns the settings of identity, and fails when minter gives the run
// no token of it, or one that its provider refuses for the length of its
// subject.
func (s *signerSource) check(ctx context.Context, minter *Minter, records runRecords, identity ir.Identity) (ir.IdentityTarget, error) {
	target, err := s.signer.target(ctx, records.namespace, identity)
	if err == nil {
		err = minter.checkSubject(target, records)
	}
	if err != nil {
		return ir.IdentityTarget{}, fmt.Errorf("%s: %w", describe(identity), err)
	}
	return target, nil
}

func (s *signerSource) attemptID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run.AttemptID
}

// readRecords returns what the records of the run say. It reads them once,
// since none of it changes during a run.
func (s *signerSource) readRecords(ctx context.Context) (runRecords, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records != nil {
		return *s.records, nil
	}
	namespaceName, dagRef, err := s.signer.DAGClaims(s.run.DAG)
	if err != nil {
		return runRecords{}, err
	}
	records := runRecords{namespace: namespaceName, dag: dagRef, rootRunID: s.run.ID}
	records.rootDAG = records.dag
	if root := s.run.Root; !root.Zero() && root.ID != s.run.ID {
		dag, err := s.signer.ReadDAG(ctx, root)
		if err != nil {
			return runRecords{}, fmt.Errorf("read the DAG of the root run %s: %w", root, err)
		}
		records.rootDAG, records.rootRunID = s.signer.dagRef(dag), root.ID
	}
	s.records = &records
	return records, nil
}

// DAGClaims returns what the tokens of the runs of dag say about it: its
// namespace, which is empty for the default one while namespaces are off, and
// the DAG as a subject names it. Server.Subject tells whether a token can name
// them.
func (s *Signer) DAGClaims(dag *ir.DAG) (namespaceName string, ref DAGRef, err error) {
	namespaceName, err = s.namespaceOf(dag)
	if err != nil {
		return "", DAGRef{}, err
	}
	return namespaceName, s.dagRef(dag), nil
}

// namespaceOf returns the namespace of a run of dag, or, while namespaces are
// off, the workspace of its file, which is empty for a file without one. It
// fails for a run whose own label names another workspace.
func (s *Signer) namespaceOf(dag *ir.DAG) (string, error) {
	if s.Namespace != "" {
		return s.Namespace, nil
	}
	label, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	if state == workspace.WorkspaceLabelInvalid {
		return "", errors.New("the DAG's workspace labels name no single valid workspace")
	}
	if dag.IdentityWorkspace == nil {
		return "", errors.New("the run's record does not name the workspace of its DAG's file: start a new run")
	}
	owner := *dag.IdentityWorkspace
	if state == workspace.WorkspaceLabelValid && label != owner {
		return "", fmt.Errorf("the run has the label workspace=%s, but its identities are those of %s",
			label, describeWorkspace(owner))
	}
	return owner, nil
}

func describeWorkspace(name string) string {
	if name == "" {
		return "DAGs without a workspace"
	}
	return fmt.Sprintf("the workspace %q", name)
}

// dagRef names dag by the file that the run recorded for its code, so a run
// keeps its subject when the file moves.
func (s *Signer) dagRef(dag *ir.DAG) DAGRef {
	return DAGFile{Path: cmp.Or(dag.IdentityFile, dag.SourceFile), Name: dag.Name, DAGsDir: s.DAGsDir, LibraryDir: s.LibraryDir}.Ref()
}

// target returns the settings of identity, which are those of its connection
// in the namespace when it names one.
func (s *Signer) target(ctx context.Context, namespaceName string, identity ir.Identity) (ir.IdentityTarget, error) {
	if identity.Target != nil {
		return identity.Target.WithDefaults(), nil
	}
	conn, err := s.Connection(ctx, connection.Key{Workspace: secret.NormalizeWorkspace(namespaceName), Name: identity.Connection})
	if err != nil {
		return ir.IdentityTarget{}, err
	}
	if conn.Identity == nil {
		return ir.IdentityTarget{}, connection.ErrNotIdentityConnection
	}
	return conn.Identity.WithDefaults(), nil
}

// checkReady fails when no issuer can be in a token, or when the server has a
// key set that cannot sign one. It creates neither.
func (m *Minter) checkReady(ctx context.Context) error {
	if _, err := m.Issuer(ctx); err != nil {
		return err
	}
	keys, err := m.store.Keys(ctx)
	if errors.Is(err, ErrNoKeySet) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = keys.current()
	return err
}

// checkSubject fails when target gets no token for a run with records, or one
// that its provider refuses for its length.
func (m *Minter) checkSubject(target ir.IdentityTarget, records runRecords) error {
	if _, err := m.server.Subject(ir.IdentityScopeDAG, records.namespace, records.dag); err != nil {
		return err
	}
	subject, err := m.server.Subject(target.Scope, records.namespace, records.dag)
	if err != nil || target.Provider != ir.IdentityProviderGCP {
		return err
	}
	return CheckGoogleSubject(subject)
}

// CheckProviders fails when dag, or a step or a handler of it, names two
// identities of one provider: only one of them could be in the provider's
// variables. providerOf returns the provider of an identity connection.
func CheckProviders(dag *ir.DAG, providerOf func(connection string) (ir.IdentityProvider, error)) error {
	errs := []error{checkProviders("the DAG", dag.Identities, providerOf)}
	for _, step := range dag.IdentitySteps() {
		errs = append(errs, checkProviders(fmt.Sprintf("step %q", step.Name), step.Identities, providerOf))
	}
	return errors.Join(errs...)
}

func checkProviders(owner string, identities []ir.Identity, providerOf func(string) (ir.IdentityProvider, error)) error {
	seen := make(map[ir.IdentityProvider]ir.Identity, len(identities))
	for _, identity := range identities {
		var provider ir.IdentityProvider
		if identity.Target != nil {
			provider = identity.Target.Provider
		} else {
			var err error
			if provider, err = providerOf(identity.Connection); err != nil {
				return fmt.Errorf("%s: %w", describe(identity), err)
			}
		}
		if other, ok := seen[provider]; ok {
			return fmt.Errorf("%s has two identities of the provider %s, %s and %s: it takes at most one per provider",
				owner, provider, describe(other), describe(identity))
		}
		seen[provider] = identity
	}
	return nil
}

// requested returns the identity that req names, if the DAG names it for the
// step of req, or for a secret when req has no step.
func requested(dag *ir.DAG, req TokenRequest) (ir.Identity, error) {
	user, identities := "a secret", dag.SecretIdentities()
	if req.Step != "" {
		user = fmt.Sprintf("step %q", req.Step)
		step, ok := dag.SecretStep(req.Step)
		if !ok {
			return ir.Identity{}, fmt.Errorf("%w: it has no %s that takes one", ErrNotNamed, user)
		}
		identities = dag.IdentitiesOf(step)
	}
	i := slices.IndexFunc(identities, func(identity ir.Identity) bool {
		if req.Connection != "" {
			return identity.Connection == req.Connection
		}
		return identity.Target != nil && string(identity.Target.Provider) == req.Provider
	})
	if i < 0 {
		return ir.Identity{}, fmt.Errorf("%w: %q for %s", ErrNotNamed, cmp.Or(req.Connection, req.Provider), user)
	}
	return identities[i], nil
}

// named returns each identity that dag names, each connection once.
func named(dag *ir.DAG) []ir.Identity {
	identities := dag.SecretIdentities()
	for _, step := range dag.IdentitySteps() {
		for _, identity := range step.Identities {
			if !slices.Contains(identities, identity) {
				identities = append(identities, identity)
			}
		}
	}
	return identities
}

// describe names identity in an error.
func describe(identity ir.Identity) string {
	if identity.Connection != "" {
		return fmt.Sprintf("connection %q", identity.Connection)
	}
	return fmt.Sprintf("the inline %s identity", identity.Target.Provider)
}
