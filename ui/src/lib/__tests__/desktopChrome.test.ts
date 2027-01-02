// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { createEvent, fireEvent } from '@testing-library/react';
import { beforeAll, beforeEach, describe, expect, it } from 'vitest';
import { startDesktopChrome } from '../desktopChrome';

/** Right-clicks the element and reports whether the WebView shows its menu. */
function showsNativeMenu(id: string): boolean {
  const element = document.getElementById(id)!;
  const event = createEvent.contextMenu(element);
  fireEvent(element, event);
  return !event.defaultPrevented;
}

beforeAll(startDesktopChrome);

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
