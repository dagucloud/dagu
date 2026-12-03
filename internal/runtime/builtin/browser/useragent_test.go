// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package browser

import (
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The user agent a browser sends with a window is the one it sends without,
// less the headless mark, whatever else the browser adds.
func TestHeadedFrom(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ sent, headed string }{
		"chrome": {
			sent:   "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/155.0.0.0 Safari/537.36",
			headed: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36",
		},
		"edge": {
			sent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/155.0.0.0 Safari/537.36 Edg/155.0.0.0",
			headed: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36 Edg/155.0.0.0",
		},
		"with a window": {
			sent:   "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36",
			headed: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36",
		},
	} {
		agent := headedFrom("/opt/chrome", browserhost.Version{Product: "Chrome/155.0.8059.80", UserAgent: tc.sent})
		assert.Equal(t, headedUserAgent{Executable: "/opt/chrome", Product: "Chrome/155.0.8059.80", UserAgent: tc.headed}, agent, name)
	}
}

// A user agent is kept per executable, and one that cannot be read is
// learned again.
func TestKeptUserAgents(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	chrome := headedUserAgent{Executable: "/opt/chrome", Product: "Chrome/155.0.8059.80", UserAgent: "Mozilla/5.0 Chrome/155.0.0.0"}
	require.NoError(t, keepUserAgent(dir, chrome))
	kept, ok := loadUserAgent(dir, "/opt/chrome")
	require.True(t, ok)
	assert.Equal(t, chrome, kept)
	_, ok = loadUserAgent(dir, "/opt/edge")
	assert.False(t, ok, "another executable has its own")

	require.NoError(t, os.WriteFile(userAgentPath(dir, "/opt/chrome"), []byte("{"), userAgentFileMode))
	_, ok = loadUserAgent(dir, "/opt/chrome")
	assert.False(t, ok)
}

// A launch that names no executable starts the one CHROME_PATH names, so
// its user agent is kept under that name.
func TestUserAgentKeyFollowsChromePath(t *testing.T) {
	t.Setenv(chromePathEnv, "/opt/chrome")

	assert.Equal(t, "/opt/chrome", userAgentKey(""))
	assert.Equal(t, "/opt/edge", userAgentKey("/opt/edge"))
}

// A launch asks the executable again only once it reports another version
// than the one its user agent was learned from. The browser's own user agent
// tells the one it sends with a window, unless the browser was given one;
// then a browser started for it alone tells it.
func TestCheckUserAgent(t *testing.T) {
	t.Parallel()

	const headed = "Mozilla/5.0 Chrome/155.0.0.0"
	kept := headedUserAgent{Executable: "/opt/chrome", Product: "Chrome/155.0.8059.80", UserAgent: headed}
	updated := browserhost.Version{Product: "Chrome/156.0.8100.10", UserAgent: "Mozilla/5.0 HeadlessChrome/156.0.0.0"}
	for name, tc := range map[string]struct {
		known   headedUserAgent
		version browserhost.Version
		sent    string
		want    userAgentCheck
	}{
		"kept for this version": {
			known: kept, version: browserhost.Version{Product: kept.Product, UserAgent: headed}, sent: headed, want: userAgentHolds,
		},
		"none kept":                   {version: updated, want: userAgentFromVersion},
		"given the kept one, updated": {known: kept, version: browserhost.Version{Product: updated.Product, UserAgent: headed}, sent: headed, want: userAgentFromProbe},
		"with a window, updated":      {known: kept, version: updated, want: userAgentFromVersion},
	} {
		assert.Equal(t, tc.want, checkUserAgent(tc.known, tc.version, tc.sent), name)
	}
}

// A browser without a window starts again only to send another user agent
// than the one it sends; a browser with a window never does.
func TestRestartsWith(t *testing.T) {
	t.Parallel()

	learned := headedUserAgent{Executable: "/opt/chrome", Product: "Chrome/155.0.8059.80", UserAgent: "Mozilla/5.0 Chrome/155.0.0.0"}
	const outdated = "Mozilla/5.0 Chrome/1.0.0.0"
	for name, tc := range map[string]struct {
		headless bool
		sent     string
		version  browserhost.Version
		want     bool
	}{
		"sending its own":         {headless: true, version: browserhost.Version{UserAgent: "Mozilla/5.0 HeadlessChrome/155.0.0.0"}, want: true},
		"sending the learned one": {headless: true, sent: learned.UserAgent, version: browserhost.Version{UserAgent: learned.UserAgent}},
		"sending an outdated one": {headless: true, sent: outdated, version: browserhost.Version{UserAgent: outdated}, want: true},
		"with a window":           {version: browserhost.Version{UserAgent: "Mozilla/5.0 Chrome/156.0.0.0"}},
	} {
		assert.Equal(t, tc.want, restartsWith(tc.headless, learned, tc.sent, tc.version), name)
	}
}
