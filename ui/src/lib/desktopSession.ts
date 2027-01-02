// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The desktop session of Spec 110: a page that the Dagu Desktop window
 * loads. The page acts as the desktop user without a token, pins the
 * generation of its first `GET <api>/auth/me`, and opens its streams and
 * saves its downloads through the bridge that the app gives it.
 *
 * @module lib/desktopSession
 */
import { ErrorCode } from '@/api/v1/schema';
import { hasUnsavedEdits } from './unsavedEdits';

/** The part of EventSource that the page uses. */
export type EventSourceLike = Pick<
  EventSource,
  'addEventListener' | 'close' | 'onerror'
>;

/** The part of WebSocket that the page uses. */
export type WebSocketLike = Pick<
  WebSocket,
  | 'readyState'
  | 'send'
  | 'close'
  | 'onopen'
  | 'onmessage'
  | 'onerror'
  | 'onclose'
>;

/** What became of a file that Dagu Desktop saves. */
export type SaveOutcome = 'saved' | 'cancelled';

/** An MCP client whose configuration Dagu Desktop writes. */
export interface DesktopMCPClient {
  id: string;
  name: string;
  /** The name of the API key that the app creates for the client. */
  keyName: string;
  /** Whether the client has run in the user's account, so the app can set it up. */
  found: boolean;
}

/** How far Dagu Desktop is with an update of itself. */
export type DesktopUpdateStage =
  | { stage: 'idle' }
  | { stage: 'checking' }
  | {
      stage: 'downloading';
      version: string;
      downloadedBytes: number;
      /** The size of the download, or null when the server does not tell. */
      totalBytes: number | null;
    }
  | { stage: 'ready'; version: string }
  | { stage: 'installing'; version: string }
  | { stage: 'upToDate'; version: string }
  | { stage: 'failed'; message: string };

/** The status of the update of Dagu Desktop. */
export type DesktopUpdate = DesktopUpdateStage & {
  /** Whether the page shows the stage, or leaves it to the app's menu. */
  shown: boolean;
  /** The version that the last restart installed, until it is dismissed. */
  updatedTo: string | null;
};

/**
 * The bridge that Dagu Desktop defines as `window.daguDesktop` before the
 * UI loads; it makes the page a desktop session. Each method sends a
 * request for url, a URL on the page's origin, with headers.
 */
export interface DesktopBridge {
  /** A custom command palette binding, when the user has set one. */
  readonly paletteShortcut?: {
    keys: string;
    label: string;
    matches(event: KeyboardEvent): boolean;
  };
  /** Opens a server-sent event stream that behaves as an EventSource. */
  openEventSource(
    url: string,
    headers: Record<string, string>
  ): EventSourceLike;
  /** Opens a connection that behaves as a WebSocket. */
  openWebSocket(url: string, headers: Record<string, string>): WebSocketLike;
  /**
   * Sends a POST of body, JSON, and resolves with the response once its
   * head arrives, as fetch does. Its body streams as the server sends it.
   */
  postStream(
    url: string,
    headers: Record<string, string>,
    body: string,
    signal?: AbortSignal
  ): Promise<Response>;
  /**
   * Saves the response to a GET in a file that the user picks, named as
   * the response names it, else filename. It rejects with the server's
   * message.
   */
  saveDownload(
    url: string,
    headers: Record<string, string>,
    filename: string
  ): Promise<SaveOutcome>;
  /** Saves data in a file that the user picks, named filename by default. */
  saveFile(data: Blob, filename: string): Promise<SaveOutcome>;
  /**
   * The language of the app's own text, which the page starts with until
   * the user picks one. An app older than the language bridge has none.
   */
  readonly locale?: string;
  /** Tells the app the language that the user picked, for its menus. */
  setLocale?(locale: string): Promise<void>;
  /**
   * Gives the bars of the window the look of the page: the theme that the
   * user chose, or null for that of the OS, and the color of the sidebar as
   * red, green, and blue. An app older than this has bars of its own look.
   */
  setAppearance?(
    theme: 'light' | 'dark' | null,
    sidebar: [number, number, number] | null
  ): Promise<void>;
  /**
   * Lets the page reach under the title bar, where it then leaves room for
   * the buttons of the window and gives the user a bar to move it by. It
   * resolves with the zoom of the page, 1 for none, and a `dagu:zoom` event
   * tells each change, since those buttons do not zoom. Only macOS has it,
   * and an app older than this has not.
   */
  coverTitleBar?(): Promise<number>;
  /**
   * Restarts the app with a downloaded update, or checks for one. The
   * status tells how it goes; an app without followUpdate tells the user in
   * a dialog.
   */
  updateApp?(): Promise<void>;
  /** Shows a downloaded update, or checks for one. It never restarts the app. */
  showUpdate?(): Promise<void>;
  /** The status of the app's update, once the page follows it. */
  readonly update?: DesktopUpdate;
  /** Calls listener after each change of update. Returns its removal. */
  followUpdate?(listener: () => void): () => void;
  /** Hides the update until there is a newer one or the user asks for it. */
  dismissUpdate?(): Promise<void>;
  /**
   * The MCP clients that the app sets up. An app older than MCP setup in
   * the window has neither this nor setUpMCPClient.
   */
  mcpClients?(): Promise<DesktopMCPClient[]>;
  /**
   * Creates an API key with role for the client and writes the client's
   * configuration with it, as Settings does. The key never reaches the
   * page. It resolves with what to tell the user and rejects with why it
   * failed.
   */
  setUpMCPClient?(client: string, role: string): Promise<string>;
}

declare global {
  interface Window {
    daguDesktop?: DesktopBridge;
  }
}

const GENERATION_HEADER = 'Dagu-Desktop-Generation';
const ME_TIMEOUT_MS = 10_000;
/** The route of the app that tells whether Dagu answers, or starts. */
const STARTUP_ROUTE = '/.dagu-desktop/startup';
/** The status of the app's answer to a request that does not reach Dagu. */
const DAGU_UNREACHABLE = 502;

/** The API URL of the session, once it starts. */
let sessionAPIURL: string | null = null;
let pinnedGeneration: string | null = null;
let sessionChanged = false;
let checkingGeneration = false;
let checkingStartup = false;
const sessionChangeListeners = new Set<() => void>();

/** Returns the bridge of a desktop session, or undefined outside one. */
export function desktopBridge(): DesktopBridge | undefined {
  const bridge = window.daguDesktop;
  // An element whose id is daguDesktop also shows on window; only the
  // bridge has these methods.
  if (
    typeof bridge?.openEventSource !== 'function' ||
    typeof bridge.openWebSocket !== 'function'
  ) {
    return undefined;
  }
  return bridge;
}

/** Reports whether the page is in a desktop session. */
export function isDesktopSession(): boolean {
  return desktopBridge() !== undefined;
}

/**
 * Pins the generation that response carries, unless the page has pinned
 * one already. It has no effect outside a desktop session.
 */
export function pinDesktopGeneration(response: Response): void {
  if (pinnedGeneration !== null || !isDesktopSession()) {
    return;
  }
  pinnedGeneration = response.headers.get(GENERATION_HEADER);
}

/**
 * Sends `GET <api>/auth/me`, which a desktop session sends before any other
 * API request, and pins the generation of its response. It resolves once
 * the response arrives or the request fails.
 */
export async function startDesktopSession(apiURL: string): Promise<void> {
  sessionAPIURL = apiURL;
  try {
    pinDesktopGeneration(await fetchMe(apiURL, {}));
  } catch {
    // The page loads the user again, and pins the generation then.
  }
}

/** Sends `GET <api>/auth/me` with headers. */
function fetchMe(
  apiURL: string,
  headers: Record<string, string>
): Promise<Response> {
  return fetch(`${apiURL}/auth/me`, {
    headers,
    signal: AbortSignal.timeout(ME_TIMEOUT_MS),
  });
}

/**
 * Asks the server whether the pinned generation still holds; an event
 * stream of the page calls it when it fails. A stream refused for an older
 * generation fails like a lost one, so an idle page learns of a restart
 * here rather than at its next request.
 */
function checkGeneration(): void {
  if (
    checkingGeneration ||
    sessionChanged ||
    sessionAPIURL === null ||
    pinnedGeneration === null
  ) {
    return;
  }
  checkingGeneration = true;
  fetchMe(sessionAPIURL, desktopSessionHeaders())
    .then(noteDesktopResponse, () => undefined)
    .finally(() => {
      checkingGeneration = false;
    });
}

/** Returns the headers that every API request of a desktop session carries. */
export function desktopSessionHeaders(): Record<string, string> {
  return pinnedGeneration !== null && isDesktopSession()
    ? { [GENERATION_HEADER]: pinnedGeneration }
    : {};
}

/**
 * Marks the session changed when response refuses a request of an older
 * generation, and then reloads the page unless it holds unsaved edits. A
 * response that did not reach Dagu makes the page wait while Dagu starts.
 * It has no effect outside a desktop session.
 */
export function noteDesktopResponse(response: Response): void {
  if (sessionChanged || !isDesktopSession()) {
    return;
  }
  if (response.status === DAGU_UNREACHABLE) {
    waitForDagu();
    return;
  }
  if (response.status !== 401 || response.bodyUsed) {
    return;
  }
  void response
    .clone()
    .json()
    .then(
      (body: { code?: unknown } | null) => {
        if (body?.code === ErrorCode.auth_desktop_session_changed) {
          markSessionChanged();
        }
      },
      () => undefined
    );
}

/**
 * Reloads the page while Dagu starts, unless it holds unsaved edits. The app
 * answers with its splash, which returns to the page once Dagu is ready.
 */
function waitForDagu(): void {
  if (checkingStartup) {
    return;
  }
  checkingStartup = true;
  fetch(STARTUP_ROUTE, { cache: 'no-store' })
    .then((response) => response.json())
    .then((state: { stage?: unknown } | null) => {
      if (state?.stage && !hasUnsavedEdits()) {
        window.location.reload();
      }
    })
    .catch(() => undefined)
    .finally(() => {
      checkingStartup = false;
    });
}

function markSessionChanged(): void {
  if (sessionChanged) {
    return;
  }
  sessionChanged = true;
  for (const listener of sessionChangeListeners) {
    listener();
  }
  // The page comes back by itself, unless a reload would lose edits; the
  // user then reloads once they kept what they need.
  if (!hasUnsavedEdits()) {
    window.location.reload();
  }
}

/** Reports whether the server refused a request of the pinned generation. */
export function isDesktopSessionChanged(): boolean {
  return sessionChanged;
}

/** Calls listener once the session changes. Returns its removal. */
export function addDesktopSessionChangeListener(
  listener: () => void
): () => void {
  sessionChangeListeners.add(listener);
  return () => sessionChangeListeners.delete(listener);
}

/** Opens the server-sent event stream of url, a URL on the page's origin. */
export function openEventSource(url: URL): EventSourceLike {
  const bridge = desktopBridge();
  if (bridge) {
    const source = bridge.openEventSource(
      url.toString(),
      desktopSessionHeaders()
    );
    source.addEventListener('error', checkGeneration);
    return source;
  }
  return new EventSource(url.toString());
}

/** Opens the WebSocket of url, an http or https URL on the page's origin. */
export function openWebSocket(url: URL): WebSocketLike {
  const bridge = desktopBridge();
  if (bridge) {
    return bridge.openWebSocket(url.toString(), desktopSessionHeaders());
  }
  const socketURL = new URL(url);
  socketURL.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  return new WebSocket(socketURL.toString());
}
