// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * What makes the UI feel like an app in the Dagu Desktop window. The marked
 * page takes the system font, arrow cursor, and native scrollbars from
 * styles/global.css; a browser page stays as it is.
 *
 * @module lib/desktopChrome
 */

import { desktopBridge } from './desktopSession';

/** Where the menu of the WebView has items that the user needs. */
const NATIVE_MENU_TARGETS =
  'input, textarea, [contenteditable="true"], .monaco-editor, .xterm, a[target="_blank"]';

/** Marks the page for the desktop styles and drops the browser's menu. */
export function startDesktopChrome(): void {
  document.documentElement.dataset.desktop = '';
  window.addEventListener('contextmenu', (event) => {
    if (!needsNativeMenu(event.target)) event.preventDefault();
  });
}

/**
 * Reports whether a right-click on target needs Copy, Paste, or a link's
 * items. Elsewhere the menu of the WebView offers only Reload and Back.
 */
function needsNativeMenu(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  if (target.closest(NATIVE_MENU_TARGETS)) return true;
  const selection = window.getSelection();
  return (
    selection !== null &&
    !selection.isCollapsed &&
    selection.getRangeAt(0).intersectsNode(target)
  );
}

/**
 * Gives the bars of the desktop window the look of the page. theme is the
 * choice of the user, as the window follows the OS by itself for `system`.
 * sidebarColor is a CSS color. It has no effect in a browser.
 */
export function showDesktopAppearance(
  theme: 'light' | 'dark' | 'system',
  sidebarColor: string
): void {
  desktopBridge()
    ?.setAppearance?.(theme === 'system' ? null : theme, toRGB(sidebarColor))
    .catch(() => undefined);
}

/** Resolves a CSS color, or returns null for one that is not plain RGB. */
function toRGB(color: string): [number, number, number] | null {
  const probe = document.createElement('div');
  probe.style.color = color;
  document.body.appendChild(probe);
  const computed = getComputedStyle(probe).color;
  probe.remove();
  const match = /^rgba?\((\d+), (\d+), (\d+)/.exec(computed);
  return match && [Number(match[1]), Number(match[2]), Number(match[3])];
}
