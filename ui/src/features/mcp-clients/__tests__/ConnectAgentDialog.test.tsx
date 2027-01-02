// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import {
  afterEach,
  beforeEach,
  describe,
  expect,
  it,
  onTestFinished,
  vi,
} from 'vitest';
import type { components } from '@/api/v1/schema';
import type { DesktopBridge, DesktopMCPClient } from '@/lib/desktopSession';
import { ConnectAgentDialog } from '../ConnectAgentDialog';

type APIKey = components['schemas']['APIKey'];

const api = vi.hoisted(() => ({ POST: vi.fn(), DELETE: vi.fn() }));
// The key list that the server returns, which a test changes as calls
// arrive. Undefined while the read is pending, or after error.
const server = vi.hoisted(() => ({
  keys: [] as APIKey[] | undefined,
  error: undefined as Error | undefined,
}));
const desktop = vi.hoisted(() => ({
  bridge: undefined as Partial<DesktopBridge> | undefined,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => api,
  useQuery: () => ({
    data: server.keys && { apiKeys: server.keys },
    error: server.error,
    mutate: vi.fn(),
  }),
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ basePath: '/dagu', authMode: 'builtin' }),
}));
vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => ({ user: { id: 'u1', username: 'alice' } }),
}));
vi.mock('@/lib/desktopSession', () => ({
  desktopBridge: () => desktop.bridge,
}));

const SECRET = 'dagu_s3cret';

function key(name: string, lastUsedAt?: string): APIKey {
  return { id: `id-${name}`, name, lastUsedAt } as APIKey;
}

// A client as Dagu Desktop lists it.
function desktopClient(
  id: string,
  name: string,
  found: boolean
): DesktopMCPClient {
  return { id, name, keyName: `${name} (Dagu Desktop)`, found };
}

function renderDialog() {
  return render(
    <MemoryRouter>
      <ConnectAgentDialog onClose={vi.fn()} />
    </MemoryRouter>
  );
}

beforeEach(() => {
  api.POST.mockResolvedValue({ data: { key: SECRET } });
  api.DELETE.mockResolvedValue({});
});

afterEach(() => {
  vi.clearAllMocks();
  server.keys = [];
  server.error = undefined;
  desktop.bridge = undefined;
});

describe('ConnectAgentDialog', () => {
  it('creates a key for the agent and shows its setup', async () => {
    const view = renderDialog();

    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }));
    fireEvent.click(screen.getByRole('button', { name: 'Create key' }));

    expect(
      await screen.findByText(
        `claude mcp remove --scope user dagu 2>/dev/null claude mcp add --scope user --transport http dagu '${window.location.origin}/dagu/mcp' --header "Authorization: Bearer ${SECRET}"`
      )
    ).toBeVisible();
    expect(
      screen.getByText('Restart Claude Code if it is open.')
    ).toBeVisible();
    expect(api.POST).toHaveBeenCalledWith(
      '/api-keys',
      expect.objectContaining({
        body: expect.objectContaining({
          name: 'Claude Code MCP (alice)',
          role: 'developer',
          allowedSurfaces: ['mcp'],
          ownerUserId: 'u1',
        }),
      })
    );
    expect(api.DELETE).not.toHaveBeenCalled();
    expect(screen.getByText('Waiting for the first call')).toBeVisible();

    // The agent's first call marks its key used.
    server.keys = [key('Claude Code MCP (alice)', new Date().toISOString())];
    view.rerender(
      <MemoryRouter>
        <ConnectAgentDialog onClose={vi.fn()} />
      </MemoryRouter>
    );
    expect(screen.getByText(/Claude Code called Dagu/)).toBeVisible();
  });

  // Key names are unique, so a client's new key takes its last key's place,
  // and a CLI that refuses a name in use removes Dagu first.
  it('replaces the key of a connected agent', async () => {
    server.keys = [key('Factory Droid MCP (alice)', '2026-12-01T00:00:00Z')];
    renderDialog();

    const tile = screen.getByRole('button', { name: /Factory Droid/ });
    expect(tile).toHaveTextContent('Connected');
    fireEvent.click(tile);
    fireEvent.click(screen.getByRole('button', { name: 'Replace key' }));

    expect(
      await screen.findByText(
        /^droid mcp remove dagu 2>\/dev\/null droid mcp add dagu /
      )
    ).toBeVisible();
    expect(api.DELETE).toHaveBeenCalledWith(
      '/api-keys/{keyId}',
      expect.objectContaining({
        params: expect.objectContaining({
          path: { keyId: 'id-Factory Droid MCP (alice)' },
        }),
      })
    );
    expect(api.DELETE.mock.invocationCallOrder[0]).toBeLessThan(
      api.POST.mock.invocationCallOrder[0] ?? 0
    );
    // The list still holds the old key, whose calls say nothing of the new.
    expect(screen.getByText('Waiting for the first call')).toBeVisible();
  });

  // A try that failed after deleting the old key leaves nothing to delete.
  it('replaces a key that is gone already', async () => {
    server.keys = [key('Codex MCP (alice)')];
    api.DELETE.mockResolvedValue({
      error: { message: 'API key not found' },
      response: { status: 404 },
    });
    renderDialog();

    fireEvent.click(screen.getByRole('button', { name: /Codex/ }));
    fireEvent.click(screen.getByRole('button', { name: 'Replace key' }));

    expect(await screen.findByText('Add Dagu to the agent')).toBeVisible();
    expect(api.POST).toHaveBeenCalled();
  });

  it('offers a new key to an agent whose key expired', () => {
    server.keys = [
      {
        ...key('Gemini CLI MCP (alice)', '2026-12-01T00:00:00Z'),
        expired: true,
      },
    ];
    renderDialog();

    const tile = screen.getByRole('button', { name: /Gemini CLI/ });
    expect(tile).toHaveTextContent('Key expired');
    fireEvent.click(tile);
    expect(screen.getByRole('button', { name: 'Replace key' })).toBeVisible();
  });

  // The key list names the key a new one replaces, so a connection waits
  // for it, and a failed read says why.
  it('connects once the key list is read', () => {
    server.keys = undefined;
    const view = renderDialog();
    fireEvent.click(screen.getByRole('button', { name: 'Codex' }));
    expect(screen.getByRole('button', { name: 'Create key' })).toBeDisabled();

    server.error = new Error('Not authenticated');
    view.rerender(
      <MemoryRouter>
        <ConnectAgentDialog onClose={vi.fn()} />
      </MemoryRouter>
    );
    expect(screen.getByRole('alert')).toHaveTextContent('Not authenticated');

    server.keys = [];
    server.error = undefined;
    view.rerender(
      <MemoryRouter>
        <ConnectAgentDialog onClose={vi.fn()} />
      </MemoryRouter>
    );
    expect(screen.getByRole('button', { name: 'Create key' })).toBeEnabled();
  });

  it('shows why the server refused the key', async () => {
    api.POST.mockResolvedValue({
      error: { message: 'API key management is not available' },
    });
    renderDialog();

    fireEvent.click(screen.getByRole('button', { name: 'Codex' }));
    fireEvent.click(screen.getByRole('button', { name: 'Create key' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'API key management is not available'
    );
    expect(screen.getByRole('link', { name: 'Open API keys' })).toHaveAttribute(
      'href',
      '/api-keys'
    );
  });

  // In Dagu Desktop the app writes the client's configuration, so the page
  // never holds the key. VS Code shares the servers of GitHub Copilot.
  it('lets Dagu Desktop set up the clients it has', async () => {
    const setUpMCPClient = vi
      .fn()
      .mockResolvedValue('GitHub Copilot uses Dagu.');
    desktop.bridge = {
      mcpClients: vi
        .fn()
        .mockResolvedValue([
          desktopClient('claude-code', 'Claude Code', false),
          desktopClient('copilot', 'GitHub Copilot', true),
        ]),
      setUpMCPClient,
    };
    server.keys = [key('GitHub Copilot (Dagu Desktop)')];
    renderDialog();

    const vscode = await screen.findByRole('button', { name: /VS Code/ });
    expect(vscode).toHaveTextContent('Not used yet');
    expect(
      screen.queryByRole('button', { name: /Codex/ })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: /Other MCP client/ })
    ).not.toBeInTheDocument();

    fireEvent.click(vscode);
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }));

    expect(await screen.findByText('GitHub Copilot uses Dagu.')).toBeVisible();
    expect(setUpMCPClient).toHaveBeenCalledWith('copilot', 'developer');
    expect(api.POST).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(screen.getByText('Waiting for the first call')).toBeVisible()
    );
  });

  it('asks to run a client that Dagu Desktop has not found', async () => {
    desktop.bridge = {
      mcpClients: vi
        .fn()
        .mockResolvedValue([
          desktopClient('claude-code', 'Claude Code', false),
        ]),
      setUpMCPClient: vi.fn(),
    };
    renderDialog();

    fireEvent.click(await screen.findByRole('button', { name: 'Claude Code' }));

    expect(
      screen.getByText(
        'Run Claude Code once on this computer, then connect it.'
      )
    ).toBeVisible();
    expect(
      screen.queryByRole('button', { name: 'Connect' })
    ).not.toBeInTheDocument();
  });

  // The user runs the client elsewhere and comes back to the window.
  it('finds a client that ran while the dialog was open', async () => {
    const mcpClients = vi
      .fn()
      .mockResolvedValue([desktopClient('claude-code', 'Claude Code', false)]);
    desktop.bridge = { mcpClients, setUpMCPClient: vi.fn() };
    renderDialog();
    fireEvent.click(await screen.findByRole('button', { name: 'Claude Code' }));
    expect(
      screen.queryByRole('button', { name: 'Connect' })
    ).not.toBeInTheDocument();

    mcpClients.mockResolvedValue([
      desktopClient('claude-code', 'Claude Code', true),
    ]);
    fireEvent.focus(window);

    expect(
      await screen.findByRole('button', { name: 'Connect' })
    ).toBeVisible();
  });

  // The dialog follows the key that the app names in its list, so a later
  // read that fails keeps the list of the last.
  it('keeps the clients it found when a read fails', async () => {
    const mcpClients = vi
      .fn()
      .mockResolvedValue([desktopClient('claude-code', 'Claude Code', true)]);
    desktop.bridge = {
      mcpClients,
      setUpMCPClient: vi.fn().mockResolvedValue('Claude Code uses Dagu.'),
    };
    const view = renderDialog();
    fireEvent.click(await screen.findByRole('button', { name: /Claude Code/ }));

    mcpClients.mockRejectedValue(new Error('no home folder'));
    await act(async () => {
      fireEvent.focus(window);
    });
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }));
    expect(await screen.findByText('Claude Code uses Dagu.')).toBeVisible();

    server.keys = [key('Claude Code (Dagu Desktop)', new Date().toISOString())];
    view.rerender(
      <MemoryRouter>
        <ConnectAgentDialog onClose={vi.fn()} />
      </MemoryRouter>
    );
    expect(screen.getByText(/Claude Code called Dagu/)).toBeVisible();
  });

  // Windows commands quote the URL for PowerShell, so the label names it.
  it('asks for PowerShell on Windows', async () => {
    const userAgent = vi
      .spyOn(window.navigator, 'userAgent', 'get')
      .mockReturnValue(
        'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36'
      );
    onTestFinished(() => userAgent.mockRestore());
    renderDialog();

    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }));
    fireEvent.click(screen.getByRole('button', { name: 'Create key' }));

    expect(await screen.findByText('Run this in PowerShell:')).toBeVisible();
    expect(
      screen.queryByText('Run this in a terminal:')
    ).not.toBeInTheDocument();
  });
});
