// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package fileutil

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withoutHardLinks makes the package act as on a file system without hard
// links, and without a rename that keeps an existing target when rename is
// false. A test that calls it must not run in parallel.
func withoutHardLinks(t *testing.T, rename bool) {
	t.Helper()
	link, renameNoReplace := linkFileOp, renameNoReplaceOp
	t.Cleanup(func() { linkFileOp, renameNoReplaceOp = link, renameNoReplace })
	linkFileOp = func(source, target string) error {
		// FAT on Linux gives EPERM, and other file systems ENOTSUP.
		return &os.LinkError{Op: "link", Old: source, New: target, Err: syscall.EPERM}
	}
	if !rename {
		renameNoReplaceOp = func(source, target string) error {
			return &os.LinkError{Op: "rename", Old: source, New: target, Err: syscall.EINVAL}
		}
	}
}

// Storage without hard links, as an SMB share, keeps the promise of an
// exclusive write: one of several writers succeeds, and each other one finds
// the complete file of that one at once.
func TestWriteFileAtomicExclusiveWithoutHardLinks(t *testing.T) {
	for name, rename := range map[string]bool{"RenameNoReplace": true, "Claim": false} {
		t.Run(name, func(t *testing.T) {
			withoutHardLinks(t, rename)
			for range 20 {
				dir := t.TempDir()
				path := filepath.Join(dir, "key")
				errs, found := make([]error, 8), make([]string, 8)
				var wg sync.WaitGroup
				for i := range errs {
					wg.Go(func() {
						errs[i] = WriteFileAtomicExclusive(path, fmt.Appendf(nil, "writer %d", i), 0o600)
						data, _ := os.ReadFile(path)
						found[i] = string(data)
					})
				}
				wg.Wait()

				var winners []string
				for i, err := range errs {
					if err == nil {
						winners = append(winners, fmt.Sprintf("writer %d", i))
						continue
					}
					require.ErrorIs(t, err, fs.ErrExist)
				}
				require.Len(t, winners, 1)
				for _, data := range found {
					require.Equal(t, winners[0], data)
				}
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				require.Len(t, entries, 1, "no staged file or claim stays behind")
			}
		})
	}
}

// A process that died while it held the claim leaves it. The write then fails
// and names the claim. It does not look like a file that exists, which a caller
// would go on to read.
func TestWriteFileAtomicExclusiveAbandonedClaim(t *testing.T) {
	withoutHardLinks(t, false)
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "key")
		claim := path + ".tmp.claim"
		require.NoError(t, os.WriteFile(claim, nil, 0o600))

		err := WriteFileAtomicExclusive(path, []byte("new"), 0o600)
		require.ErrorContains(t, err, claim)
		require.NotErrorIs(t, err, fs.ErrExist)
		require.NoFileExists(t, path)

		require.NoError(t, os.Remove(claim))
		require.NoError(t, WriteFileAtomicExclusive(path, []byte("new"), 0o600))
		assert.NoFileExists(t, claim)
	})
}
