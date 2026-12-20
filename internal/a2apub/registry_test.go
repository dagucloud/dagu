// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2apub

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fakeResolver(_ context.Context, name string) (*ir.DAG, error) {
	switch strings.TrimSuffix(name, ".yaml") {
	case "incident":
		return &ir.DAG{Name: "incident", Description: "Diagnose", Location: "/d/incident.yaml", ParamDefs: []ir.ParamDef{{Name: "PROMPT"}}}, nil
	case "other":
		return &ir.DAG{Name: "other", Location: "/d/other.yaml"}, nil
	case "twin":
		// Another file that declares the name of incident.
		return &ir.DAG{Name: "incident", Location: "/d/twin.yaml"}, nil
	case "ext":
		// A name that differs from incident only by a YAML extension.
		return &ir.DAG{Name: "incident.yml", Location: "/d/ext.yaml"}, nil
	case "upper":
		// A name that differs from incident only by letter case.
		return &ir.DAG{Name: "Incident", Location: "/d/upper.yaml"}, nil
	case "nosteps":
		// Its metadata names incident, but it fails full validation.
		return nil, errors.New("DAG has no steps")
	case "alias":
		// A link to incident.yaml, named after the link.
		return &ir.DAG{Name: "alias", Location: "/d/incident.yaml"}, nil
	}
	return nil, errors.New("not found")
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(path, old, old))
	return path
}

func problemIDs(res Result) []string {
	var ids []string
	for _, p := range res.Problems {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestRegistryValid(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "incident-diagnostics.yaml", "dag: incident\ntags: [ops, diag]\ntext_param: PROMPT\n")
	write(t, dir, "old.yaml", "dag: other\nname: Old\ndescription: D\nretired: true\n")
	write(t, dir, "README.md", "ignored")

	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	require.Empty(t, res.Problems)
	require.Len(t, res.Entries, 2)
	assert.False(t, res.Entries[0].StreamProgress, "omitted means off")

	e := res.Entries[0]
	assert.Equal(t, "incident-diagnostics", e.ID)
	assert.Equal(t, "incident", e.Name)
	assert.Equal(t, "Diagnose", e.Description)
	assert.Equal(t, []string{"ops", "diag"}, e.Tags)
	assert.Equal(t, "PROMPT", e.TextParam)
	assert.False(t, e.Retired)

	old := res.Entries[1]
	assert.Equal(t, "old", old.ID)
	assert.Equal(t, "Old", old.Name)
	assert.Equal(t, "D", old.Description)
	assert.True(t, old.Retired)
}

func TestRegistryMissingDirectory(t *testing.T) {
	res, err := New(filepath.Join(t.TempDir(), "absent"), fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Entries)
	assert.Empty(t, res.Problems)
}

func TestRegistryInvalidFiles(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"unknown":               "dag: incident\nextra: 1\n",
		"nodag":                 "name: x\n",
		"empty":                 "",
		"missingdag":            "dag: nope\n",
		"badparam":              "dag: other\ntext_param: PROMPT\n",
		"badtype":               "dag: incident\nretired: maybe\n",
		"badstream":             "dag: incident\nstream_progress: \"yes\"\n",
		"twodocs":               "dag: incident\n---\ndag: other\n",
		"dupkey":                "dag: incident\ndag: other\n",
		"bad id":                "dag: incident\n",
		"a.b":                   "dag: incident\n",
		strings.Repeat("x", 65): "dag: incident\n",
	}
	for name, content := range cases {
		write(t, dir, name+".yaml", content)
	}
	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Entries, "problems: %v", res.Problems)
	assert.Len(t, res.Problems, len(cases))
}

func TestIDBoundaries(t *testing.T) {
	require.NoError(t, ValidateID(strings.Repeat("a", 64)))
	require.Error(t, ValidateID(strings.Repeat("a", 65)))
	require.NoError(t, ValidateID("A_b-9"))
	for _, id := range []string{"", "a b", "a.b", "é", "a/b"} {
		require.Error(t, ValidateID(id), id)
	}

	dir := t.TempDir()
	write(t, dir, strings.Repeat("a", 64)+".yaml", "dag: incident\n")
	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Len(t, res.Entries, 1)
}

func TestDuplicatePublicationsAreAllRejected(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.yaml", "dag: incident\n")
	write(t, dir, "b.yaml", "dag: incident.yaml\nretired: true\n")
	write(t, dir, "c.yaml", "dag: other\n")
	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, problemIDs(res))
	require.Len(t, res.Entries, 1)
	assert.Equal(t, "c", res.Entries[0].ID)
}

func TestYMLExtensionIsAProblem(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.yml", "dag: incident\n")
	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Entries)
	assert.Equal(t, []string{"a"}, problemIDs(res))
}

func TestGet(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ok.yaml", "dag: incident\n")
	write(t, dir, "bad.yaml", "dag: nope\n")
	reg := New(dir, fakeResolver, nil)

	e, err := reg.Get(t.Context(), "ok")
	require.NoError(t, err)
	assert.Equal(t, "ok", e.ID)

	_, err = reg.Get(t.Context(), "bad")
	require.ErrorIs(t, err, ErrInvalid)

	_, err = reg.Get(t.Context(), "gone")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestFileChangesAndRemovalAreSeen(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, "a.yaml", "dag: incident\n")
	reg := New(dir, fakeResolver, nil)

	entries, err := reg.List(t.Context())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.False(t, entries[0].Retired)
	assert.Len(t, reg.cache, 1)

	// Same size, new mtime: the cache must refresh.
	require.NoError(t, os.WriteFile(path, []byte("dag: other\n"), 0o600))
	later := time.Now().Add(-30 * time.Minute)
	require.NoError(t, os.Chtimes(path, later, later))
	entries, err = reg.List(t.Context())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "other", entries[0].DAG)

	require.NoError(t, os.WriteFile(path, []byte("dag: other\nretired: true\n"), 0o600))
	require.NoError(t, os.Chtimes(path, later, later))
	entries, err = reg.List(t.Context())
	require.NoError(t, err)
	assert.True(t, entries[0].Retired)

	require.NoError(t, fileutil.Remove(path))
	entries, err = reg.List(t.Context())
	require.NoError(t, err)
	assert.Empty(t, entries)
	assert.Empty(t, reg.cache)
	_, err = reg.Get(t.Context(), "a")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestUnchangedFileIsNotReparsed(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, "a.yaml", "dag: incident\n")
	reg := New(dir, fakeResolver, nil)
	_, err := reg.List(t.Context())
	require.NoError(t, err)

	// Corrupt the cache: an unchanged file must be served from it.
	reg.mu.Lock()
	c := reg.cache[path]
	c.parsed.DAG = "other"
	reg.cache[path] = c
	reg.mu.Unlock()

	entries, err := reg.List(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "other", entries[0].DAG)
}

func TestRecentFileIsNotCached(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("dag: incident\n"), 0o600))
	reg := New(dir, fakeResolver, nil)
	_, err := reg.List(t.Context())
	require.NoError(t, err)
	assert.Empty(t, reg.cache)
}

func TestSymlinkOutsideDirectoryIsRejected(t *testing.T) {
	dir := t.TempDir()
	outside := write(t, t.TempDir(), "x.yaml", "dag: incident\n")
	if err := os.Symlink(outside, filepath.Join(dir, "link.yaml")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "store"), 0o750))
	real := write(t, filepath.Join(dir, "store"), "real.yaml", "dag: other\n")
	require.NoError(t, os.Symlink(real, filepath.Join(dir, "inner.yaml")))

	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"link"}, problemIDs(res))
	require.Len(t, res.Entries, 1)
	assert.Equal(t, "inner", res.Entries[0].ID)
}

func TestSubdirectoriesAndOversizeFiles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub.yaml"), 0o750))
	write(t, dir, "big.yaml", "dag: incident\n#"+strings.Repeat("x", maxFileSize))
	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Entries)
	assert.Equal(t, []string{"big"}, problemIDs(res))
}

// Two publications are one agent when their DAGs are one file, or when their
// runs are stored in one place, which ignores a YAML extension of the name.
func TestOneFileOrRunHistoryIsADuplicatePublication(t *testing.T) {
	for _, ref := range []string{"ext", "upper", "alias"} {
		dir := t.TempDir()
		write(t, dir, "a.yaml", "dag: incident\n")
		write(t, dir, "b.yaml", "dag: "+ref+"\n")
		write(t, dir, "c.yaml", "dag: other\n")
		identify := func(ctx context.Context, ref string) (string, string, string, error) {
			dag, err := fakeResolver(ctx, ref)
			if err != nil {
				return "", "", "", err
			}
			return "", dag.Location, filedagrun.DAGDirName(dir, dag.Name), nil
		}
		reg := New(dir, fakeResolver, identify)
		res, err := reg.Load(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "b"}, problemIDs(res), ref)
		_, err = reg.Get(t.Context(), "b")
		require.ErrorIs(t, err, ErrInvalid, ref)
	}
}

// A DAG that fails validation publishes nothing, so it does not take the run
// namespace of a valid agent; its file reports its own error.
func TestInvalidDAGIsNoDuplicate(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.yaml", "dag: incident\n")
	write(t, dir, "b.yaml", "dag: nosteps\n")
	reg := New(dir, fakeResolver, func(ctx context.Context, ref string) (string, string, string, error) {
		if ref == "nosteps" {
			return "", "/d/nosteps.yaml", "incident", nil
		}
		dag, err := fakeResolver(ctx, ref)
		if err != nil {
			return "", "", "", err
		}
		return "", dag.Location, dag.Name, nil
	})

	res, err := reg.Load(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"b"}, problemIDs(res))
	assert.Contains(t, res.Problems[0].Err.Error(), "no steps")
	_, err = reg.Get(t.Context(), "a")
	require.NoError(t, err)
}

// The lookups of one read share a DAG lookup scope, so a DAG store walks its
// directory once for all of them.
func TestLookupsOfOneReadShareAScope(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.yaml", "dag: incident\n")
	write(t, dir, "b.yaml", "dag: other\n")
	walks := 0
	walk := func(ctx context.Context) {
		_, _ = persis.SharedDAGLookup(ctx, "walk", func() (bool, error) { walks++; return true, nil })
	}
	reg := New(dir, func(ctx context.Context, name string) (*ir.DAG, error) {
		walk(ctx)
		return fakeResolver(ctx, name)
	}, func(ctx context.Context, ref string) (string, string, string, error) {
		walk(ctx)
		dag, err := fakeResolver(ctx, ref)
		if err != nil {
			return "", "", "", err
		}
		return "", dag.Location, dag.Name, nil
	})

	_, err := reg.Get(t.Context(), "a")
	require.NoError(t, err)
	assert.Equal(t, 1, walks)
	_, err = reg.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, walks)
}

// A request for one agent resolves only that agent's DAG; the others are
// only identified, which the server keeps cheap.
func TestGetResolvesOnlyTheRequestedFile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.yaml", "dag: incident\n")
	write(t, dir, "b.yaml", "dag: other\n")
	write(t, dir, "broken.yaml", "dag: nope\n")
	var resolved []string
	identified := 0
	reg := New(dir, func(ctx context.Context, name string) (*ir.DAG, error) {
		resolved = append(resolved, name)
		return fakeResolver(ctx, name)
	}, func(ctx context.Context, ref string) (string, string, string, error) {
		identified++
		dag, err := fakeResolver(ctx, ref)
		if err != nil {
			return "", "", "", err
		}
		return "", dag.Location, dag.Name, nil
	})

	e, err := reg.Get(t.Context(), "a")
	require.NoError(t, err)
	assert.Equal(t, "a", e.ID)
	assert.Equal(t, []string{"incident"}, resolved)
	assert.Equal(t, 3, identified)

	_, err = reg.Get(t.Context(), "gone")
	require.ErrorIs(t, err, ErrNotFound)
	assert.Equal(t, []string{"incident"}, resolved, "an unknown agent resolves nothing")
}

// A request for one agent confirms only the collisions that involve it, and
// identifies an unchanged DAG file from the cache.
func TestGetConfirmsOnlyItsOwnCollisions(t *testing.T) {
	dir, dags := t.TempDir(), t.TempDir()
	write(t, dir, "a.yaml", "dag: incident\n")
	write(t, dir, "b.yaml", "dag: twin\n")
	write(t, dir, "c.yaml", "dag: other\n")
	var resolved []string
	identified := 0
	reg := New(dir, func(ctx context.Context, name string) (*ir.DAG, error) {
		resolved = append(resolved, name)
		return fakeResolver(ctx, name)
	}, func(ctx context.Context, ref string) (string, string, string, error) {
		identified++
		dag, err := fakeResolver(ctx, ref)
		if err != nil {
			return "", "", "", err
		}
		// A real file, so the registry can tell when it changes.
		file := write(t, dags, ref+".yaml", "name: "+dag.Name+"\n")
		return file, file, dag.Name, nil
	})

	_, err := reg.Get(t.Context(), "c")
	require.NoError(t, err)
	assert.Equal(t, []string{"other"}, resolved, "the colliding pair is not loaded")
	assert.Equal(t, 3, identified)

	resolved = nil
	_, err = reg.Get(t.Context(), "a")
	require.ErrorIs(t, err, ErrInvalid)
	assert.ElementsMatch(t, []string{"incident", "twin"}, resolved)
	assert.Equal(t, 3, identified, "unchanged DAG files are not identified again")
}

// fileDAGs serves DAGs from real files in dir, so their identity follows the
// files: ref names dir/ref.yaml, and a file holding "name: X" is the DAG X.
type fileDAGs struct {
	dir        string
	identified map[string]int
}

// found is what a lookup of a reference finds.
type found struct{ entry, file, name string }

func (f *fileDAGs) read(ref string) (found, error) {
	entry := filepath.Join(f.dir, ref+".yaml")
	file, err := filepath.EvalSymlinks(entry)
	if err != nil {
		return found{}, err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return found{entry: entry}, err
	}
	name, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "name: ")
	if !ok {
		return found{entry: entry}, errors.New("malformed DAG")
	}
	return found{entry, file, name}, nil
}

func (f *fileDAGs) registry(dir string) *Registry {
	return New(dir, func(_ context.Context, ref string) (*ir.DAG, error) {
		got, err := f.read(ref)
		if err != nil {
			return nil, err
		}
		return &ir.DAG{Name: got.name, Location: got.file}, nil
	}, func(_ context.Context, ref string) (string, string, string, error) {
		f.identified[ref]++
		got, err := f.read(ref)
		return got.entry, got.file, got.name, err
	})
}

// A kept identity follows the DAG reference itself, so a link repointed at
// another published DAG's file makes both one agent on the next request.
func TestRepointedDAGLinkIsSeen(t *testing.T) {
	dir, dags := t.TempDir(), t.TempDir()
	write(t, dags, "alpha-v1.yaml", "name: alpha\n")
	write(t, dags, "beta-v1.yaml", "name: beta\n")
	for name, target := range map[string]string{"alpha": "alpha-v1.yaml", "beta": "beta-v1.yaml"} {
		if err := os.Symlink(filepath.Join(dags, target), filepath.Join(dags, name+".yaml")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	write(t, dir, "a.yaml", "dag: alpha\n")
	write(t, dir, "b.yaml", "dag: beta\n")
	reg := (&fileDAGs{dir: dags, identified: map[string]int{}}).registry(dir)
	_, err := reg.Get(t.Context(), "a")
	require.NoError(t, err)

	require.NoError(t, os.Remove(filepath.Join(dags, "beta.yaml")))
	require.NoError(t, os.Symlink(filepath.Join(dags, "alpha-v1.yaml"), filepath.Join(dags, "beta.yaml")))
	_, err = reg.Get(t.Context(), "a")
	require.ErrorIs(t, err, ErrInvalid)
}

// An unchanged malformed DAG is identified once, and again once it changes.
func TestMalformedDAGIsNotReread(t *testing.T) {
	dir, dags := t.TempDir(), t.TempDir()
	write(t, dags, "alpha.yaml", "name: alpha\n")
	write(t, dags, "broken.yaml", "oops\n")
	write(t, dir, "a.yaml", "dag: alpha\n")
	write(t, dir, "c.yaml", "dag: broken\n")
	f := &fileDAGs{dir: dags, identified: map[string]int{}}
	reg := f.registry(dir)
	for range 2 {
		_, err := reg.Get(t.Context(), "a")
		require.NoError(t, err)
	}
	assert.Equal(t, 1, f.identified["broken"])

	write(t, dags, "broken.yaml", "still broken\n")
	_, err := reg.Get(t.Context(), "a")
	require.NoError(t, err)
	assert.Equal(t, 2, f.identified["broken"])
}

func TestGetReportsDuplicatePublication(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.yaml", "dag: incident\n")
	write(t, dir, "b.yaml", "dag: incident.yaml\nretired: true\n")
	write(t, dir, "c.yaml", "dag: other\n")
	reg := New(dir, fakeResolver, nil)

	for _, id := range []string{"a", "b"} {
		_, err := reg.Get(t.Context(), id)
		require.ErrorIs(t, err, ErrInvalid, id)
		assert.Contains(t, err.Error(), "more than one file")
	}
	_, err := reg.Get(t.Context(), "c")
	require.NoError(t, err)
}

// Runs are found by DAG name, so two DAG files that declare one name are one
// DAG: publishing both would let one agent reach the tasks of the other.
func TestSharedDAGNameIsADuplicatePublication(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.yaml", "dag: incident\n")
	write(t, dir, "b.yaml", "dag: twin\n")
	write(t, dir, "c.yaml", "dag: other\n")
	reg := New(dir, fakeResolver, nil)

	res, err := reg.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, problemIDs(res))
	for _, id := range []string{"a", "b"} {
		_, err := reg.Get(t.Context(), id)
		require.ErrorIs(t, err, ErrInvalid, id)
		assert.Contains(t, err.Error(), "more than one file")
	}
	_, err = reg.Get(t.Context(), "c")
	require.NoError(t, err)
}

func TestSymlinkTargetEditRefreshesCache(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "store"), 0o750))
	target := write(t, filepath.Join(dir, "store"), "real.yaml", "dag: incident\n")
	if err := os.Symlink(target, filepath.Join(dir, "link.yaml")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	reg := New(dir, fakeResolver, nil)
	entries, err := reg.List(t.Context())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.False(t, entries[0].Retired)

	require.NoError(t, os.WriteFile(target, []byte("dag: incident\nretired: true\n"), 0o600))
	old := time.Now().Add(-30 * time.Minute)
	require.NoError(t, os.Chtimes(target, old, old))
	entries, err = reg.List(t.Context())
	require.NoError(t, err)
	assert.True(t, entries[0].Retired)
}

func TestScalarTypesAreNotCoerced(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "num.yaml", "dag: incident\nname: 123\n")
	write(t, dir, "tags.yaml", "dag: incident\ntags: [true]\n")
	write(t, dir, "retired.yaml", "dag: incident\nretired: \"yes\"\n")
	write(t, dir, "quoted.yaml", "dag: other\nname: \"123\"\ntags: [\"true\", ops]\n")
	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"num", "retired", "tags"}, problemIDs(res))
	messages := map[string]string{}
	for _, p := range res.Problems {
		messages[p.ID] = p.Err.Error()
	}
	assert.Contains(t, messages["num"], "name must be a string")
	assert.Contains(t, messages["tags"], "tags must be strings")
	assert.NotContains(t, messages["num"], "more than one file")
	require.Len(t, res.Entries, 1)
	assert.Equal(t, "123", res.Entries[0].Name)
}

func TestReadBoundedRejectsOversizeContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.yaml")
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("a", maxFileSize+1)), 0o600))
	_, err := readBounded(path)
	require.ErrorContains(t, err, "exceeds")
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("a", maxFileSize)), 0o600))
	_, err = readBounded(path)
	require.NoError(t, err)
}

func TestLoadAndGetAgreeOnConflictingExtensions(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "foo.yaml", "dag: incident\n")
	write(t, dir, "foo.yml", "dag: incident\n")
	write(t, dir, "bar.yaml", "dag: other\n")
	reg := New(dir, fakeResolver, nil)
	res, err := reg.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"foo", "foo"}, problemIDs(res))
	require.Len(t, res.Entries, 1)
	assert.Equal(t, "bar", res.Entries[0].ID)
	_, err = reg.Get(t.Context(), "foo")
	require.ErrorIs(t, err, ErrInvalid)
	_, err = reg.Get(t.Context(), "bar")
	require.NoError(t, err)
}

func TestDocumentCount(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "trailing.yaml", "dag: other\n---\n")
	write(t, dir, "leading.yaml", "---\ndag: other\n")
	res, err := New(dir, fakeResolver, nil).Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"trailing"}, problemIDs(res))
	require.Len(t, res.Entries, 1)
	assert.Equal(t, "leading", res.Entries[0].ID)
}

func TestRetargetedLinkMissesTheCache(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	require.NoError(t, os.Mkdir(store, 0o750))
	one := write(t, store, "one.yaml", "dag: incident\n")
	two := write(t, store, "two.yaml", "dag: other\n")
	link := filepath.Join(dir, "link.yaml")
	if err := os.Symlink(one, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	for _, f := range []string{one, two} {
		require.NoError(t, os.Chtimes(f, old, old))
	}
	reg := New(dir, fakeResolver, nil)
	entries, err := reg.List(t.Context())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "incident", entries[0].DAG)

	// Unchanged: still served from the cache.
	reg.mu.Lock()
	require.Len(t, reg.cache, 1)
	reg.mu.Unlock()

	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink(two, link))
	entries, err = reg.List(t.Context())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "other", entries[0].DAG)
}

func TestTextParamMayBeDeclaredInTheParamSchema(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.yaml", "dag: schemad\ntext_param: PROMPT\n")
	write(t, dir, "b.yaml", "dag: other\ntext_param: PROMPT\n")
	resolve := func(ctx context.Context, name string) (*ir.DAG, error) {
		if name == "schemad" {
			return &ir.DAG{Name: "schemad", Location: "/d/schemad.yaml", ParamSchema: []byte(`{"type":"object","properties":{"PROMPT":{"type":"string"}}}`)}, nil
		}
		return fakeResolver(ctx, name)
	}
	res, err := New(dir, resolve, nil).Load(t.Context())
	require.NoError(t, err)
	require.Len(t, res.Entries, 1)
	assert.Equal(t, "a", res.Entries[0].ID)
	assert.Equal(t, []string{"b"}, problemIDs(res))
}

func TestRegistryStreamProgress(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "on.yaml", "dag: incident\nstream_progress: true\n")

	res, err := New(dir, fakeResolver, nil).Load(t.Context())

	require.NoError(t, err)
	require.Len(t, res.Entries, 1)
	assert.True(t, res.Entries[0].StreamProgress)
}

func TestTextOutputValidation(t *testing.T) {
	str := func(name string) ir.StepOutputDeclaration {
		return ir.StepOutputDeclaration{Name: name, Type: "string"}
	}
	dags := map[string]*ir.DAG{
		"one": {Name: "one", Location: "/d/one.yaml", Outputs: map[string]ir.DAGOutput{"answer": {Step: "s", Output: "answer"}},
			Steps: []ir.Step{{ID: "s", Name: "s", Outputs: []ir.StepOutputDeclaration{str("answer")}}}},
		"num": {Name: "num", Location: "/d/num.yaml", Outputs: map[string]ir.DAGOutput{"answer": {Step: "s", Output: "answer"}},
			Steps: []ir.Step{{ID: "s", Name: "s", Outputs: []ir.StepOutputDeclaration{{Name: "answer", Type: "number"}}}}},
		"two": {Name: "two", Location: "/d/two.yaml", Outputs: map[string]ir.DAGOutput{"answer": {Step: "s", Output: "answer"}, "extra": {Step: "s", Output: "extra"}},
			Steps: []ir.Step{{ID: "s", Name: "s", Outputs: []ir.StepOutputDeclaration{str("answer"), str("extra")}}}},
	}
	// A DAG is published once, so each file needs its own copy.
	for _, name := range []string{"unknown", "badtype"} {
		copied := *dags["one"]
		copied.Name, copied.Location = name, "/d/"+name+".yaml"
		dags[name] = &copied
	}
	resolve := func(_ context.Context, name string) (*ir.DAG, error) { return dags[name], nil }
	dir := t.TempDir()
	write(t, dir, "ok.yaml", "dag: one\ntext_output: answer\n")
	write(t, dir, "unknown.yaml", "dag: unknown\ntext_output: nope\n")
	write(t, dir, "nonstring.yaml", "dag: num\ntext_output: answer\n")
	write(t, dir, "multi.yaml", "dag: two\ntext_output: answer\n")
	write(t, dir, "badtype.yaml", "dag: badtype\ntext_output: 5\n")

	res, err := New(dir, resolve, nil).Load(t.Context())

	require.NoError(t, err)
	require.Len(t, res.Entries, 1)
	assert.Equal(t, "answer", res.Entries[0].TextOutput)
	assert.ElementsMatch(t, []string{"unknown", "nonstring", "multi", "badtype"}, problemIDs(res))
}
