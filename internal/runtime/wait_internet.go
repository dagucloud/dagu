// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// defaultInternetCheckURLs are the addresses that a check of the internet
// asks when internet_check_urls names none.
var defaultInternetCheckURLs = []string{
	"https://cp.cloudflare.com/generate_204",
	"https://www.gstatic.com/generate_204",
}

// internetFallbackDelay is how long a check of the internet waits for an
// address before it asks the next one too.
const internetFallbackDelay = 2 * time.Second

// internetCondition is met once one of its addresses answers as an https://
// service does.
type internetCondition struct {
	addresses []serviceCondition
}

// newInternetCondition returns the condition of the internet, with the
// addresses that the configuration of this host names.
func newInternetCondition(ctx context.Context) (internetCondition, error) {
	urls := config.GetConfig(ctx).Core.InternetCheckURLs
	if len(urls) == 0 {
		urls = defaultInternetCheckURLs
	}
	condition := internetCondition{addresses: make([]serviceCondition, 0, len(urls))}
	for i, raw := range urls {
		address, err := ir.ParseServiceURL(raw)
		if err != nil {
			return internetCondition{}, fmt.Errorf("internet_check_urls[%d] %w", i, err)
		}
		condition.addresses = append(condition.addresses, newServiceCondition(address))
	}
	return condition, nil
}

func (internetCondition) target() ir.StepWait {
	return ir.StepWait{Kind: ir.WaitInternet}
}

// check asks the first address, and the next one once an address fails or
// has not answered within internetFallbackDelay, while it still takes an
// answer of the ones before. Its reason is the one of the first address.
// No request and no connection outlives the check.
func (c internetCondition) check(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, waitCheckTimeout, errNoAnswer)
	type result struct {
		first  bool
		reason string
	}
	results := make(chan result, len(c.addresses))
	var asks sync.WaitGroup
	defer func() {
		cancel()
		asks.Wait()
		c.close()
	}()
	next := 0
	ask := func() {
		address, first := c.addresses[next], next == 0
		next++
		asks.Go(func() {
			// The check of a service fails no step, so it has no error.
			reason, _ := address.check(ctx)
			results <- result{first: first, reason: reason}
		})
	}

	ask()
	fallback := time.NewTimer(internetFallbackDelay)
	defer fallback.Stop()
	var reason string
	for pending := 1; pending > 0; {
		select {
		case r := <-results:
			pending--
			if r.reason == "" {
				return "", nil
			}
			if r.first {
				reason = r.reason
			}
		case <-fallback.C:
		}
		if next < len(c.addresses) && ctx.Err() == nil {
			ask()
			pending++
			fallback.Reset(internetFallbackDelay)
		}
	}
	return reason, nil
}

func (c internetCondition) close() {
	for _, address := range c.addresses {
		address.close()
	}
}
