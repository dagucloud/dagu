// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

// A report at runs lists the DAGs the server has, each with the SHA-256 of
// its file, so that Dagu Console can tell which servers have a DAG and
// whether its definition is the same on each. The file itself, which can
// hold secrets, is never sent. A report sends the list whole, and only when
// it differs from the list the last accepted report carried, or that list
// is inventoryResend old; a report without it leaves Dagu Console's list as
// it is.

const (
	// maxInventoryDAGs and maxInventoryBytes bound the DAGs one report
	// lists; dags_total counts them all.
	maxInventoryDAGs  = 10000
	maxInventoryBytes = 1 << 20
	// maxReportBytes is the largest report Dagu Console takes, decompressed.
	// The DAGs take only the room the rest of the report leaves, less
	// inventoryReserve for their field names and total.
	maxReportBytes   = 2 << 20
	inventoryReserve = 1 << 10
	// inventoryEvery is how long one listing of the DAGs serves reports. A
	// listing reads the DAG directories, so a DAG changed outside Dagu
	// reaches Dagu Console this long after at most, as service DAGs do.
	inventoryEvery = 5 * time.Minute
	// inventoryResend is how long after Dagu Console accepted the DAGs a
	// report sends them again unchanged, so that a list it lost, or began
	// to keep only after an upgrade, comes back within it.
	inventoryResend = time.Hour
)

// DAGFiles lists the DAG definitions of a store.
type DAGFiles interface {
	// DAGFiles returns each DAG with the file that defines it.
	DAGFiles(ctx context.Context) ([]DAGFile, error)
}

// DAGFile is a DAG and the file that defines it. Size and ModTime are the
// file's as the listing found it: reports read the file again only after
// either changes, and every time while ModTime is zero.
type DAGFile struct {
	Name    string
	Path    string
	Size    int64
	ModTime time.Time
}

// inventoryEntry is a DAG as a report lists it.
type inventoryEntry struct {
	// Project is zero while projects are off.
	Project  reportedProject `json:"project,omitzero"`
	Workflow string          `json:"workflow"`
	// SHA256 is the SHA-256 of the DAG file's bytes, in base64url without
	// padding.
	SHA256 string `json:"sha256"`
}

// projectDAG is a DAG file listed in its project.
type projectDAG struct {
	project reportedProject
	file    DAGFile
}

// inventory is one listing of the DAGs, ordered by project and name, up to
// maxInventoryDAGs.
type inventory struct {
	entries []inventoryEntry
	// sizes holds the encoded size of each entry.
	sizes []int
	// total counts every DAG listed.
	total int
	// digest identifies the entries and the total.
	digest string
}

// fileStamp identifies the bytes of a DAG file as a listing found them.
type fileStamp struct {
	path    string
	size    int64
	modTime int64
}

// dagInventory lists the DAGs for reports and tracks what Dagu Console holds
// of them. The report loop owns it.
type dagInventory struct {
	// fingerprints holds the fingerprint of each file of the last listing.
	fingerprints map[fileStamp]string
	// listed is the last listing, nil when it failed, and listedAt is when
	// it was made.
	listed   *inventory
	listedAt time.Time
	// sending is the digest of the DAGs the report in flight carries whole;
	// empty when it carries none, or only those that fit its room.
	sending string
	// held is the digest of the DAGs the last accepted report carried whole,
	// heldBy the server it reported as, and heldAt when it was accepted.
	held   string
	heldBy string
	heldAt time.Time
}

// fillInventory lists the DAGs in report when Dagu Console holds a different
// list, or one inventoryResend old. The DAGs are listed again at most every
// inventoryEvery.
func (r *Reporter) fillInventory(ctx context.Context, report *reportRequest, now time.Time) error {
	d := &r.inventory
	d.sending = ""
	if d.listedAt.IsZero() || now.Sub(d.listedAt) >= inventoryEvery {
		dags, ok := r.listDAGs(ctx)
		d.relist(ctx, dags, ok, now)
	}
	if d.listed == nil || (d.held == d.listed.digest && d.heldBy == report.ServerID && now.Sub(d.heldAt) < inventoryResend) {
		return nil
	}
	rest, err := json.Marshal(report)
	if err != nil {
		return err
	}
	entries, cut := d.listed.fit(maxReportBytes - inventoryReserve - len(rest))
	total := d.listed.total
	report.DAGs, report.DAGsTotal = entries, &total
	if !cut {
		d.sending = d.listed.digest
	}
	return nil
}

// accept records that Dagu Console accepted the report in flight, sent as
// serverID, at now.
func (d *dagInventory) accept(serverID string, now time.Time) {
	if d.sending == "" {
		return
	}
	d.held, d.heldBy, d.heldAt = d.sending, serverID, now
}

// forget drops what Dagu Console was told of the DAGs and the last listing,
// so that the next report that may list them lists them anew. Fingerprints
// are kept.
func (d *dagInventory) forget() {
	d.listed, d.listedAt = nil, time.Time{}
	d.sending, d.held, d.heldBy, d.heldAt = "", "", "", time.Time{}
}

// listDAGs lists the server's DAG files while projects are off, and those of
// every project otherwise. It returns false when a listing fails.
func (r *Reporter) listDAGs(ctx context.Context) ([]projectDAG, bool) {
	if r.projects == nil {
		if r.dags == nil {
			return nil, false
		}
		return listProjectDAGs(ctx, r.dags, reportedProject{}, nil)
	}
	projects, ok := r.projects()
	if !ok {
		return nil, false
	}
	var dags []projectDAG
	for _, p := range projects {
		if p.DAGs == nil {
			continue
		}
		if dags, ok = listProjectDAGs(ctx, p.DAGs, reportedProject{ID: p.ID, Name: p.Name, DisplayName: p.DisplayName}, dags); !ok {
			return nil, false
		}
	}
	return dags, true
}

// listProjectDAGs appends the DAG files of store, in project, to dags.
func listProjectDAGs(ctx context.Context, store DAGFiles, project reportedProject, dags []projectDAG) ([]projectDAG, bool) {
	files, err := store.DAGFiles(ctx)
	if err != nil {
		logger.Debug(ctx, "Failed to list the DAGs for the server report", tag.Name(project.Name), tag.Error(err))
		return nil, false
	}
	for _, f := range files {
		dags = append(dags, projectDAG{project: project, file: f})
	}
	return dags, true
}

// relist makes dags, listed at now, the listing reports send; ok false
// leaves none. A DAG whose name Dagu Console would not keep, or whose file
// cannot be read, is left out.
func (d *dagInventory) relist(ctx context.Context, dags []projectDAG, ok bool, now time.Time) {
	d.listed, d.listedAt = nil, now
	if !ok {
		return
	}
	fingerprints := make(map[fileStamp]string, len(dags))
	entries := make([]inventoryEntry, 0, len(dags))
	for _, dag := range dags {
		if dag.file.Name == "" || len(dag.file.Name) > maxNameBytes {
			continue
		}
		sum, err := d.fingerprint(dag.file, fingerprints)
		if err != nil {
			logger.Debug(ctx, "Failed to read a DAG file for the server report", tag.File(dag.file.Path), tag.Error(err))
			continue
		}
		entries = append(entries, inventoryEntry{Project: dag.project, Workflow: dag.file.Name, SHA256: sum})
	}
	d.fingerprints = fingerprints

	slices.SortFunc(entries, func(a, b inventoryEntry) int {
		return cmp.Or(cmp.Compare(a.Project.Name, b.Project.Name), cmp.Compare(a.Workflow, b.Workflow))
	})
	listed := &inventory{entries: entries[:min(len(entries), maxInventoryDAGs)], total: len(entries)}
	digest := sha256.New()
	_, _ = fmt.Fprintf(digest, "%d\n", listed.total)
	listed.sizes = make([]int, len(listed.entries))
	for i, e := range listed.entries {
		// An entry of strings always encodes.
		encoded, _ := json.Marshal(e)
		listed.sizes[i] = len(encoded)
		_, _ = digest.Write(append(encoded, '\n'))
	}
	listed.digest = string(digest.Sum(nil))
	d.listed = listed
}

// fingerprint returns the fingerprint of file, from the last listing when
// its stamp is unchanged, and keeps it in next.
func (d *dagInventory) fingerprint(file DAGFile, next map[fileStamp]string) (string, error) {
	stamped := !file.ModTime.IsZero()
	stamp := fileStamp{path: file.Path, size: file.Size, modTime: file.ModTime.UnixNano()}
	if stamped {
		if sum, ok := next[stamp]; ok {
			return sum, nil
		}
		if sum, ok := d.fingerprints[stamp]; ok {
			next[stamp] = sum
			return sum, nil
		}
	}
	sum, err := fileSHA256(file.Path)
	if err != nil {
		return "", err
	}
	if stamped {
		next[stamp] = sum
	}
	return sum, nil
}

// fileSHA256 returns the SHA-256 of the file at path, in base64url without
// padding.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // a DAG file the store listed
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)), nil
}

// fit returns the entries that fit in room bytes and the limits, and
// whether room, rather than the limits, left some out.
func (inv *inventory) fit(room int) ([]inventoryEntry, bool) {
	n := inv.fitting(min(room, maxInventoryBytes))
	return inv.entries[:n], n < inv.fitting(maxInventoryBytes)
}

// fitting counts the leading entries that encode, as a JSON array, in
// limit bytes.
func (inv *inventory) fitting(limit int) int {
	size := 1
	for i, s := range inv.sizes {
		if size+s+1 > limit {
			return i
		}
		size += s + 1
	}
	return len(inv.sizes)
}
