// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"sync"
	"time"
)

const (
	// chunkBytes is the largest chunk of a request body or of a response body in
	// one message of the stream (Spec 094, "Limits and timeouts").
	chunkBytes = 65536
)

// Limits are the limits and the timeouts of the gateway.
type Limits struct {
	MaxRequestBytes       int64
	MaxResponseBytes      int64
	MaxHeaderBytes        int64
	MaxStreamsPerRun      int
	MaxStreams            int
	ConnectTimeout        time.Duration
	ResponseHeaderTimeout time.Duration
	IdleTimeout           time.Duration
	TotalTimeout          time.Duration
}

// defaultLimits returns the defaults of Spec 094, "Configuration".
func defaultLimits() Limits {
	return Limits{
		MaxRequestBytes:       16 << 20,
		MaxResponseBytes:      256 << 20,
		MaxHeaderBytes:        32 << 10,
		MaxStreamsPerRun:      8,
		MaxStreams:            128,
		ConnectTimeout:        10 * time.Second,
		ResponseHeaderTimeout: 600 * time.Second,
		IdleTimeout:           300 * time.Second,
		TotalTimeout:          3600 * time.Second,
	}
}

// Streams counts the open streams of a process and of each of its runs.
// Every gateway of a process shares one, so the limit of open streams holds
// for the process, and the limit of a run for each run (Spec 094, "Limits and
// Timeouts").
type Streams struct {
	counter *streamCounter
}

// NewStreams returns a count of open streams under the stream limits of
// limits. The zero value takes the defaults of Spec 094.
func NewStreams(limits Limits) *Streams {
	if limits == (Limits{}) {
		limits = defaultLimits()
	}
	return &Streams{counter: newStreamCounter(limits.MaxStreams, limits.MaxStreamsPerRun)}
}

// streamCounter counts the open streams of the coordinator and of each run.
type streamCounter struct {
	mu        sync.Mutex
	total     int
	perRun    map[string]int
	maxTotal  int
	maxPerRun int
}

func newStreamCounter(maxTotal, maxPerRun int) *streamCounter {
	return &streamCounter{perRun: map[string]int{}, maxTotal: maxTotal, maxPerRun: maxPerRun}
}

// acquire takes a slot for the run. It returns the function that gives the slot
// back, or a failure with the reason too_many_streams.
func (c *streamCounter) acquire(run string) (func(), *Failure) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total >= c.maxTotal {
		return nil, Fail(ReasonTooManyStreams, "the gateway has %d open streams", c.total)
	}
	if c.perRun[run] >= c.maxPerRun {
		return nil, Fail(ReasonTooManyStreams, "the run has %d open streams", c.perRun[run])
	}
	c.total++
	c.perRun[run]++
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.total--
			if c.perRun[run]--; c.perRun[run] <= 0 {
				delete(c.perRun, run)
			}
		})
	}, nil
}

// open returns the number of open streams of the gateway.
func (c *streamCounter) open() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.total
}
