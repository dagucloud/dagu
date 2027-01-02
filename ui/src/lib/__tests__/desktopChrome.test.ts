// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { createEvent, fireEvent, waitFor } from '@testing-library/react';
import {
  afterAll,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from 'vitest';
import {
  drawsTitleBar,
  showDesktopAppearance,
  startDesktopChrome,
  titleBarProps,
} from '../desktopChrome';
import type { DesktopBridge } from '../desktopSession';

/** Right-clicks the element and reports whether the WebView shows its menu. */
function showsNativeMenu(id: string): boolean {
  const element = document.getElementById(id)!;
  const event = createEvent.contextMenu(element);
  fireEvent(element, event);
  return !event.defaultPrevented;
}

// The test files of a worker share its window, so the listeners that the page
// keeps for its whole life have to go with this file.
const listen = vi.spyOn(window, 'addEventListener');

beforeAll(startDesktopChrome);

afterAll(() => {
  for (const [type, listener] of listen.mock.calls) {
    window.removeEventListener(type, listener);
  }
});

beforeEach(() => {
  window.getSelection()?.removeAllRanges();
  document.body.innerHTML = `
    <button id="button">Run</button>
    <input id="input" />
    <a id="external" href="https://docs.dagu.sh" target="_blank">Docs</a>
    <p id="error">exit status 1</p>
  `;
});

describe('startDesktopChrome', () => {
  it('marks the page for the desktop styles', () => {
    expect(document.documentElement).toHaveAttribute('data-desktop');
  });

  it('draws the title bar only in an app that offers it', async () => {
    expect(drawsTitleBar()).toBe(false);
    expect(titleBarProps()).toEqual({});

    const coverTitleBar = vi.fn().mockResolvedValue(1.25);
    window.daguDesktop = {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
      coverTitleBar,
    } as unknown as DesktopBridge;
    startDesktopChrome();

    expect(coverTitleBar).toHaveBeenCalledOnce();
    expect(drawsTitleBar()).toBe(true);
    expect(titleBarProps()).toEqual({ 'data-tauri-drag-region': 'deep' });

    // The bar has to keep the height of the window buttons at every zoom.
    const { style } = document.documentElement;
    await waitFor(() =>
      expect(style.getPropertyValue('--page-zoom')).toBe('1.25')
    );
    window.dispatchEvent(new CustomEvent('dagu:zoom', { detail: 1.5 }));
    expect(style.getPropertyValue('--page-zoom')).toBe('1.5');
  });

  // The bars of the window cannot be transparent.
  it('gives the window only an opaque sidebar color', () => {
    const setAppearance = vi.fn().mockResolvedValue(undefined);
    window.daguDesktop = {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
      setAppearance,
    } as unknown as DesktopBridge;

    showDesktopAppearance('dark', 'rgb(1, 2, 3)');
    expect(setAppearance).toHaveBeenLastCalledWith('dark', [1, 2, 3]);
    showDesktopAppearance('system', 'rgba(1, 2, 3, 0.5)');
    expect(setAppearance).toHaveBeenLastCalledWith(null, null);
  });

  it('keeps the native menu only where it has useful items', () => {
    expect(showsNativeMenu('button')).toBe(false);
    expect(showsNativeMenu('error')).toBe(false);
    expect(showsNativeMenu('input')).toBe(true);
    expect(showsNativeMenu('external')).toBe(true);
  });

  it('keeps the native menu on selected text, so it can be copied', () => {
    window.getSelection()!.selectAllChildren(document.getElementById('error')!);
    expect(showsNativeMenu('error')).toBe(true);
    expect(showsNativeMenu('button')).toBe(false);
  });
});
