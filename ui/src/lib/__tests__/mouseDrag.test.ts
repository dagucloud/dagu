// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { followMouseDrag } from '../mouseDrag';

function handlers() {
  return { move: vi.fn(), end: vi.fn(), cancel: vi.fn() };
}

describe('followMouseDrag', () => {
  let following: AbortController | undefined;
  afterEach(() => following?.abort());

  // The moves arrive anywhere in the page, and an element that stops them
  // does not hide them.
  it('follows the mouse until the primary button comes up', () => {
    const drag = handlers();
    following = followMouseDrag(drag);
    const other = document.body.appendChild(document.createElement('div'));
    other.addEventListener('mousemove', (event) => event.stopPropagation());

    fireEvent.mouseMove(other, { clientY: 40 });
    fireEvent.mouseUp(document.body, { button: 2, clientY: 30 });
    fireEvent.mouseUp(document.body, { button: 0, clientY: 20 });
    fireEvent.mouseMove(document.body, { clientY: 10 });

    expect(drag.move).toHaveBeenCalledTimes(1);
    expect(drag.move.mock.calls[0]?.[0]).toMatchObject({ clientY: 40 });
    expect(drag.end).toHaveBeenCalledTimes(1);
    expect(drag.end.mock.calls[0]?.[0]).toMatchObject({ clientY: 20 });
    expect(drag.cancel).not.toHaveBeenCalled();
    other.remove();
  });

  it.each([
    ['the window loses the focus', () => fireEvent.blur(window)],
    ['a native drag starts', () => fireEvent.dragStart(document.body)],
  ])('cancels the drag when %s', (_, lose) => {
    const drag = handlers();
    following = followMouseDrag(drag);

    lose();
    fireEvent.mouseMove(document.body, { clientY: 10 });
    fireEvent.mouseUp(document.body, { button: 0 });

    expect(drag.cancel).toHaveBeenCalledTimes(1);
    expect(drag.move).not.toHaveBeenCalled();
    expect(drag.end).not.toHaveBeenCalled();
  });

  it('stops without a call when it is aborted', () => {
    const drag = handlers();
    followMouseDrag(drag).abort();

    fireEvent.mouseMove(document.body, { clientY: 10 });
    fireEvent.mouseUp(document.body, { button: 0 });
    fireEvent.blur(window);

    expect(drag.move).not.toHaveBeenCalled();
    expect(drag.end).not.toHaveBeenCalled();
    expect(drag.cancel).not.toHaveBeenCalled();
  });
});
