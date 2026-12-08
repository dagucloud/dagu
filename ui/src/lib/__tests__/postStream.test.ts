// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { TOKEN_KEY } from '../authSession';
import { postStream } from '../postStream';

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe('postStream', () => {
  it('posts with fetch in a browser', async () => {
    localStorage.setItem(TOKEN_KEY, 'token-1');
    const response = new Response('event: done\ndata: {}\n\n');
    const fetchMock = vi.fn(async () => response);
    vi.stubGlobal('fetch', fetchMock);
    const signal = new AbortController().signal;

    await expect(
      postStream('/api/v1/node-host-keys', { nodes: ['web01'] }, signal)
    ).resolves.toBe(response);

    expect(fetchMock).toHaveBeenCalledWith('/api/v1/node-host-keys', {
      method: 'POST',
      headers: {
        Accept: 'text/event-stream',
        Authorization: 'Bearer token-1',
        'Content-Type': 'application/json',
      },
      body: '{"nodes":["web01"]}',
      signal,
    });
  });

  it('posts through the bridge in a desktop session', async () => {
    const response = new Response('event: done\ndata: {}\n\n');
    const bridgePost = vi.fn(async () => response);
    vi.stubGlobal('daguDesktop', {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
      postStream: bridgePost,
    });
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);

    await expect(
      postStream('/api/v1/node-host-keys', { nodes: ['web01'] })
    ).resolves.toBe(response);

    expect(bridgePost).toHaveBeenCalledWith(
      '/api/v1/node-host-keys',
      { Accept: 'text/event-stream', 'Content-Type': 'application/json' },
      '{"nodes":["web01"]}',
      undefined
    );
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
