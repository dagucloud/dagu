// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef } from 'react';
import { useHref, useLocation, useParams } from 'react-router-dom';
import { useLeaveGuardHost } from '@/contexts/LeaveGuardHostContext';
import { useRequestProject } from '@/contexts/ProjectContext';
import { PROJECT_PARAM } from '@/lib/project';
import { useWorkspaceEditor } from '../canvas/WorkspaceEditorContext';
import { useSettingsLeaveGuard } from './useSettingsLeaveGuard';

function insideBase(pathname: string, base: string): boolean {
  return pathname === base || pathname.startsWith(`${base}/`);
}

/**
 * Whether url stays on the workflow shown: under its base, and naming no
 * project other than project, since a switch shows another workflow.
 */
function staysOn(url: URL, base: string, project: string): boolean {
  if (!insideBase(url.pathname.replace(/\/+$/, ''), base)) return false;
  const linked = url.searchParams.get(PROJECT_PARAM)?.trim().toLowerCase();
  return !project || !linked || linked === project.toLowerCase();
}

/**
 * Asks before the editor draft or a draft of the Workflow panel is lost. The
 * router has no blocker (the app uses BrowserRouter), so three exits are
 * covered by hand: unload (reload, close, external link), a click on a link
 * that leaves the workflow, and browser Back or Forward. The run page entry
 * calls guardLeave itself, and a host such as the workflow overlay asks
 * before it closes. Renders nothing.
 */
export function EditorLeaveGuard() {
  const { state } = useWorkspaceEditor();
  const { setEditorDirty, guardLeave, leaveAtRisk, atRisk } =
    useSettingsLeaveGuard();
  const register = useLeaveGuardHost()?.register;
  const project = useRequestProject();
  const { pathname, key } = useLocation();
  const { tab } = useParams<{ tab?: string }>();
  const trimmed = pathname.replace(/\/+$/, '');
  const base = tab
    ? trimmed.slice(0, trimmed.length - tab.length - 1)
    : trimmed;
  const baseHref = useHref(base).replace(/\/+$/, '');
  const dirty = !!state?.dirty;

  useEffect(() => {
    setEditorDirty(dirty);
    return () => setEditorDirty(false);
  }, [dirty, setEditorDirty]);

  useEffect(() => register?.(guardLeave), [register, guardLeave]);

  // The history index of the entry that the router shows. Navigation of the
  // router stores it in history.state.
  const index = useRef<number | null>(null);
  useEffect(() => {
    const value = (window.history.state as { idx?: unknown } | null)?.idx;
    index.current = typeof value === 'number' ? value : null;
  }, [key]);

  useEffect(() => {
    if (!dirty && !atRisk) return;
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
      if (staysOn(url, baseHref, project)) return;
      event.preventDefault();
      event.stopPropagation();
      guardLeave(() => {
        replaying = true;
        try {
          anchor.click();
        } finally {
          replaying = false;
        }
      });
    };

    const onPopState = (event: PopStateEvent) => {
      if (replaying) return;
      const from = index.current;
      const to = (window.history.state as { idx?: unknown } | null)?.idx;
      if (typeof from !== 'number' || typeof to !== 'number' || from === to) {
        return;
      }
      if (staysOn(new URL(window.location.href), baseHref, project)) return;
      // A move that the user already accepted, such as the close of the
      // overlay, has nothing left to ask about.
      if (!leaveAtRisk()) return;
      // Keep the router on the workflow, then ask.
      event.stopImmediatePropagation();
      window.history.go(from - to);
      guardLeave(() => {
        replaying = true;
        window.history.go(to - from);
      });
    };

    document.addEventListener('click', onClick, true);
    window.addEventListener('popstate', onPopState, true);
    return () => {
      document.removeEventListener('click', onClick, true);
      window.removeEventListener('popstate', onPopState, true);
    };
  }, [dirty, atRisk, baseHref, guardLeave, leaveAtRisk, project]);

  return null;
}
