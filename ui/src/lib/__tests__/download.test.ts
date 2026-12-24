// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TOKEN_KEY } from '../authSession';
import { downloadBlob, downloadFile } from '../download';

const createObjectURL = vi.fn(() => 'blob:mock');
const revokeObjectURL = vi.fn();

beforeEach(() => {
  // jsdom does not implement object URLs.
  vi.stubGlobal(
    'URL',
    Object.assign(URL, { createObjectURL, revokeObjectURL })
  );
});

afterEach(() => {
  createObjectURL.mockClear();
  revokeObjectURL.mockClear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
  localStorage.clear();
});

/** Stubs the bridge of a desktop session, which saves files itself. */
function stubDesktop() {
  const bridge = {
    openEventSource: vi.fn(),
    openWebSocket: vi.fn(),
    saveDownload: vi.fn(async () => 'saved'),
    saveFile: vi.fn(async () => 'cancelled'),
  };
  vi.stubGlobal('daguDesktop', bridge);
  return bridge;
}

/** Records the anchors that a download clicks. */
function stubAnchor() {
  const anchor = document.createElement('a');
  anchor.click = vi.fn();
  vi.spyOn(document, 'createElement').mockReturnValue(anchor);
  return anchor;
}

describe('downloadBlob', () => {
  it('saves through a temporary object URL and revokes it after the download starts', async () => {
    vi.useFakeTimers();
    const anchor = stubAnchor();

    await expect(downloadBlob(new Blob(['content']), 'run.log')).resolves.toBe(
      'started'
    );

    expect(createObjectURL).toHaveBeenCalledTimes(1);
    expect(anchor.download).toBe('run.log');
    expect(anchor.click).toHaveBeenCalled();
    // Revoking in the click task could abort the navigation.
    expect(revokeObjectURL).not.toHaveBeenCalled();

    vi.advanceTimersByTime(1000);
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:mock');
  });

  it('saves through the bridge in a desktop session', async () => {
    const bridge = stubDesktop();
    const blob = new Blob(['content']);
    const createElement = vi.spyOn(document, 'createElement');

    await expect(downloadBlob(blob, 'run.log')).resolves.toBe('cancelled');

    expect(bridge.saveFile).toHaveBeenCalledWith(blob, 'run.log');
    expect(createElement).not.toHaveBeenCalled();
    expect(createObjectURL).not.toHaveBeenCalled();
  });
});

// A plain object instead of a real Response: constructing Response from a
// Blob needs Blob.stream, which the CI jsdom/Node combination lacks.
function fetchResponse({
  ok = true,
  status = 200,
  statusText = 'OK',
  disposition,
}: {
  ok?: boolean;
  status?: number;
  statusText?: string;
  disposition?: string;
} = {}) {
  return {
    ok,
    status,
    statusText,
    headers: {
      get: (name: string) =>
        name === 'Content-Disposition' ? (disposition ?? null) : null,
    },
    blob: async () => new Blob(['data']),
  };
}

describe('downloadFile', () => {
  it('sends the auth token and uses the Content-Disposition filename', async () => {
    localStorage.setItem(TOKEN_KEY, 'token-1');
    const fetchMock = vi.fn(async () =>
      fetchResponse({ disposition: 'attachment; filename="server.log"' })
    );
    vi.stubGlobal('fetch', fetchMock);
    const anchor = stubAnchor();

    await expect(
      downloadFile('/api/v1/log/download', 'fallback.log')
    ).resolves.toBe('started');

    expect(fetchMock).toHaveBeenCalledWith('/api/v1/log/download', {
      headers: { Authorization: 'Bearer token-1' },
    });
    expect(anchor.download).toBe('server.log');
  });

  it('falls back to the given filename without a Content-Disposition header', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => fetchResponse())
    );
    const anchor = stubAnchor();

    await downloadFile('/api/v1/log/download', 'fallback.log');

    expect(anchor.download).toBe('fallback.log');
  });

  // HTTP/2 has no status text.
  it.each([
    ['Internal Server Error', 'Download failed: Internal Server Error'],
    ['', 'Download failed: 500'],
  ])(
    'rejects on a non-OK response with status text "%s"',
    async (statusText, message) => {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => fetchResponse({ ok: false, status: 500, statusText }))
      );

      await expect(
        downloadFile('/api/v1/log/download', 'fallback.log')
      ).rejects.toThrow(message);
    }
  );

  it('rejects with the message that the server gives', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({
        ...fetchResponse({ ok: false, status: 404 }),
        json: async () => ({ code: 'not_found', message: 'no run r9' }),
      }))
    );

    await expect(
      downloadFile('/api/v1/log/download', 'fallback.log')
    ).rejects.toThrow(/^no run r9$/);
  });

  it.each(['token-1', null])(
    'submits a form download with token %s',
    async (token) => {
      vi.useFakeTimers();
      if (token) {
        localStorage.setItem(TOKEN_KEY, token);
      }
      const submit = vi
        .spyOn(HTMLFormElement.prototype, 'submit')
        .mockImplementation(function (this: HTMLFormElement) {
          expect(this.isConnected).toBe(true);
          expect(this.method).toBe('post');
          expect(this.action).toBe(
            `${window.location.origin}/api/v1/steps/log/download`
          );
          expect(this.target).toBe('_blank');
          expect(this.rel).toBe('noopener');
          expect(new FormData(this).get('token')).toBe(token);
        });

      await expect(
        downloadFile('/api/v1/steps/log/download', 'steps.zip', 'form')
      ).resolves.toBe('started');

      expect(submit).toHaveBeenCalledTimes(1);
      vi.runAllTimers();
      expect(document.querySelector('form')).toBeNull();
    }
  );

  it('rejects form destinations outside this origin', async () => {
    await expect(
      downloadFile('https://other.example/download', 'a.zip', 'form')
    ).rejects.toThrow('same origin');
  });

  it('reports a form submission failure and removes the temporary form', async () => {
    vi.useFakeTimers();
    vi.spyOn(HTMLFormElement.prototype, 'submit').mockImplementation(() => {
      throw new Error('Cannot submit');
    });

    await expect(downloadFile('/download', 'a.zip', 'form')).rejects.toThrow(
      'Cannot submit'
    );

    vi.runAllTimers();
    expect(document.querySelector('form')).toBeNull();
  });

  // Dagu Desktop saves no download that the page starts, so the app sends
  // the GET itself, for a form download too.
  it.each(['fetch', 'form'] as const)(
    'saves a %s download through the bridge in a desktop session',
    async (mode) => {
      const bridge = stubDesktop();
      const fetchMock = vi.fn();
      vi.stubGlobal('fetch', fetchMock);
      const submit = vi.spyOn(HTMLFormElement.prototype, 'submit');

      await expect(
        downloadFile('/api/v1/steps/log/download', 'steps.zip', mode)
      ).resolves.toBe('saved');

      expect(bridge.saveDownload).toHaveBeenCalledWith(
        '/api/v1/steps/log/download',
        {},
        'steps.zip'
      );
      expect(fetchMock).not.toHaveBeenCalled();
      expect(submit).not.toHaveBeenCalled();
    }
  );
});
