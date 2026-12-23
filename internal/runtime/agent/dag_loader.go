// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

var _ runtime.DAGLoader = &fallbackDAGLoader{}

type fallbackDAGLoader struct {
	// caller is the DAG whose steps name the DAGs to load.
	caller *ir.DAG
	local  dagDetailsLoader
	remote RemoteDAGLoader
}

type dagDetailsLoader interface {
	GetDetails(context.Context, string, persis.DAGLoadOptions) (*ir.DAG, error)
}

func newDAGLoader(caller *ir.DAG, local dagDetailsLoader, remote RemoteDAGLoader) *fallbackDAGLoader {
	return &fallbackDAGLoader{caller: caller, local: local, remote: remote}
}

func (l *fallbackDAGLoader) GetDAG(ctx context.Context, name string) (*ir.DAG, error) {
	if l.local == nil {
		logger.Info(ctx, "No local DAG store, trying remote fallback", tag.SubDAG(name))
		if l.remote == nil {
			return nil, fmt.Errorf("no local DAG store and no remote loader configured for DAG %s", name)
		}
		remoteDAG, remoteErr := l.remote(ctx, name)
		if remoteErr != nil {
			logger.Warn(ctx, "Remote DAG fallback failed", tag.SubDAG(name), tag.Error(remoteErr))
			return nil, fmt.Errorf("remote DAG load failed for %s: %w", name, remoteErr)
		}
		if remoteDAG == nil {
			return nil, fmt.Errorf("DAG %s not found locally or remotely", name)
		}
		logger.Info(ctx, "DAG loaded from remote fallback", tag.SubDAG(name))
		return remoteDAG, nil
	}

	dag, err := l.local.GetDetails(ctx, name, persis.DAGLoadOptions{})
	if err == nil {
		l.nameBesideCaller(name, dag)
		return dag, nil
	}
	// Only fallback to remote for not-found errors; propagate other errors directly
	if !errors.Is(err, persis.ErrDAGNotFound) {
		return nil, err
	}
	// Try remote fallback if configured
	if l.remote == nil {
		return nil, err
	}
	logger.Info(ctx, "DAG not found locally, trying remote fallback",
		tag.SubDAG(name),
	)
	remoteDAG, remoteErr := l.remote(ctx, name)
	if remoteErr != nil {
		logger.Warn(ctx, "Remote DAG fallback failed",
			tag.SubDAG(name),
			tag.Error(remoteErr),
		)
		return nil, err // Return the original local error
	}
	if remoteDAG == nil {
		return nil, err // Return the original local error
	}
	logger.Info(ctx, "DAG loaded from remote fallback",
		tag.SubDAG(name),
	)
	return remoteDAG, nil
}

// nameBesideCaller names dag, which name found, in its workload identities by
// its path beside the caller's entry in the DAG directory. The lookup also
// searches where the links of the caller's file lead, and that place can
// change. A DAG that is found anywhere else keeps its own entry.
func (l *fallbackDAGLoader) nameBesideCaller(name string, dag *ir.DAG) {
	if l.caller.IdentityFile == "" || l.caller.SourceFile == "" {
		return
	}
	rel, err := filepath.Rel(filepath.Dir(l.caller.SourceFile), dag.SubjectFile())
	if err != nil || !filepath.IsLocal(rel) ||
		fileutil.TrimYAMLFileExtension(rel) != fileutil.TrimYAMLFileExtension(filepath.Clean(filepath.FromSlash(name))) {
		return
	}
	entry := filepath.Join(filepath.Dir(l.caller.IdentityFile), rel)
	if spec.EntryLeadsTo(entry, dag.SourceFile) {
		dag.IdentityFile = entry
	}
}
