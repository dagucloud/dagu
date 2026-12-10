// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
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

    render(<TerminalPage />);

    expect(openWebSocket).toHaveBeenCalledWith(
      `${window.location.origin}/api/v1/terminal/ws`,
      {}
    );
  });

  it('opens a WebSocket with the token in a browser session', () => {
    localStorage.setItem('dagu_auth_token', 'token-1');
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

    render(<TerminalPage />);

    expect(urls).toEqual([
      `ws://${window.location.host}/api/v1/terminal/ws?token=token-1`,
    ]);
  });
});
