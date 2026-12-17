// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  useCallback,
  useState,
  type KeyboardEvent,
  type PointerEvent,
  type ReactElement,
} from 'react';
import { useMouseDrag } from '@/hooks/useMouseDrag';
import { writeLocalStorage } from '@/lib/local-storage-migration';
import { useI18n } from '@/i18n/I18nProvider';

/** Storage key of the width of the workflow overlay, in pixels. */
export const OVERLAY_WIDTH_KEY = 'dagu.workflowOverlay.width';
/** Storage key of the width of the panel of the sub-runs, in pixels. */
export const SUB_RUN_WIDTH_KEY = 'dagu.subRunPanel.width';
const MIN_WIDTH = 640;
/** The overlay leaves at least this much of the page below in sight. */
const MIN_ROOM_BELOW = 96;
/** The width that an arrow key adds or takes. */
const KEY_STEP = 32;

function clampWidth(width: number): number {
  const max = Math.max(MIN_WIDTH, window.innerWidth - MIN_ROOM_BELOW);
  return Math.round(Math.min(max, Math.max(MIN_WIDTH, width)));
}

function storedWidth(key: string): number | null {
  try {
    const value = Number(window.localStorage.getItem(key));
    return Number.isFinite(value) && value > 0 ? clampWidth(value) : null;
  } catch {
    // Storage can be unavailable in privacy-restricted browser contexts.
    return null;
  }
}

/**
 * The width of a panel from the right that the user set, kept across visits
 * under `key`; null for the default width. `set` keeps it, `reset` drops it.
 */
export function useOverlayWidth(key: string = OVERLAY_WIDTH_KEY): {
  width: number | null;
  set(width: number, keep: boolean): void;
  reset(): void;
} {
  const [width, setWidth] = useState(() => storedWidth(key));
  const set = useCallback(
    (next: number, keep: boolean) => {
      const value = clampWidth(next);
      setWidth(value);
      if (keep) writeLocalStorage(key, String(value));
    },
    [key]
  );
  const reset = useCallback(() => {
    setWidth(null);
    try {
      window.localStorage.removeItem(key);
    } catch {
      // The default applies for this visit only.
    }
  }, [key]);
  return { width, set, reset };
}

/**
 * The left edge of the overlay: a drag or the arrow keys change the width
 * of the overlay, a double click gives the default back. `width` is the
 * width that shows; the edge reads it at the start of a change.
 */
export function OverlayResizeHandle({
  width,
  onResize,
  onReset,
  label,
}: {
  width: () => number;
  onResize(width: number, keep: boolean): void;
  onReset(): void;
  /** The name of the edge. Default: Resize workflow view. */
  label?: string;
}): ReactElement {
  const { ts } = useI18n();
  const [drag, setDrag] = useState<{
    /** Null for a mouse, which useMouseDrag follows. */
    pointerId: number | null;
    startX: number;
    startWidth: number;
  } | null>(null);

  // The overlay stands at the right: a move to the left widens it.
  const widthAt = (clientX: number) =>
    drag ? drag.startWidth + drag.startX - clientX : width();
  const dragTo = (clientX: number) => {
    if (drag) onResize(widthAt(clientX), false);
  };
  const endDrag = (clientX: number) => {
    if (!drag) return;
    onResize(widthAt(clientX), true);
    setDrag(null);
  };
  // Each input acts only on the drag that it started; null is the mouse.
  const owns = (pointerId: number | null) => drag?.pointerId === pointerId;
  const followMouse = useMouseDrag({
    move: (event) => {
      if (owns(null)) dragTo(event.clientX);
    },
    end: (event) => {
      if (owns(null)) endDrag(event.clientX);
    },
    cancel: () => {
      if (owns(null)) setDrag(null);
    },
  });

  const onPointerDown = (event: PointerEvent<HTMLDivElement>) => {
    if (event.button !== 0) return;
    const mouse = event.pointerType === 'mouse';
    setDrag({
      pointerId: mouse ? null : event.pointerId,
      startX: event.clientX,
      startWidth: width(),
    });
    if (mouse) {
      followMouse();
      return;
    }
    event.preventDefault();
    event.currentTarget.setPointerCapture(event.pointerId);
  };
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
    event.preventDefault();
    const step = event.key === 'ArrowLeft' ? KEY_STEP : -KEY_STEP;
    onResize(width() + step, true);
  };

  return (
    <div
      role="separator"
      aria-label={label ?? ts('Resize workflow view')}
      aria-orientation="vertical"
      aria-valuenow={Math.round(width())}
      tabIndex={0}
      title={label ?? ts('Resize workflow view')}
      className="group absolute inset-y-0 left-0 z-20 hidden w-3 -translate-x-1.5 cursor-col-resize touch-none outline-none md:block"
      // A mouse press keeps its pointerdown uncancelled for useMouseDrag;
      // its mousedown is cancelled instead.
      onMouseDown={(event) => {
        if (event.button === 0) event.preventDefault();
      }}
      onPointerDown={onPointerDown}
      onPointerMove={(event) => {
        if (owns(event.pointerId)) dragTo(event.clientX);
      }}
      onPointerUp={(event) => {
        if (owns(event.pointerId)) endDrag(event.clientX);
      }}
      onPointerCancel={(event) => {
        if (owns(event.pointerId)) setDrag(null);
      }}
      onKeyDown={onKeyDown}
      onDoubleClick={onReset}
    >
      <div className="mx-auto h-full w-px bg-transparent transition-colors group-hover:bg-primary/60 group-focus-visible:bg-primary" />
    </div>
  );
}
