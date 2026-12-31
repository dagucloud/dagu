// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// errWindowsPath fails a wait for a path written for Windows on another
// system, where it cannot exist.
var errWindowsPath = fmt.Errorf("wait_for: names a path of Windows, and this host runs %s; run the step on Windows", goruntime.GOOS)

// pathStats looks at the paths of all file conditions of the process.
var pathStats = newStatCalls(func(path string) error {
	_, err := os.Stat(path)
	return err
})

// fileCondition is met once a file or a folder exists at its path.
type fileCondition struct {
	stats *statCalls
	// shown is the path with its references and ~ replaced, which the wait
	// names. path is the one to look at, which is below the working
	// directory of the step when shown is relative.
	shown, path string
}

// newFileCondition returns the condition of the path of a file. ~ is the
// home folder of the user that runs Dagu, and a relative path starts at the
// working directory of the step.
func newFileCondition(ctx context.Context, path string) (fileCondition, error) {
	if goruntime.GOOS != "windows" && ir.IsWindowsPath(path) {
		return fileCondition{}, errWindowsPath
	}
	// Neither the home folder nor the working directory is joined with a
	// clean, so that the system resolves .. after a symbolic link and a / at
	// the end, as it does for the command of the step.
	sep := string(filepath.Separator)
	if strings.HasPrefix(path, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return fileCondition{}, fmt.Errorf("wait_for: cannot find the home folder: %w", err)
		}
		path = strings.TrimSuffix(home, sep) + path[1:]
	}
	full := path
	if strings.HasPrefix(path, ".") {
		full = strings.TrimSuffix(GetEnv(ctx).WorkingDir, sep) + sep + path
	}
	pathStats.hold(full)
	return fileCondition{stats: pathStats, shown: path, path: full}, nil
}

func (c fileCondition) target() ir.StepWait {
	return ir.StepWait{Kind: ir.WaitFile, Target: c.shown}
}

// check looks once. A path that Dagu may not look at fails the step. Any
// other error than a missing path is a failed check, as of a network drive
// that is gone.
func (c fileCondition) check(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, waitCheckTimeout, errNoAnswer)
	defer cancel()
	err := c.stats.stat(ctx, c.path)
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, errNoAnswer):
		return errNoAnswer.Error(), nil
	case fileutil.IsAbsent(err):
		return "does not exist", nil
	case errors.Is(err, fs.ErrPermission):
		return "", fmt.Errorf("wait_for: Dagu is not allowed to look at %s: %w", c.shown, withoutPath(err))
	}
	return withoutPath(err).Error(), nil
}

func (c fileCondition) close() {
	c.stats.release(c.path)
}

// withoutPath returns the error of the system in err, without the path,
// which the condition names already.
func withoutPath(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}
	return err
}

// statCalls looks at paths for the conditions that hold them. A system that
// does not answer, as for a network drive that is gone, can block a look for
// good, and nothing cancels it. So a path has one look at a time, whatever
// the number of conditions that hold it, and the answer of a look that a
// check gave up on counts for the next check.
type statCalls struct {
	look  func(path string) error
	mu    sync.Mutex
	paths map[string]*heldPath
}

// heldPath is a path that conditions hold, or that a look still blocks on.
type heldPath struct {
	// holders is the number of conditions that hold the path.
	holders int
	// call is the look in progress, or the one whose answer no check has
	// taken yet, or nil.
	call *statCall
}

// statCall is one look at a path. err is its answer once done is closed.
type statCall struct {
	done chan struct{}
	err  error
}

func newStatCalls(look func(path string) error) *statCalls {
	return &statCalls{look: look, paths: map[string]*heldPath{}}
}

// hold keeps the answers of the looks at path until a check takes them.
func (s *statCalls) hold(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.paths[path]
	if held == nil {
		held = &heldPath{}
		s.paths[path] = held
	}
	held.holders++
}

// release undoes one hold. A look still in progress then ends unwatched.
func (s *statCalls) release(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.paths[path]
	held.holders--
	if held.holders == 0 && (held.call == nil || held.call.answered()) {
		delete(s.paths, path)
	}
}

// stat returns the answer of a look at the held path, which starts unless one
// is in progress or has an answer that no check has taken, or the cause of
// ctx when ctx ends first.
func (s *statCalls) stat(ctx context.Context, path string) error {
	s.mu.Lock()
	held := s.paths[path]
	call := held.call
	if call == nil {
		call = &statCall{done: make(chan struct{})}
		held.call = call
		go s.run(path, held, call)
	}
	s.mu.Unlock()

	select {
	case <-call.done:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	s.mu.Lock()
	if held.call == call {
		held.call = nil
	}
	s.mu.Unlock()
	return call.err
}

// run makes the look of call without the lock, since the system may never
// answer.
func (s *statCalls) run(path string, held *heldPath, call *statCall) {
	err := s.look(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	call.err = err
	close(call.done)
	if held.holders == 0 {
		delete(s.paths, path)
	}
}

func (c *statCall) answered() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}
