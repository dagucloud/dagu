package tree

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const chunk = 256 << 10

// Item is one path to change, or a further part of the file before it.
type Item struct {
	Path string
	Meta Meta
	// Base is what the sender believes the receiver has. Had is false when
	// that is nothing.
	Base   Meta
	Had    bool
	Delete bool
	Data   []byte
	More   bool
	End    bool
}

// Send writes one path as items.
func Send(root string, it Item, emit func(Item) error) error {
	if it.Delete || it.Meta.Dir || it.Meta.Link != "" {
		return emit(it)
	}
	f, err := os.Open(filepath.Join(root, it.Path))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	left := it.Meta.Size
	for {
		n := min(left, chunk)
		it.Data = make([]byte, n)
		if _, err := io.ReadFull(f, it.Data); err != nil {
			return fmt.Errorf("%s changed while it was read: %w", it.Path, err)
		}
		left -= n
		it.More = left > 0
		if err := emit(it); err != nil {
			return err
		}
		if !it.More {
			return nil
		}
		it = Item{Path: it.Path, Meta: it.Meta}
	}
}

// Writer changes a directory and nothing outside it.
type Writer struct {
	Root    *os.Root
	Exclude []string
	// Check makes the writer refuse a path that is not what the sender
	// believes it to be.
	Check bool

	Applied   []string
	Conflicts []string
	Refused   []string

	path string // of the file that is still open or skipped
	open *os.File
	temp string
	skip bool
	dirs []Item
}

// Put handles one item.
func (w *Writer) Put(it Item) error {
	if it.Path != w.path {
		// The sender gave up on the file before, because it changed.
		w.drop()
		w.path = it.Path
	}
	if w.open == nil && !w.skip {
		if !filepath.IsLocal(it.Path) || it.Path == "." || filepath.Clean(it.Path) != it.Path || Excluded(it.Path, w.Exclude) {
			w.Refused = append(w.Refused, it.Path)
			w.skip = it.More
			return nil
		}
		if w.Check && !w.expected(it) {
			w.Conflicts = append(w.Conflicts, it.Path)
			w.skip = it.More
			return nil
		}
	}
	if w.skip {
		w.skip = it.More
		return nil
	}
	if w.open == nil {
		done, err := w.start(it)
		if err != nil {
			if isEscape(err) {
				w.Refused = append(w.Refused, it.Path)
				w.skip = it.More
				return nil
			}
			return err
		}
		if done {
			w.Applied = append(w.Applied, it.Path)
			return nil
		}
	}
	if _, err := w.open.Write(it.Data); err != nil {
		return err
	}
	if it.More {
		return nil
	}
	err := errors.Join(w.open.Chmod(fs.FileMode(it.Meta.Mode)), w.open.Close())
	w.open = nil
	if err != nil {
		return err
	}
	t := time.Unix(0, it.Meta.MTime)
	if err := w.Root.Chtimes(w.temp, t, t); err != nil {
		return err
	}
	if err := w.Root.Rename(w.temp, it.Path); err != nil {
		return err
	}
	w.Applied = append(w.Applied, it.Path)
	return nil
}

func isEscape(err error) bool {
	return strings.Contains(err.Error(), "escapes") || errors.Is(err, fs.ErrInvalid)
}

func (w *Writer) expected(it Item) bool {
	now, ok := w.stat(it.Path)
	if !ok {
		return !it.Had || it.Delete
	}
	if !it.Delete && now == it.Meta {
		return true
	}
	if now.Dir && (it.Meta.Dir || it.Base.Dir) {
		return true
	}
	return it.Had && now == it.Base
}

func (w *Writer) stat(path string) (Meta, bool) {
	info, err := w.Root.Lstat(path)
	if err != nil {
		return Meta{}, false
	}
	return Of(info, func() (string, error) { return w.Root.Readlink(path) })
}

// start makes everything but the content of a regular file.
func (w *Writer) start(it Item) (bool, error) {
	now, exists := w.stat(it.Path)
	if it.Delete {
		if exists && now.Dir {
			// Removed after its content. A folder that still holds something,
			// such as an excluded path, stays.
			_ = w.Root.Remove(it.Path)
			return true, nil
		}
		err := w.Root.Remove(it.Path)
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return true, err
	}
	if exists && now.Dir != it.Meta.Dir {
		if err := w.Root.RemoveAll(it.Path); err != nil {
			return false, err
		}
		exists = false
	}
	if err := w.Root.MkdirAll(filepath.Dir(it.Path), 0o755); err != nil {
		return false, err
	}
	if it.Meta.Dir {
		if !exists {
			if err := w.Root.Mkdir(it.Path, 0o755); err != nil {
				return false, err
			}
		}
		w.dirs = append(w.dirs, it)
		return true, nil
	}
	if it.Meta.Link != "" {
		if w.Check && !filepath.IsLocal(filepath.Join(filepath.Dir(it.Path), it.Meta.Link)) || w.Check && filepath.IsAbs(it.Meta.Link) {
			return false, fmt.Errorf("%s: %w", it.Path, fs.ErrInvalid)
		}
		if exists {
			if err := w.Root.Remove(it.Path); err != nil {
				return false, err
			}
		}
		return true, w.Root.Symlink(it.Meta.Link, it.Path)
	}
	w.temp = filepath.Join(filepath.Dir(it.Path), ".dagu-copy-"+filepath.Base(it.Path))
	_ = w.Root.Remove(w.temp)
	f, err := w.Root.OpenFile(w.temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	w.open = f
	return false, err
}

// Close sets the modes of folders last, since one can forbid writing.
func (w *Writer) Close() error {
	w.drop()
	for _, d := range slices.Backward(w.dirs) {
		if err := w.Root.Chmod(d.Path, fs.FileMode(d.Meta.Mode)); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) drop() {
	if w.open != nil {
		_ = w.open.Close()
		_ = w.Root.Remove(w.temp)
	}
	w.open, w.skip = nil, false
}
