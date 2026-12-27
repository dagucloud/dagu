// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import TerminalPage from '../index';

const configMock = vi.hoisted(() => ({
  terminalEnabled: true,
  tunnelBlocksTerminal: false,
}));

vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    cols = 80;
    rows = 24;
    options = {};
    loadAddon() {}
    open() {}
    focus() {}
    onData() {
      return { dispose() {} };
    }
    onBinary() {
      return { dispose() {} };
    }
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
  useConfig: () => ({ basePath: '', ...configMock }),
}));
vi.mock('@/contexts/UserPreference', () => ({
  useResolvedTheme: () => 'light',
}));

type Socket = {
  url: string;
  readyState: number;
  close: () => void;
  onclose: ((event: { code: number }) => void) | null;
};

// Records each WebSocket that the page opens in a browser.
function recordSockets(): Socket[] {
  const sockets: Socket[] = [];
  vi.stubGlobal(
    'WebSocket',
    Object.assign(
      vi.fn(function (url: string) {
        const socket: Socket = {
          url,
          readyState: 0,
          close: vi.fn(),
          onclose: null,
        };
        sockets.push(socket);
        return socket;
      }),
      { CONNECTING: 0, OPEN: 1 }
    )
  );
  return sockets;
}

describe('TerminalPage', () => {
  beforeEach(() => {
    configMock.terminalEnabled = true;
    configMock.tunnelBlocksTerminal = false;
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('opens a shell on the host of this server, and another once it ended', async () => {
    const sockets = recordSockets();
    render(<TerminalPage />);

    expect(sockets.map((socket) => socket.url)).toEqual([
      `ws://${window.location.host}/api/v1/terminal/ws`,
    ]);
    act(() => sockets[0]!.onclose?.({ code: 1006 }));
    await userEvent.click(screen.getByRole('button', { name: 'Open again' }));
    expect(sockets).toHaveLength(2);
  });

  it('names the setting that turns the shell on', () => {
    configMock.terminalEnabled = false;
    render(<TerminalPage />);

    expect(screen.getByText('DAGU_TERMINAL_ENABLED=true')).toBeTruthy();
  });

  // A page that came through the tunnel names the setting of the tunnel,
  // since the shell is already on at the server.
  it('names the setting of the tunnel when the tunnel keeps the shell closed', () => {
    configMock.terminalEnabled = false;
    configMock.tunnelBlocksTerminal = true;
    render(<TerminalPage />);

    expect(screen.getByText('DAGU_TUNNEL_ALLOW_TERMINAL=true')).toBeTruthy();
  });
});
