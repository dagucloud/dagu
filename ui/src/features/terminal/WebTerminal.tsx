// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { FitAddon } from '@xterm/addon-fit';
import { WebLinksAddon } from '@xterm/addon-web-links';
import { type ITheme, Terminal } from '@xterm/xterm';
import '@xterm/xterm/css/xterm.css';
import { Loader2, RotateCcw, X } from 'lucide-react';
import React from 'react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { useConfig } from '@/contexts/ConfigContext';
import {
  type ResolvedTheme,
  useResolvedTheme,
} from '@/contexts/UserPreference';
import { useI18n } from '@/i18n/I18nProvider';
import { getAuthToken } from '@/lib/authSession';
import { openWebSocket, type WebSocketLike } from '@/lib/desktopSession';
import { cn } from '@/lib/utils';
import {
  base64ToBytes,
  binaryStringToBase64,
  stringToBase64,
} from './encoding';

/** A message of the socket of the web terminal, both ways. */
type TerminalMessage = {
  type: 'input' | 'output' | 'resize' | 'close' | 'error';
  data?: string;
  cols?: number;
  rows?: number;
};

// The code with which the server closes the socket once the shell exited,
// and the client once the person closed the terminal.
const NORMAL_CLOSURE = 1000;

const TERMINAL_THEMES: Record<ResolvedTheme, ITheme> = {
  light: {
    background: '#ffffff',
    foreground: '#111114',
    cursor: '#111114',
    cursorAccent: '#ffffff',
    selectionBackground: '#dedafa',
  },
  dark: {
    background: '#0e0e11',
    foreground: '#ededf0',
    cursor: '#ededf0',
    cursorAccent: '#0e0e11',
    selectionBackground: '#2f2a5a',
  },
};

/** How a session ended. */
export type TerminalEnding =
  /** The socket never opened: the server refused it, or did not answer. */
  | 'refused'
  /** The person closed the terminal. */
  | 'closed'
  /** The shell ended, and the server closed the socket. */
  | 'exited'
  /** The connection broke off. */
  | 'lost';

type Session =
  | { state: 'connecting' }
  | { state: 'connected' }
  /** error is the last error that the server sent, such as a shell that did not start. */
  | { state: 'ended'; ending: TerminalEnding; error: string | null };

/**
 * A shell of the web terminal of this server, in the page. It connects
 * when it mounts and the session lasts until it unmounts, the shell ends,
 * or the person closes it. Once it ended, the terminal keeps its output and
 * says how it ended, with onReopen to start another.
 */
export function WebTerminal({
  params,
  reopenLabel,
  onReopen,
  onOutput,
  onEnd,
  className,
}: {
  /** The query of the socket that chooses the shell; none for the host. */
  params?: Record<string, string>;
  /** The name of the action that follows the end; "Open again" by default. */
  reopenLabel?: string;
  onReopen: () => void;
  /** Called on each output of the session. */
  onOutput?: () => void;
  /** Called once when the session ends, with how it ended. */
  onEnd?: (ending: TerminalEnding) => void;
  className?: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const { basePath } = useConfig();
  const theme = useResolvedTheme();
  const [session, setSession] = React.useState<Session>({
    state: 'connecting',
  });
  const containerRef = React.useRef<HTMLDivElement>(null);
  const termRef = React.useRef<Terminal | null>(null);
  const socketRef = React.useRef<WebSocketLike | null>(null);
  const closedRef = React.useRef(false);

  // The theme and the callbacks change without ending the session: the
  // session reads them from refs, and the theme applies to the open
  // terminal.
  const themeRef = React.useRef(theme);
  React.useEffect(() => {
    themeRef.current = theme;
    if (termRef.current) termRef.current.options.theme = TERMINAL_THEMES[theme];
  }, [theme]);
  const onOutputRef = React.useRef(onOutput);
  const onEndRef = React.useRef(onEnd);
  React.useEffect(() => {
    onOutputRef.current = onOutput;
    onEndRef.current = onEnd;
  }, [onOutput, onEnd]);

  const query = new URLSearchParams(params).toString();
  React.useEffect(() => {
    const container = containerRef.current;
    if (!container) return;
    const term = new Terminal({
      cursorBlink: true,
      fontSize: 14,
      fontFamily: 'Menlo, Monaco, "Courier New", monospace',
      theme: TERMINAL_THEMES[themeRef.current],
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.loadAddon(new WebLinksAddon());
    term.open(container);
    term.focus();
    termRef.current = term;

    const url = new URL(
      `${basePath}/api/v1/terminal/ws`,
      window.location.origin
    );
    for (const [key, value] of new URLSearchParams(query)) {
      url.searchParams.set(key, value);
    }
    // A desktop session acts as the desktop user without a token.
    const token = getAuthToken();
    if (token) url.searchParams.set('token', token);
    const socket = openWebSocket(url);
    socketRef.current = socket;

    const send = (message: TerminalMessage) => {
      if (socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify(message));
      }
    };
    const sendSize = () =>
      send({ type: 'resize', cols: term.cols, rows: term.rows });
    const resizeObserver = new ResizeObserver(() => {
      fit.fit();
      sendSize();
    });
    resizeObserver.observe(container);
    const inputs = [
      term.onData((data) =>
        send({ type: 'input', data: stringToBase64(data) })
      ),
      term.onBinary((data) =>
        send({ type: 'input', data: binaryStringToBase64(data) })
      ),
    ];

    let opened = false;
    let error: string | null = null;
    socket.onopen = () => {
      opened = true;
      setSession({ state: 'connected' });
      fit.fit();
      sendSize();
    };
    socket.onmessage = (event) => {
      const message: TerminalMessage = JSON.parse(event.data);
      if (message.type === 'output' && message.data) {
        term.write(base64ToBytes(message.data));
        onOutputRef.current?.();
      } else if (message.type === 'error' && message.data) {
        error = message.data;
      }
    };
    socket.onclose = (event) => {
      let ending: TerminalEnding = 'lost';
      if (closedRef.current) ending = 'closed';
      else if (!opened) ending = 'refused';
      else if (event.code === NORMAL_CLOSURE) ending = 'exited';
      setSession({ state: 'ended', ending, error });
      onEndRef.current?.(ending);
    };

    return () => {
      socket.onopen = null;
      socket.onmessage = null;
      socket.onclose = null;
      if (
        socket.readyState === WebSocket.CONNECTING ||
        socket.readyState === WebSocket.OPEN
      ) {
        socket.close(NORMAL_CLOSURE);
      }
      socketRef.current = null;
      resizeObserver.disconnect();
      for (const input of inputs) input.dispose();
      term.dispose();
      termRef.current = null;
    };
  }, [basePath, query]);

  const close = () => {
    const socket = socketRef.current;
    if (!socket) return;
    closedRef.current = true;
    if (socket.readyState === WebSocket.OPEN) {
      socket.send(JSON.stringify({ type: 'close' } satisfies TerminalMessage));
    }
    socket.close(NORMAL_CLOSURE);
  };

  return (
    <div
      className={cn(
        'flex min-h-0 flex-col overflow-hidden rounded-md border',
        className
      )}
    >
      <div className="flex min-h-9 flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b bg-muted/40 px-2 py-1">
        <SessionStatus session={session} />
        {session.state === 'ended' ? (
          <Button size="xs" onClick={onReopen}>
            <RotateCcw aria-hidden="true" />
            {reopenLabel ?? ts('Open again')}
          </Button>
        ) : (
          <Button size="xs" variant="ghost" onClick={close}>
            <X aria-hidden="true" />
            {ts('Close')}
          </Button>
        )}
      </div>
      <div
        className="min-h-0 flex-1 p-2"
        style={{ background: TERMINAL_THEMES[theme].background }}
      >
        <div ref={containerRef} className="h-full w-full" />
      </div>
    </div>
  );
}

/** Says whether the session connects, runs, or how it ended. */
function SessionStatus({ session }: { session: Session }): React.ReactElement {
  const { ts } = useI18n();
  if (session.state === 'connecting') {
    return (
      <Badge variant="warning" role="status">
        <Loader2 className="animate-spin" aria-hidden="true" />
        {ts('Connecting…')}
      </Badge>
    );
  }
  if (session.state === 'connected') {
    return (
      <Badge variant="success" role="status">
        {ts('Connected')}
      </Badge>
    );
  }
  const endings: Record<TerminalEnding, string> = {
    refused: ts("Couldn't connect to the terminal."),
    closed: ts('You closed the terminal.'),
    exited: ts('The shell ended.'),
    lost: ts('The connection to the terminal was lost.'),
  };
  // A shell that exited with a code is no failure; the server says which.
  const failed = session.ending === 'refused' || session.ending === 'lost';
  const problem =
    failed || (session.error !== null && session.ending !== 'exited');
  return (
    <p
      role={problem ? 'alert' : 'status'}
      className={cn(
        'min-w-0 flex-1 whitespace-pre-wrap break-words text-xs',
        problem ? 'text-destructive' : 'text-muted-foreground'
      )}
    >
      {session.error ?? endings[session.ending]}
    </p>
  );
}
