// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type artifactHandler struct {
	dagRunRepository   *persis.DAGRunRepository
	attemptValidator   func(context.Context, attemptIdentity) error
	foreachLogDir      string
	foreachDestination string
	foreachStage       string
	foreachBuffer      *bufio.Writer
}

type artifactWriter struct {
	file            *os.File
	buffer          *bufio.Writer
	tempPath        string
	finalPath       string
	bytesSinceFlush uint64
}

const artifactFlushThreshold = 64 * 1024
const foreachHistoryComplete = ".history-complete"

func newArtifactHandler(dagRunRepository *persis.DAGRunRepository) *artifactHandler {
	return &artifactHandler{dagRunRepository: dagRunRepository}
}

func (w *artifactWriter) write(data []byte) (int, error) {
	n, err := w.buffer.Write(data)
	if err != nil {
		return n, err
	}
	w.bytesSinceFlush += uint64(n) // #nosec G115 -- n is non-negative from successful Write
	if w.bytesSinceFlush < artifactFlushThreshold {
		return n, nil
	}
	if err := w.buffer.Flush(); err != nil {
		return n, fmt.Errorf("flush artifact buffer for %s: %w", w.tempPath, err)
	}
	w.bytesSinceFlush = 0
	return n, nil
}

func (w *artifactWriter) close() error {
	return errors.Join(w.buffer.Flush(), fileutil.Sync(w.file), w.file.Close())
}

func (h *artifactHandler) handleStream(stream coordinatorv1.CoordinatorService_StreamArtifactsServer) error {
	ctx := stream.Context()
	var chunksReceived uint64
	var bytesWritten uint64
	var validatedIdentity *attemptIdentity
	activeWriters := make(map[string]*artifactWriter)
	var digest hash.Hash
	if h.foreachLogDir != "" {
		digest = sha256.New()
	}
	archiveComplete := false

	defer func() {
		for key := range activeWriters {
			_ = h.closeWriter(activeWriters, key, false)
		}
		if h.foreachStage != "" {
			_ = fileutil.RemoveAll(h.foreachStage)
		}
	}()

	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			if digest != nil {
				if !archiveComplete {
					return status.Error(codes.InvalidArgument, "missing foreach archive completion marker")
				}
				if h.attemptValidator != nil && validatedIdentity != nil {
					if err := h.attemptValidator(ctx, *validatedIdentity); err != nil {
						return err
					}
				}
				if err := h.publishForeachHistory(ctx, digest.Sum(nil)); err != nil {
					return err
				}
			}
			return stream.SendAndClose(&coordinatorv1.StreamArtifactsResponse{
				ChunksReceived:  chunksReceived,
				BytesWritten:    bytesWritten,
				ArchiveComplete: archiveComplete,
			})
		}
		if err != nil {
			return fmt.Errorf("failed to receive artifact chunk: %w", err)
		}
		if archiveComplete {
			return status.Error(codes.InvalidArgument, "data after foreach archive completion")
		}

		chunksReceived++
		key := h.streamKey(chunk)

		if h.attemptValidator != nil || h.foreachLogDir != "" {
			identity, identityErr := artifactChunkIdentity(chunk)
			if identityErr != nil {
				return status.Error(codes.InvalidArgument, identityErr.Error())
			}
			if validatedIdentity != nil {
				if identity != *validatedIdentity {
					return status.Error(codes.FailedPrecondition, "artifact stream attempt identity changed")
				}
			} else {
				if h.attemptValidator != nil {
					if err := h.attemptValidator(ctx, identity); err != nil {
						return err
					}
				}
				validatedIdentity = &identity
			}
		}

		if digest != nil && chunk.ArchiveComplete {
			if h.foreachStage == "" || len(activeWriters) != 0 ||
				chunk.RelativePath != "" || len(chunk.Data) != 0 || chunk.IsFinal {
				return status.Error(codes.InvalidArgument, "invalid foreach archive completion marker")
			}
			archiveComplete = true
			continue
		}
		if len(chunk.Data) == 0 && !chunk.IsFinal {
			continue
		}
		if digest != nil {
			// The file boundaries and lengths make the digest unambiguous.
			var header [17]byte
			binary.LittleEndian.PutUint64(header[:8], uint64(len(chunk.RelativePath)))
			binary.LittleEndian.PutUint64(header[8:16], uint64(len(chunk.Data)))
			if chunk.IsFinal {
				header[16] = 1
			}
			_, _ = digest.Write(header[:])
			_, _ = io.WriteString(digest, chunk.RelativePath)
			_, _ = digest.Write(chunk.Data)
		}

		writer, err := h.getOrCreateWriter(ctx, chunk, activeWriters)
		if err != nil {
			return fmt.Errorf("failed to create artifact writer: %w", err)
		}

		if len(chunk.Data) > 0 {
			n, err := writer.write(chunk.Data)
			if err != nil {
				return fmt.Errorf("failed to write artifact data: %w", err)
			}
			if n > 0 {
				bytesWritten += uint64(n) // #nosec G115 -- n is non-negative from successful Write
			}
		}

		if chunk.IsFinal {
			if _, err := h.archiveDir(ctx, chunk); err != nil {
				_ = h.closeWriter(activeWriters, key, false)
				return fmt.Errorf("failed to validate artifact finalization: %w", err)
			}
			if err := h.closeWriter(activeWriters, key, true); err != nil {
				return fmt.Errorf("failed to finalize artifact: %w", err)
			}
		}
	}
}

func (h *artifactHandler) streamKey(chunk *coordinatorv1.ArtifactChunk) string {
	relPath := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(chunk.RelativePath, "\\", "/")), "/")
	return fmt.Sprintf("%s/%s/%s/%s",
		chunk.DagName,
		chunk.DagRunId,
		chunk.AttemptId,
		relPath,
	)
}

func (h *artifactHandler) getOrCreateWriter(
	ctx context.Context,
	chunk *coordinatorv1.ArtifactChunk,
	activeWriters map[string]*artifactWriter,
) (*artifactWriter, error) {
	key := h.streamKey(chunk)
	if w, ok := activeWriters[key]; ok {
		return w, nil
	}

	filePath, err := h.artifactFilePath(ctx, chunk)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(filePath), 0o750); err != nil {
		return nil, fmt.Errorf("failed to create artifact directory: %w", err)
	}

	file, err := os.CreateTemp(filepath.Dir(filePath), ".dagu-artifact-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temporary artifact file: %w", err)
	}

	var buffer *bufio.Writer
	if h.foreachStage != "" && len(activeWriters) == 0 {
		if h.foreachBuffer == nil {
			h.foreachBuffer = bufio.NewWriterSize(file, artifactFlushThreshold)
		} else {
			h.foreachBuffer.Reset(file)
		}
		buffer = h.foreachBuffer
	} else {
		buffer = bufio.NewWriterSize(file, artifactFlushThreshold)
	}
	w := &artifactWriter{
		file:      file,
		buffer:    buffer,
		tempPath:  file.Name(),
		finalPath: filePath,
	}

	activeWriters[key] = w
	return w, nil
}

func (h *artifactHandler) artifactFilePath(ctx context.Context, chunk *coordinatorv1.ArtifactChunk) (string, error) {
	archiveDir, err := h.archiveDir(ctx, chunk)
	if err != nil {
		return "", err
	}
	filePath, err := fileutil.ResolvePathWithinBase(archiveDir, chunk.RelativePath)
	if h.foreachStage != "" && filePath == filepath.Join(archiveDir, foreachHistoryComplete) {
		return "", errors.New("reserved foreach history path")
	}
	if err != nil {
		return "", fmt.Errorf("resolve artifact path %q: %w", chunk.RelativePath, err)
	}
	return filePath, nil
}

func (h *artifactHandler) archiveDir(ctx context.Context, chunk *coordinatorv1.ArtifactChunk) (string, error) {
	if h.foreachStage != "" {
		return h.foreachStage, nil
	}
	var (
		attempt dagrun.Attempt
		err     error
	)
	if chunk.RootDagRunId != "" && chunk.RootDagRunId != chunk.DagRunId {
		attempt, err = h.dagRunRepository.FindSubAttempt(ctx, ir.DAGRunRef{
			Name: chunk.RootDagRunName,
			ID:   chunk.RootDagRunId,
		}, chunk.DagRunId)
	} else {
		attempt, err = h.dagRunRepository.FindAttempt(ctx, ir.DAGRunRef{
			Name: chunk.DagName,
			ID:   chunk.DagRunId,
		})
	}
	if err != nil {
		return "", fmt.Errorf("find DAG run attempt for artifacts: %w", err)
	}

	runStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return "", fmt.Errorf("read DAG run status for artifacts: %w", err)
	}
	if runStatus == nil {
		return "", fmt.Errorf("status is not available for dag run %s", chunk.DagRunId)
	}
	if h.foreachLogDir != "" {
		if chunk.AttemptId == "" || chunk.AttemptId != runStatus.AttemptID || runStatus.Log == "" {
			return "", fmt.Errorf("foreach history attempt %q has no matching log directory", chunk.AttemptId)
		}
		// The recorded scheduler log and step logs share the attempt
		// directory, including when the run continued in a legacy layout.
		rel, err := filepath.Rel(h.foreachLogDir, filepath.Dir(runStatus.Log))
		if err != nil {
			return "", err
		}
		dir, err := fileutil.ResolvePathWithinBase(h.foreachLogDir, filepath.ToSlash(filepath.Join(rel, logpath.ForeachLogDirName)))
		if err != nil {
			return "", fmt.Errorf("resolve foreach history directory: %w", err)
		}
		if err := os.MkdirAll(h.foreachLogDir, 0o750); err != nil {
			return "", err
		}
		root, err := os.OpenRoot(h.foreachLogDir)
		if err != nil {
			return "", err
		}
		defer func() { _ = root.Close() }()
		if err := root.MkdirAll(rel, 0o750); err != nil {
			return "", err
		}
		existingParent, err := fileutil.ResolveExistingPathWithinBase(h.foreachLogDir, filepath.ToSlash(rel))
		if err != nil {
			return "", fmt.Errorf("validate foreach history parent: %w", err)
		}
		stage, err := os.MkdirTemp(existingParent, ".dagu-foreach-*")
		if err != nil {
			return "", fmt.Errorf("create foreach history staging directory: %w", err)
		}
		h.foreachStage = stage
		h.foreachDestination = filepath.Join(existingParent, filepath.Base(dir))
		return stage, nil
	}
	if runStatus.ArchiveDir == "" {
		return "", fmt.Errorf("artifact directory is not available for dag run %s", chunk.DagRunId)
	}
	if chunk.AttemptId != "" && runStatus.AttemptID != "" && chunk.AttemptId != runStatus.AttemptID {
		return "", fmt.Errorf("artifact chunk attempt %q does not match latest attempt %q for dag run %s", chunk.AttemptId, runStatus.AttemptID, chunk.DagRunId)
	}

	return runStatus.ArchiveDir, nil
}

// publishForeachHistory exposes all records at once. A retry after an
// ambiguous acknowledgement can find the already published attempt tree.
func (h *artifactHandler) publishForeachHistory(ctx context.Context, digest []byte) error {
	if err := fileutil.WriteFileAtomic(filepath.Join(h.foreachStage, foreachHistoryComplete), digest, 0o600); err != nil {
		return err
	}
	err := fileutil.RenameDirNoReplace(ctx, h.foreachStage, h.foreachDestination)
	if err != nil {
		existing, readErr := fileutil.ReadFile(filepath.Join(h.foreachDestination, foreachHistoryComplete))
		if readErr == nil {
			if bytes.Equal(existing, digest) {
				return fileutil.SyncDir(filepath.Dir(h.foreachDestination))
			}
			return status.Error(codes.AlreadyExists, "published foreach history differs from replay")
		}
		return fmt.Errorf("publish foreach history: %w", err)
	}
	h.foreachStage = ""
	return fileutil.SyncDir(filepath.Dir(h.foreachDestination))
}

func (h *artifactHandler) closeWriter(
	activeWriters map[string]*artifactWriter,
	key string,
	commit bool,
) error {
	w, ok := activeWriters[key]
	if !ok {
		return nil
	}
	delete(activeWriters, key)

	if err := w.close(); err != nil {
		_ = fileutil.Remove(w.tempPath)
		return err
	}
	if commit {
		if err := fileutil.ReplaceFile(w.tempPath, w.finalPath); err != nil {
			_ = fileutil.Remove(w.tempPath)
			return err
		}
		return nil
	}
	if err := fileutil.Remove(w.tempPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove temporary artifact file: %w", err)
	}
	return nil
}
