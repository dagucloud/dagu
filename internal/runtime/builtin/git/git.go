// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/sshconn"
	gogit "github.com/go-git/go-git/v5"
	gogitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/gofrs/flock"
)

const (
	executorType = "git"
	remoteName   = "origin"

	opCheckout       = "checkout"
	opWorktreeAdd    = "worktree.add"
	opWorktreeRemove = "worktree.remove"
)

var (
	_ executor.Executor                = (*executorImpl)(nil)
	_ executor.ExitCoder               = (*executorImpl)(nil)
	_ executor.OutputsProvider         = (*executorImpl)(nil)
	_ executor.DeclaredOutputsProvider = (*executorImpl)(nil)
	_ io.Closer                        = (*executorImpl)(nil)
)

type executorImpl struct {
	mu           sync.Mutex
	stdout       io.Writer
	stderr       io.Writer
	cancel       context.CancelFunc
	kill         context.Context
	cfg          config
	worktreeCfg  worktreeConfig
	op           string
	workDir      string
	dagRunID     string
	stepIdentity string
	outputs      map[string]any
	repoLock     *flock.Flock
	exitCode     int
}

type checkoutResult struct {
	Operation string `json:"operation"`
	Path      string `json:"path"`
	Ref       string `json:"ref,omitempty"`
	Commit    string `json:"commit"`
	Cloned    bool   `json:"cloned"`
	Changed   bool   `json:"changed"`
}

func init() {
	executor.RegisterExecutor(executorType, newExecutor, validateStep, registry.ExecutorCapabilities{
		Command:                true,
		PathInputs:             []string{"path", "ssh_key_path"},
		ActionPublishesOutputs: publishesOutputs,
	})
}

// publishesOutputs reports whether the step's operation publishes named
// outputs. Only the worktree operations do; checkout prints its result.
func publishesOutputs(step ir.Step) bool {
	op := stepOperation(step)
	return op == opWorktreeAdd || op == opWorktreeRemove
}

func newExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	op := stepOperation(step)
	cfg := config{}
	worktreeCfg := worktreeConfig{}
	switch op {
	case opCheckout:
		if err := decodeConfig(step.ExecutorConfig.Config, &cfg); err != nil {
			return nil, err
		}
		if err := validateConfig(op, cfg); err != nil {
			return nil, err
		}
	case opWorktreeAdd, opWorktreeRemove:
		var err error
		worktreeCfg, err = decodeWorktreeConfig(op, step.ExecutorConfig.Config)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("git: unsupported operation %q", op)
	}

	kill, cancel := context.WithCancel(ctx)
	env := runtime.GetEnv(ctx)
	stepIdentity := step.ID
	if stepIdentity == "" {
		stepIdentity = step.Name
	}
	return &executorImpl{
		stdout:       os.Stdout,
		stderr:       os.Stderr,
		cancel:       cancel,
		kill:         kill,
		cfg:          cfg,
		worktreeCfg:  worktreeCfg,
		op:           op,
		workDir:      env.WorkingDir,
		dagRunID:     env.DAGRunID,
		stepIdentity: stepIdentity,
	}, nil
}

func validateStep(step ir.Step) error {
	if step.ExecutorConfig.Type != executorType {
		return nil
	}
	op := stepOperation(step)
	if op == opWorktreeAdd || op == opWorktreeRemove {
		_, err := decodeWorktreeConfig(op, step.ExecutorConfig.Config)
		return err
	}
	cfg := config{}
	if err := decodeConfig(step.ExecutorConfig.Config, &cfg); err != nil {
		return err
	}
	return validateConfig(op, cfg)
}

func stepOperation(step ir.Step) string {
	if len(step.Commands) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(step.Commands[0].Command))
}

func (e *executorImpl) SetStdout(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stdout = out
}

func (e *executorImpl) SetStderr(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stderr = out
}

func (e *executorImpl) Kill(_ os.Signal) error {
	e.mu.Lock()
	cancel := e.cancel
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (e *executorImpl) ExitCode() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.exitCode
}

func (e *executorImpl) Run(ctx context.Context) error {
	ctx, stop := e.runContext(ctx)
	defer stop()

	var err error
	switch e.op {
	case opCheckout:
		err = e.runCheckout(ctx)
	case opWorktreeAdd, opWorktreeRemove:
		err = e.runWorktree(ctx)
	default:
		err = fmt.Errorf("git: unsupported operation %q", e.op)
	}

	e.mu.Lock()
	if err != nil {
		e.exitCode = 1
		e.outputs = nil
	} else {
		e.exitCode = 0
	}
	e.mu.Unlock()
	if err != nil && (e.op == opWorktreeAdd || e.op == opWorktreeRemove) {
		e.mu.Lock()
		stderr := e.stderr
		e.mu.Unlock()
		_, _ = fmt.Fprintln(stderr, err)
	}
	return err
}

// GetOutputs returns the fixed output set published by a worktree action.
func (e *executorImpl) GetOutputs() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	return maps.Clone(e.outputs)
}

// PublishesDeclaredOutputs exposes fixed action fields to strict output references.
func (e *executorImpl) PublishesDeclaredOutputs() bool {
	return e.op == opWorktreeAdd || e.op == opWorktreeRemove
}

// Close releases repository mutation serialization held for output capture.
func (e *executorImpl) Close() error {
	e.mu.Lock()
	lock := e.repoLock
	e.repoLock = nil
	e.mu.Unlock()
	if lock == nil {
		return nil
	}
	return lock.Close()
}

func (e *executorImpl) runContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	go func() {
		select {
		case <-e.kill.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (e *executorImpl) runCheckout(ctx context.Context) error {
	target := e.resolvePath(e.cfg.Path)
	auth, err := e.auth(ctx)
	if err != nil {
		return err
	}

	cloned := false
	repo, err := gogit.PlainOpen(target)
	if err != nil {
		if !errors.Is(err, gogit.ErrRepositoryNotExists) {
			return fmt.Errorf("git checkout: open repository: %w", err)
		}
		if err := ensureCloneTarget(target); err != nil {
			return err
		}
		repo, err = e.clone(ctx, target, auth)
		if err != nil {
			return err
		}
		cloned = true
	}

	before := headHash(repo)
	if !cloned {
		if err := e.fetch(ctx, repo, auth); err != nil {
			return err
		}
	}
	commit, err := e.checkoutRef(ctx, repo, auth)
	if err != nil {
		return err
	}

	result := checkoutResult{
		Operation: opCheckout,
		Path:      target,
		Ref:       strings.TrimSpace(e.cfg.Ref),
		Commit:    commit,
		Cloned:    cloned,
		Changed:   cloned || before != commit,
	}
	return e.writeJSON(result)
}

func (e *executorImpl) clone(ctx context.Context, target string, auth transport.AuthMethod) (*gogit.Repository, error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // a directory for the step's output keeps the usual mode
		return nil, fmt.Errorf("git checkout: create parent directory: %w", err)
	}
	repo, err := gogit.PlainCloneContext(ctx, target, false, &gogit.CloneOptions{
		URL:   strings.TrimSpace(e.cfg.Repository),
		Auth:  auth,
		Depth: e.cfg.Depth,
	})
	if err != nil {
		return nil, fmt.Errorf("git checkout: clone failed: %w", err)
	}
	return repo, nil
}

func (e *executorImpl) fetch(ctx context.Context, repo *gogit.Repository, auth transport.AuthMethod) error {
	err := e.fetchRefs(ctx, repo, auth)
	if err != nil && removeEmptyBranchDirs(repo) {
		err = e.fetchRefs(ctx, repo, auth)
	}
	if err != nil {
		return fmt.Errorf("git checkout: fetch failed: %w", err)
	}
	return nil
}

func (e *executorImpl) fetchRefs(ctx context.Context, repo *gogit.Repository, auth transport.AuthMethod) error {
	err := repo.FetchContext(ctx, &gogit.FetchOptions{
		Auth:       auth,
		RemoteName: remoteName,
		Depth:      e.cfg.Depth,
		Force:      true,
		// Drop the branches the remote no longer has. Tags come from the option
		// and not from a refspec, which would drop the checkout's own tags too.
		Prune: true,
		Tags:  gogit.AllTags,
		RefSpecs: []gogitconfig.RefSpec{
			"+HEAD:refs/remotes/" + remoteName + "/HEAD",
			"+refs/heads/*:refs/remotes/" + remoteName + "/*",
		},
	})
	if errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

// removeEmptyBranchDirs removes the folders that dropped remote branches leave
// behind and reports whether there were any. go-git keeps the folder of
// feature/x, where the file of a new branch named feature has to go.
func removeEmptyBranchDirs(repo *gogit.Repository) bool {
	storage, ok := repo.Storer.(*filesystem.Storage)
	if !ok {
		return false
	}
	root := filepath.Join(storage.Filesystem().Root(), "refs", "remotes", remoteName)
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && path != root {
			dirs = append(dirs, path)
		}
		return nil
	})
	removed := false
	for _, dir := range slices.Backward(dirs) {
		// Remove fails on a folder that still holds a branch.
		removed = os.Remove(dir) == nil || removed
	}
	return removed
}

func (e *executorImpl) checkoutRef(ctx context.Context, repo *gogit.Repository, auth transport.AuthMethod) (string, error) {
	ref := strings.TrimSpace(e.cfg.Ref)
	if ref == "" {
		hash, name, ok := remoteDefaultHead(ctx, repo, auth)
		if ok {
			return e.checkoutHash(repo, hash, name)
		}
		return currentHead(repo)
	}

	hash, err := resolveRef(repo, ref)
	if err != nil {
		return "", err
	}
	return e.checkoutHash(repo, hash, ref)
}

func (e *executorImpl) checkoutHash(repo *gogit.Repository, hash plumbing.Hash, ref string) (string, error) {
	wt, err := repo.Worktree()
	if err != nil {
		return "", fmt.Errorf("git checkout: worktree: %w", err)
	}
	if err := wt.Checkout(&gogit.CheckoutOptions{Hash: hash, Force: e.cfg.Force}); err != nil {
		return "", fmt.Errorf("git checkout: checkout %q: %w", ref, err)
	}
	return hash.String(), nil
}

func remoteDefaultHead(ctx context.Context, repo *gogit.Repository, auth transport.AuthMethod) (plumbing.Hash, string, bool) {
	revisions := []plumbing.Revision{
		plumbing.Revision(plumbing.NewRemoteHEADReferenceName(remoteName)),
		plumbing.Revision(remoteName + "/HEAD"),
	}
	for _, revision := range revisions {
		hash, err := repo.ResolveRevision(revision)
		if err == nil && hash != nil {
			return *hash, string(revision), true
		}
	}

	remote, err := repo.Remote(remoteName)
	if err == nil {
		refs, err := remote.ListContext(ctx, &gogit.ListOptions{Auth: auth})
		if err == nil {
			for _, ref := range refs {
				if ref.Name() == plumbing.HEAD && !ref.Hash().IsZero() {
					return ref.Hash(), string(plumbing.HEAD), true
				}
			}
		}
	}
	return plumbing.ZeroHash, "", false
}

func resolveRef(repo *gogit.Repository, ref string) (plumbing.Hash, error) {
	if plumbing.IsHash(ref) {
		hash := plumbing.NewHash(ref)
		if _, err := repo.CommitObject(hash); err != nil {
			return plumbing.ZeroHash, fmt.Errorf("git checkout: resolve %q: %w", ref, err)
		}
		return hash, nil
	}

	revisions := []plumbing.Revision{plumbing.Revision(ref)}
	if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok && isShortRefName(branch) {
		// The full name of a branch, which webhooks of Git hosts send, also
		// resolves to the fetched remote branch.
		revisions = []plumbing.Revision{
			plumbing.Revision("refs/remotes/" + remoteName + "/" + branch),
			plumbing.Revision(ref),
		}
	} else if isShortRefName(ref) {
		// A branch name resolves to the fetched remote branch. The local
		// branch a clone created is never updated by a fetch, so it can be
		// behind. Tags keep precedence over branches, as in git.
		revisions = []plumbing.Revision{
			plumbing.Revision("refs/tags/" + ref),
			plumbing.Revision("refs/remotes/" + remoteName + "/" + ref),
			plumbing.Revision(ref),
		}
	}
	if len(revisions) > 1 && followsRemoteBranch(repo, strings.TrimPrefix(ref, "refs/heads/")) {
		// The local branch would only be reached once the remote has dropped
		// its own. No fetch updates it, so it would select an old commit.
		revisions = revisions[:len(revisions)-1]
	}
	for _, revision := range revisions {
		hash, err := repo.ResolveRevision(revision)
		if err == nil && hash != nil {
			return *hash, nil
		}
	}
	return plumbing.ZeroHash, fmt.Errorf("git checkout: ref %q not found", ref)
}

// followsRemoteBranch reports whether name is a local branch set up to follow
// the branch of the same name on the remote, as the one a clone creates.
func followsRemoteBranch(repo *gogit.Repository, name string) bool {
	branch, err := repo.Branch(name)
	return err == nil && branch.Remote == remoteName && branch.Merge == plumbing.NewBranchReferenceName(name)
}

// isShortRefName reports whether ref may be the short name of a branch or
// tag, rather than HEAD, a full ref such as refs/heads/main, or a revision
// expression such as main~1.
func isShortRefName(ref string) bool {
	if ref == "HEAD" || strings.HasSuffix(ref, "_HEAD") || strings.HasPrefix(ref, "refs/") {
		return false
	}
	return !strings.ContainsAny(ref, "~^:?*[\\ ") && !strings.Contains(ref, "@{")
}

func currentHead(repo *gogit.Repository) (string, error) {
	ref, err := repo.Head()
	if err != nil {
		return "", fmt.Errorf("git checkout: head: %w", err)
	}
	return ref.Hash().String(), nil
}

func headHash(repo *gogit.Repository) string {
	ref, err := repo.Head()
	if err != nil {
		return ""
	}
	return ref.Hash().String()
}

func ensureCloneTarget(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("git checkout: stat target: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("git checkout: target path exists and is not a directory")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("git checkout: read target directory: %w", err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("git checkout: target directory is not a git repository and is not empty")
	}
	return nil
}

// auth returns how the step signs in to the repository. A request it makes
// to ssh-agent ends when ctx does.
func (e *executorImpl) auth(ctx context.Context) (transport.AuthMethod, error) {
	if e.cfg.SSHKeyPath != "" {
		signer, err := sshconn.KeyFileSigner(ctx, e.resolvePath(e.cfg.SSHKeyPath), e.cfg.SSHPassphrase)
		if err != nil {
			return nil, fmt.Errorf("git checkout: load ssh key: %w", err)
		}
		// No host key callback: go-git's transport checks known_hosts.
		return &gitssh.PublicKeys{User: e.sshUser(), Signer: signer}, nil
	}
	if e.cfg.Token != "" {
		return &githttp.BasicAuth{Username: "git", Password: e.cfg.Token}, nil
	}
	if e.cfg.Password != "" {
		username := e.cfg.Username
		if username == "" {
			username = "git"
		}
		return &githttp.BasicAuth{Username: username, Password: e.cfg.Password}, nil
	}
	return nil, nil
}

// sshUser returns the user for SSH key authentication: with.username, then
// the user in the repository URL, then git.
func (e *executorImpl) sshUser() string {
	if e.cfg.Username != "" {
		return e.cfg.Username
	}
	endpoint, err := transport.NewEndpoint(strings.TrimSpace(e.cfg.Repository))
	if err == nil && endpoint.User != "" {
		return endpoint.User
	}
	return "git"
}

func (e *executorImpl) resolvePath(path string) string {
	path = strings.TrimSpace(path)
	if filepath.IsAbs(path) || e.workDir == "" {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(e.workDir, path))
}

func (e *executorImpl) writeJSON(value any) error {
	e.mu.Lock()
	out := e.stdout
	e.mu.Unlock()
	data, err := jsonutil.MarshalUnescaped(value)
	if err != nil {
		return err
	}
	_, err = out.Write(append(data, '\n'))
	return err
}
