// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import type { components } from '@/api/v1/schema';
import { gridLayout, pictureWidth, TILE_GAP } from './layout';
import { ScreenTile, type ScreenTileHandle } from './ScreenTile';
import type { ScreenFrame } from './screenStream';
import { useScreenStream } from './useScreenStream';

type Worker = components['schemas']['Worker'];

const DEFAULT_RATIO = 800 / 1280;

/**
 * The live screens of workers, all in view when they fit. Only those in view
 * are streamed, at the size they show at, so what the page costs follows
 * from its size and not from how many workers there are.
 */
export function WorkerScreens({
  workers,
  onSelect,
}: {
  workers: Worker[];
  onSelect: (workerId: string) => void;
}) {
  const [box, setBox] = React.useState<HTMLDivElement | null>(null);
  const [size, setSize] = React.useState({ width: 0, height: 0 });
  // Height to width of each screen that sent a picture, by worker.
  const [ratios, setRatios] = React.useState<ReadonlyMap<string, number>>(
    new Map()
  );
  const [inView, setInView] = React.useState<ReadonlySet<string>>(new Set());
  const tiles = React.useRef(new Map<string, ScreenTileHandle>());

  React.useEffect(() => {
    if (!box) return;
    const observer = new ResizeObserver(() =>
      setSize({ width: box.clientWidth, height: box.clientHeight })
    );
    observer.observe(box);
    return () => observer.disconnect();
  }, [box]);

  const observer = React.useMemo(
    () =>
      box &&
      new IntersectionObserver(
        (entries) =>
          setInView((before) => {
            const after = new Set(before);
            for (const { target, isIntersecting } of entries) {
              const id = (target as HTMLElement).dataset.worker!;
              if (isIntersecting) after.add(id);
              else after.delete(id);
            }
            return after;
          }),
        { root: box }
      ),
    [box]
  );
  React.useEffect(() => () => observer?.disconnect(), [observer]);
  const observe = React.useCallback(
    (element: HTMLElement) => {
      observer?.observe(element);
      return () => observer?.unobserve(element);
    },
    [observer]
  );

  // The tallest screen fits, and so do the others.
  const known = workers.flatMap(({ id }) => ratios.get(id) ?? []);
  const { columns, tileWidth } = gridLayout(
    workers.length,
    size.width,
    size.height,
    known.length > 0 ? Math.max(...known) : DEFAULT_RATIO
  );
  useScreenStream(
    workers.filter((worker) => inView.has(worker.id)).map(({ id }) => id),
    size.width && pictureWidth(tileWidth * window.devicePixelRatio),
    (frame: ScreenFrame) => {
      const ratio = frame.height / frame.width;
      setRatios((before) =>
        before.get(frame.workerId) === ratio
          ? before
          : new Map(before).set(frame.workerId, ratio)
      );
      tiles.current.get(frame.workerId)?.show(frame);
    }
  );

  return (
    <div ref={setBox} className="min-h-0 flex-1 overflow-y-auto">
      {observer && size.width > 0 && (
        <div
          className="grid items-start justify-center"
          style={{
            gap: TILE_GAP,
            gridTemplateColumns: `repeat(${columns}, ${tileWidth}px)`,
          }}
        >
          {workers.map((worker) => (
            <ScreenTile
              key={worker.id}
              worker={worker}
              ratio={ratios.get(worker.id) ?? DEFAULT_RATIO}
              onSelect={() => onSelect(worker.id)}
              observe={observe}
              ref={(tile) => {
                if (tile) tiles.current.set(worker.id, tile);
                else tiles.current.delete(worker.id);
              }}
            />
          ))}
        </div>
      )}
    </div>
  );
}
