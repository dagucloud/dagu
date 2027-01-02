// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnattendedOptions(t *testing.T) {
	s := &Sandbox{
		Unattended: map[string]any{"skip_asking": true},
		Permission: Refusal{"skipasking", "mode"},
	}
	for _, tc := range []struct {
		name    string
		options map[string]any
		want    map[string]any
	}{
		{"added below the step", map[string]any{"model": "m"}, map[string]any{"skip-asking": true, "model": "m"}},
		{"the step decides", map[string]any{"skip-asking": false}, map[string]any{"skip-asking": false}},
		{"another permission option", map[string]any{"Mode": "plan"}, map[string]any{"Mode": "plan"}},
		{"a permission option in args", map[string]any{"args": []string{"--mode=plan"}}, map[string]any{"args": []string{"--mode=plan"}}},
		// A short option can name a permission option.
		{"a short option in args", map[string]any{"args": []string{"-m"}}, map[string]any{"args": []string{"-m"}}},
		{"other args", map[string]any{"args": []string{"--verbose"}}, map[string]any{"skip-asking": true, "args": []string{"--verbose"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, s.UnattendedOptions(tc.options))
		})
	}
	options := map[string]any{"model": "m"}
	require.Equal(t, options, (*Sandbox)(nil).UnattendedOptions(options))
}

// An option of the step that can decide what a CLI may do without asking
// keeps out the option that turns asking off, which would win over it.
func TestSandboxPermission(t *testing.T) {
	for _, tc := range []struct {
		cli, option string
		value       any
	}{
		{"antigravity", "mode", "plan"},
		{"antigravity", "sandbox", true},
		{"antigravity", "settings", `{"toolPermission":"request-review"}`},
		{"claude", "restricted", true},
		{"claude", "permission-prompts", "none"},
		{"claude", "permission-prompt-tool", "mcp__auth__prompt"},
		{"claude", "settings", `{"permissions":{"defaultMode":"plan"}}`},
		{"codex", "config", `sandbox_mode="read-only"`},
		{"codex", "profile", "review"},
		{"deepseek", "permission-mode", "workspace-write"},
		{"deepseek", "patch", "review.yml"},
		{"grok", "allow", "Bash(git:*)"},
		{"grok", "dangerously-skip-permissions", true},
		{"grok", "permission-mode", "plan"},
	} {
		cli, ok := Lookup(tc.cli)
		require.True(t, ok, tc.cli)
		options := map[string]any{tc.option: tc.value}
		require.Equal(t, options, cli.Sandbox.UnattendedOptions(options), "%s --%s", tc.cli, tc.option)
		args := map[string]any{"args": []string{"--" + tc.option + "=x"}}
		require.Equal(t, args, cli.Sandbox.UnattendedOptions(args), "%s --%s in args", tc.cli, tc.option)
	}
	for name, want := range map[string]map[string]any{
		"antigravity": {"model": "m", "dangerously-skip-permissions": true},
		"claude":      {"model": "m", "dangerously-skip-permissions": true},
		"codex":       {"model": "m", "dangerously-bypass-approvals-and-sandbox": true},
		"deepseek":    {"model": "m", "permission-mode": "danger-full-access"},
		"grok":        {"model": "m", "always-approve": true},
	} {
		cli, _ := Lookup(name)
		require.Equal(t, want, cli.Sandbox.UnattendedOptions(map[string]any{"model": "m"}), name)
	}
}

func TestReleaseBuild(t *testing.T) {
	gnu := Build{Arch: "arm64", Libc: LibcGNU, URL: "https://example.com/gnu"}
	musl := Build{Arch: "arm64", Libc: LibcMusl, URL: "https://example.com/musl"}
	static := Build{Arch: "amd64", URL: "https://example.com/static"}
	r := &Release{Builds: []Build{gnu, musl, static}}
	for _, tc := range []struct {
		arch string
		libc Libc
		want Build
		ok   bool
	}{
		{"arm64", LibcGNU, gnu, true},
		{"arm64", LibcMusl, musl, true},
		{"arm64", LibcNone, Build{}, false},
		{"amd64", LibcMusl, static, true},
		{"amd64", LibcNone, static, true},
	} {
		got, ok := r.Build(tc.arch, tc.libc)
		require.Equal(t, tc.ok, ok, "%s %q", tc.arch, tc.libc)
		require.Equal(t, tc.want, got, "%s %q", tc.arch, tc.libc)
	}
}

// Each release that Dagu pins has an HTTPS build with a SHA-256 for each
// architecture of Dagu's sandboxes, on every C library. Only a static build
// runs without one.
func TestReleases(t *testing.T) {
	for name, static := range map[string]bool{"claude": false, "codex": true, "copilot": false, "goose": true, "opencode": false} {
		cli, ok := Lookup(name)
		require.True(t, ok, name)
		release := cli.Sandbox.Release
		require.NotNil(t, release, name)
		require.NotEmpty(t, release.Version, name)
		for _, arch := range []string{"amd64", "arm64"} {
			for _, libc := range []Libc{LibcNone, LibcGNU, LibcMusl} {
				b, ok := release.Build(arch, libc)
				if libc == LibcNone && !static {
					require.False(t, ok, "%s %s", name, arch)
					continue
				}
				require.True(t, ok, "%s %s %q", name, arch, libc)
				require.Regexp(t, `^https://`, b.URL)
				require.Regexp(t, `^[0-9a-f]{64}$`, b.SHA256)
			}
		}
	}
}
