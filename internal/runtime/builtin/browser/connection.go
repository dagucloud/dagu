// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package browser

import (
	"sync"

	"github.com/browserbase/stagehand/packages/sdk-go/v4"

	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
)

// sharedConnections keeps, for the next step, the connections to the shared
// browsers this process holds open. The runtime has no way to close a
// connection and leave its browser running, and every connection left open
// receives and keeps what all later steps exchange with the browser, so the
// steps sharing a browser share one connection to it.
var sharedConnections connectionStore

// browserProcess tells a browser from a later one on the same port.
type browserProcess struct {
	cdpURL    string
	pid       int
	startedAt int64
}

// connectionStore holds connections no engine uses.
type connectionStore struct {
	mu   sync.Mutex
	idle map[browserProcess]*stagehand.Browser
}

// put keeps the connection to the browser of handle, and forgets those to
// browsers that have exited.
func (s *connectionStore) put(handle browserHandle, connection *stagehand.Browser) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for process := range s.idle {
		if startedAt, ok := procutil.StartTime(process.pid); !ok || startedAt != process.startedAt {
			delete(s.idle, process)
		}
	}
	if handle.BrowserPID <= 0 || handle.BrowserStartedAt == 0 {
		return
	}
	if s.idle == nil {
		s.idle = make(map[browserProcess]*stagehand.Browser)
	}
	s.idle[processOf(handle)] = connection
}

// take returns the connection kept to the browser of handle, or nil.
func (s *connectionStore) take(handle browserHandle) *stagehand.Browser {
	s.mu.Lock()
	defer s.mu.Unlock()
	connection := s.idle[processOf(handle)]
	delete(s.idle, processOf(handle))
	return connection
}

func processOf(handle browserHandle) browserProcess {
	return browserProcess{cdpURL: handle.CDPURL, pid: handle.BrowserPID, startedAt: handle.BrowserStartedAt}
}
