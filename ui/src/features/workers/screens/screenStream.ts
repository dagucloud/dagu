// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** What changed on a worker's screen, in the screen's own pixels. */
export type ScreenFrame = {
  workerId: string;
  width: number;
  height: number;
  pointerX: number;
  pointerY: number;
  /** The new picture; undefined when only the pointer moved. */
  image?: Blob;
};

const LENGTH_BYTES = 4;

/**
 * Splits the body of POST /workers/screens into frames: a big-endian length,
 * that much JSON, and the JPEG whose size the JSON's imageBytes gives.
 */
export class ScreenFrameParser {
  private chunks: Uint8Array[] = [];
  private size = 0;

  /** Takes the next piece of the body and returns the frames it completes. */
  push(chunk: Uint8Array): ScreenFrame[] {
    this.chunks.push(chunk);
    this.size += chunk.length;
    // A picture arrives in many pieces, joined once its size is reached.
    if (this.size < this.needed) return [];

    const data = this.join();
    const view = new DataView(data.buffer, data.byteOffset, data.byteLength);
    const frames: ScreenFrame[] = [];
    let start = 0;
    for (;;) {
      this.needed = LENGTH_BYTES;
      if (data.length - start < this.needed) break;
      const headEnd = start + LENGTH_BYTES + view.getUint32(start);
      this.needed = headEnd - start;
      if (data.length < headEnd) break;
      const { imageBytes, ...head } = JSON.parse(
        new TextDecoder().decode(data.subarray(start + LENGTH_BYTES, headEnd))
      ) as Omit<ScreenFrame, 'image'> & { imageBytes: number };
      const end = headEnd + imageBytes;
      this.needed = end - start;
      if (data.length < end) break;
      frames.push({
        ...head,
        image: imageBytes
          ? new Blob([data.slice(headEnd, end)], { type: 'image/jpeg' })
          : undefined,
      });
      start = end;
    }
    this.chunks = [data.subarray(start)];
    this.size = data.length - start;
    return frames;
  }

  private needed = LENGTH_BYTES;

  private join(): Uint8Array {
    if (this.chunks.length === 1) return this.chunks[0]!;
    const data = new Uint8Array(this.size);
    let at = 0;
    for (const chunk of this.chunks) {
      data.set(chunk, at);
      at += chunk.length;
    }
    return data;
  }
}
