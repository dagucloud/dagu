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
  coverTitleBar();
  window.addEventListener('contextmenu', (event) => {
    if (!needsNativeMenu(event.target)) event.preventDefault();
  });
}

/** Takes the place of the title bar where the app lets the page do so. */
function coverTitleBar(): void {
  const bridge = desktopBridge();
  if (!bridge?.coverTitleBar) return;
  const root = document.documentElement;
  const keepZoom = (zoom: number) =>
    root.style.setProperty('--page-zoom', String(zoom));
  root.dataset.titleBar = 'overlay';
  window.addEventListener('dagu:zoom', (event) =>
    keepZoom((event as CustomEvent<number>).detail)
  );
  bridge
    .coverTitleBar()
    .then(keepZoom)
    // The window still has its own title bar.
    .catch(() => delete root.dataset.titleBar);
}

/** Reports whether the page draws the title bar of its window. */
export function drawsTitleBar(): boolean {
  return document.documentElement.dataset.titleBar === 'overlay';
}

/**
 * The props of a bar at the top of the window, by which the user moves the
 * window where the page draws the title bar. Its controls still work.
 */
export function titleBarProps(): { 'data-tauri-drag-region'?: 'deep' } {
  return drawsTitleBar() ? { 'data-tauri-drag-region': 'deep' } : {};
}

/**
 * Reports whether a right-click on target needs Copy, Paste, or a link's
 * items. Elsewhere the menu of the WebView offers only Reload and Back.
 */
export function needsNativeMenu(target: EventTarget | null): boolean {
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

/** Resolves a CSS color, or returns null for one that is not opaque RGB. */
function toRGB(color: string): [number, number, number] | null {
  const probe = document.createElement('div');
  probe.style.color = color;
  document.body.appendChild(probe);
  const computed = getComputedStyle(probe).color;
  probe.remove();
  const match = /^rgb\((\d+), (\d+), (\d+)\)$/.exec(computed);
  return match && [Number(match[1]), Number(match[2]), Number(match[3])];
}
