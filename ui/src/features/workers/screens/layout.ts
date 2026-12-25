// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** Below this width a screen is too small to follow, so the grid scrolls. */
const MIN_TILE_WIDTH = 200;
/** Space between tiles, and the height of a tile's caption. */
export const TILE_GAP = 8;
export const CAPTION_HEIGHT = 24;

/**
 * How to lay out `count` screens of a `ratio` of height to width: as large as
 * they get with all of them in view, or at the smallest size to follow, in as
 * many columns as fit, when there are too many for that.
 */
export function gridLayout(
  count: number,
  width: number,
  height: number,
  ratio: number
): { columns: number; tileWidth: number } {
  let best = { columns: 1, tileWidth: 0 };
  for (let columns = 1; columns <= count; columns++) {
    const rows = Math.ceil(count / columns);
    const tileWidth = Math.floor(
      Math.min(
        (width - TILE_GAP * (columns - 1)) / columns,
        ((height - TILE_GAP * (rows - 1)) / rows - CAPTION_HEIGHT) / ratio
      )
    );
    if (tileWidth > best.tileWidth) best = { columns, tileWidth };
  }
  if (best.tileWidth >= MIN_TILE_WIDTH) return best;
  const columns = Math.max(
    1,
    Math.floor((width + TILE_GAP) / (MIN_TILE_WIDTH + TILE_GAP))
  );
  return {
    columns,
    tileWidth: Math.floor((width - TILE_GAP * (columns - 1)) / columns),
  };
}

const PICTURE_WIDTHS = [160, 320, 480, 640, 960, 1280, 1920, 2560, 3840];

/**
 * The width to ask pictures in for a tile of `pixels` device pixels: one of
 * a few, so that resizing the window a little does not restart the stream.
 */
export function pictureWidth(pixels: number): number {
  return PICTURE_WIDTHS.find((width) => width >= pixels) ?? 3840;
}
