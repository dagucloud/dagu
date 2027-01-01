// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useLayoutEffect, useState } from 'react';
import type { InlineFact } from './RunFacts';

/**
 * The width of the tokens, in px. Only a run that used a model has them: its
 * start and its trigger need a bar that much wider. The tokens themselves
 * come in earlier than that: a long workflow name gives way to them.
 */
const TOKENS_PX = 104;

/**
 * The narrowest bar, in px, that has room for each fact of the run row. The
 * facts go in this order when the bar narrows: the trigger first, then the
 * start, then the tokens, then the duration. The ID is the last: under its
 * width the row is gone and the tooltip of the status icon holds the ID. The
 * widths come from the measured text of each fact
 * (e2e/workspace/run-header.spec.ts).
 */
export const FACT_MIN_BAR_PX: Readonly<Record<InlineFact, number>> = {
  id: 1152,
  duration: 1152,
  tokens: 1200,
  started: 1216,
  trigger: 1280,
};

/** The same widths for a failed run: its failed step takes the room of the trigger. */
export const FACT_MIN_BAR_PX_FAILED: Readonly<Record<InlineFact, number>> = {
  id: 1152,
  duration: 1216,
  tokens: 1264,
  started: 1280,
  trigger: Number.POSITIVE_INFINITY,
};

/** The facts that a bar of this width has room for. */
export function factsShownAt(
  barWidth: number,
  failed: boolean,
  hasTokens = false
): ReadonlySet<InlineFact> {
  const mins = failed ? FACT_MIN_BAR_PX_FAILED : FACT_MIN_BAR_PX;
  const width = (fact: InlineFact) =>
    hasTokens && (fact === 'started' || fact === 'trigger')
      ? mins[fact] + TOKENS_PX
      : mins[fact];
  return new Set(
    (Object.keys(mins) as InlineFact[]).filter(
      (fact) => barWidth >= width(fact) && (fact !== 'tokens' || hasTokens)
    )
  );
}

const BAR = '[data-testid="ww-bar"]';

/**
 * The width of the workflow bar around the element, kept current. 0 while it
 * is unknown. The bar is the one container that all the room decisions of
 * the run chip read.
 */
export function useBarWidth(element: HTMLElement | null): number {
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const bar = element?.closest(BAR);
    if (!bar) return;
    const read = () => setWidth(bar.getBoundingClientRect().width);
    read();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(read);
    observer.observe(bar);
    return () => observer.disconnect();
  }, [element]);
  return width;
}
