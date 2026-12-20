// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

// A report at runs lists the DAGs the server has, each with the SHA-256 of
// its file, so that Dagu Console can tell which servers have a DAG and
// whether its definition is the same on each. The file itself, which can
// hold secrets, is never sent. A report sends the list whole, and only when
// it differs from the list the last accepted report carried, or that list
// is inventoryResend old; a report without it, as one without room for it,
// leaves Dagu Console's list as it is.

const (
	// maxInventoryDAGs and maxInventoryBytes bound the DAGs one report
	// lists; dags_total counts them all.
	maxInventoryDAGs  = 10000
	maxInventoryBytes = 1 << 20
	// maxReportBytes is the largest report Dagu Console takes, decompressed.
	// A report lists the DAGs only when they fit in the room the rest of it
	// leaves, less inventoryReserve for their field names and total.
	maxReportBytes   = 2 << 20
	inventoryReserve = 1 << 10
	// inventoryStampAge is how long before a file is read it must have been
	// last modified for its fingerprint to serve later listings that find
	// the same stamp. File systems record modification times in ticks of up
	// to 2s, so a write in the same tick as the read can leave the stamp
	// unchanged, as the DAG index also allows for.
	inventoryStampAge = 5 * time.Second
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

// DAGFile is a DAG and the file that defines it. FileName identifies the
// DAG in its store, as the DAG API does, while names can repeat. Path is the
// file to read, after links are followed. Size and ModTime are the file's
// as the listing found it: reports read the file again only after Path or
// either changes, and every time while ModTime is zero.
type DAGFile struct {
	Name     string
	FileName string
	Path     string
	Size     int64
	ModTime  time.Time
}

// inventoryEntry is a DAG as a report lists it.
type inventoryEntry struct {
	// Project is zero while projects are off.
	Project  reportedProject `json:"project,omitzero"`
	Workflow string          `json:"workflow"`
	// FileName is the DAG's file name without its extension, which
	// identifies it within its project where workflow names can repeat.
	FileName string `json:"file_name"`
	// SHA256 is the SHA-256 of the DAG file's bytes, in base64url without
	// padding.
	SHA256 string `json:"sha256"`
}

// projectDAG is a DAG file listed in its project.
type projectDAG struct {
	project reportedProject
	file    DAGFile
}

// dagKey names a DAG file within the list: its project and file name.
type dagKey struct {
	project  string
	fileName string
}

// inventory is one listing of the DAGs, ordered by project, name, and file
// name, up to maxInventoryDAGs and maxInventoryBytes.
type inventory struct {
	entries []inventoryEntry
	// size is the encoded size of entries as a JSON array.
	size int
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
	// sending is the digest of the DAGs the report in flight carries, empty
	// when it carries none, and sendingTerm the event lease term it was
	// built under.
	sending     string
	sendingTerm int
	// held is the digest of the DAGs the last accepted report carried,
	// heldBy the server it reported as, heldTerm the event lease term it
	// was sent under, and heldAt when it was accepted. A later term sends
	// the DAGs whole, as another process may have reported them meanwhile.
	held     string
	heldBy   string
	heldTerm int
	heldAt   time.Time
}

// fillInventory lists the DAGs in report when Dagu Console holds a different
// list, or one inventoryResend old, and the rest of report leaves room for
// them; otherwise a later report tries again. The DAGs are listed again at
// most every inventoryEvery.
func (r *Reporter) fillInventory(ctx context.Context, report *reportRequest, now time.Time) error {
	d := &r.inventory
	d.sending = ""
	if d.listedAt.IsZero() || now.Sub(d.listedAt) >= inventoryEvery {
		dags, ok := r.listDAGs(ctx)
		d.relist(ctx, dags, ok, now)
	}
	term := r.events.leaseTerm()
	if d.listed == nil || (d.held == d.listed.digest && d.heldBy == report.ServerID && d.heldTerm == term &&
		now.Sub(d.heldAt) < inventoryResend) {
		return nil
	}
	rest, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if len(rest)+inventoryReserve+d.listed.size > maxReportBytes {
		return nil
	}
	total := d.listed.total
	report.DAGs, report.DAGsTotal = d.listed.entries, &total
	d.sending, d.sendingTerm = d.listed.digest, term
	return nil
}

// accept records that Dagu Console accepted the report in flight, sent as
// serverID, at now.
func (d *dagInventory) accept(serverID string, now time.Time) {
	if d.sending == "" {
		return
	}
	d.held, d.heldBy, d.heldTerm, d.heldAt = d.sending, serverID, d.sendingTerm, now
}

// forget drops what Dagu Console was told of the DAGs and the last listing,
// so that the next report that may list them lists them anew. Fingerprints
// are kept.
func (d *dagInventory) forget() {
	*d = dagInventory{fingerprints: d.fingerprints}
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
// leaves none, as does a file that changed since it was listed, which has
// the next report list them again. A DAG whose name or file name Dagu
// Console would not keep, or whose file cannot be read, is left out.
func (d *dagInventory) relist(ctx context.Context, dags []projectDAG, ok bool, now time.Time) {
	d.listed, d.listedAt = nil, now
	if !ok {
		if ctx.Err() != nil {
			// A report stopped mid-listing lists again next time.
			d.listedAt = time.Time{}
		}
		return
	}
	// A project's file names key the list, so a name listed twice, which
	// could be either file a lookup finds, is left out with all its files.
	listings := make(map[dagKey]int, len(dags))
	for _, dag := range dags {
		listings[dagKey{dag.project.ID, dag.file.FileName}]++
	}
	fingerprints := make(map[fileStamp]string, len(dags))
	entries := make([]inventoryEntry, 0, len(dags))
	for _, dag := range dags {
		if listings[dagKey{dag.project.ID, dag.file.FileName}] > 1 {
			continue
		}
		if ctx.Err() != nil {
			// A report stopped mid-listing lists again next time.
			d.listedAt = time.Time{}
			return
		}
		if !keptName(dag.file.Name) || !keptName(dag.file.FileName) {
			continue
		}
		sum, err := d.fingerprint(dag.file, fingerprints)
		if errors.Is(err, errFileChanged) {
			// The name listed may not be that of the bytes read.
			d.listedAt = time.Time{}
			return
		}
		if err != nil {
			logger.Debug(ctx, "Failed to read a DAG file for the server report", tag.File(dag.file.Path), tag.Error(err))
			continue
		}
		entries = append(entries, inventoryEntry{Project: dag.project, Workflow: dag.file.Name,
			FileName: dag.file.FileName, SHA256: sum})
	}
	d.fingerprints = fingerprints

	slices.SortFunc(entries, func(a, b inventoryEntry) int {
		return cmp.Or(cmp.Compare(a.Project.Name, b.Project.Name), cmp.Compare(a.Workflow, b.Workflow),
			cmp.Compare(a.FileName, b.FileName))
	})
	listed := &inventory{total: len(entries), size: 1}
	digest := sha256.New()
	_, _ = fmt.Fprintf(digest, "%d\n", listed.total)
	for i, e := range entries[:min(len(entries), maxInventoryDAGs)] {
		// An entry of strings always encodes.
		encoded, _ := json.Marshal(e)
		if listed.size+len(encoded)+1 > maxInventoryBytes {
			break
		}
		listed.entries, listed.size = entries[:i+1], listed.size+len(encoded)+1
		_, _ = digest.Write(append(encoded, '\n'))
	}
	if listed.entries == nil {
		listed.entries = entries[:0]
	}
	listed.digest = string(digest.Sum(nil))
	d.listed = listed
}

// keptName reports whether Dagu Console keeps name.
func keptName(name string) bool {
	return name != "" && len(name) <= maxNameBytes
}

// fingerprint returns the fingerprint of file, from the last listing when
// its stamp is unchanged, and keeps it in next unless the file was modified
// within inventoryStampAge of the read.
func (d *dagInventory) fingerprint(file DAGFile, next map[fileStamp]string) (string, error) {
	readAt := time.Now()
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
	sum, info, err := fileSHA256(file.Path)
	if err != nil {
		return "", err
	}
	if stamped && (info.Size() != file.Size || !info.ModTime().Equal(file.ModTime)) {
		return "", errFileChanged
	}
	if stamped && readAt.Sub(file.ModTime) >= inventoryStampAge {
		next[stamp] = sum
	}
	return sum, nil
}

// errFileChanged reports that a DAG file changed after it was listed.
var errFileChanged = errors.New("the DAG file changed after it was listed")

// fileSHA256 returns the SHA-256 of the file at path, in base64url without
// padding, and the file's state once read.
func fileSHA256(path string) (string, os.FileInfo, error) {
	f, err := fileutil.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)), info, nil
}
