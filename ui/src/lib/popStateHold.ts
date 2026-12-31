// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

const holds = new Set<() => boolean>();

function onPopState(event: PopStateEvent): void {
  for (const hold of holds) {
    if (hold()) {
      event.stopImmediatePropagation();
      return;
    }
  }
}

/**
 * Lets holdPopState keep a Back or Forward from the router. Call it before the
 * router mounts: Chrome runs the popstate listeners of window in the order
 * they were added, capture or not. Returns a function that stops the watch.
 */
export function watchPopState(): () => void {
  window.addEventListener('popstate', onPopState);
  return () => window.removeEventListener('popstate', onPopState);
}

/**
 * Asks hold on each Back or Forward; true keeps the event from the router.
 * Returns a function that removes hold.
 */
export function holdPopState(hold: () => boolean): () => void {
  holds.add(hold);
  return () => {
    holds.delete(hold);
  };
}
