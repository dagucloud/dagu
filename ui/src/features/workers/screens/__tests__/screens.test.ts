// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { gridLayout } from '../layout';
import { type ScreenFrame, ScreenFrameParser } from '../screenStream';

function encode(workerId: string, image: string): Uint8Array {
  const head = new TextEncoder().encode(
    JSON.stringify({
      workerId,
      width: 1280,
      height: 800,
      pointerX: 1,
      pointerY: 2,
      imageBytes: image.length,
    })
  );
  const frame = new Uint8Array(4 + head.length + image.length);
  new DataView(frame.buffer).setUint32(0, head.length);
  frame.set(head, 4);
  frame.set(new TextEncoder().encode(image), 4 + head.length);
  return frame;
}

describe('ScreenFrameParser', () => {
  it.each([1, 7, 1000])('reads frames cut every %i bytes', (step) => {
    const body = new Uint8Array([
      ...encode('東京', 'picture'),
      ...encode('w2', ''),
      ...encode('w3', 'x'),
    ]);
    const parser = new ScreenFrameParser();
    const frames: ScreenFrame[] = [];
    for (let at = 0; at < body.length; at += step) {
      frames.push(...parser.push(body.slice(at, at + step)));
    }
    expect(frames.map((f) => [f.workerId, f.image?.size])).toEqual([
      ['東京', 7],
      ['w2', undefined],
      ['w3', 1],
    ]);
  });
});

describe('gridLayout', () => {
  it('shows all screens as large as they fit', () => {
    expect(gridLayout(1, 1600, 900, 0.625).columns).toBe(1);
    expect(gridLayout(16, 1312, 830, 0.625).columns).toBe(4);
  });

  it('keeps screens legible when there are too many to fit', () => {
    const { columns, tileWidth } = gridLayout(500, 1312, 830, 0.625);
    expect(columns).toBe(6);
    expect(tileWidth).toBeGreaterThanOrEqual(200);
  });
});
