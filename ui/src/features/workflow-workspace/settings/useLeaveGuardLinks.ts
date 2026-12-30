// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef } from 'react';
import { useLocation } from 'react-router-dom';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { linkedNamespace } from '@/lib/namespace';
import { holdPopState } from '@/lib/popStateHold';

function insideBase(pathname: string, base: string): boolean {
  return pathname === base || pathname.startsWith(`${base}/`);
}

/**
 * Whether url stays on the page shown: under its base, and naming no namespace
 * other than namespace, since a switch shows another page.
 */
function staysOn(url: URL, base: string, namespace: string): boolean {
  if (!insideBase(url.pathname.replace(/\/+$/, ''), base)) return false;
  const linked = linkedNamespace(url.searchParams)?.trim().toLowerCase();
  return !namespace || !linked || linked === namespace.toLowerCase();
}

/**
 * Asks before a draft is lost. The router has no blocker (the app uses
 * BrowserRouter), so two exits are covered by hand while `dirty` or `atRisk`
 * is true: a click on a link that leaves `baseHref`, and browser Back or
 * Forward. A move inside `baseHref` is free, unless `keeps` says that it
 * loses the draft. `guard` runs the move at once or after the user confirms;
 * see useSettingsLeaveGuard, whose guard also covers unload. A Back or
 * Forward move that `leaveAtRisk` finds safe, such as the close of the
 * workflow overlay, has nothing to ask about.
 */
export function useLeaveGuardLinks({
  dirty,
  atRisk = false,
  leaveAtRisk,
  baseHref,
  guard,
  keeps,
}: {
  dirty: boolean;
  /** A draft other than the dirty one is at risk. */
  atRisk?: boolean;
  /** Whether a move out of the page would lose a draft now. */
  leaveAtRisk?: () => boolean;
  /** The href of the page that holds the draft, without a trailing slash. */
  baseHref: string;
  guard: (next: () => void) => void;
  /** Whether a move to a URL inside `baseHref` keeps the draft. */
  keeps?: (url: URL) => boolean;
}): void {
  const namespace = useRequestNamespace();
  const { key } = useLocation();

  // The history index of the entry that the router shows. Navigation of the
  // router stores it in history.state.
  const index = useRef<number | null>(null);
  useEffect(() => {
    const value = (window.history.state as { idx?: unknown } | null)?.idx;
    index.current = typeof value === 'number' ? value : null;
  }, [key]);

  useEffect(() => {
    if (!dirty && !atRisk) return;
    const free = (url: URL) =>
      staysOn(url, baseHref, namespace) && (!keeps || keeps(url));
    // Set while a confirmed exit replays the event that was held back.
    let replaying = false;

    const onClick = (event: MouseEvent) => {
      if (replaying || event.defaultPrevented || event.button !== 0) return;
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
        return;
      }
      const target = event.target instanceof Element ? event.target : null;
      const anchor = target?.closest('a[href]');
      if (!(anchor instanceof HTMLAnchorElement)) return;
      if (anchor.target && anchor.target !== '_self') return;
      if (anchor.hasAttribute('download')) return;
      const url = new URL(anchor.href, window.location.href);
      if (url.origin !== window.location.origin) return;
      if (free(url)) return;
      event.preventDefault();
      event.stopPropagation();
      guard(() => {
        replaying = true;
        try {
          anchor.click();
        } finally {
          replaying = false;
        }
      });
    };

    const onPopState = () => {
      if (replaying) return false;
      const from = index.current;
      const to = (window.history.state as { idx?: unknown } | null)?.idx;
      if (typeof from !== 'number' || typeof to !== 'number' || from === to) {
        return false;
      }
      if (free(new URL(window.location.href))) return false;
      if (leaveAtRisk && !leaveAtRisk()) return false;
      // Restore the history entry for the page the router still shows.
      window.history.go(from - to);
      guard(() => {
        replaying = true;
        window.history.go(to - from);
      });
      return true;
    };

    document.addEventListener('click', onClick, true);
    const releasePopState = holdPopState(onPopState);
    return () => {
      document.removeEventListener('click', onClick, true);
      releasePopState();
    };
  }, [dirty, atRisk, baseHref, guard, leaveAtRisk, namespace, keeps]);
}
