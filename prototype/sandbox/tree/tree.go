// Package tree compares and copies working directories. The host and the
// guest use the same code, so both see a file the same way.
package tree

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// Meta tells whether two copies of a path are the same without reading them.
type Meta struct {
	Size  int64
	MTime int64
	Mode  uint32
	Link  string
	Dir   bool
}

// Tree is what a directory holds, by relative path.
type Tree map[string]Meta

// Excluded tells whether an entry leaves out a path. An entry without a slash
// matches at any depth.
func Excluded(rel string, exclude []string) bool {
	for _, e := range exclude {
		if strings.Contains(e, "/") {
			if rel == e || strings.HasPrefix(rel, e+"/") {
				return true
			}
		} else if slices.Contains(strings.Split(rel, "/"), e) {
			return true
		}
	}
	return false
}

// Of returns the metadata of a path. Devices, sockets, and pipes have none.
func Of(info fs.FileInfo, link func() (string, error)) (Meta, bool) {
	m := Meta{Mode: uint32(info.Mode().Perm())}
	switch {
	case info.IsDir():
		m.Dir = true
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := link()
		if err != nil {
			return m, false
		}
		m.Link, m.Mode = target, 0
	case info.Mode().IsRegular():
		m.Size, m.MTime = info.Size(), info.ModTime().UnixNano()
	default:
		return m, false
	}
	return m, true
}

// Scan reads a directory, several folders at a time.
func Scan(root string, exclude []string) (Tree, error) {
	out := Tree{}
	var (
		mu    sync.Mutex
		first error
		wg    sync.WaitGroup
		slots = make(chan struct{}, 2*runtime.NumCPU())
		walk  func(rel string)
	)
	walk = func(rel string) {
		defer wg.Done()
		slots <- struct{}{}
		dir, err := os.Open(filepath.Join(root, rel))
		var entries []fs.DirEntry
		if err == nil {
			entries, err = dir.ReadDir(-1)
			_ = dir.Close()
		}
		found := make(Tree, len(entries))
		for _, e := range entries {
			path := filepath.Join(rel, e.Name())
			if Excluded(path, exclude) {
				continue
			}
			info, infoErr := e.Info()
			if infoErr != nil {
				continue // removed meanwhile
			}
			if m, ok := Of(info, func() (string, error) { return os.Readlink(filepath.Join(root, path)) }); ok {
				found[path] = m
			}
		}
		<-slots
		mu.Lock()
		if err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = err
		}
		for path, m := range found {
			out[path] = m
		}
		mu.Unlock()
		for path, m := range found {
			if m.Dir {
				wg.Add(1)
				go walk(path)
			}
		}
	}
	wg.Add(1)
	go walk(".")
	wg.Wait()
	return out, first
}

// Paths returns the paths of a tree, parents first.
func (t Tree) Paths() []string {
	paths := make([]string, 0, len(t))
	for p := range t {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return paths
}
