// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useLayoutEffect, type RefObject } from 'react';
import { useLastReady } from './useLastReady';

/** The element that scrolls el: itself, or the nearest one around it. */
function scrollerOf(el: HTMLElement | null): HTMLElement | null {
  while (el && !/auto|scroll/.test(getComputedStyle(el).overflowY)) {
    el = el.parentElement;
  }
  return el;
}

/**
 * The list to show while the list of a new filter is read: the one before,
 * with held true, unless it is of another server. The new one starts at the
 * top of what scrolls the element of within.
 */
export function useHeldList<T extends { remoteNode: string }>(
  list: T,
  ready: boolean,
  within: RefObject<HTMLElement | null>
): { shown: T; held: boolean } {
  const last = useLastReady(list, ready);
  const held = last !== list && last.remoteNode === list.remoteNode;
  useLayoutEffect(() => {
    if (!held) return;
    return () => {
      const scroller = scrollerOf(within.current);
      if (scroller) scroller.scrollTop = 0;
    };
  }, [held, within]);
  return { shown: held ? last : list, held };
}
