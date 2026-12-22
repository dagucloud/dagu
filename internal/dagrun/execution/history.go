// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package execution stores completed local command invocations outside run status.
package execution

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/google/uuid"
)

type Log struct {
	Path       string
	Start, End int64
}

type Record struct {
	ID, Step       string
	StartedAt      time.Time
	ExitCode       int
	Failed         bool
	Stdout, Stderr Log
}

func dir(attemptDir, step string) string {
	return filepath.Join(attemptDir, "executions", fileutil.SafeKey(step))
}

// History uses the same namespace mapping as the attempt's status.
type History struct {
	Paths interface {
		StoreLog(string) string
		ResolveLog(string) string
	}
}

func For(attempt any) History {
	if provider, ok := attempt.(interface{ ExecutionHistory() History }); ok {
		return provider.ExecutionHistory()
	}
	return History{}
}

func (h History) Save(attemptDir string, r Record) error {
	if h.Paths != nil {
		r.Stdout.Path = h.Paths.StoreLog(r.Stdout.Path)
		r.Stderr.Path = h.Paths.StoreLog(r.Stderr.Path)
	}
	d := dir(attemptDir, r.Step)
	if err := os.MkdirAll(d, 0700); err != nil {
		return err
	}
	return fileutil.WriteJSONAtomic(filepath.Join(d, r.ID+".json"), r, 0600)
}

func (h History) Read(attemptDir, step, id string) (Record, error) {
	if uuid.Validate(id) != nil || len(id) != 36 {
		return Record{}, os.ErrNotExist
	}
	data, err := fileutil.ReadFile(filepath.Join(dir(attemptDir, step), id+".json"))
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err = json.Unmarshal(data, &r); err != nil {
		return Record{}, err
	}
	if r.Step != step || r.ID != id {
		return Record{}, os.ErrNotExist
	}
	if h.Paths != nil {
		r.Stdout.Path = h.Paths.ResolveLog(r.Stdout.Path)
		r.Stderr.Path = h.Paths.ResolveLog(r.Stderr.Path)
	}
	return r, nil
}

func (h History) List(attemptDir, step string) ([]Record, error) {
	entries, err := fileutil.ReadDir(dir(attemptDir, step))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []Record
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		r, err := h.Read(attemptDir, step, id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	slices.SortFunc(records, func(a, b Record) int { return cmp.Compare(b.StartedAt.UnixNano(), a.StartedAt.UnixNano()) })
	return records, nil
}

func (l Log) open() (*os.File, error) {
	f, err := fileutil.Open(l.Path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || l.Start < 0 || l.End < l.Start || info.Size() < l.End {
		_ = f.Close()
		return nil, io.ErrUnexpectedEOF
	}
	return f, nil
}

func (r Record) Verify() error {
	for _, l := range []Log{r.Stdout, r.Stderr} {
		f, err := l.open()
		if err != nil {
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
		if r.Stdout == r.Stderr {
			break
		}
	}
	return nil
}

// Page never reads past the end captured before the next automatic retry.
func (l Log) Page(offset int64) (string, int64, error) {
	f, err := l.open()
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	if offset < 0 || offset > l.End-l.Start {
		return "", 0, os.ErrInvalid
	}
	remaining := l.End - l.Start - offset
	b := make([]byte, min(remaining, 64<<10))
	if _, err := f.ReadAt(b, l.Start+offset); err != nil {
		return "", 0, err
	}
	var next int64
	if int64(len(b)) < remaining {
		i := len(b) - 1
		for i > len(b)-utf8.UTFMax && !utf8.RuneStart(b[i]) {
			i--
		}
		if !utf8.FullRune(b[i:]) {
			b = b[:i]
		}
		next = offset + int64(len(b))
	}
	return string(b), next, nil
}
