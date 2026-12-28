// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useConfig } from '@/contexts/ConfigContext';
import { postStream } from '@/lib/postStream';
import { type ScreenFrame, ScreenFrameParser } from './screenStream';

/** How long a change of the watched workers settles, as while scrolling. */
const SETTLE_MS = 150;
const RETRY_MS = 1000;

/**
 * Watches the screens of `workerIds` in pictures of `width` pixels, all over
 * one connection, and calls `onFrame` with each change. It reconnects when
 * the connection ends or fails, but not after a 4xx answer, and watches
 * nothing while the page is hidden.
 */
export function useScreenStream(
  workerIds: string[],
  width: number,
  onFrame: (frame: ScreenFrame) => void
): void {
  const { apiURL } = useConfig();
  const show = React.useRef(onFrame);
  React.useEffect(() => {
    show.current = onFrame;
  });
  const hidden = React.useSyncExternalStore(
    (changed) => {
      document.addEventListener('visibilitychange', changed);
      return () => document.removeEventListener('visibilitychange', changed);
    },
    () => document.hidden
  );
  const watched = JSON.stringify([...workerIds].sort());

  React.useEffect(() => {
    const ids = JSON.parse(watched) as string[];
    if (hidden || ids.length === 0 || width <= 0) return;
    const stop = new AbortController();
    let timer = window.setTimeout(watch, SETTLE_MS);

    async function watch() {
      try {
        const response = await postStream(
          `${apiURL}/workers/screens`,
          { workerIds: ids, width },
          stop.signal
        );
        // A refusal, such as a missing role, stays the same on asking again.
        if (response.status >= 400 && response.status < 500) return;
        const reader = response.ok ? response.body?.getReader() : undefined;
        const parser = new ScreenFrameParser();
        while (reader) {
          const { done, value } = await reader.read();
          if (done) break;
          parser.push(value).forEach((frame) => show.current(frame));
        }
      } catch {
        // The connection is made again below.
      }
      if (!stop.signal.aborted) timer = window.setTimeout(watch, RETRY_MS);
    }

    return () => {
      window.clearTimeout(timer);
      stop.abort();
    };
  }, [apiURL, hidden, watched, width]);
}
