// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"fmt"
	"sync"
	"time"
)

const (
	// progressInterval is the least time between two reports of a Progress.
	progressInterval = 5 * time.Second
	// progressParts bounds how many reports a Progress makes.
	progressParts = 20
)

// Progress tells the log of a step how far a download is. It counts what is
// written to it, also by several goroutines at once.
type Progress struct {
	// what names the download.
	what   string
	total  int64
	report func(text string)

	mu   sync.Mutex
	done int64
	// reported is what was done at the latest report, and at its time.
	reported int64
	at       time.Time
}

// NewProgress returns the progress of the download of what, of total bytes,
// which starts now. It calls report, one call at a time, once in a while as the
// download gets on, but not at its end. Without a total, it reports nothing.
func NewProgress(what string, total int64, report func(text string)) *Progress {
	return &Progress{what: what, total: total, report: report, at: time.Now()}
}

// Write counts b. It never fails.
func (p *Progress) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done += int64(len(b))
	if p.done < p.total && p.done-p.reported >= p.total/progressParts && time.Since(p.at) >= progressInterval {
		p.reported, p.at = p.done, time.Now()
		p.report(fmt.Sprintf("Dagu downloaded %s of the %s of %s.", FormatSize(p.done), FormatSize(p.total), p.what))
	}
	return len(b), nil
}
