// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { DesktopBridge } from '../desktopSession';

const GENERATION = 'Dagu-Desktop-Generation';

function stubBridge(): DesktopBridge {
  const bridge = {
    openEventSource: vi.fn(() => ({}) as EventSource),
    openWebSocket: vi.fn(() => ({}) as WebSocket),
  };
  vi.stubGlobal('daguDesktop', bridge);
  return bridge;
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
    vi.unstubAllGlobals();
    localStorage.clear();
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

    it('reports a request of an older generation and keeps the page', async () => {
      stubBridge();
      const { session, auth } = await loadModules();
      const listener = vi.fn();
      session.addDesktopSessionChangeListener(listener);
      const sessionEvents = vi.fn();
      auth.addAuthSessionListener(sessionEvents);

      auth.handleAuthResponse(sessionChangedResponse());
      await vi.waitFor(() =>
        expect(session.isDesktopSessionChanged()).toBe(true)
      );
      expect(listener).toHaveBeenCalledTimes(1);
      expect(sessionEvents).not.toHaveBeenCalled();
    });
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
