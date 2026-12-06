// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package untrusted

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestStepShareReadOnlyCopyNonIsolated(t *testing.T) {
	t.Parallel()

	src := filepath.Join(t.TempDir(), "payload")
	got, err := (&Step{name: "verify"}).ShareReadOnlyCopy("webhook-payload", src)
	require.NoError(t, err)
	assert.Equal(t, src, got)
}

func TestIsolationShareReadOnlyCopy(t *testing.T) {
	t.Parallel()

	newTestIso := func(t *testing.T) (*isolation, string, string) {
		t.Helper()
		privDir := t.TempDir()
		require.NoError(t, os.Chmod(privDir, 0o711))
		workDir := t.TempDir()
		return &isolation{
			step:       "webhook-step",
			uid:        uint32(os.Geteuid()), //nolint:gosec // Test process UID fits in uint32.
			gid:        uint32(os.Getegid()), //nolint:gosec // Test process GID fits in uint32.
			workerUID:  os.Geteuid(),
			workerGID:  os.Getegid(),
			workDir:    workDir,
			privateDir: privDir,
		}, privDir, workDir
	}

	t.Run("CopiesPayloadsAndSetsReadOnlyMode", func(t *testing.T) {
		t.Parallel()

		cases := map[string][]byte{
			"empty":        {},
			"json":         []byte(`{"event":"push","ok":true}`),
			"binary-large": append(bytes.Repeat([]byte("A\x00B"), 90_000), '\n'),
		}
		for name, payload := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				iso, privDir, _ := newTestIso(t)

				srcDir := t.TempDir()
				require.NoError(t, os.Chmod(srcDir, 0o700))
				src := filepath.Join(srcDir, "payload")
				require.NoError(t, os.WriteFile(src, payload, 0o600))

				dst, err := iso.shareReadOnlyCopy("webhook-payload", src)
				require.NoError(t, err)
				assert.Equal(t, filepath.Join(privDir, "webhook-payload"), dst)

				got, err := os.ReadFile(dst) // #nosec G304 -- path returned by shareReadOnlyCopy in test temp dir.
				require.NoError(t, err)
				assert.Equal(t, payload, got)

				dstInfo, err := os.Lstat(dst)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o440), dstInfo.Mode().Perm())

				srcInfo, err := os.Lstat(src)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o600), srcInfo.Mode().Perm())
			})
		}
	})

	t.Run("RejectsUnsafeNamesAndNonRegularSources", func(t *testing.T) {
		t.Parallel()

		iso, _, workDir := newTestIso(t)
		reg := filepath.Join(t.TempDir(), "payload")
		require.NoError(t, os.WriteFile(reg, []byte("ok"), 0o600))

		for _, badName := range []string{"", ".", "..", "../escape", "sub/file", `sub\file`} {
			_, err := iso.shareReadOnlyCopy(badName, reg)
			require.Error(t, err, "name %q", badName)
		}

		outsideLink := filepath.Join(t.TempDir(), "payload.link")
		require.NoError(t, os.Symlink(reg, outsideLink))
		_, err := iso.shareReadOnlyCopy("link-out", outsideLink)
		require.Error(t, err)

		workSub := filepath.Join(workDir, "sub")
		require.NoError(t, os.Symlink(filepath.Dir(reg), workSub))
		_, err = iso.shareReadOnlyCopy("link-in-work", filepath.Join(workSub, "payload"))
		require.Error(t, err)

		fifo := filepath.Join(t.TempDir(), "fifo")
		require.NoError(t, unix.Mkfifo(fifo, 0o600))
		_, err = iso.shareReadOnlyCopy("fifo-copy", fifo)
		require.Error(t, err)

		iso.ended.Store(true)
		_, err = iso.shareReadOnlyCopy("after-end", reg)
		require.ErrorIs(t, err, ErrRunAborted)
	})
}

func TestIsolatedStepReadsWebhookPayloadFile(t *testing.T) {
	requireIsolation(t)

	ctx := context.Background()
	workDir := testWorkDir(t)

	// Mimic webhookPayload(): 0700 directory and 0600 file owned by worker user,
	// with a payload large enough (>128 KiB) to exceed one Linux env entry.
	srcDir, err := os.MkdirTemp("", "dagu-webhook-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(srcDir) })
	require.NoError(t, os.Chmod(srcDir, 0o700))

	payload := strings.Repeat("webhook-chunk-", 12_000)
	srcFile := filepath.Join(srcDir, "payload")
	require.NoError(t, os.WriteFile(srcFile, []byte(payload), 0o600))

	step, err := beginStep(t, ctx, testRequest(t, workDir, workDir))
	require.NoError(t, err)
	require.True(t, step.Isolated())

	copied, err := step.ShareReadOnlyCopy("webhook-payload", srcFile)
	require.NoError(t, err)
	assert.NotEqual(t, srcFile, copied)

	script := strings.Join([]string{
		fmt.Sprintf(`cat %q >/dev/null 2>&1 && echo orig:allowed || echo orig:denied`, srcFile),
		`wc -c < "$WEBHOOK_PAYLOAD_FILE" | tr -d ' '`,
		`(printf x >> "$WEBHOOK_PAYLOAD_FILE") 2>/dev/null && echo write:allowed || echo write:denied`,
		`chmod 600 "$WEBHOOK_PAYLOAD_FILE" 2>/dev/null && echo chmod:allowed || echo chmod:denied`,
		`head -c 28 "$WEBHOOK_PAYLOAD_FILE"; echo`,
	}, "\n")
	out := runAs(t, WithStep(ctx, step), workDir, script, "WEBHOOK_PAYLOAD_FILE="+copied)
	assert.Contains(t, out, "orig:denied\n")
	assert.Contains(t, out, strconv.Itoa(len(payload))+"\n")
	assert.Contains(t, out, "write:denied\n")
	assert.Contains(t, out, "chmod:denied\n")
	assert.Contains(t, out, payload[:28]+"\n")

	require.NoError(t, step.End(ctx))
	assert.NoFileExists(t, copied, "shared payload copy is removed when the step ends")
	gotOrig, err := os.ReadFile(srcFile) // #nosec G304 -- test temp path created above.
	require.NoError(t, err)
	assert.Equal(t, payload, string(gotOrig), "worker payload file remains intact")
}
