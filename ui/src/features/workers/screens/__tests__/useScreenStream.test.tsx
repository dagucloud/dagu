// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { postStream } from '@/lib/postStream';
import { useScreenStream } from '../useScreenStream';

vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ apiURL: '/api/v1' }),
}));
vi.mock('@/lib/postStream', () => ({ postStream: vi.fn() }));

const post = vi.mocked(postStream);

/** Watches one worker and lets the stream retry for a few seconds. */
async function watchForSeconds(seconds: number): Promise<void> {
  renderHook(() => useScreenStream(['w1'], 640, vi.fn()));
  await act(() => vi.advanceTimersByTimeAsync(seconds * 1000));
}

beforeEach(() => {
  vi.useFakeTimers();
  post.mockReset();
});

afterEach(() => {
  vi.useRealTimers();
});

describe('useScreenStream', () => {
  // A refusal does not change by asking again, so the hook asks once.
  it.each([401, 403, 404])('stops after a %i answer', async (status) => {
    post.mockResolvedValue(new Response(null, { status }));

    await watchForSeconds(5);

    expect(post).toHaveBeenCalledTimes(1);
  });

  it.each([
    ['a network failure', () => post.mockRejectedValue(new TypeError('down'))],
    ['an ended stream', () => post.mockResolvedValue(new Response(''))],
    [
      'a server error',
      () => post.mockResolvedValue(new Response(null, { status: 503 })),
    ],
  ])('reconnects after %s', async (_, answer) => {
    answer();

    await watchForSeconds(5);

    expect(post.mock.calls.length).toBeGreaterThan(1);
  });
});
