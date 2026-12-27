// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen } from '@testing-library/react';
import { useLayoutEffect } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useLiveEnd } from '../useLiveEnd';

const onLeave = vi.fn();

function Viewer({ newestFirst = false }: { newestFirst?: boolean }) {
  const { container, scrollToLiveEnd, onScroll } = useLiveEnd({
    pinned: true,
    newestFirst,
    onLeave,
  });
  useLayoutEffect(scrollToLiveEnd, [scrollToLiveEnd]);
  return (
    <div ref={container} role="log" onScroll={onScroll}>
      <pre>lines</pre>
    </div>
  );
}

/** Gives the viewer the layout that jsdom lacks. */
function layOut(element: HTMLElement, scrollHeight: number, height: number) {
  let top = 0;
  Object.defineProperties(element, {
    scrollHeight: { configurable: true, value: scrollHeight },
    clientHeight: { configurable: true, value: height },
    scrollTop: {
      configurable: true,
      get: () => top,
      set: (value: number) => {
        top = Math.max(0, Math.min(value, scrollHeight - height));
      },
    },
  });
}

describe('useLiveEnd', () => {
  let resized: () => void;

  beforeEach(() => {
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(callback: () => void) {
          resized = callback;
        }
        observe() {}
        disconnect() {}
      }
    );
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    onLeave.mockReset();
  });

  it('stays at the end when the viewer gets smaller', () => {
    render(<Viewer />);
    const viewer = screen.getByRole('log');
    layOut(viewer, 100, 70);
    act(() => resized());
    expect(viewer.scrollTop).toBe(30);

    // The scroll event of that move comes once the viewer is smaller.
    layOut(viewer, 100, 35);
    viewer.scrollTop = 30;
    fireEvent.scroll(viewer);
    expect(onLeave).not.toHaveBeenCalled();

    act(() => resized());
    expect(viewer.scrollTop).toBe(65);
  });

  it('tells when the reader scrolls away from the end', () => {
    const { unmount } = render(<Viewer />);
    let viewer = screen.getByRole('log');
    layOut(viewer, 100, 35);
    act(() => resized());
    viewer.scrollTop = 20;
    fireEvent.scroll(viewer);
    expect(onLeave).toHaveBeenCalledTimes(1);
    unmount();

    render(<Viewer newestFirst />);
    viewer = screen.getByRole('log');
    layOut(viewer, 100, 35);
    viewer.scrollTop = 20;
    fireEvent.scroll(viewer);
    expect(onLeave).toHaveBeenCalledTimes(2);
  });
});
