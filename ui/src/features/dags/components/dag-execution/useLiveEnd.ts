// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useRef } from 'react';
import { distanceFromLiveEnd } from './LogOrderToggle';

/** Distance from the live end, in pixels, that still counts as following. */
const THRESHOLD_PX = 4;

type Options = {
  /** Whether the viewer stays at the live end of the log. */
  pinned: boolean;
  newestFirst: boolean;
  /** Told when the reader scrolls away from the live end while pinned. */
  onLeave: () => void;
};

/**
 * Keeps a log viewer at the live end of its log: the bottom when the oldest
 * line is at the top, the top when the newest line is.
 *
 * A change of the layout, such as a toolbar that wraps, moves the end of the
 * log and not the position of the viewer. So only a change of the position
 * tells that the reader left, and the viewer goes back to the end after each
 * change of its size or that of its lines.
 */
export function useLiveEnd({ pinned, newestFirst, onLeave }: Options) {
  const container = useRef<HTMLDivElement>(null);
  const position = useRef(0);

  const scrollToLiveEnd = useCallback(() => {
    const element = container.current;
    if (element) {
      element.scrollTop = newestFirst ? 0 : element.scrollHeight;
      position.current = element.scrollTop;
    }
  }, [newestFirst]);

  // Each render can replace the elements that hold the lines.
  useEffect(() => {
    const element = container.current;
    if (!pinned || !element) return;
    const observer = new ResizeObserver(scrollToLiveEnd);
    for (const observed of [element, ...element.children]) {
      observer.observe(observed);
    }
    return () => observer.disconnect();
  });

  function onScroll(): void {
    const element = container.current;
    if (!element) return;
    const moved = element.scrollTop - position.current;
    position.current = element.scrollTop;
    if (
      pinned &&
      (newestFirst ? moved > 0 : moved < 0) &&
      distanceFromLiveEnd(element, newestFirst) > THRESHOLD_PX
    ) {
      onLeave();
    }
  }

  return { container, scrollToLiveEnd, onScroll };
}
