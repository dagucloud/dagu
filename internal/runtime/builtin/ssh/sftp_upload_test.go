// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ssh

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUploadFileReplacesExistingFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		wrap func(sftp.FileCmder) sftp.FileCmder
	}{
		{name: "ServerReplaces"},
		{
			// The server announces posix-rename but handles it as a plain
			// rename, which refuses to overwrite.
			name: "ServerRefusesToOverwrite",
			wrap: func(next sftp.FileCmder) sftp.FileCmder {
				return renameHook{next: next}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := newMemSFTPClient(t, tt.wrap)
			writeRemote(t, client, "/data/report.csv", "old")

			require.NoError(t, uploadReport(t, client, "/data/report.csv"))

			assert.Equal(t, "new", readRemote(t, client, "/data/report.csv"))
			assert.Equal(t, []string{"report.csv"}, remoteNames(t, client, "/data"))
		})
	}
}

// When the uploaded file cannot take its final name, the file that was there
// before stays.
func TestUploadFileFailedRenameKeepsExistingFile(t *testing.T) {
	t.Parallel()

	client := newMemSFTPClient(t, func(next sftp.FileCmder) sftp.FileCmder {
		return renameHook{next: next, refuse: func(from, to string) bool {
			return to == "/data/report.csv" && strings.Contains(from, ".dagu-tmp-")
		}}
	})
	writeRemote(t, client, "/data/report.csv", "old")

	require.ErrorContains(t, uploadReport(t, client, "/data/report.csv"), "failed to rename temp file")

	assert.Equal(t, "old", readRemote(t, client, "/data/report.csv"))
	assert.Equal(t, []string{"report.csv"}, remoteNames(t, client, "/data"))
}

func TestUploadFileKeepsDirectoryAtDestination(t *testing.T) {
	t.Parallel()

	client := newMemSFTPClient(t, nil)
	require.NoError(t, client.MkdirAll("/data/incoming"))

	require.ErrorContains(t, uploadReport(t, client, "/data/incoming"), "/data/incoming is a directory")

	info, err := client.Stat("/data/incoming")
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.Equal(t, []string{"incoming"}, remoteNames(t, client, "/data"))
}

// A directory can appear at the destination while the upload runs, after the
// first check.
func TestReplaceRemoteFileKeepsDirectory(t *testing.T) {
	t.Parallel()

	client := newMemSFTPClient(t, func(next sftp.FileCmder) sftp.FileCmder {
		return renameHook{next: next}
	})
	writeRemote(t, client, "/data/report.tmp", "new")
	require.NoError(t, client.MkdirAll("/data/report.csv"))

	err := replaceRemoteFile(client, "/data/report.tmp", "/data/report.csv", "/data/report.old")
	require.ErrorContains(t, err, "/data/report.csv is a directory")

	info, err := client.Stat("/data/report.csv")
	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

// renameHook refuses the renames that refuse selects. It has no PosixRename
// method, so the server handles that extension as a plain rename.
type renameHook struct {
	next   sftp.FileCmder
	refuse func(from, to string) bool
}

func (h renameHook) Filecmd(r *sftp.Request) error {
	if r.Method == "Rename" && h.refuse != nil && h.refuse(r.Filepath, r.Target) {
		return errors.New("rename refused")
	}
	return h.next.Filecmd(r)
}

// newMemSFTPClient returns a client of an SFTP server that keeps its files in
// memory. wrap, if set, replaces the handler of its file commands.
func newMemSFTPClient(t *testing.T, wrap func(sftp.FileCmder) sftp.FileCmder) *sftp.Client {
	t.Helper()
	handlers := sftp.InMemHandler()
	if wrap != nil {
		handlers.FileCmd = wrap(handlers.FileCmd)
	}
	toServer, fromClient := io.Pipe()
	fromServer, toClient := io.Pipe()
	server := sftp.NewRequestServer(struct {
		io.Reader
		io.WriteCloser
	}{toServer, toClient}, handlers)
	go func() { _ = server.Serve() }()
	client, err := sftp.NewClientPipe(fromServer, fromClient)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = toClient.Close()
		_ = client.Close()
	})
	return client
}

// uploadReport uploads a local file with the content "new" to remotePath.
func uploadReport(t *testing.T, client *sftp.Client, remotePath string) error {
	t.Helper()
	source := filepath.Join(t.TempDir(), "report.csv")
	require.NoError(t, os.WriteFile(source, []byte("new"), 0o600))
	exec := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
	return exec.uploadFile(t.Context(), client, source, remotePath)
}

func writeRemote(t *testing.T, client *sftp.Client, name, content string) {
	t.Helper()
	require.NoError(t, client.MkdirAll("/data"))
	file, err := client.Create(name)
	require.NoError(t, err)
	_, err = file.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func readRemote(t *testing.T, client *sftp.Client, name string) string {
	t.Helper()
	file, err := client.Open(name)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(file)
	require.NoError(t, err)
	return string(content)
}

func remoteNames(t *testing.T, client *sftp.Client, dir string) []string {
	t.Helper()
	entries, err := client.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
