// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { stringToBase64 } from '../encoding';
import { WebTerminal } from '../WebTerminal';

const xterm = vi.hoisted(() => ({
  terminals: [] as { options: Record<string, unknown>; focused: boolean }[],
}));
vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    cols = 80;
    rows = 24;
    options: Record<string, unknown>;
    focused = false;
    written: Uint8Array[] = [];
    constructor(options: Record<string, unknown>) {
      this.options = { ...options };
      xterm.terminals.push(this);
    }
    loadAddon() {}
    open() {}
    focus() {
      this.focused = true;
    }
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
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ basePath: '' }),
}));
const preference = vi.hoisted(() => ({ theme: 'light' as 'light' | 'dark' }));
vi.mock('@/contexts/UserPreference', () => ({
  useResolvedTheme: () => preference.theme,
}));

// A socket that the test opens, sends to, and closes as the server would.
type FakeSocket = {
  url: string;
  readyState: number;
  sent: unknown[];
  send: (data: string) => void;
  close: ReturnType<typeof vi.fn>;
  onopen: (() => void) | null;
  onmessage: ((event: { data: string }) => void) | null;
  onclose: ((event: { code: number }) => void) | null;
};

function recordSockets(): FakeSocket[] {
  const sockets: FakeSocket[] = [];
  vi.stubGlobal(
    'WebSocket',
    Object.assign(
      vi.fn(function (url: string) {
        const socket: FakeSocket = {
          url,
          readyState: 0,
          sent: [],
          send(data) {
            socket.sent.push(JSON.parse(data));
          },
          close: vi.fn(),
          onopen: null,
          onmessage: null,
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

function open(socket: FakeSocket) {
  act(() => {
    socket.readyState = 1;
    socket.onopen?.();
  });
}

function receive(socket: FakeSocket, message: object) {
  act(() => socket.onmessage?.({ data: JSON.stringify(message) }));
}

function closeFromServer(socket: FakeSocket, code: number) {
  act(() => {
    socket.readyState = 3;
    socket.onclose?.({ code });
  });
}

describe('WebTerminal', () => {
  beforeEach(() => {
    localStorage.clear();
    xterm.terminals.length = 0;
    preference.theme = 'light';
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    localStorage.clear();
  });

  it('opens the terminal through the desktop bridge without a token', () => {
    const openWebSocket = vi.fn(() => ({ readyState: 0, close: vi.fn() }));
    vi.stubGlobal('daguDesktop', { openEventSource: vi.fn(), openWebSocket });

    render(<WebTerminal onReopen={vi.fn()} />);

    expect(openWebSocket).toHaveBeenCalledWith(
      `${window.location.origin}/api/v1/terminal/ws`,
      {}
    );
  });

  it('opens the shell of its params with the token, focused', () => {
    localStorage.setItem('dagu_auth_token', 'token-1');
    const sockets = recordSockets();

    render(
      <WebTerminal
        params={{ sandbox: 'dev', namespace: 'payments' }}
        onReopen={vi.fn()}
      />
    );

    expect(sockets.map((socket) => socket.url)).toEqual([
      `ws://${window.location.host}/api/v1/terminal/ws?sandbox=dev&namespace=payments&token=token-1`,
    ]);
    expect(xterm.terminals[0]?.focused).toBe(true);
  });

  // A change of the theme once ended the shell: the page connected anew.
  it('applies a new theme to the open shell', () => {
    const sockets = recordSockets();
    const { rerender } = render(<WebTerminal onReopen={vi.fn()} />);
    open(sockets[0]!);

    preference.theme = 'dark';
    rerender(<WebTerminal onReopen={vi.fn()} />);

    expect(sockets).toHaveLength(1);
    expect(sockets[0]!.close).not.toHaveBeenCalled();
    expect(xterm.terminals[0]?.options.theme).toMatchObject({
      background: '#0e0e11',
    });
  });

  it('reports output, and says that the shell ended', async () => {
    const sockets = recordSockets();
    const onOutput = vi.fn();
    const onEnd = vi.fn();
    const onReopen = vi.fn();
    render(
      <WebTerminal onReopen={onReopen} onOutput={onOutput} onEnd={onEnd} />
    );
    const socket = sockets[0]!;

    expect(screen.getByRole('status')).toHaveTextContent('Connecting…');
    open(socket);
    expect(screen.getByRole('status')).toHaveTextContent('Connected');
    receive(socket, { type: 'output', data: stringToBase64('$ ') });
    expect(onOutput).toHaveBeenCalledTimes(1);

    closeFromServer(socket, 1000);
    expect(screen.getByRole('status')).toHaveTextContent('The shell ended.');
    expect(onEnd).toHaveBeenCalledTimes(1);
    await userEvent.click(screen.getByRole('button', { name: 'Open again' }));
    expect(onReopen).toHaveBeenCalledTimes(1);
  });

  it('shows the error of a shell that did not start', () => {
    const sockets = recordSockets();
    render(<WebTerminal reopenLabel="Try again" onReopen={vi.fn()} />);
    const socket = sockets[0]!;

    open(socket);
    receive(socket, {
      type: 'error',
      data: 'Failed to start shell: image not found',
    });
    closeFromServer(socket, 1006);

    expect(screen.getByRole('alert')).toHaveTextContent(
      'Failed to start shell: image not found'
    );
    expect(screen.getByRole('button', { name: 'Try again' })).toBeVisible();
  });

  it('tells a refused connection from a lost one', () => {
    const sockets = recordSockets();
    const { unmount } = render(<WebTerminal onReopen={vi.fn()} />);
    closeFromServer(sockets[0]!, 1006);
    expect(screen.getByRole('alert')).toHaveTextContent(
      "Couldn't connect to the terminal."
    );
    unmount();

    render(<WebTerminal onReopen={vi.fn()} />);
    open(sockets[1]!);
    closeFromServer(sockets[1]!, 1006);
    expect(screen.getByRole('alert')).toHaveTextContent(
      'The connection to the terminal was lost.'
    );
  });

  it('closes the shell on request', async () => {
    const sockets = recordSockets();
    render(<WebTerminal onReopen={vi.fn()} />);
    const socket = sockets[0]!;
    open(socket);

    await userEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(socket.sent).toContainEqual({ type: 'close' });
    expect(socket.close).toHaveBeenCalledWith(1000);
    closeFromServer(socket, 1000);

    expect(screen.getByRole('status')).toHaveTextContent(
      'You closed the terminal.'
    );
  });
});
