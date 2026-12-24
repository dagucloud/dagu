// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter, type InitialEntry } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { sandboxTerminalLink } from '@/pages/sandboxes/terminal';
import TerminalPage from '../index';

vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    cols = 80;
    rows = 24;
    loadAddon() {}
    open() {}
    onData() {}
    onBinary() {}
    write() {}
    dispose() {}
  },
}));
vi.mock('@xterm/addon-fit', () => ({
  FitAddon: class {
    fit() {}
  },
}));
vi.mock('@xterm/addon-web-links', () => ({ WebLinksAddon: class {} }));
vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => ({ user: { username: 'alice' } }),
  useIsAdmin: () => true,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ basePath: '', terminalEnabled: true }),
}));
vi.mock('@/contexts/UserPreference', () => ({
  useResolvedTheme: () => 'light',
}));

function renderPage(entry: InitialEntry = '/terminal') {
  render(
    <MemoryRouter initialEntries={[entry]}>
      <TerminalPage />
    </MemoryRouter>
  );
}

// Records the URL of each WebSocket that the page opens in a browser.
function recordSockets(): string[] {
  const urls: string[] = [];
  vi.stubGlobal(
    'WebSocket',
    Object.assign(
      vi.fn(function (url: string) {
        urls.push(url);
        return connectingSocket();
      }),
      { CONNECTING: 0, OPEN: 1 }
    )
  );
  return urls;
}

// A socket that stays connecting; the page only opens it here.
function connectingSocket() {
  return {
    readyState: 0,
    send: vi.fn(),
    close: vi.fn(),
    onopen: null,
    onmessage: null,
    onerror: null,
    onclose: null,
  } as unknown as WebSocket;
}

describe('TerminalPage', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    localStorage.clear();
  });

  it('opens the terminal through the desktop bridge without a token', () => {
    const openWebSocket = vi.fn(connectingSocket);
    vi.stubGlobal('daguDesktop', { openEventSource: vi.fn(), openWebSocket });

    renderPage();

    expect(openWebSocket).toHaveBeenCalledWith(
      `${window.location.origin}/api/v1/terminal/ws`,
      {}
    );
  });

  it('opens a WebSocket with the token in a browser session', () => {
    localStorage.setItem('dagu_auth_token', 'token-1');
    const urls = recordSockets();

    renderPage();

    expect(urls).toEqual([
      `ws://${window.location.host}/api/v1/terminal/ws?token=token-1`,
    ]);
  });

  // A link from elsewhere can name any image, from which the terminal makes
  // the sandbox, so the page shows what the link asks for first.
  it('opens the shell in the sandbox of a link once the person agrees', async () => {
    localStorage.setItem('dagu_auth_token', 'token-1');
    const urls = recordSockets();

    renderPage('/terminal?sandbox=dev&namespace=payments&image=alpine');

    const prompt = screen.getByRole('region', {
      name: 'Open a shell in this sandbox?',
    });
    expect(prompt).toHaveTextContent('SandboxdevNamespacepaymentsImagealpine');
    expect(urls).toEqual([]);
    await userEvent.click(screen.getByRole('button', { name: 'Open shell' }));
    expect(urls).toEqual([
      `ws://${window.location.host}/api/v1/terminal/ws?sandbox=dev&namespace=payments&image=alpine&token=token-1`,
    ]);
  });

  it('opens the shell at once in the sandbox chosen in Dagu', () => {
    localStorage.setItem('dagu_auth_token', 'token-1');
    const urls = recordSockets();
    const link = sandboxTerminalLink({ name: 'dev', namespace: 'payments' });
    const url = new URL(link.to, window.location.origin);

    renderPage({
      pathname: url.pathname,
      search: url.search,
      state: link.state,
    });

    expect(urls).toEqual([
      `ws://${window.location.host}/api/v1/terminal/ws?sandbox=dev&namespace=payments&token=token-1`,
    ]);
    expect(screen.queryByRole('button', { name: 'Open shell' })).toBeNull();
  });

  it('asks first when the page names another sandbox than the one chosen', () => {
    localStorage.setItem('dagu_auth_token', 'token-1');
    const urls = recordSockets();
    const link = sandboxTerminalLink({ name: 'dev', namespace: 'payments' });

    renderPage({
      pathname: '/terminal',
      search: '?sandbox=dev&namespace=ops',
      state: link.state,
    });

    expect(screen.getByRole('button', { name: 'Open shell' })).toBeVisible();
    expect(urls).toEqual([]);
  });
});
