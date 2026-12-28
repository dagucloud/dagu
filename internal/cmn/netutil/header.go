// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package netutil

import (
	"net/http"
	"strings"
)

// hostHeader names the request's virtual host. net/http sends a request's
// Host field as this header and ignores the header in the request's Header.
const hostHeader = "Host"

// SetRequestHeaders sets headers on req. A Host entry, in any letter case,
// sets the Host that req is sent with.
func SetRequestHeaders(req *http.Request, headers map[string]string) {
	for name, value := range headers {
		if strings.EqualFold(name, hostHeader) {
			req.Host = value
			continue
		}
		req.Header.Set(name, value)
	}
}

// HostHeader returns the value of the Host entry of headers, in any letter
// case, or an empty string when headers have none.
func HostHeader(headers map[string]string) string {
	for name, value := range headers {
		if strings.EqualFold(name, hostHeader) {
			return value
		}
	}
	return ""
}
