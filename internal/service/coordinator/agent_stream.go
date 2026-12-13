// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The stream file of an agent.run step on a worker. A worker sends each
// record of the file as one upload, in one log stream. The coordinator stages
// the upload in a file of its temp folder and adds it to the stream file at
// its final chunk, at most once for each upload identity, and only when its
// order is above that of the last record added. An upload whose stream ends
// before its final chunk is dropped with its staged file.
//
//	worker --chunks--> staged file --final chunk--> stream file + commit record
//	                        |
//	                        +-- stream ends first: removed

// agentStreamStagePrefix starts the name of a staged upload in the temp
// folder of the coordinator.
const agentStreamStagePrefix = "dagu-coordinator-agent-stream-"

// agentStreamUploads holds the staged uploads of one log stream.
type agentStreamUploads struct {
	handler *logHandler
	staged  map[string]*stagedAgentStream
}

// stagedAgentStream is an upload whose final chunk has not arrived yet.
type stagedAgentStream struct {
	uploadID string
	order    uint64
	file     *os.File
}

// agentStreamCommit is the content of the commit record of a stream file.
type agentStreamCommit struct {
	// Upload is the identity of the last record that the file received, and
	// Order its order.
	Upload string `json:"upload"`
	Order  uint64 `json:"order"`
	// Size is the size of the file with that record.
	Size int64 `json:"size"`
}

func newAgentStreamUploads(h *logHandler) *agentStreamUploads {
	return &agentStreamUploads{handler: h, staged: make(map[string]*stagedAgentStream)}
}

// receive stages the data of chunk, or adds its upload to the stream file at
// its final chunk. It returns the bytes that it staged.
func (u *agentStreamUploads) receive(chunk *coordinatorv1.LogChunk) (int, error) {
	if chunk.GetUploadId() == "" || chunk.GetUploadOrder() == 0 || chunk.HasByteOffset() {
		return 0, status.Error(codes.InvalidArgument, "an agent stream chunk needs upload_id, upload_order and no byte_offset")
	}
	key := u.handler.streamKey(chunk)
	upload := u.staged[key]
	if upload != nil && (upload.uploadID != chunk.GetUploadId() || upload.order != chunk.GetUploadOrder()) {
		return 0, status.Error(codes.InvalidArgument, "agent stream upload changed before its final chunk")
	}
	if chunk.IsFinal {
		delete(u.staged, key)
		var record *os.File
		if upload != nil {
			defer upload.remove()
			record = upload.file
		}
		err := commitAgentStream(u.handler.logFilePath(chunk), chunk.GetUploadId(), chunk.GetUploadOrder(), record)
		if errors.Is(err, errAgentStreamSuperseded) {
			return 0, status.Error(codes.FailedPrecondition, err.Error())
		}
		if err != nil {
			return 0, status.Errorf(codes.Internal, "failed to add the agent stream record: %v", err)
		}
		return 0, nil
	}
	if len(chunk.Data) == 0 {
		return 0, nil
	}
	if upload == nil {
		file, err := os.CreateTemp(u.handler.stageDir, agentStreamStagePrefix+"*")
		if err != nil {
			return 0, status.Errorf(codes.Internal, "failed to stage the agent stream record: %v", err)
		}
		upload = &stagedAgentStream{uploadID: chunk.GetUploadId(), order: chunk.GetUploadOrder(), file: file}
		u.staged[key] = upload
	}
	n, err := upload.file.Write(chunk.Data)
	if err != nil {
		return n, status.Errorf(codes.Internal, "failed to stage the agent stream record: %v", err)
	}
	return n, nil
}

// discard drops each upload whose final chunk did not arrive.
func (u *agentStreamUploads) discard() {
	for key, upload := range u.staged {
		upload.remove()
		delete(u.staged, key)
	}
}

func (s *stagedAgentStream) remove() {
	_ = s.file.Close()
	_ = fileutil.Remove(s.file.Name())
}

// agentStreamLocks orders the commits to each stream file.
var agentStreamLocks keyedMutex

// errAgentStreamSuperseded refuses a record whose order is not above that of
// the last record that the stream file received, such as one of a stream
// that its worker gave up on before a later record arrived.
var errAgentStreamSuperseded = errors.New("a later record of the agent stream was added already")

// commitAgentStream adds record, or nothing when it is nil, to the stream
// file at path as the upload uploadID of order, unless the last record that
// the file received is that upload. The commit record next to the file names
// the last upload, its order, and the size of the file after it, so a commit
// that stopped halfway is cut away by the next one.
func commitAgentStream(path, uploadID string, order uint64, record *os.File) error {
	unlock := agentStreamLocks.lock(path)
	defer unlock()

	commitPath := path + logpath.AgentStreamCommitSuffix
	last, err := readAgentStreamCommit(path, commitPath)
	if err != nil {
		return err
	}
	switch {
	case last.Upload == uploadID && last.Order == order:
		return nil
	case last.Upload != "" && order <= last.Order:
		return errAgentStreamSuperseded
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	file, err := fileutil.OpenOrCreateFileForRandomWrite(path)
	if err != nil {
		return err
	}
	size, err := appendAgentStream(file, last.Size, record)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	data, err := json.Marshal(agentStreamCommit{Upload: uploadID, Order: order, Size: size})
	if err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(commitPath, data, 0o600)
}

// readAgentStreamCommit returns the commit record at commitPath. With no
// record, the file at path holds no upload, and its size is that of path.
func readAgentStreamCommit(path, commitPath string) (agentStreamCommit, error) {
	var last agentStreamCommit
	data, err := os.ReadFile(commitPath) //nolint:gosec // commitPath is derived from the log directory.
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &last); err != nil {
			return last, fmt.Errorf("read the commit record: %w", err)
		}
		return last, nil
	case !errors.Is(err, os.ErrNotExist):
		return last, err
	}
	info, err := os.Stat(path)
	switch {
	case err == nil:
		last.Size = info.Size()
	case !errors.Is(err, os.ErrNotExist):
		return last, err
	}
	return last, nil
}

// appendAgentStream writes record into file at size, cuts away whatever
// followed size, and returns the new size of the file.
func appendAgentStream(file *os.File, size int64, record *os.File) (int64, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() < size {
		return 0, fmt.Errorf("the stream file has %d bytes, fewer than its records", info.Size())
	}
	if err := file.Truncate(size); err != nil {
		return 0, err
	}
	if record != nil {
		if _, err := record.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
		n, err := io.Copy(io.NewOffsetWriter(file, size), record)
		if err != nil {
			return 0, err
		}
		size += n
	}
	return size, fileutil.Sync(file)
}

// removeStagedAgentStreams removes the uploads in dir that an earlier
// coordinator process of this host staged and did not finish. A process that
// still writes a staged file holds it open: on Unix its file stays readable
// through that handle, and Windows refuses to remove an open file.
func removeStagedAgentStreams(ctx context.Context, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), agentStreamStagePrefix) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if err := fileutil.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Debug(ctx, "Failed to remove a staged agent stream", slog.String("path", path), slog.String("error", err.Error()))
		}
	}
}

// keyedMutex holds one lock for each key in use.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

// lock takes the lock of key and returns the func that releases it.
func (k *keyedMutex) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*keyedLock)
	}
	l := k.locks[key]
	if l == nil {
		l = &keyedLock{}
		k.locks[key] = l
	}
	l.refs++
	k.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		k.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}
