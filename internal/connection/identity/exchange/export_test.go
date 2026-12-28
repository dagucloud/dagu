// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package exchange

import "net/http"

// WithTransport returns c with its requests sent through rt.
func WithTransport(c Client, rt http.RoundTripper) Client {
	c.transport = rt
	return c
}
