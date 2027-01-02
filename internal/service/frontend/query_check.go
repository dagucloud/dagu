// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"net/http"
	"net/url"
	"strings"
)

// refuseMalformedQuery answers 400 to a request under apiBasePath whose query
// has a parameter that cannot be decoded. url.URL.Query drops such a
// parameter without an error, so the request would act on another target than
// the one it names.
func refuseMalformedQuery(apiBasePath string) func(http.Handler) http.Handler {
	base := strings.TrimRight(apiBasePath, "/")
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, base+"/") {
				if _, err := url.ParseQuery(r.URL.RawQuery); err != nil {
					writeBadRequest(w, "invalid query string: "+err.Error())
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
