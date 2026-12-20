// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2apub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

var (
	// ErrNotFound means no publishing file has the agent ID: a deleted or
	// never-published agent. A retired agent is not this error; it is a valid
	// Entry with Retired set.
	ErrNotFound = errors.New("a2a agent not found")
	// ErrInvalid means a publishing file exists for the agent ID but is
	// invalid, so the agent is not served. Callers must treat it as distinct
	// from ErrNotFound.
	ErrInvalid = errors.New("invalid a2a publishing file")
)

// racyWindow is how recent a file's mtime may be, relative to the read,
// before the cached parse is not trusted: an edit within the same clock tick
// can keep both mtime and size.
const racyWindow = 2 * time.Second

// Resolver loads the DAG that a publishing file names, without evaluating
// it. It returns an error when the DAG does not exist or is invalid.
type Resolver func(ctx context.Context, name string) (*ir.DAG, error)

// Entry is a valid publishing file with its DAG.
type Entry struct {
	// ID is the base name of the file, the agent's stable address.
	ID string
	// File is the path of the publishing file.
	File string
	// DAG is the DAG reference as written in the file.
	DAG string
	// Name and Description default to those of the DAG.
	Name        string
	Description string
	Tags        []string
	// TextParam names the DAG parameter that receives a text part, or "".
	TextParam string
	// TextOutput names the declared string output published as a text part, or "".
	TextOutput string
	// Retired entries accept no new messages but keep their tasks reachable.
	Retired bool
	// StreamProgress publishes filtered ACP tool progress on streams.
	StreamProgress bool
	// Target is the DAG as the resolver loaded it.
	Target *ir.DAG
}

// Problem is a publishing file that is not served. A file that cannot be
// told apart from another, such as one of two files that publish the same
// DAG, is a problem too.
type Problem struct {
	File string
	// ID is the base name of the file.
	ID  string
	Err error
}

func (p Problem) Error() string { return fmt.Sprintf("%s: %v", p.File, p.Err) }

func (p Problem) Unwrap() error { return p.Err }

// Result is what one read of the publishing directory finds, both sorted by ID.
type Result struct {
	Entries  []Entry
	Problems []Problem
}

// Registry reads the publishing files in one directory on demand. It holds no
// state beyond a parse cache and an identity cache, each with at most one
// entry per file in the directory, refreshed when the publishing file or its
// DAG file changes and pruned when a publishing file disappears. It starts no
// goroutine.
type Registry struct {
	dir      string
	resolve  Resolver
	identify func(ctx context.Context, ref string) (entry, file, runs string, err error)

	mu     sync.Mutex
	cache  map[string]cached
	idents map[string]identified
}

// identity is what makes two publications one DAG: the DAG file, or where
// its runs are stored, folded to lower case.
type identity struct{ file, runs string }

// identified is the identity of a publishing file's DAG, or the failure to
// identify it, kept while the reference and what it finds stay unchanged.
type identified struct {
	ref   string
	entry string
	info  os.FileInfo
	id    identity
	ok    bool
}

type cached struct {
	// target is the resolved file, so a link that points elsewhere misses.
	target  string
	modTime time.Time
	size    int64
	parsed  fields
}

// New returns a registry of the publishing files in dir. The directory may be
// absent, which means no agent is published.
//
// identify names the path that a reference finds before following links
// (entry), the DAG file it resolves to, and where its runs are stored; two
// publications that share the file or the runs are the same DAG. It returns
// entry, when known, even when the DAG cannot be identified. An identity is
// kept while entry, followed, stays the same file with the same mtime and
// size. With nil, resolve is used, with the DAG's name as where its runs are
// stored, and nothing is kept.
func New(dir string, resolve Resolver, identify func(ctx context.Context, ref string) (entry, file, runs string, err error)) *Registry {
	if identify == nil {
		identify = func(ctx context.Context, ref string) (string, string, string, error) {
			dag, err := resolve(ctx, ref)
			if err != nil {
				return "", "", "", err
			}
			return "", dag.Location, dag.Name, nil
		}
	}
	return &Registry{dir: dir, resolve: resolve, identify: identify, cache: map[string]cached{}, idents: map[string]identified{}}
}

// Dir returns the publishing directory.
func (r *Registry) Dir() string { return r.dir }

// List returns the valid entries, sorted by ID, retired ones included.
func (r *Registry) List(ctx context.Context) ([]Entry, error) {
	res, err := r.Load(ctx)
	return res.Entries, err
}

// Get returns the entry of an agent ID. It returns ErrNotFound when no file
// has the ID, and an error wrapping ErrInvalid when the file is not valid,
// as in Load. It resolves only the requested file's DAG and identifies the
// others; a DAG that may publish the same DAG as another is resolved too.
func (r *Registry) Get(ctx context.Context, id string) (Entry, error) {
	ctx = persis.WithDAGLookupScope(ctx)
	parsed, problems, err := r.scan()
	if err != nil {
		return Entry{}, err
	}
	if i := slices.IndexFunc(problems, func(p Problem) bool { return p.ID == id }); i >= 0 {
		return Entry{}, fmt.Errorf("%w: %w", ErrInvalid, problems[i])
	}
	i := slices.IndexFunc(parsed, func(pf parsedFile) bool { return pf.id == id })
	if i < 0 {
		return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	entry, problem := r.entry(ctx, parsed[i], r.check(ctx, parsed, id))
	if problem != nil {
		return Entry{}, fmt.Errorf("%w: %w", ErrInvalid, *problem)
	}
	return entry, nil
}

// Load reads the directory and returns every file as an entry or a problem.
// An error means the directory itself cannot be read.
func (r *Registry) Load(ctx context.Context) (Result, error) {
	ctx = persis.WithDAGLookupScope(ctx)
	parsed, problems, err := r.scan()
	if err != nil {
		return Result{}, err
	}
	res := Result{Problems: problems}
	r.resolveAll(ctx, parsed, &res)
	slices.SortFunc(res.Entries, func(a, b Entry) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(res.Problems, func(a, b Problem) int { return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.File, b.File)) })
	return res, nil
}

// scan reads the directory and parses each file, without resolving DAGs.
func (r *Registry) scan() ([]parsedFile, []Problem, error) {
	dirEntries, err := fileutil.ReadDir(r.dir)
	if errors.Is(err, fs.ErrNotExist) {
		r.prune(nil)
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read publishing directory: %w", err)
	}

	var problems []Problem
	var parsed []parsedFile
	seen := map[string]struct{}{}
	for _, de := range dirEntries {
		id, ok := idOf(de.Name())
		if !ok || de.IsDir() {
			continue
		}
		path := filepath.Join(r.dir, de.Name())
		if filepath.Ext(path) != FileExtension {
			problems = append(problems, Problem{File: path, ID: id, Err: fmt.Errorf("publishing files must end in %s", FileExtension)})
			continue
		}
		seen[path] = struct{}{}
		f, err := r.read(path, id)
		if err != nil {
			problems = append(problems, Problem{File: path, ID: id, Err: err})
			continue
		}
		parsed = append(parsed, parsedFile{id: id, path: path, fields: f})
	}
	r.prune(seen)
	return claimIDs(parsed, problems)
}

// claimIDs turns a parsed file whose ID another file also has, such as a
// foo.yml beside foo.yaml, into a problem, so that Load and Get agree.
func claimIDs(parsed []parsedFile, problems []Problem) ([]parsedFile, []Problem, error) {
	taken := map[string]bool{}
	for _, p := range problems {
		taken[p.ID] = true
	}
	kept := parsed[:0]
	for _, pf := range parsed {
		if !taken[pf.id] {
			kept = append(kept, pf)
			continue
		}
		problems = append(problems, Problem{File: pf.path, ID: pf.id, Err: errors.New("agent ID is used by more than one file")})
	}
	return kept, problems, nil
}

// readBounded reads a file, failing when it holds more than maxFileSize
// bytes, whatever its size was when it was last stat'ed.
func readBounded(path string) ([]byte, error) {
	f, err := fileutil.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("file exceeds %d bytes", maxFileSize)
	}
	return data, nil
}

func entryOf(pf parsedFile, target *ir.DAG) Entry {
	f := pf.fields
	return Entry{
		ID:             pf.id,
		File:           pf.path,
		DAG:            f.DAG,
		Name:           cmp.Or(f.Name, target.Name),
		Description:    cmp.Or(f.Description, target.Description),
		Tags:           f.Tags,
		TextParam:      f.TextParam,
		TextOutput:     f.TextOutput,
		Retired:        f.Retired,
		StreamProgress: f.StreamProgress,
		Target:         target,
	}
}

type parsedFile struct {
	id, path string
	fields   fields
}

// read returns the fields of the file at path, from the cache while its
// mtime and size are unchanged. A link must resolve inside the directory.
func (r *Registry) read(path, id string) (fields, error) {
	if err := ValidateID(id); err != nil {
		return fields{}, err
	}
	target, err := fileutil.ResolveExistingPathWithinBase(r.dir, filepath.Base(path))
	if err != nil {
		return fields{}, fmt.Errorf("file must lie inside the publishing directory: %w", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return fields{}, err
	}
	if !info.Mode().IsRegular() {
		return fields{}, errors.New("not a regular file")
	}
	if info.Size() > maxFileSize {
		return fields{}, fmt.Errorf("file exceeds %d bytes", maxFileSize)
	}

	r.mu.Lock()
	c, ok := r.cache[path]
	r.mu.Unlock()
	if ok && c.target == target && c.size == info.Size() && c.modTime.Equal(info.ModTime()) {
		return c.parsed, nil
	}

	data, err := readBounded(target)
	if err != nil {
		return fields{}, err
	}
	f, err := parse(data)
	if err != nil {
		return fields{}, err
	}
	if time.Since(info.ModTime()) > racyWindow {
		r.mu.Lock()
		r.cache[path] = cached{target: target, modTime: info.ModTime(), size: info.Size(), parsed: f}
		r.mu.Unlock()
	}
	return f, nil
}

// prune drops the cache entries of files that are no longer listed.
func (r *Registry) prune(seen map[string]struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for path := range r.cache {
		if _, ok := seen[path]; !ok {
			delete(r.cache, path)
		}
	}
	for path := range r.idents {
		if _, ok := seen[path]; !ok {
			delete(r.idents, path)
		}
	}
}

// resolveAll resolves each file's DAG and splits the files into entries and
// problems.
func (r *Registry) resolveAll(ctx context.Context, files []parsedFile, res *Result) {
	pubs := r.check(ctx, files, "")
	for _, pf := range files {
		entry, problem := r.entry(ctx, pf, pubs)
		if problem != nil {
			res.Problems = append(res.Problems, *problem)
			continue
		}
		res.Entries = append(res.Entries, entry)
	}
}

// publications is what one read finds about the DAGs of the publishing files.
type publications struct {
	// dup holds the IDs of the files that publish the same DAG as another.
	dup map[string]bool
	// resolved holds the DAGs already resolved, by file ID.
	resolved map[string]resolution
}

type resolution struct {
	target *ir.DAG
	err    error
}

// check finds the files that publish the same DAG as another: their DAGs are
// one file, or keep their runs in one place, compared without regard to
// case. Identifying a DAG only nominates it; it counts once it resolves, so a
// DAG that fails validation publishes nothing. With only set, just the files
// that share the identity of that file's DAG are resolved and counted.
func (r *Registry) check(ctx context.Context, files []parsedFile, only string) publications {
	ids := map[string]identity{}
	for _, pf := range files {
		if it, ok := r.identityOf(ctx, pf, only == ""); ok {
			ids[pf.id] = it
		}
	}
	if only != "" {
		want, ok := ids[only]
		for id, it := range ids {
			if !ok || it.runs != want.runs && (it.file == "" || it.file != want.file) {
				delete(ids, id)
			}
		}
	}
	shared := func(of map[string]identity) map[string]bool {
		byFile, byRuns := map[string]int{}, map[string]int{}
		for _, it := range of {
			if it.file != "" {
				byFile[it.file]++
			}
			byRuns[it.runs]++
		}
		out := map[string]bool{}
		for id, it := range of {
			out[id] = byFile[it.file] > 1 || byRuns[it.runs] > 1
		}
		return out
	}
	pubs := publications{dup: map[string]bool{}, resolved: map[string]resolution{}}
	nominated := shared(ids)
	confirmed := map[string]identity{}
	for _, pf := range files {
		if !nominated[pf.id] {
			continue
		}
		target, err := r.resolve(ctx, pf.fields.DAG)
		pubs.resolved[pf.id] = resolution{target, err}
		if err == nil {
			confirmed[pf.id] = ids[pf.id]
		}
	}
	pubs.dup = shared(confirmed)
	return pubs
}

// identityOf identifies the DAG of a publishing file. Unless fresh, it uses
// the kept identity, or kept failure, while the reference is unchanged and
// the path it finds still leads to the same, unchanged file. A full read of
// the directory refreshes it, which catches a reference that now finds
// another path.
func (r *Registry) identityOf(ctx context.Context, pf parsedFile, fresh bool) (identity, bool) {
	r.mu.Lock()
	c, kept := r.idents[pf.path]
	r.mu.Unlock()
	if kept && !fresh && c.ref == pf.fields.DAG && unchanged(c.entry, c.info) {
		return c.id, c.ok
	}
	entry, file, runs, err := r.identify(ctx, pf.fields.DAG)
	it := identity{file, strings.ToLower(runs)}
	info, statErr := os.Stat(entry)
	r.mu.Lock()
	if entry != "" && statErr == nil && time.Since(info.ModTime()) > racyWindow {
		r.idents[pf.path] = identified{ref: pf.fields.DAG, entry: entry, info: info, id: it, ok: err == nil}
	} else {
		delete(r.idents, pf.path)
	}
	r.mu.Unlock()
	return it, err == nil
}

// unchanged reports whether path, links followed, is still the file kept,
// with the same mtime and size.
func unchanged(path string, kept os.FileInfo) bool {
	now, err := os.Stat(path)
	return err == nil && os.SameFile(kept, now) && now.Size() == kept.Size() && now.ModTime().Equal(kept.ModTime())
}

// entry resolves the DAG of one file, or returns why the file is invalid.
func (r *Registry) entry(ctx context.Context, pf parsedFile, pubs publications) (Entry, *Problem) {
	invalid := func(err error) (Entry, *Problem) {
		return Entry{}, &Problem{File: pf.path, ID: pf.id, Err: err}
	}
	if pubs.dup[pf.id] {
		return invalid(fmt.Errorf("dag %q is published by more than one file", pf.fields.DAG))
	}
	res, ok := pubs.resolved[pf.id]
	if !ok {
		res.target, res.err = r.resolve(ctx, pf.fields.DAG)
	}
	if res.err != nil {
		return invalid(fmt.Errorf("dag %q: %w", pf.fields.DAG, res.err))
	}
	if err := checkTextParam(pf.fields.TextParam, res.target); err != nil {
		return invalid(err)
	}
	if err := checkTextOutput(pf.fields.TextOutput, res.target); err != nil {
		return invalid(err)
	}
	return entryOf(pf, res.target), nil
}

// checkTextOutput accepts a name only when it is the DAG's single declared
// output and that output is a string, so no other result is dropped.
func checkTextOutput(name string, dag *ir.DAG) error {
	if name == "" {
		return nil
	}
	out, ok := dag.Outputs[name]
	if !ok {
		return fmt.Errorf("text_output %q is not an output of dag %q", name, dag.Name)
	}
	if len(dag.Outputs) > 1 {
		return fmt.Errorf("text_output requires dag %q to declare exactly one output, found %d", dag.Name, len(dag.Outputs))
	}
	for _, step := range dag.Steps {
		if step.ID != out.Step {
			continue
		}
		for _, decl := range step.ValueOutputs() {
			if decl.Name == out.Output && (decl.Type == "" || decl.Type == "string") {
				return nil
			}
		}
	}
	return fmt.Errorf("text_output %q is not a string output of dag %q", name, dag.Name)
}

func checkTextParam(name string, dag *ir.DAG) error {
	if name == "" {
		return nil
	}
	if slices.ContainsFunc(dag.ParamDefs, func(p ir.ParamDef) bool { return p.Name == name }) {
		return nil
	}
	// A schema-backed parameter set declares its names as properties.
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(dag.ParamSchema, &schema) == nil {
		if _, ok := schema.Properties[name]; ok {
			return nil
		}
	}
	return fmt.Errorf("text_param %q is not a parameter of dag %q", name, dag.Name)
}
