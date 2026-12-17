// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/uuid"
)

const (
	maxExternalJobs     = 32
	maxExternalJobLine  = 4 << 10
	maxExternalJobInput = 256 << 10
)

type externalJobRegistration struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	Status   string `json:"status"`
	URL      string `json:"url"`
}

// externalJobRecorder reads the file descriptor Dagu created. A rename or
// replacement of the path cannot redirect the reader to a different file.
type externalJobRecorder struct {
	file      *os.File
	owner     ir.ExternalJob
	prior     []ir.ExternalJob
	current   []externalJobRegistration
	offset    int64
	buffer    [maxExternalJobLine]byte
	warned    bool
	stopped   bool
	truncated bool
}

func openExternalJobs(ctx context.Context, node *Node) (context.Context, *externalJobRecorder, error) {
	dir, err := filepath.Abs(os.TempDir())
	if err != nil {
		return ctx, nil, fmt.Errorf("resolve external job registration directory: %w", err)
	}
	file, err := os.CreateTemp(dir, "dagu-external-jobs-*")
	if err != nil {
		return ctx, nil, fmt.Errorf("create external job registration file: %w", err)
	}
	dagCtx, _ := LookupDAGContext(ctx)
	state := node.State()
	jobs := &externalJobRecorder{
		file: file,
		owner: ir.ExternalJob{
			RunAttemptID: dagCtx.AttemptID,
			ExecutionID:  uuid.NewString(),
			RetryCount:   state.RetryCount,
		},
		prior:     state.ExternalJobs,
		truncated: state.ExternalJobsTruncated,
	}
	env := GetEnv(ctx)
	env.Scope = env.Scope.WithEntry(runenv.EnvKeyExternalJobsFile, file.Name(), cmnvalue.EnvSourceStepEnv)
	return WithEnv(ctx, env), jobs, nil
}

func (r *externalJobRecorder) close() error {
	return errors.Join(r.file.Close(), fileutil.Remove(r.file.Name()))
}

// capture consumes complete lines, leaving the offset at an unfinished line
// so a writer can finish appending it before the next capture.
func (r *externalJobRecorder) capture(ctx context.Context, node *Node) bool {
	if r.stopped {
		return false
	}
	changed := false
	for r.offset < maxExternalJobInput {
		window := r.buffer[:min(int64(len(r.buffer)), maxExternalJobInput-r.offset)]
		n, err := r.file.ReadAt(window, r.offset)
		data := window[:n]
		newline := bytes.LastIndexByte(data, '\n')
		if newline >= 0 {
			for line := range bytes.SplitSeq(data[:newline], []byte{'\n'}) {
				changed = r.register(ctx, node.Name(), line) || changed
			}
			r.offset += int64(newline + 1)
		}
		if err != nil && err != io.EOF {
			r.stop(ctx, node.Name(), "Could not read external job registrations")
			break
		}
		if newline < 0 && n == len(window) {
			r.stop(ctx, node.Name(), "External job registration input exceeded the size limit")
			break
		}
		if err == io.EOF {
			break
		}
	}
	if r.offset == maxExternalJobInput {
		r.stop(ctx, node.Name(), "External job registrations reached the input size limit")
	}
	if !changed {
		return false
	}
	jobs := make([]ir.ExternalJob, 0, min(maxExternalJobs, len(r.prior)+len(r.current)))
	dropped := max(0, len(r.prior)+len(r.current)-maxExternalJobs)
	r.truncated = r.truncated || dropped > 0
	jobs = append(jobs, r.prior[dropped:]...)
	for _, record := range r.current {
		job := r.owner
		job.Provider, job.ID, job.Status, job.URL = record.Provider, record.ID, record.Status, record.URL
		jobs = append(jobs, node.outputs.maskExternalJob(job))
	}
	state := node.State()
	if slices.Equal(jobs, state.ExternalJobs) && r.truncated == state.ExternalJobsTruncated {
		return false
	}
	node.setExternalJobs(jobs, r.truncated)
	return true
}

func (r *externalJobRecorder) register(ctx context.Context, step string, line []byte) bool {
	var record externalJobRegistration
	if !utf8.Valid(line) || json.Unmarshal(line, &record) != nil ||
		!validExternalJobText(record.Provider, 64) || !validExternalJobText(record.ID, 256) ||
		!validExternalJobText(record.Status, 64) {
		if !r.warned {
			logger.Warn(ctx, "Ignored an invalid external job registration", tag.Step(step))
			r.warned = true
		}
		return false
	}
	if record.URL != "" && !ir.SafeExternalJobURL(record.URL) {
		record.URL = ""
	}
	for i, previous := range r.current {
		if previous.Provider == record.Provider && previous.ID == record.ID {
			if previous == record {
				return false
			}
			r.current[i] = record
			return true
		}
	}
	if len(r.current) == maxExternalJobs {
		r.truncated = true
		copy(r.current, r.current[1:])
		r.current[len(r.current)-1] = record
	} else {
		r.current = append(r.current, record)
	}
	return true
}

func (r *externalJobRecorder) stop(ctx context.Context, step, message string) {
	logger.Warn(ctx, message, tag.Step(step))
	r.stopped = true
}

func validExternalJobText(value string, maxSize int) bool {
	return len(value) > 0 && len(value) <= maxSize && value == strings.TrimSpace(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}
