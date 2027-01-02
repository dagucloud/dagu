// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { MCP_CLIENTS, OTHER_CLIENT, setupOf, type MCPClient } from '../clients';

const ENDPOINT = { url: 'https://dagu.example.com/mcp', key: 'dagu_k3y' };

function client(id: string): MCPClient {
  const found = MCP_CLIENTS.find((entry) => entry.id === id);
  if (!found) throw new Error(`no client ${id}`);
  return found;
}

describe('MCP client setups', () => {
  // Whatever form a setup takes, the user ends with Dagu's URL and key.
  it.each([...MCP_CLIENTS, OTHER_CLIENT].map((entry) => [entry.id, entry]))(
    'carries the endpoint and key to %s',
    (_, entry) => {
      const text = setupOf(entry, ENDPOINT, { os: 'linux' })
        .map((part) => (part.kind === 'link' ? part.href : part.text))
        .join('\n');
      expect(text).toContain('dagu.example.com');
      expect(text).toContain('Bearer dagu_k3y');
    }
  );

  // A CLI that refuses a name in use removes Dagu first, whether or not it
  // has Dagu: the page cannot see its configuration.
  it.each([
    [
      'claude-code',
      'mac',
      `claude mcp remove --scope user dagu 2>/dev/null\nclaude mcp add --scope user --transport http dagu 'https://dagu.example.com/mcp' --header "Authorization: Bearer dagu_k3y"`,
    ],
    [
      'claude-code',
      'windows',
      `claude mcp remove --scope user dagu 2>$null\nclaude mcp add --scope user --transport http dagu 'https://dagu.example.com/mcp' --header "Authorization: Bearer dagu_k3y"`,
    ],
    [
      'gemini',
      'mac',
      `gemini mcp add --scope user --transport http --header "Authorization: Bearer dagu_k3y" dagu 'https://dagu.example.com/mcp'`,
    ],
    [
      'antigravity',
      'mac',
      `agy mcp add --type http --header "Authorization: Bearer dagu_k3y" dagu 'https://dagu.example.com/mcp'`,
    ],
    [
      'antigravity',
      'windows',
      `agy mcp add --type http --header "Authorization: Bearer dagu_k3y" dagu 'https://dagu.example.com/mcp'`,
    ],
    [
      'grok',
      'mac',
      `grok mcp add --transport http --header "Authorization: Bearer dagu_k3y" dagu 'https://dagu.example.com/mcp'`,
    ],
    [
      'grok',
      'windows',
      `grok mcp add --transport http --header "Authorization: Bearer dagu_k3y" dagu 'https://dagu.example.com/mcp'`,
    ],
    [
      'droid',
      'linux',
      `droid mcp remove dagu 2>/dev/null\ndroid mcp add dagu 'https://dagu.example.com/mcp' --type http --header "Authorization: Bearer dagu_k3y" --no-oauth`,
    ],
  ] as const)('gives %s on %s its command', (id, os, command) => {
    expect(setupOf(client(id), ENDPOINT, { os })).toEqual([
      { kind: 'command', text: command },
    ]);
  });

  // A URL can carry a dollar sign, as in a reverse proxy at /team$reports.
  // A double-quoted argument lets bash and PowerShell expand it before the
  // CLI sees it.
  it.each(['mac', 'windows', 'linux'] as const)(
    'quotes the URL literally in every command setup on %s',
    (os) => {
      const url = 'https://dagu.example.com/team$reports/mcp';
      for (const entry of MCP_CLIENTS) {
        for (const part of setupOf(entry, { url, key: 'dagu_k3y' }, { os })) {
          if (part.kind !== 'command') continue;
          expect(part.text).toContain(`'${url}'`);
          expect(part.text).not.toContain(`"${url}"`);
        }
      }
    }
  );

  it('writes a single quote inside the URL as the shell expects', () => {
    const url = "https://dagu.example.com/o'brien/mcp";
    const mac = setupOf(client('claude-code'), { url, key: 'k' }, { os: 'mac' })[0];
    expect(mac?.kind === 'command' ? mac.text : '').toContain(
      "'https://dagu.example.com/o'\\''brien/mcp'"
    );
    const windows = setupOf(client('claude-code'), { url, key: 'k' }, {
      os: 'windows',
    })[0];
    expect(windows?.kind === 'command' ? windows.text : '').toContain(
      "'https://dagu.example.com/o''brien/mcp'"
    );
  });

  // PowerShell reads the typographic apostrophes U+2018 and U+2019 as quote
  // characters too, so the Windows branch doubles them as well.
  it('writes typographic apostrophes inside the URL as PowerShell expects', () => {
    const url = 'https://dagu.example.com/o\u2019brien\u2018s/mcp';
    const windows = setupOf(client('claude-code'), { url, key: 'k' }, {
      os: 'windows',
    })[0];
    expect(windows?.kind === 'command' ? windows.text : '').toContain(
      "'https://dagu.example.com/o\u2019\u2019brien\u2018\u2018s/mcp'"
    );
    const mac = setupOf(client('claude-code'), { url, key: 'k' }, {
      os: 'mac',
    })[0];
    expect(mac?.kind === 'command' ? mac.text : '').toContain(`'${url}'`);
  });

  it('writes the key to the TOML of Codex, at the path of the OS', () => {
    expect(setupOf(client('codex'), ENDPOINT, { os: 'windows' })).toEqual([
      {
        kind: 'file',
        path: '%USERPROFILE%\\.codex\\config.toml',
        text: '[mcp_servers.dagu]\nurl = "https://dagu.example.com/mcp"\nhttp_headers = { Authorization = "Bearer dagu_k3y" }',
      },
    ]);
  });

  it.each([
    ['mac', '~/.kimi-code/mcp.json'],
    ['windows', '%USERPROFILE%\\.kimi-code\\mcp.json'],
  ] as const)('adds Dagu to the servers of Kimi Code on %s', (os, path) => {
    expect(setupOf(client('kimi'), ENDPOINT, { os })).toEqual([
      {
        kind: 'file',
        path,
        text: JSON.stringify(
          {
            mcpServers: {
              dagu: {
                url: 'https://dagu.example.com/mcp',
                headers: { Authorization: 'Bearer dagu_k3y' },
              },
            },
          },
          null,
          2
        ),
      },
    ]);
  });

  // The Windows package of Claude Desktop ignores a server in
  // %APPDATA%\Claude, without a word to the user.
  it('names the file that Claude Desktop reads on Windows', () => {
    const [part] = setupOf(client('claude-desktop'), ENDPOINT, {
      os: 'windows',
    });
    expect(part).toMatchObject({
      kind: 'file',
      path: '%LOCALAPPDATA%\\Claude-Data\\claude_pzs8sxrjxfjjc\\claude_desktop_config.json',
    });
  });

  // VS Code reads the servers of GitHub Copilot CLI, which offers no tool
  // of a server whose entry lists none.
  it('adds Dagu to the servers that VS Code shares with Copilot', () => {
    const [part] = setupOf(client('vscode'), ENDPOINT, { os: 'linux' });
    expect(part).toMatchObject({
      kind: 'file',
      path: '~/.copilot/mcp-config.json',
    });
    expect(JSON.parse(part?.kind === 'file' ? part.text : '')).toEqual({
      mcpServers: {
        dagu: {
          type: 'http',
          url: 'https://dagu.example.com/mcp',
          headers: { Authorization: 'Bearer dagu_k3y' },
          tools: ['*'],
        },
      },
    });
  });

  // opencode 1.x has no flags for `mcp add`, and 2.x still reads this form.
  it('adds Dagu to the configuration of opencode', () => {
    expect(setupOf(client('opencode'), ENDPOINT, { os: 'mac' })).toEqual([
      {
        kind: 'file',
        path: '~/.config/opencode/opencode.json',
        text: JSON.stringify(
          {
            mcp: {
              dagu: {
                type: 'remote',
                enabled: true,
                url: 'https://dagu.example.com/mcp',
                headers: { Authorization: 'Bearer dagu_k3y' },
              },
            },
          },
          null,
          2
        ),
      },
    ]);
  });

  // Goose reads a link's values with URLSearchParams, and a header as
  // name=value.
  it('links to Goose Desktop with the header to confirm', () => {
    const [link] = setupOf(client('goose'), ENDPOINT, { os: 'mac' });
    expect(link?.kind).toBe('link');
    const params = new URL(link?.kind === 'link' ? link.href : '').searchParams;
    expect(params.get('url')).toBe('https://dagu.example.com/mcp');
    expect(params.get('name')).toBe('Dagu');
    expect(params.getAll('header')).toEqual(['Authorization=Bearer dagu_k3y']);
  });
});
