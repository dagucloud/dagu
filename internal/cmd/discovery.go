// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/persis/file/discovery"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/google/uuid"
)

// serverInstance identifies a server process to health requests and in its
// discovery records.
type serverInstance struct {
	// id is a random UUID, new each time the process starts.
	id string
	// profileID is the ID of the profile the server serves, or empty when it
	// cannot be resolved.
	profileID desktop.ProfileID
}

// serverRecords are the discovery records of a server: a shared one in the
// data folder and, when the server holds a start lock in the runtime folder,
// a private one there. The server writes them once it listens and removes
// them when it stops, both under the start lock.
type serverRecords struct {
	record  discovery.Record
	folders []discovery.Folder

	mu sync.Mutex
	// withdrawn is set once the records are removed, so that a server that
	// stops while it starts writes none after.
	withdrawn bool
}

// newServerInstance returns the instance of a server process that serves the
// profile of cfg. A server that takes the profile lock fails without the
// profile ID; another reports none.
func newServerInstance(ctx context.Context, cfg *config.Config, locksProfile bool) (serverInstance, error) {
	id, err := profileID(cfg)
	if err != nil {
		if locksProfile {
			return serverInstance{}, err
		}
		logger.Warn(ctx, "Cannot resolve the profile ID; health reports none", tag.Error(err))
	}
	return serverInstance{id: uuid.NewString(), profileID: id}, nil
}

// apiOption makes health report the instance.
func (i serverInstance) apiOption() frontend.ServerOption {
	return frontend.WithAPIOption(apiv1.WithServerInstance(i.id, string(i.profileID)))
}

// openServerRecords returns the records of a server of instance, with a
// private record when hold has a runtime folder, and removes stale records
// from their folders.
func openServerRecords(ctx context.Context, cfg *config.Config, instance serverInstance, hold *profileHold) (*serverRecords, error) {
	basePath, err := frontend.BasePath(ctx, cfg)
	if err != nil {
		return nil, err
	}
	apiPath, err := frontend.APIPath(ctx, cfg)
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	folders := []discovery.Folder{discovery.Shared(cfg.Paths.DataDir)}
	if hold != nil {
		folders = append(folders, discovery.Private(hold.folder.Path()))
	}
	for _, folder := range folders {
		if err := folder.RemoveStale(host); err != nil {
			logger.Warn(ctx, "Failed to remove stale discovery records", tag.Error(err))
		}
	}
	return &serverRecords{
		record: discovery.Record{
			InstanceID: instance.id,
			ProfileID:  string(instance.profileID),
			Version:    config.Version,
			Host:       host,
			PID:        os.Getpid(),
			StartedAt:  processStartedAt(),
			BasePath:   basePath,
			APIPath:    apiPath,
		},
		folders: folders,
	}, nil
}

// publish writes the records of a server that listens at url, or not on
// TCP when url is empty, serves the local socket when localSocket is set,
// and runs the coordinator at coordinator, or none when it is empty. It writes nothing once the records
// are withdrawn. The records are for information, so a failed write is
// logged and the server serves on.
func (r *serverRecords) publish(ctx context.Context, url string, localSocket bool, coordinator string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.withdrawn {
		return
	}
	record := r.record
	if url != "" {
		record.URL = &url
	}
	record.LocalSocket = localSocket
	record.Coordinator = coordinator
	for _, folder := range r.folders {
		if err := folder.Write(record); err != nil {
			logger.Warn(ctx, "Failed to write a discovery record", tag.Error(err))
		}
	}
}

// withdraw removes the records of the server, and keeps them from being
// written after.
func (r *serverRecords) withdraw(ctx context.Context) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.withdrawn = true
	r.remove(ctx)
}

// unpublish removes the records of the server, which a later publish writes
// again, as when the migration gate closes before the server's own
// listeners open.
func (r *serverRecords) unpublish(ctx context.Context) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.remove(ctx)
}

// remove removes the records from their folders. The caller holds r.mu.
func (r *serverRecords) remove(ctx context.Context) {
	for _, folder := range r.folders {
		if err := folder.Remove(r.record.InstanceID); err != nil {
			logger.Warn(ctx, "Failed to remove a discovery record", tag.Error(err))
		}
	}
}

// processStartedAt returns when the process started, as the OS records it,
// so that a reader can compare it with the process that has the PID. It
// returns zero when the OS does not tell, which a reader takes as unknown.
func processStartedAt() time.Time {
	if startedAt, ok := procutil.StartTime(os.Getpid()); ok {
		return time.UnixMilli(startedAt).UTC()
	}
	return time.Time{}
}
