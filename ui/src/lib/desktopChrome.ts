// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * What makes the UI feel like an app in the Dagu Desktop window. The marked
 * page takes the system font, arrow cursor, and native scrollbars from
 * styles/global.css; a browser page stays as it is.
 *
 * @module lib/desktopChrome
 */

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
