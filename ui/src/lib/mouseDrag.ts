// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** `MouseEvent.button` of the primary (left) button. */
const PRIMARY_BUTTON = 0;

/** What a mouse drag reports, from its press to its end. */
export interface MouseDragHandlers {
  /** The mouse moved during the drag. */
  move(event: MouseEvent): void;
  /** The primary button came up: the drag is over. */
  end(event: MouseEvent): void;
  /**
   * The page lost the mouse before the release: the window lost the focus,
   * or a native drag of the browser took the mouse.
   */
  cancel(): void;
}

/**
 * Follows a mouse drag across the whole document until the primary button
 * comes up. Call it at the press, from the pointerdown of a mouse, and leave
 * that pointerdown uncancelled: a cancelled pointerdown stops the mouse
 * events of the press. Aborting the returned controller stops following the
 * drag without a call to a handler.
 *
 * Mouse drags follow mouse events rather than pointer events because Chrome
 * on Linux can give the moves of a drag another pointer ID than its press,
 * which pointer capture and pointer ID checks then miss.
 */
export function followMouseDrag(handlers: MouseDragHandlers): AbortController {
  const controller = new AbortController();
  // The capture phase sees each event before an element can stop it.
  const options = { capture: true, signal: controller.signal };
  const cancel = () => {
    controller.abort();
    handlers.cancel();
  };
  document.addEventListener(
    'mousemove',
    (event) => handlers.move(event),
    options
  );
  document.addEventListener(
    'mouseup',
    (event) => {
      if (event.button !== PRIMARY_BUTTON) return;
      controller.abort();
      handlers.end(event);
    },
    options
  );
  document.addEventListener('dragstart', cancel, options);
  window.addEventListener('blur', cancel, options);
  return controller;
}
