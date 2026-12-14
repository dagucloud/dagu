// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useLayoutEffect, useRef } from 'react';
import { followMouseDrag, type MouseDragHandlers } from '@/lib/mouseDrag';

/**
 * Returns a function that follows a mouse drag with followMouseDrag, from the
 * pointerdown of a mouse press, and reports it to the `handlers` of the
 * latest render. A call during a drag, whose release the page missed,
 * replaces it. A replaced drag, or one in progress when the component
 * unmounts, stops without a call to a handler.
 */
export function useMouseDrag(handlers: MouseDragHandlers): () => void {
  const latest = useRef(handlers);
  useLayoutEffect(() => {
    latest.current = handlers;
  });
  const drag = useRef<AbortController | null>(null);
  useEffect(() => () => drag.current?.abort(), []);

  return useCallback(() => {
    drag.current?.abort();
    drag.current = followMouseDrag({
      move: (event) => latest.current.move(event),
      end: (event) => {
        drag.current = null;
        latest.current.end(event);
      },
      cancel: () => {
        drag.current = null;
        latest.current.cancel();
      },
    });
  }, []);
}
