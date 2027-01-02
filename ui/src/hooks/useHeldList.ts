// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useLayoutEffect, type RefObject } from 'react';
import { useLastReady } from './useLastReady';

/**
 * The list to show while the list of a new filter is read: the one before,
 * with held true, unless it is of another server. The new one starts at the
 * top of its scroller.
 */
export function useHeldList<T extends { remoteNode: string }>(
  list: T,
  ready: boolean,
  scroller: RefObject<HTMLElement | null>
): { shown: T; held: boolean } {
  const last = useLastReady(list, ready);
  const held = last !== list && last.remoteNode === list.remoteNode;
  useLayoutEffect(() => {
    if (!held) return;
    return () => {
      if (scroller.current) scroller.current.scrollTop = 0;
    };
  }, [held, scroller]);
  return { shown: held ? last : list, held };
}
