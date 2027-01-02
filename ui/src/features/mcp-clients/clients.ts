// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The MCP clients that the Connect an AI agent dialog sets up, each with the
 * setup it takes for a server at a URL: a command of its own CLI where the
 * CLI's releases agree on one that sets a header, else the text of its user
 * configuration file, and an install link where the client has one. Each
 * agent CLI that harness.run runs and that takes MCP servers is here.
 *
 * @module features/mcp-clients/clients
 */
import { buildMCPSetupPrompt } from './mcpSetupPrompt';

/** The name of Dagu among the MCP servers of a client. */
const SERVER = 'dagu';

/**
 * The configuration of Claude Desktop on Windows, whose package does not
 * read %APPDATA%\Claude.
 */
const CLAUDE_DESKTOP_WINDOWS_FILE =
  '%LOCALAPPDATA%\\Claude-Data\\claude_pzs8sxrjxfjjc\\claude_desktop_config.json';

/** Where a client reaches Dagu, and the key it calls with. */
export interface Endpoint {
  /** The Streamable HTTP endpoint. */
  url: string;
  /** The client's API key, which it sends as a bearer token. */
  key: string;
}

/** One part of a client's setup, in the order the user takes them. */
export type SetupPart =
  /** Commands to run in a terminal, one per line. */
  | { kind: 'command'; text: string }
  /** The dagu server to add to a configuration file, merged with its text. */
  | { kind: 'file'; path: string; text: string }
  /** A link that opens the client, which asks before it adds Dagu. */
  | { kind: 'link'; label: string; href: string }
  /** Instructions for an agent that adds Dagu to its own client. */
  | { kind: 'prompt'; text: string };

export type OS = 'mac' | 'windows' | 'linux';

/** How the setup of a client goes. */
export interface SetupOptions {
  /** The operating system of the browser, where the client usually runs. */
  os: OS;
}

export interface MCPClient {
  id: string;
  name: string;
  /**
   * The ID under which Dagu Desktop sets the client up, where it does: the
   * client's own ID unless another client shares its configuration.
   */
  desktopId?: string;
  group: 'agent' | 'app';
  /** Whether the client reads a new server only when it starts again. */
  restart?: boolean;
  setup(endpoint: Endpoint, options: SetupOptions): SetupPart[];
}

/** The value of the Authorization header that carries the key. */
function bearer(endpoint: Endpoint): string {
  return `Bearer ${endpoint.key}`;
}

/**
 * The header option of a CLI. A CLI takes the header as `Name: value`, or
 * with separator '=' as `Name=value`.
 */
function headerOption(
  endpoint: Endpoint,
  separator: ': ' | '=' = ': '
): string {
  return `--header "Authorization${separator}${bearer(endpoint)}"`;
}

/**
 * The URL as one single-quoted shell argument, so the shell keeps a `$` in
 * it literal, as in a reverse-proxy path like /team$reports. Bash ends the
 * string at an inner single quote and opens it again as `'\''`; PowerShell
 * writes an inner quote as two, including the typographic apostrophes
 * U+2018 and U+2019 that it also reads as quotes.
 */
function shellLiteral(value: string, os: OS): string {
  return os === 'windows'
    ? `'${value.replace(/['\u2018\u2019]/g, (quote) => quote + quote)}'`
    : `'${value.replace(/'/g, "'\\''")}'`;
}

/** Commands, one per line, with the removal of Dagu first when it is needed. */
function commands(remove: string | false, add: string): SetupPart {
  return { kind: 'command', text: remove ? `${remove}\n${add}` : add };
}

/**
 * The command that removes Dagu from a CLI that refuses a name in use. The
 * page cannot see whether the client has Dagu already, as after a key was
 * deleted, so it always removes it and silences the error when there is
 * none. PowerShell is the shell on Windows.
 */
function removeFirst(command: string, os: OS): string {
  return `${command} 2>${os === 'windows' ? '$null' : '/dev/null'}`;
}

/** The text of a JSON configuration whose member member holds Dagu as entry. */
function jsonFile(path: string, member: string, entry: object): SetupPart {
  return {
    kind: 'file',
    path,
    text: JSON.stringify({ [member]: { [SERVER]: entry } }, null, 2),
  };
}

/** A server entry of `url` and `headers`, after the members of extra. */
function remoteEntry(endpoint: Endpoint, extra: object = {}): object {
  return {
    ...extra,
    url: endpoint.url,
    headers: { Authorization: bearer(endpoint) },
  };
}

/** A TOML or YAML double-quoted string, whose escapes JSON's match. */
function quoted(value: string): string {
  return JSON.stringify(value);
}

/** The path of a file below the home folder, as the user's shell names it. */
function home(path: string, os: OS): string {
  return os === 'windows' ? `%USERPROFILE%\\${windowsPath(path)}` : `~/${path}`;
}

/** The path of a file below the folder of application data on Windows. */
function appData(path: string): string {
  return `%APPDATA%\\${windowsPath(path)}`;
}

function windowsPath(path: string): string {
  return path.replace(/\//g, '\\');
}

/** Every client that the dialog lists, in the order it lists them. */
export const MCP_CLIENTS: MCPClient[] = [
  {
    id: 'claude-code',
    name: 'Claude Code',
    group: 'agent',
    restart: true,
    // A name in use makes `mcp add` fail.
    setup: (endpoint, { os }) => [
      commands(
        removeFirst(`claude mcp remove --scope user ${SERVER}`, os),
        `claude mcp add --scope user --transport http ${SERVER} ${shellLiteral(endpoint.url, os)} ${headerOption(endpoint)}`
      ),
    ],
  },
  {
    id: 'codex',
    name: 'Codex',
    group: 'agent',
    restart: true,
    // `codex mcp add` sets no header, so the key goes in the file.
    setup: (endpoint, { os }) => [
      {
        kind: 'file',
        path: home('.codex/config.toml', os),
        text: [
          `[mcp_servers.${SERVER}]`,
          `url = ${quoted(endpoint.url)}`,
          `http_headers = { Authorization = ${quoted(bearer(endpoint))} }`,
        ].join('\n'),
      },
    ],
  },
  {
    id: 'gemini',
    name: 'Gemini CLI',
    group: 'agent',
    restart: true,
    // The default scope is the namespace, so the user scope is named.
    setup: (endpoint, { os }) => [
      commands(
        false,
        `gemini mcp add --scope user --transport http ${headerOption(endpoint)} ${SERVER} ${shellLiteral(endpoint.url, os)}`
      ),
    ],
  },
  {
    id: 'antigravity',
    name: 'Antigravity CLI',
    group: 'agent',
    restart: true,
    // `mcp add` refuses an option after the name.
    setup: (endpoint, { os }) => [
      commands(
        false,
        `agy mcp add --type http ${headerOption(endpoint)} ${SERVER} ${shellLiteral(endpoint.url, os)}`
      ),
    ],
  },
  {
    id: 'grok',
    name: 'Grok Build',
    group: 'agent',
    restart: true,
    setup: (endpoint, { os }) => [
      commands(
        false,
        `grok mcp add --transport http ${headerOption(endpoint)} ${SERVER} ${shellLiteral(endpoint.url, os)}`
      ),
    ],
  },
  {
    id: 'copilot',
    name: 'GitHub Copilot CLI',
    group: 'agent',
    restart: true,
    setup: (endpoint, { os }) => [
      commands(
        removeFirst(`copilot mcp remove ${SERVER}`, os),
        `copilot mcp add --transport http ${headerOption(endpoint)} ${SERVER} ${shellLiteral(endpoint.url, os)}`
      ),
    ],
  },
  // opencode and its fork Kilo CLI read servers in this form, whose
  // `mcp add` differs from one version to the next.
  {
    id: 'opencode',
    name: 'opencode',
    group: 'agent',
    setup: (endpoint, { os }) => [
      jsonFile(
        home('.config/opencode/opencode.json', os),
        'mcp',
        remoteEntry(endpoint, { type: 'remote', enabled: true })
      ),
    ],
  },
  {
    id: 'qwen',
    name: 'Qwen Code',
    group: 'agent',
    setup: (endpoint, { os }) => [
      commands(
        false,
        `qwen mcp add --scope user --transport http ${headerOption(endpoint)} ${SERVER} ${shellLiteral(endpoint.url, os)}`
      ),
    ],
  },
  {
    id: 'kimi',
    name: 'Kimi Code',
    group: 'agent',
    // An open session connects to a new server, but not every model can call
    // its tools there.
    restart: true,
    // The CLI has no command that adds a server.
    setup: (endpoint, { os }) => [
      jsonFile(
        home('.kimi-code/mcp.json', os),
        'mcpServers',
        remoteEntry(endpoint)
      ),
    ],
  },
  {
    id: 'droid',
    name: 'Factory Droid',
    group: 'agent',
    // A name in use makes `mcp add` fail.
    setup: (endpoint, { os }) => [
      commands(
        removeFirst(`droid mcp remove ${SERVER}`, os),
        `droid mcp add ${SERVER} ${shellLiteral(endpoint.url, os)} --type http ${headerOption(endpoint)} --no-oauth`
      ),
    ],
  },
  {
    id: 'amp',
    name: 'Amp',
    group: 'agent',
    restart: true,
    // A name in use makes `mcp add` fail.
    setup: (endpoint, { os }) => [
      commands(
        removeFirst(`amp mcp remove ${SERVER}`, os),
        `amp mcp add ${SERVER} ${headerOption(endpoint, '=')} ${shellLiteral(endpoint.url, os)}`
      ),
    ],
  },
  {
    id: 'kilo',
    name: 'Kilo CLI',
    group: 'agent',
    restart: true,
    setup: (endpoint, { os }) => [
      jsonFile(
        home('.config/kilo/kilo.json', os),
        'mcp',
        remoteEntry(endpoint, { type: 'remote', enabled: true })
      ),
    ],
  },
  {
    id: 'cline',
    name: 'Cline',
    group: 'agent',
    restart: true,
    // Without --yes, the CLI asks in a wizard.
    setup: (endpoint, { os }) => [
      commands(
        false,
        `cline mcp add ${SERVER} ${shellLiteral(endpoint.url, os)} --transport http ${headerOption(endpoint)} --yes`
      ),
    ],
  },
  {
    id: 'goose',
    name: 'Goose',
    group: 'agent',
    restart: true,
    setup: (endpoint, { os }) => {
      // A link with url adds a Streamable HTTP extension. With a header,
      // Goose shows it for the user to confirm.
      const link = new URLSearchParams({
        url: endpoint.url,
        name: 'Dagu',
        description: 'Dagu workflows',
        timeout: '300',
        header: `Authorization=${bearer(endpoint)}`,
      });
      return [
        {
          kind: 'link',
          label: 'Add to Goose Desktop',
          href: `goose://extension?${link.toString()}`,
        },
        {
          kind: 'file',
          path:
            os === 'windows'
              ? appData('Block/goose/config/config.yaml')
              : home('.config/goose/config.yaml', os),
          text: [
            'extensions:',
            `  ${SERVER}:`,
            `    name: ${SERVER}`,
            '    type: streamable_http',
            '    enabled: true',
            `    uri: ${quoted(endpoint.url)}`,
            '    headers:',
            `      Authorization: ${quoted(bearer(endpoint))}`,
            '    timeout: 300',
          ].join('\n'),
        },
      ];
    },
  },
  {
    id: 'kiro',
    name: 'Kiro',
    group: 'agent',
    // The Kiro IDE and Kiro CLI share the file. `kiro-cli mcp add` sets no
    // header, so the key goes in the file.
    setup: (endpoint, { os }) => [
      jsonFile(
        home('.kiro/settings/mcp.json', os),
        'mcpServers',
        remoteEntry(endpoint)
      ),
    ],
  },
  {
    id: 'pi',
    name: 'pi',
    group: 'agent',
    restart: true,
    setup: (endpoint, { os }) => [
      commands(
        false,
        `pi mcp add ${SERVER} --url ${shellLiteral(endpoint.url, os)} ${headerOption(endpoint, '=')}`
      ),
    ],
  },
  {
    id: 'deepseek',
    name: 'DeepSeek Harness',
    group: 'agent',
    restart: true,
    // dsh merges each patch file into its configuration.
    setup: (endpoint, { os }) => [
      {
        kind: 'file',
        path: home('.dsh/cordis.patch.yml', os),
        text: [
          '- insert:',
          `    - id: mcp-${SERVER}`,
          "      name: '@deepseek-ai/dsh-mcp-client'",
          '      config:',
          `        serverName: ${SERVER}`,
          '        transport: streamable-http',
          `        url: ${quoted(endpoint.url)}`,
          '        headers:',
          `          Authorization: ${quoted(bearer(endpoint))}`,
        ].join('\n'),
      },
    ],
  },
  {
    id: 'cursor',
    name: 'Cursor',
    group: 'app',
    restart: true,
    // The editor, its CLI, and Grok Build read the same file.
    setup: (endpoint, { os }) => [
      jsonFile(
        home('.cursor/mcp.json', os),
        'mcpServers',
        remoteEntry(endpoint)
      ),
    ],
  },
  {
    id: 'vscode',
    name: 'VS Code',
    group: 'app',
    restart: true,
    // VS Code reads the servers of GitHub Copilot CLI.
    desktopId: 'copilot',
    setup: (endpoint, { os }) => [
      jsonFile(
        home('.copilot/mcp-config.json', os),
        'mcpServers',
        remoteEntry(endpoint, { type: 'http', tools: ['*'] })
      ),
    ],
  },
  {
    id: 'claude-desktop',
    name: 'Claude Desktop',
    group: 'app',
    restart: true,
    // Its configuration runs local commands only, so mcp-remote relays
    // HTTP. The header goes through env, since on Windows Claude Desktop
    // does not escape the spaces of args.
    setup: (endpoint, { os }) => [
      jsonFile(
        os === 'windows'
          ? CLAUDE_DESKTOP_WINDOWS_FILE
          : os === 'mac'
            ? home(
                'Library/Application Support/Claude/claude_desktop_config.json',
                os
              )
            : home('.config/Claude/claude_desktop_config.json', os),
        'mcpServers',
        {
          command: 'npx',
          args: [
            '-y',
            'mcp-remote',
            endpoint.url,
            '--header',
            'Authorization:${AUTH_HEADER}',
          ],
          env: { AUTH_HEADER: bearer(endpoint) },
        }
      ),
    ],
  },
  {
    id: 'devin',
    name: 'Devin Desktop',
    group: 'app',
    restart: true,
    setup: (endpoint, { os }) => [
      jsonFile(
        os === 'windows'
          ? appData('devin/mcp_config.json')
          : home('.config/devin/mcp_config.json', os),
        'mcpServers',
        remoteEntry(endpoint, { transport: 'http' })
      ),
    ],
  },
  {
    id: 'zed',
    name: 'Zed',
    group: 'app',
    setup: (endpoint, { os }) => [
      jsonFile(
        os === 'windows'
          ? appData('Zed/settings.json')
          : home('.config/zed/settings.json', os),
        'context_servers',
        remoteEntry(endpoint)
      ),
    ],
  },
];

/**
 * A client that the list lacks: the user's agent adds Dagu to it, from
 * instructions that name no client.
 */
export const OTHER_CLIENT: MCPClient = {
  id: 'other',
  name: 'Other MCP client',
  group: 'app',
  setup: (endpoint) => [
    { kind: 'prompt', text: buildMCPSetupPrompt(endpoint.url, endpoint.key) },
  ],
};

/** The operating system of the browser. */
export function browserOS(): OS {
  const agent = navigator.userAgent;
  if (/Windows/i.test(agent)) return 'windows';
  if (/Mac OS X|Macintosh/i.test(agent)) return 'mac';
  return 'linux';
}

/** The setup of client for endpoint. */
export function setupOf(
  client: MCPClient,
  endpoint: Endpoint,
  options: Partial<SetupOptions> = {}
): SetupPart[] {
  return client.setup(endpoint, { os: options.os ?? browserOS() });
}
