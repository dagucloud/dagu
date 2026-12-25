// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import type { components } from '@/api/v1/schema';
import { I18nText } from '@/i18n/I18nText';
import { CAPTION_HEIGHT } from './layout';
import type { ScreenFrame } from './screenStream';

type Worker = components['schemas']['Worker'];

export type ScreenTileHandle = { show: (frame: ScreenFrame) => void };

type Props = {
  worker: Worker;
  /** Height to width of the screen. */
  ratio: number;
  onSelect: () => void;
  /** Called once with the element, to follow whether it is in view. */
  observe: (element: HTMLElement) => () => void;
  ref: React.Ref<ScreenTileHandle>;
};

/**
 * One worker's screen. Frames are drawn past React, since many screens
 * change many times a second.
 */
export function ScreenTile({ worker, ratio, onSelect, observe, ref }: Props) {
  const button = React.useRef<HTMLButtonElement>(null);
  const canvas = React.useRef<HTMLCanvasElement>(null);
  const pointer = React.useRef<HTMLDivElement>(null);
  const waiting = React.useRef<HTMLDivElement>(null);
  const decoding = React.useRef(false);
  const next = React.useRef<Blob | undefined>(undefined);

  React.useEffect(() => observe(button.current!), [observe]);

  const draw = React.useCallback(async (image: Blob) => {
    // A picture that arrives while one is decoded replaces any other waiting.
    next.current = image;
    if (decoding.current) return;
    decoding.current = true;
    while (next.current) {
      const blob = next.current;
      next.current = undefined;
      try {
        const bitmap = await createImageBitmap(blob);
        const target = canvas.current;
        if (target) {
          if (target.width !== bitmap.width) target.width = bitmap.width;
          if (target.height !== bitmap.height) target.height = bitmap.height;
          target.getContext('2d')?.drawImage(bitmap, 0, 0);
        }
        bitmap.close();
      } catch {
        // The next picture replaces one that cannot be decoded.
      }
    }
    decoding.current = false;
  }, []);

  React.useImperativeHandle(
    ref,
    () => ({
      show(frame) {
        if (waiting.current) waiting.current.hidden = true;
        if (pointer.current) {
          const x = (frame.pointerX / frame.width) * 100;
          const y = (frame.pointerY / frame.height) * 100;
          pointer.current.hidden = false;
          pointer.current.style.transform = `translate(${x}%, ${y}%)`;
        }
        if (frame.image) void draw(frame.image);
      },
    }),
    [draw]
  );

  const task = worker.runningTasks[0];
  return (
    <button
      ref={button}
      type="button"
      data-worker={worker.id}
      onClick={onSelect}
      className="min-w-0 text-left"
    >
      <div
        className="relative overflow-hidden rounded border bg-muted"
        style={{ aspectRatio: `1 / ${ratio}` }}
      >
        <canvas ref={canvas} className="absolute inset-0 h-full w-full" />
        <div
          ref={waiting}
          className="absolute inset-0 flex items-center justify-center text-xs text-muted-foreground"
        >
          <I18nText text={'Waiting for the screen'} />
        </div>
        {/* As large as the screen, so that a translation in percent places
            the arrow in its top left corner. */}
        <div
          ref={pointer}
          hidden
          aria-hidden
          className="pointer-events-none absolute inset-0 transition-transform duration-75 ease-linear will-change-transform"
        >
          <svg viewBox="0 0 12 18" className="h-[18px] w-3 drop-shadow">
            <path
              d="M0.7 0.9v13.6l3.3-3 2.2 5.2 2.3-1-2.2-5.1h4.4z"
              fill="#000"
              stroke="#fff"
            />
          </svg>
        </div>
      </div>
      <div
        className="flex items-center gap-2 text-xs"
        style={{ height: CAPTION_HEIGHT }}
      >
        <span className="truncate font-mono">{worker.id}</span>
        <span className="ml-auto truncate text-muted-foreground">
          {task ? task.dagName : <I18nText text={'Idle'} />}
        </span>
      </div>
    </button>
  );
}
