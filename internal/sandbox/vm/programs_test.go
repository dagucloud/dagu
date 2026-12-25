// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// TestKernelDigest checks that this build names the digest of the guest
// kernel that CI publishes.
func TestKernelDigest(t *testing.T) {
	digest, err := kernelDigest()
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{64}$`, digest)
}

// TestVerifyPrograms checks that Verify accepts only the programs whose
// digests the build pins, beside the executable.
func TestVerifyPrograms(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "dagu")
	p := ProgramsBeside(exe)
	assert.Equal(t, filepath.Join(filepath.Dir(exe), sandbox.ProgramsDir), p.Dir)
	require.NoError(t, os.MkdirAll(p.Dir, 0o700))
	digests := map[string]string{}
	for _, path := range []string{p.Helper(), p.Kernel(), p.Initrd()} {
		require.NoError(t, os.WriteFile(path, []byte(path), 0o600))
		sum := sha256.Sum256([]byte(path))
		digests[path] = hex.EncodeToString(sum[:])
	}
	t.Run("unpinned", func(t *testing.T) {
		pinDigests(t, "", digests[p.Kernel()], "")
		assert.ErrorContains(t, p.Verify(), "this build of dagu does not pin the digests")
	})
	t.Run("pinned", func(t *testing.T) {
		pinDigests(t, digests[p.Helper()], digests[p.Kernel()], digests[p.Initrd()])
		assert.NoError(t, p.Verify())
	})
	t.Run("replaced after open", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows refuses to replace a file that is open")
		}
		pinDigests(t, digests[p.Helper()], digests[p.Kernel()], digests[p.Initrd()])
		o, err := p.Open()
		require.NoError(t, err)
		defer o.Close()
		next := p.Kernel() + ".next"
		require.NoError(t, os.WriteFile(next, []byte("another kernel"), 0o600))
		require.NoError(t, os.Rename(next, p.Kernel()))
		assert.NoError(t, o.Verify(), "the opened programs are checked as they were opened")
		assert.ErrorContains(t, p.Verify(), p.Kernel()+" has the digest")
	})
	t.Run("changed", func(t *testing.T) {
		pinDigests(t, digests[p.Helper()], digests[p.Kernel()], digests[p.Initrd()])
		require.NoError(t, os.WriteFile(p.Kernel(), []byte("another kernel"), 0o600))
		assert.ErrorContains(t, p.Verify(), p.Kernel()+" has the digest")
	})
	t.Run("missing", func(t *testing.T) {
		pinDigests(t, digests[p.Helper()], digests[p.Kernel()], digests[p.Initrd()])
		require.NoError(t, os.Remove(p.Helper()))
		assert.ErrorContains(t, p.Verify(), p.Helper()+" is missing")
	})
}

// pinDigests makes this build pin the digests of the helper, the kernel,
// and the RAM disk until the test ends.
func pinDigests(t *testing.T, helper, kernel, initrd string) {
	t.Helper()
	saved := []string{helperSHA256, kernelSums, initrdSHA256}
	t.Cleanup(func() { helperSHA256, kernelSums, initrdSHA256 = saved[0], saved[1], saved[2] })
	helperSHA256, kernelSums, initrdSHA256 = helper, kernel+"  kernel\n", initrd
}
