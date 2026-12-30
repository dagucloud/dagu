// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two people read a script and save it: the second save is refused and
// leaves the first in place.
func TestFilesSecondSaveRefused(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	var created api.PutFileResponse
	server.Client().Put(fileContentURL("scripts/load.sh", ""), api.PutFileRequest{Content: ""}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &created)
	assert.Equal(t, api.PutFileResponse{Created: true, Hash: sha("")}, created)

	var read api.FileContentResponse
	server.Client().Get(fileContentURL("scripts/load.sh", "")).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &read)
	assert.Equal(t, api.FileContentResponse{Content: new(""), Hash: created.Hash, Size: 0}, read)
	var listed api.FileListResponse
	server.Client().Get("/api/v1/files?path=scripts").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &listed)
	assert.Equal(t, []api.FileEntry{{Name: "load.sh", Type: api.FileEntryTypeFile, Size: new(int64(0))}}, listed.Entries)

	first := api.PutFileRequest{Content: "#!/bin/sh\necho first\n", Hash: &read.Hash}
	server.Client().Put(fileContentURL("scripts/load.sh", ""), first).ExpectStatus(http.StatusOK).Send(t)
	second := api.PutFileRequest{Content: "#!/bin/sh\necho second\n", Hash: &read.Hash}
	server.Client().Put(fileContentURL("scripts/load.sh", ""), second).ExpectStatus(http.StatusConflict).Send(t)
	server.Client().Delete(fileContentURL("scripts/load.sh", read.Hash)).ExpectStatus(http.StatusConflict).Send(t)

	assert.Equal(t, first.Content, readDAGsDirFile(t, server, "scripts/load.sh"))
}

func TestFilesRefusedPaths(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	dir := server.Config.Paths.DAGsDir
	writeDAGsDirFile(t, server, ".env", "TOKEN=secret")
	writeDAGsDirFile(t, server, ".gitignore", "out.csv\n")
	writeDAGsDirFile(t, server, "out.csv", "a,b\n")
	writeDAGsDirFile(t, server, "wiki/page.md", "# Page\n")
	writeDAGsDirFile(t, server, "scripts/load.sh", "#!/bin/sh\n")
	writeDAGsDirFile(t, server, "real.yaml", "steps:\n  - run: echo real\n")
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.sh"), []byte("secret"), 0o600))
	linked := os.Symlink(outside, filepath.Join(dir, "linked")) == nil

	refused := []string{"../outside.sh", ".env", "wiki/page.md", "scripts"}
	if linked {
		// A link to a DAG is refused before the DAG requests see it.
		require.NoError(t, os.Symlink("real.yaml", filepath.Join(dir, "alias.yaml")))
		refused = append(refused, "linked/secret.sh", "alias.yaml")
	}
	if fileutil.IsCaseInsensitiveFS(filepath.Join(dir, "real.yaml")) {
		// Another spelling of a file would reach it by another lock, and of
		// a DAG, past the DAG requests.
		refused = append(refused, "Scripts/load.sh", "REAL.yaml")
	}
	for _, rel := range refused {
		server.Client().Get(fileContentURL(rel, "")).ExpectStatus(http.StatusBadRequest).Send(t)
		server.Client().Put(fileContentURL(rel, ""), api.PutFileRequest{Content: "changed"}).
			ExpectStatus(http.StatusBadRequest).Send(t)
		server.Client().Delete(fileContentURL(rel, sha("secret"))).ExpectStatus(http.StatusBadRequest).Send(t)
	}
	assert.Equal(t, "TOKEN=secret", readDAGsDirFile(t, server, ".env"))
	assert.Equal(t, "steps:\n  - run: echo real\n", readDAGsDirFile(t, server, "real.yaml"))

	var listed api.FileListResponse
	server.Client().Get("/api/v1/files").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &listed)
	names := map[string]api.FileEntry{}
	for _, entry := range listed.Entries {
		names[entry.Name] = entry
	}
	assert.NotContains(t, names, ".env")
	assert.NotContains(t, names, "linked")
	assert.True(t, names["out.csv"].Ignored)
	assert.False(t, names[".gitignore"].Ignored)
	assert.Equal(t, api.FileEntryTypeDir, names["wiki"].Type)
}

// A file that Dagu loads as a DAG is checked, saved, and deleted as a DAG.
func TestFilesDAG(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	server.Client().Put(fileContentURL("etl.yaml", ""), api.PutFileRequest{Content: "steps: [\n"}).
		ExpectStatus(http.StatusBadRequest).Send(t)
	assert.NoFileExists(t, filepath.Join(server.Config.Paths.DAGsDir, "etl.yaml"))

	spec := "steps:\n  - run: echo one\n"
	server.Client().Put(fileContentURL("etl.yaml", ""), api.PutFileRequest{Content: spec}).
		ExpectStatus(http.StatusOK).Send(t)
	var read api.FileContentResponse
	server.Client().Get(fileContentURL("etl.yaml", "")).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &read)
	assert.Equal(t, new("etl"), read.Dag)

	server.Client().Put(fileContentURL("etl.yaml", ""), api.PutFileRequest{Content: spec}).
		ExpectStatus(http.StatusConflict).Send(t)
	server.Client().Put(fileContentURL("etl.yaml", ""), api.PutFileRequest{Content: "steps: [\n", Hash: &read.Hash}).
		ExpectStatus(http.StatusBadRequest).Send(t)
	assert.Equal(t, spec, readDAGsDirFile(t, server, "etl.yaml"))

	server.Client().Delete(fileContentURL("etl.yaml", "")).ExpectStatus(http.StatusConflict).Send(t)
	server.Client().Delete(fileContentURL("etl.yaml", read.Hash)).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Get("/api/v1/dags/etl/spec").ExpectStatus(http.StatusNotFound).Send(t)
}

// A server whose Git sync only pulls refuses writes and still returns text.
func TestFilesPullOnlySync(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.GitSync.Enabled = true
		cfg.GitSync.PushEnabled = false
	}))
	writeDAGsDirFile(t, server, "load.sh", "#!/bin/sh\n")

	server.Client().Get(fileContentURL("load.sh", "")).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Put(fileContentURL("load.sh", ""), api.PutFileRequest{Content: "", Hash: new(sha("#!/bin/sh\n"))}).
		ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Delete(fileContentURL("load.sh", sha("#!/bin/sh\n"))).ExpectStatus(http.StatusForbidden).Send(t)
	assert.Equal(t, "#!/bin/sh\n", readDAGsDirFile(t, server, "load.sh"))
}

// A viewer sees the names of the files, and not their text.
func TestFilesViewer(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	viewer := createAPIKeyForRole(t, server, getAdminToken(t, server), "viewer", api.UserRoleViewer)
	writeDAGsDirFile(t, server, "load.sh", "#!/bin/sh\n")

	server.Client().Get("/api/v1/files").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get(fileContentURL("load.sh", "")).WithBearerToken(viewer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Put(fileContentURL("new.sh", ""), api.PutFileRequest{Content: ""}).
		WithBearerToken(viewer).ExpectStatus(http.StatusForbidden).Send(t)
	assert.NoFileExists(t, filepath.Join(server.Config.Paths.DAGsDir, "new.sh"))
}

func TestFilesNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)

	server.Client().Put(fileContentURL("load.sh", "")+"&namespace=infra", api.PutFileRequest{Content: "infra"}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)

	paths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(paths.DAGsDir, "load.sh"))
	require.NoError(t, err)
	assert.Equal(t, "infra", string(data))
	assert.NoFileExists(t, filepath.Join(server.Config.Paths.DAGsDir, "load.sh"))
}

// fileContentURL returns the address of the file at rel, with hash when it
// is set.
func fileContentURL(rel, hash string) string {
	query := url.Values{"path": {rel}}
	if hash != "" {
		query.Set("hash", hash)
	}
	return "/api/v1/files/content?" + query.Encode()
}

func writeDAGsDirFile(t *testing.T, server test.Server, rel, content string) {
	t.Helper()
	path := filepath.Join(server.Config.Paths.DAGsDir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func readDAGsDirFile(t *testing.T, server test.Server, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(server.Config.Paths.DAGsDir, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return string(data)
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
