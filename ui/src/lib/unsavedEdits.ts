// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The edits of the page that a reload would lose. A part of the page holds
 * them while it has them, and the page does not reload by itself while any
 * are held.
 *
 * @module lib/unsavedEdits
 */
import { useEffect } from 'react';

const holds = new Set<object>();

/** Holds the edits of the caller while unsaved is true. */
export function useHoldUnsavedEdits(unsaved: boolean): void {
  useEffect(() => {
    if (!unsaved) {
      return;
    }
    const hold = {};
    holds.add(hold);
    return () => {
      holds.delete(hold);
    };
  }, [unsaved]);
}

/** Reports whether the page has edits that a reload would lose. */
export function hasUnsavedEdits(): boolean {
  return holds.size > 0;
}
