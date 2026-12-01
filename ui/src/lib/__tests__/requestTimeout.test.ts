// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  DEFAULT_WRITE_TIMEOUT_MS,
  RequestTimeoutError,
  fetchWithTimeout,
} from '../requestTimeout';

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

// A fetch that answers only when its signal aborts.
function stubHangingFetch() {
  vi.stubGlobal(
    'fetch',
    (_input: RequestInfo | URL, init?: RequestInit) =>
      new Promise((_, reject) =>
        init?.signal?.addEventListener('abort', () =>
          reject(init.signal?.reason)
        )
      )
  );
}

describe('fetchWithTimeout', () => {
  it('waits the given timeout instead of the default', async () => {
    vi.useFakeTimers();
    stubHangingFetch();
    let settled = false;
    const request = fetchWithTimeout(
      'https://dagu.example.com/api',
      { method: 'POST' },
      DEFAULT_WRITE_TIMEOUT_MS * 2
    ).finally(() => {
      settled = true;
    });
    const failure = expect(request).rejects.toBeInstanceOf(RequestTimeoutError);

    await vi.advanceTimersByTimeAsync(DEFAULT_WRITE_TIMEOUT_MS + 1);
    expect(settled).toBe(false);

    await vi.advanceTimersByTimeAsync(DEFAULT_WRITE_TIMEOUT_MS);
    await failure;
  });
});
