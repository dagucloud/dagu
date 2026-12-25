import { AppBarContext } from '@/contexts/AppBarContext';
import { useAuth, useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useResolvedTheme } from '@/contexts/UserPreference';
import { FitAddon } from '@xterm/addon-fit';
import { WebLinksAddon } from '@xterm/addon-web-links';
import { Terminal } from '@xterm/xterm';
import '@xterm/xterm/css/xterm.css';
import { useCallback, useContext, useEffect, useRef, useState } from 'react';
import { useLocation, useSearchParams } from 'react-router-dom';
import {
  base64ToBytes,
  binaryStringToBase64,
  stringToBase64,
} from '@/features/terminal/encoding';
import { I18nText } from '@/i18n/I18nText';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { EmptyState } from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import { Lock, SquareTerminal } from 'lucide-react';
import { getAuthToken } from '@/lib/authSession';
import {
  isDesktopSession,
  openWebSocket,
  type WebSocketLike,
} from '@/lib/desktopSession';
import {
  confirmedSandboxQuery,
  sandboxTerminalOf,
  sandboxTerminalQuery,
  type SandboxTerminal,
} from '@/pages/sandboxes/terminal';

type MessageType = 'input' | 'output' | 'resize' | 'close' | 'error';
type ConnectionStatus = 'connecting' | 'connected' | 'disconnected' | 'error';

function getStatusBadgeClass(status: ConnectionStatus): string {
  switch (status) {
    case 'connected':
      return 'bg-green-100 text-green-800 dark:bg-green-900 dark:text-green-200';
    case 'connecting':
      return 'bg-yellow-100 text-yellow-800 dark:bg-yellow-900 dark:text-yellow-200';
    case 'error':
      return 'bg-red-100 text-red-800 dark:bg-red-900 dark:text-red-200';
    case 'disconnected':
    default:
      return 'bg-gray-100 text-gray-800 dark:bg-gray-800 dark:text-gray-200';
  }
}

function getStatusText(
  status: ConnectionStatus,
  errorMessage: string | null
): string {
  switch (status) {
    case 'connected':
      return 'Connected';
    case 'connecting':
      return 'Connecting...';
    case 'error':
      return errorMessage || 'Error';
    case 'disconnected':
    default:
      return 'Disconnected';
  }
}

interface TerminalMessage {
  type: MessageType;
  data?: string;
  cols?: number;
  rows?: number;
}

export default function TerminalPage() {
  const termRef = useRef<HTMLDivElement>(null);
  const terminalRef = useRef<Terminal | null>(null);
  const wsRef = useRef<WebSocketLike | null>(null);
  const fitAddonRef = useRef<FitAddon | null>(null);
  const resizeObserverRef = useRef<ResizeObserver | null>(null);
  const config = useConfig();
  const { user } = useAuth();
  const isAdmin = useIsAdmin();
  const appBarContext = useContext(AppBarContext);
  const [connectionStatus, setConnectionStatus] =
    useState<ConnectionStatus>('disconnected');
  const [errorMessage, setErrorMessage] = useState<string | null>(null);

  const theme = useResolvedTheme();
  // A shell in a named sandbox instead of on the host of the server.
  const [searchParams] = useSearchParams();
  const sandbox = sandboxTerminalOf(searchParams);
  const sandboxQuery = sandbox ? sandboxTerminalQuery(sandbox).toString() : '';
  // The terminal can make the sandbox from any image, so the page connects
  // only to the sandbox that the person chose: in Dagu before it came here,
  // or on this page, where a link from elsewhere lands first.
  const location = useLocation();
  const [chosenHere, setChosenHere] = useState<string | null>(null);
  const chosen =
    !sandbox ||
    [confirmedSandboxQuery(location.state), chosenHere].includes(sandboxQuery);

  // Set page title on mount
  useEffect(() => {
    appBarContext.setTitle('Terminal');
  }, []);

  const sendMessage = useCallback((msg: TerminalMessage) => {
    if (wsRef.current?.readyState === WebSocket.OPEN) {
      wsRef.current.send(JSON.stringify(msg));
    }
  }, []);

  const handleResize = useCallback(() => {
    if (fitAddonRef.current && terminalRef.current) {
      fitAddonRef.current.fit();
      sendMessage({
        type: 'resize',
        cols: terminalRef.current.cols,
        rows: terminalRef.current.rows,
      });
    }
  }, [sendMessage]);

  useEffect(() => {
    if (!termRef.current || !isAdmin || !config.terminalEnabled || !chosen) {
      return;
    }

    // Initialize terminal with theme
    const term = new Terminal({
      cursorBlink: true,
      fontSize: 14,
      fontFamily: 'Menlo, Monaco, "Courier New", monospace',
      theme: {
        background: theme === 'dark' ? '#0e0e11' : '#ffffff',
        foreground: theme === 'dark' ? '#ededf0' : '#111114',
        cursor: theme === 'dark' ? '#ededf0' : '#111114',
        cursorAccent: theme === 'dark' ? '#0e0e11' : '#ffffff',
        selectionBackground: theme === 'dark' ? '#2f2a5a' : '#dedafa',
      },
      allowProposedApi: true,
    });
    const fitAddon = new FitAddon();
    const webLinksAddon = new WebLinksAddon();

    term.loadAddon(fitAddon);
    term.loadAddon(webLinksAddon);
    term.open(termRef.current);

    terminalRef.current = term;
    fitAddonRef.current = fitAddon;
    // Initial fit
    setTimeout(() => fitAddon.fit(), 0);

    // A desktop session acts as the desktop user without a token.
    const token = getAuthToken();
    if (!token && !isDesktopSession()) {
      term.dispose();
      terminalRef.current = null;
      fitAddonRef.current = null;
      setErrorMessage('Authentication required');
      setConnectionStatus('error');
      return;
    }

    const wsUrl = new URL(
      `${config.basePath}/api/v1/terminal/ws`,
      window.location.origin
    );
    for (const [key, value] of new URLSearchParams(sandboxQuery)) {
      wsUrl.searchParams.set(key, value);
    }
    if (token) {
      wsUrl.searchParams.set('token', token);
    }

    setConnectionStatus('connecting');
    const ws = openWebSocket(wsUrl);
    wsRef.current = ws;

    ws.onopen = () => {
      setConnectionStatus('connected');
      setErrorMessage(null);
      // Send initial resize
      setTimeout(() => {
        fitAddon.fit();
        ws.send(
          JSON.stringify({
            type: 'resize',
            cols: term.cols,
            rows: term.rows,
          })
        );
      }, 100);
    };

    ws.onmessage = (event) => {
      try {
        const msg: TerminalMessage = JSON.parse(event.data);
        if (msg.type === 'output' && msg.data) {
          term.write(base64ToBytes(msg.data));
        } else if (msg.type === 'error' && msg.data) {
          term.write(`\r\n\x1b[31mError: ${msg.data}\x1b[0m\r\n`);
        }
      } catch (e) {
        console.error('Failed to parse message:', e);
      }
    };

    ws.onerror = () => {
      setConnectionStatus('error');
      setErrorMessage('Connection error');
    };

    ws.onclose = (event) => {
      setConnectionStatus('disconnected');
      if (event.code !== 1000) {
        term.write('\r\n\x1b[33mConnection closed\x1b[0m\r\n');
      }
    };

    // Handle terminal input
    term.onData((data) => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(
          JSON.stringify({
            type: 'input',
            data: stringToBase64(data),
          })
        );
      }
    });

    term.onBinary((data) => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(
          JSON.stringify({
            type: 'input',
            data: binaryStringToBase64(data),
          })
        );
      }
    });

    // Handle resize with ResizeObserver
    const resizeObserver = new ResizeObserver(() => {
      if (fitAddon && term) {
        fitAddon.fit();
        if (ws.readyState === WebSocket.OPEN) {
          ws.send(
            JSON.stringify({
              type: 'resize',
              cols: term.cols,
              rows: term.rows,
            })
          );
        }
      }
    });
    resizeObserver.observe(termRef.current);
    resizeObserverRef.current = resizeObserver;

    // Cleanup
    return () => {
      resizeObserver.disconnect();
      if (
        ws.readyState === WebSocket.OPEN ||
        ws.readyState === WebSocket.CONNECTING
      ) {
        ws.close(1000, 'Component unmounted');
      }
      term.dispose();
    };
  }, [
    config.basePath,
    config.terminalEnabled,
    isAdmin,
    theme,
    sandboxQuery,
    chosen,
  ]);

  // Handle window resize
  useEffect(() => {
    const handleWindowResize = () => handleResize();
    window.addEventListener('resize', handleWindowResize);
    return () => window.removeEventListener('resize', handleWindowResize);
  }, [handleResize]);

  if (!isAdmin) {
    return (
      <EmptyState
        headingLevel={1}
        icon={<Lock />}
        title={
          <I18nText text={'You do not have permission to access this page.'} />
        }
      />
    );
  }

  if (!config.terminalEnabled) {
    return (
      <EmptyState
        headingLevel={1}
        icon={<SquareTerminal />}
        title={<I18nText text={'Terminal is turned off'} />}
        description={
          <I18nTemplate
            text="Set {setting} on the server to enable it."
            values={{ setting: <code>DAGU_TERMINAL_ENABLED=true</code> }}
          />
        }
      />
    );
  }

  return (
    <div className="flex flex-col h-full">
      <div className="flex items-center justify-between mb-2">
        <div>
          <h1 className="text-2xl font-semibold tracking-[-0.01em]">
            <I18nText text={'Terminal'} />
          </h1>
          <p className="text-sm text-muted-foreground">
            {sandbox ? (
              <I18nTemplate
                text="Shell in the sandbox {name}. Dagu keeps this sandbox until a person deletes it."
                values={{
                  name: <code className="font-mono">{sandbox.name}</code>,
                }}
              />
            ) : (
              <I18nText
                text="Interactive shell connection to local server as {username}"
                values={{ username: user?.username || 'admin' }}
              />
            )}
          </p>
        </div>
        {chosen && (
          <div className="flex items-center gap-2">
            <span
              className={`inline-flex items-center px-2 py-0.5 text-xs rounded ${getStatusBadgeClass(connectionStatus)}`}
            >
              {getStatusText(connectionStatus, errorMessage)}
            </span>
          </div>
        )}
      </div>
      {errorMessage && connectionStatus === 'error' && (
        <div className="p-3 mb-2 text-sm text-destructive bg-destructive/10 rounded-md">
          {errorMessage}
        </div>
      )}
      {sandbox && !chosen ? (
        <SandboxShellPrompt
          sandbox={sandbox}
          onOpen={() => setChosenHere(sandboxQuery)}
        />
      ) : (
        <div
          ref={termRef}
          className="flex-1 rounded border bg-background min-h-0 overflow-hidden"
          style={{ minHeight: '400px' }}
        />
      )}
    </div>
  );
}

/**
 * Shows the sandbox, namespace, and image that a link asks for, and opens
 * the shell there on request.
 */
function SandboxShellPrompt({
  sandbox,
  onOpen,
}: {
  sandbox: SandboxTerminal;
  onOpen: () => void;
}) {
  const facts: [string, string][] = [
    ['Sandbox', sandbox.name],
    ['Namespace', sandbox.namespace],
    ['Image', sandbox.image ?? ''],
  ];
  return (
    <section
      aria-labelledby="sandbox-shell-prompt"
      className="max-w-xl space-y-3 rounded border p-4"
    >
      <h2 id="sandbox-shell-prompt" className="font-medium">
        <I18nText text="Open a shell in this sandbox?" />
      </h2>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
        {facts
          .filter(([, value]) => value)
          .map(([label, value]) => (
            <div key={label} className="contents">
              <dt className="text-muted-foreground">
                <I18nText text={label} />
              </dt>
              <dd className="font-mono break-all">{value}</dd>
            </div>
          ))}
      </dl>
      <p className="text-sm text-muted-foreground">
        <I18nText text="A link opened this page. If there is no sandbox of this name, the terminal makes one." />
      </p>
      <Button size="sm" onClick={onOpen}>
        <I18nText text="Open shell" />
      </Button>
    </section>
  );
}
