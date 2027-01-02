// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useLayoutEffect, useRef } from 'react';

/**
 * Returns value while it is ready, and until then the last value that was, if
 * any. A page that opens another item keeps what it shows until that item is
 * read, and then swaps the two in one step, without a loading state between.
 */
export function useLastReady<T>(value: T, ready: boolean): T {
  const last = useRef<{ value: T } | null>(null);
  useLayoutEffect(() => {
    if (ready) last.current = { value };
  });
  return ready || !last.current ? value : last.current.value;
}
