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

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// errWindowsPath fails a wait for a path written for Windows on another
// system, where it cannot exist.
var errWindowsPath = fmt.Errorf("wait_for: names a path of Windows, and this host runs %s; run the step on Windows", goruntime.GOOS)

// fileCondition is met once a file or a folder exists at its path. A system
// that does not answer, as for a network drive that is gone, can block a look
// for good, and nothing cancels it. So the condition has one look at a time,
// and a check that gives up on it leaves its answer to the next check.
type fileCondition struct {
	// shown is the path with its references and ~ replaced, which the wait
	// names. path is the one to look at, which is below the working
	// directory of the step when shown is relative.
	shown, path string
	look        func(path string) error
	// answer gets the answer of the look in progress, or is nil when none
	// runs. The checks of one wait run one after another, so it needs no lock.
	answer chan error
}

// newFileCondition returns the condition of the path of a file. ~ is the
// home folder of the user that runs Dagu, and a relative path starts at the
// working directory of the step.
func newFileCondition(ctx context.Context, path string) (*fileCondition, error) {
	if goruntime.GOOS != "windows" && ir.IsWindowsPath(path) {
		return nil, errWindowsPath
	}
	// Neither the home folder nor the working directory is joined with a
	// clean, so that the system resolves .. after a symbolic link and a / at
	// the end, as it does for the command of the step.
	if strings.HasPrefix(path, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("wait_for: cannot find the home folder: %w", err)
		}
		path = home + path[1:]
	}
	full := path
	if strings.HasPrefix(path, ".") {
		full = GetEnv(ctx).WorkingDir + string(filepath.Separator) + path
	}
	return &fileCondition{shown: path, path: full, look: statPath}, nil
}

func statPath(path string) error {
	_, err := os.Stat(path)
	return err
}

func (c *fileCondition) target() ir.StepWait {
	return ir.StepWait{Kind: ir.WaitFile, Target: c.shown}
}

// check takes the answer of the look in progress, or starts a look when none
// runs. A path that Dagu may not look at fails the step. Any other error than
// a missing path is a failed check, as of a network drive that is gone.
func (c *fileCondition) check(ctx context.Context) (string, error) {
	if c.answer == nil {
		answer := make(chan error, 1)
		go func() { answer <- c.look(c.path) }()
		c.answer = answer
	}
	ctx, cancel := context.WithTimeoutCause(ctx, waitCheckTimeout, errNoAnswer)
	defer cancel()
	var err error
	select {
	case err = <-c.answer:
		c.answer = nil
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	switch {
	case err == nil:
		return "", nil
	case fileutil.IsAbsent(err):
		return "does not exist", nil
	case errors.Is(err, fs.ErrPermission):
		return "", fmt.Errorf("wait_for: Dagu is not allowed to look at %s: %w", c.shown, withoutPath(err))
	}
	return withoutPath(err).Error(), nil
}

// withoutPath returns the error of the system in err, without the path,
// which the condition names already.
func withoutPath(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}
	return err
}
