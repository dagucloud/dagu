// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package logpath

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	// ForeachExecutionPageSize bounds both an index segment and a history page.
	ForeachExecutionPageSize = 32
	foreachIndexDir          = "execution-index"
	foreachIndexHead         = "head.json"
)

type foreachIndexHeadRecord struct {
	Count  int    `json:"count"`
	Latest string `json:"latest"`
}

func readForeachIndexFile(path string, dst any) (bool, error) {
	data, err := fileutil.ReadFile(path) //nolint:gosec // path starts at a recorded log directory
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(data, dst)
}

func readForeachHead(root string) (foreachIndexHeadRecord, bool, error) {
	var head foreachIndexHeadRecord
	found, err := readForeachIndexFile(filepath.Join(root, foreachIndexDir, foreachIndexHead), &head)
	if err == nil && found && (head.Count < 1 || !foreachExecutionIDPattern.MatchString(head.Latest)) {
		err = errors.New("invalid foreach execution index head")
	}
	return head, found, err
}

func readLegacyForeachExecutions(root string) ([]ir.ForeachExecution, error) {
	var entries []ir.ForeachExecution
	_, err := readForeachIndexFile(filepath.Join(root, ForeachExecutionsFile), &entries)
	return entries, err
}

func latestForeachExecution(root string) (string, error) {
	head, found, err := readForeachHead(root)
	if found || err != nil {
		return head.Latest, err
	}
	legacy, err := readLegacyForeachExecutions(root)
	if err != nil || len(legacy) == 0 {
		return "", err
	}
	id := legacy[len(legacy)-1].ID
	if !foreachExecutionIDPattern.MatchString(id) {
		return "", errors.New("invalid ID in foreach execution index")
	}
	return id, nil
}

func foreachSegmentPath(indexDir string, segment int) string {
	return filepath.Join(indexDir, strconv.Itoa(segment)+".json")
}

func readForeachSegment(indexDir string, segment int) ([]ir.ForeachExecution, error) {
	var entries []ir.ForeachExecution
	found, err := readForeachIndexFile(foreachSegmentPath(indexDir, segment), &entries)
	if err == nil && (!found || len(entries) > ForeachExecutionPageSize) {
		err = fmt.Errorf("invalid foreach index segment %d", segment)
	}
	return entries, err
}

// AppendForeachExecution publishes one completed item list. A foreach step
// expands serially within its attempt. Only the partially filled segment and
// the head are replaced. The head commits the count after the segment exists.
func AppendForeachExecution(root string, entry ir.ForeachExecution) error {
	head, found, err := readForeachHead(root)
	if err != nil {
		return err
	}
	indexDir := filepath.Join(root, foreachIndexDir)
	if err := os.MkdirAll(indexDir, 0o750); err != nil {
		return err
	}

	var tail []ir.ForeachExecution
	if !found {
		// Convert a legacy index once, when its next expansion is written.
		// Readers can keep using the old file until the new head is published.
		legacy, err := readLegacyForeachExecutions(root)
		if err != nil {
			return err
		}
		for len(legacy) >= ForeachExecutionPageSize {
			if err := fileutil.WriteJSONAtomic(foreachSegmentPath(indexDir, head.Count/ForeachExecutionPageSize), legacy[:ForeachExecutionPageSize], 0o600); err != nil {
				return err
			}
			legacy = legacy[ForeachExecutionPageSize:]
			head.Count += ForeachExecutionPageSize
		}
		tail = legacy
		head.Count += len(tail)
	} else if committed := head.Count % ForeachExecutionPageSize; committed != 0 {
		tail, err = readForeachSegment(indexDir, head.Count/ForeachExecutionPageSize)
		if err != nil {
			return err
		}
		if len(tail) < committed {
			return errors.New("incomplete foreach execution segment")
		}
		// An interrupted writer can leave one entry past the committed count.
		tail = tail[:committed]
	}

	if err := fileutil.WriteJSONAtomic(foreachSegmentPath(indexDir, head.Count/ForeachExecutionPageSize), append(tail, entry), 0o600); err != nil {
		return err
	}
	return fileutil.WriteJSONAtomic(filepath.Join(indexDir, foreachIndexHead), foreachIndexHeadRecord{
		Count: head.Count + 1, Latest: entry.ID,
	}, 0o600)
}

// ReadForeachExecutionPage reads one page of history, with page one holding
// the most recent expansions. Entries within a page are oldest first.
func ReadForeachExecutionPage(root string, page int) ([]ir.ForeachExecution, int, error) {
	head, found, err := readForeachHead(root)
	if err != nil {
		return nil, 0, err
	}
	var legacy []ir.ForeachExecution
	if !found {
		legacy, err = readLegacyForeachExecutions(root)
		if err != nil {
			return nil, 0, err
		}
		head.Count = len(legacy)
	}

	offset := max(1, page) - 1
	if head.Count == 0 || offset > (head.Count-1)/ForeachExecutionPageSize {
		return nil, head.Count, nil
	}
	end := head.Count - offset*ForeachExecutionPageSize
	start := max(0, end-ForeachExecutionPageSize)
	if !found {
		return legacy[start:end], head.Count, nil
	}

	entries := make([]ir.ForeachExecution, 0, end-start)
	for start < end {
		segment, from := start/ForeachExecutionPageSize, start%ForeachExecutionPageSize
		part, err := readForeachSegment(filepath.Join(root, foreachIndexDir), segment)
		if err != nil {
			return nil, 0, err
		}
		count := min(end-start, ForeachExecutionPageSize-from)
		if from+count > len(part) {
			return nil, 0, errors.New("incomplete foreach execution segment")
		}
		entries = append(entries, part[from:from+count]...)
		start += count
	}
	return entries, head.Count, nil
}
