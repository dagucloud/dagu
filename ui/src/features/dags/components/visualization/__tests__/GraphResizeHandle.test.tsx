// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import React from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  GraphResizeHandle,
  useResizableGraphHeight,
} from '../GraphResizeHandle';

const STORAGE_KEY = 'dagu.graph.height';
const MEASURED_HEIGHT = 300;

function ResizableGraph() {
  const { height, graphBoxRef, handleProps } = useResizableGraphHeight();
  return (
    <>
      <div
        ref={graphBoxRef}
        data-testid="graph"
        data-height={height ?? 'auto'}
      />
      <GraphResizeHandle {...handleProps} />
    </>
  );
}

function graphHeight(): string | null {
  return screen.getByTestId('graph').getAttribute('data-height');
}

function handle(): HTMLElement {
  return screen.getByRole('separator', { name: 'Resize graph' });
}

function drag(fromY: number, toY: number) {
  const pointer = { pointerId: 1, button: 0 };
  fireEvent.pointerDown(handle(), { ...pointer, clientY: fromY });
  fireEvent.pointerMove(handle(), { ...pointer, clientY: toY });
  fireEvent.pointerUp(handle(), { ...pointer, clientY: toY });
}

describe('useResizableGraphHeight', () => {
  // jsdom has no layout, so the graph box reports a fixed measured height.
  beforeEach(() => {
    localStorage.clear();
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
      height: MEASURED_HEIGHT,
    } as DOMRect);
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('lets the graph size itself until it is resized', () => {
    render(<ResizableGraph />);

    expect(graphHeight()).toBe('auto');
  });

  it('remembers a dragged height for later graphs', () => {
    const { unmount } = render(<ResizableGraph />);

    drag(100, 160);

    expect(graphHeight()).toBe('360');
    expect(localStorage.getItem(STORAGE_KEY)).toBe('360');
    unmount();
    render(<ResizableGraph />);
    expect(graphHeight()).toBe('360');
  });

  // Chrome on Linux can give the moves of a mouse drag another pointer ID
  // than its press: the drag follows the mouse events instead.
  it('follows a mouse drag across the page', () => {
    render(<ResizableGraph />);

    fireEvent.pointerDown(handle(), {
      pointerType: 'mouse',
      pointerId: 1,
      button: 0,
      clientY: 100,
    });
    fireEvent.pointerMove(handle(), { pointerId: 9, clientY: 400 });
    fireEvent.mouseMove(document.body, { clientY: 160 });
    expect(graphHeight()).toBe('360');
    expect(localStorage.getItem(STORAGE_KEY)).toBeNull();

    fireEvent.mouseUp(document.body, { button: 0, clientY: 180 });
    expect(graphHeight()).toBe('380');
    expect(localStorage.getItem(STORAGE_KEY)).toBe('380');
  });

  // A touch that starts during a mouse drag takes the handle over: the mouse
  // moves nothing after it, and its release saves nothing.
  it('lets a touch take a mouse drag over', () => {
    render(<ResizableGraph />);

    fireEvent.pointerDown(handle(), {
      pointerType: 'mouse',
      pointerId: 1,
      button: 0,
      clientY: 100,
    });
    fireEvent.pointerDown(handle(), {
      pointerType: 'touch',
      pointerId: 2,
      button: 0,
      clientY: 100,
    });
    fireEvent.mouseMove(document.body, { clientY: 400 });
    expect(graphHeight()).toBe('auto');

    fireEvent.pointerMove(handle(), { pointerId: 2, clientY: 160 });
    fireEvent.pointerUp(handle(), { pointerId: 2, clientY: 160 });
    fireEvent.mouseUp(document.body, { button: 0, clientY: 400 });
    expect(graphHeight()).toBe('360');
    expect(localStorage.getItem(STORAGE_KEY)).toBe('360');
  });

  it('keeps the automatic size after a press without movement', () => {
    render(<ResizableGraph />);

    drag(100, 100);

    expect(graphHeight()).toBe('auto');
    expect(localStorage.getItem(STORAGE_KEY)).toBeNull();
  });

  it('stays between the minimum height and the window height', () => {
    render(<ResizableGraph />);

    drag(500, 0);
    expect(graphHeight()).toBe('200');

    drag(0, 5000);
    expect(graphHeight()).toBe(String(window.innerHeight));
  });

  it('resizes from the keyboard', () => {
    render(<ResizableGraph />);

    fireEvent.keyDown(handle(), { key: 'ArrowDown' });
    expect(graphHeight()).toBe('340');

    fireEvent.keyDown(handle(), { key: 'ArrowUp' });
    expect(graphHeight()).toBe('300');

    fireEvent.keyDown(handle(), { key: 'Home' });
    expect(graphHeight()).toBe('200');

    fireEvent.keyDown(handle(), { key: 'End' });
    expect(graphHeight()).toBe(String(window.innerHeight));
  });

  it('returns to the automatic size on double-click', () => {
    localStorage.setItem(STORAGE_KEY, '360');
    render(<ResizableGraph />);

    fireEvent.doubleClick(handle());

    expect(graphHeight()).toBe('auto');
    expect(localStorage.getItem(STORAGE_KEY)).toBeNull();
  });

  it('ignores an unusable stored height', () => {
    localStorage.setItem(STORAGE_KEY, 'tall');
    const { unmount } = render(<ResizableGraph />);
    expect(graphHeight()).toBe('auto');
    unmount();

    localStorage.setItem(STORAGE_KEY, '99999');
    render(<ResizableGraph />);
    expect(graphHeight()).toBe(String(window.innerHeight));
  });
});
