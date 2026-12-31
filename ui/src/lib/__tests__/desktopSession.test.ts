// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { DesktopBridge } from '../desktopSession';

const GENERATION = 'Dagu-Desktop-Generation';

const edits = vi.hoisted(() => ({ unsaved: false }));
vi.mock('../unsavedEdits', () => ({ hasUnsavedEdits: () => edits.unsaved }));

function stubBridge(): DesktopBridge {
  const bridge = {
    openEventSource: vi.fn(() => new EventTarget() as EventSource),
    openWebSocket: vi.fn(() => ({}) as WebSocket),
    postStream: vi.fn(),
    saveDownload: vi.fn(),
    saveFile: vi.fn(),
  };
  vi.stubGlobal('daguDesktop', bridge);
  return bridge;
}

// jsdom does not reload, so the reload is read from a stand-in location.
const realLocation = window.location;

function stubReload() {
  const reload = vi.fn();
  Object.defineProperty(window, 'location', {
    configurable: true,
    value: { origin: realLocation.origin, reload },
  });
  return reload;
}

function meResponse(generation: string): Response {
  return new Response(JSON.stringify({ user: { id: 'user-1' } }), {
    status: 200,
    headers: { [GENERATION]: generation },
  });
}

function sessionChangedResponse(): Response {
  return new Response(
    JSON.stringify({
      code: 'auth.desktop_session_changed',
      message: 'Dagu restarted. Reload to continue.',
    }),
    { status: 401 }
  );
}

// The session state lives in the module, so each test loads it afresh.
async function loadModules() {
  vi.resetModules();
  const session = await import('../desktopSession');
  const auth = await import('../authSession');
  return { session, auth };
}

describe('desktopSession', () => {
  beforeEach(() => {
    localStorage.clear();
    vi.stubGlobal('getConfig', () => ({ authMode: 'builtin' }));
  });

  afterEach(() => {
    edits.unsaved = false;
    vi.unstubAllGlobals();
    localStorage.clear();
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: realLocation,
    });
  });

  describe('in a desktop session', () => {
    it('pins the generation of its first GET /auth/me without a token', async () => {
      const bridge = stubBridge();
      localStorage.setItem('dagu_auth_token', 'stale-token');
      const fetchMock = vi.fn().mockResolvedValue(meResponse('g1'));
      vi.stubGlobal('fetch', fetchMock);
      const { session, auth } = await loadModules();

      await session.startDesktopSession('/api/v1');

      expect(fetchMock).toHaveBeenCalledTimes(1);
      const [url, init] = fetchMock.mock.calls[0]!;
      expect(url).toBe('/api/v1/auth/me');
      expect(new Headers(init.headers).has('Authorization')).toBe(false);
      expect(session.isDesktopSession()).toBe(true);
      expect(auth.getAuthToken()).toBeNull();
      expect(session.desktopSessionHeaders()).toEqual({ [GENERATION]: 'g1' });

      // A later response does not move the pin.
      session.pinDesktopGeneration(meResponse('g2'));
      expect(session.desktopSessionHeaders()).toEqual({ [GENERATION]: 'g1' });

      const streamURL = new URL(
        '/api/v1/events/stream',
        window.location.origin
      );
      session.openEventSource(streamURL);
      expect(bridge.openEventSource).toHaveBeenCalledWith(
        streamURL.toString(),
        { [GENERATION]: 'g1' }
      );

      const terminalURL = new URL(
        '/api/v1/terminal/ws',
        window.location.origin
      );
      session.openWebSocket(terminalURL);
      expect(bridge.openWebSocket).toHaveBeenCalledWith(
        terminalURL.toString(),
        { [GENERATION]: 'g1' }
      );
    });

    // A page without unsaved edits comes back by itself, once for the
    // change, however many of its requests the server refuses at once.
    it('reloads once when the server refuses the pinned generation', async () => {
      stubBridge();
      const reload = stubReload();
      const { session, auth } = await loadModules();
      const listener = vi.fn();
      session.addDesktopSessionChangeListener(listener);
      const sessionEvents = vi.fn();
      auth.addAuthSessionListener(sessionEvents);

      auth.handleAuthResponse(sessionChangedResponse());
      auth.handleAuthResponse(sessionChangedResponse());
      await vi.waitFor(() => expect(reload).toHaveBeenCalled());
      // Let the second refusal be read too.
      await new Promise((resolve) => setTimeout(resolve, 0));

      expect(reload).toHaveBeenCalledTimes(1);
      expect(session.isDesktopSessionChanged()).toBe(true);
      expect(listener).toHaveBeenCalledTimes(1);
      expect(sessionEvents).not.toHaveBeenCalled();
    });

    // A stream refused for an older generation fails like a lost one, so a
    // failed stream makes the page ask whether its generation still holds.
    it('checks the generation when an event stream fails', async () => {
      stubBridge();
      const reload = stubReload();
      const fetchMock = vi
        .fn()
        .mockResolvedValueOnce(meResponse('g1'))
        .mockResolvedValueOnce(meResponse('g1'))
        .mockResolvedValueOnce(sessionChangedResponse());
      vi.stubGlobal('fetch', fetchMock);
      const { session } = await loadModules();
      await session.startDesktopSession('/api/v1');
      const stream = session.openEventSource(
        new URL('/api/v1/events/stream', realLocation.origin)
      ) as unknown as EventTarget;

      // The server still serves the pinned generation: the page stays.
      stream.dispatchEvent(new Event('error'));
      await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
      const [url, init] = fetchMock.mock.calls[1]!;
      expect(url).toBe('/api/v1/auth/me');
      expect(new Headers(init.headers).get(GENERATION)).toBe('g1');
      // Let the check end before the stream fails again.
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(reload).not.toHaveBeenCalled();

      stream.dispatchEvent(new Event('error'));
      await vi.waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
      expect(fetchMock).toHaveBeenCalledTimes(3);
    });

    // The app answers the reload with its splash until Dagu is back, as
    // while it migrates its data. A Dagu that does not start, as after
    // Quit, leaves the page as it is.
    it.each([
      { state: { stage: 'Connecting' }, unsaved: false, reloads: 1 },
      {
        state: {
          stage: 'Dagu is updating its data',
          migration: {
            phase: 'waiting-for-runs',
            waitingFor: ['etl:run-1'],
            moved: 0,
            total: 0,
          },
        },
        unsaved: false,
        reloads: 1,
      },
      { state: { stage: 'Connecting' }, unsaved: true, reloads: 0 },
      { state: { error: 'Dagu is not running.' }, unsaved: false, reloads: 0 },
      { state: { ready: true }, unsaved: false, reloads: 0 },
    ])(
      'reloads $reloads times when it loses Dagu, with $state and unsaved edits $unsaved',
      async ({ state, unsaved, reloads }) => {
        stubBridge();
        edits.unsaved = unsaved;
        const reload = stubReload();
        vi.stubGlobal(
          'fetch',
          vi.fn(async () => new Response(JSON.stringify(state)))
        );
        const { auth } = await loadModules();

        auth.handleAuthResponse(new Response('{}', { status: 502 }));
        auth.handleAuthResponse(new Response('{}', { status: 502 }));
        await new Promise((resolve) => setTimeout(resolve, 0));

        expect(reload).toHaveBeenCalledTimes(reloads);
      }
    );
  });

  describe('in a browser session', () => {
    it('opens streams with EventSource and WebSocket', async () => {
      const eventSources: string[] = [];
      const webSockets: string[] = [];
      vi.stubGlobal(
        'EventSource',
        vi.fn(function (url: string) {
          eventSources.push(url);
        })
      );
      vi.stubGlobal(
        'WebSocket',
        vi.fn(function (url: string) {
          webSockets.push(url);
        })
      );
      const { session } = await loadModules();

      session.openEventSource(new URL('http://localhost/api/v1/events/stream'));
      session.openWebSocket(new URL('https://example.com/api/v1/terminal/ws'));

      expect(session.isDesktopSession()).toBe(false);
      expect(eventSources).toEqual(['http://localhost/api/v1/events/stream']);
      expect(webSockets).toEqual(['wss://example.com/api/v1/terminal/ws']);
    });

    it('pins no generation and keeps the token flow', async () => {
      localStorage.setItem('dagu_auth_token', 'token-1');
      const { session, auth } = await loadModules();

      session.pinDesktopGeneration(meResponse('g1'));
      auth.handleAuthResponse(sessionChangedResponse());

      expect(session.desktopSessionHeaders()).toEqual({});
      expect(session.isDesktopSessionChanged()).toBe(false);
      expect(localStorage.getItem('dagu_auth_token')).toBeNull();
    });

    // An element with id="daguDesktop" shows on window too; it is no bridge.
    it('ignores a window property that is not a bridge', async () => {
      vi.stubGlobal('daguDesktop', document.createElement('div'));
      const { session } = await loadModules();

      expect(session.isDesktopSession()).toBe(false);
    });
  });
});
