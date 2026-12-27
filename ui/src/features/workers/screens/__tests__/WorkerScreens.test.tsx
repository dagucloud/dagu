// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import {
  type components,
  WorkerHealthStatus,
  WorkerVersionDrift,
} from '@/api/v1/schema';
import { useScreenStream } from '../useScreenStream';
import { WorkerScreens } from '../WorkerScreens';

vi.mock('../useScreenStream', () => ({ useScreenStream: vi.fn() }));

const stream = vi.mocked(useScreenStream);

function worker(id: string): components['schemas']['Worker'] {
  return {
    id,
    labels: {},
    totalPollers: 1,
    busyPollers: 0,
    runningTasks: [],
    lastHeartbeatAt: new Date().toISOString(),
    healthStatus: WorkerHealthStatus.healthy,
    versionDrift: WorkerVersionDrift.none,
  };
}

/** Sends a frame of a worker's screen over the watched stream. */
function sendFrame(workerId: string, width: number, height: number): void {
  const [, , onFrame] = stream.mock.lastCall!;
  act(() => onFrame({ workerId, width, height, pointerX: 0, pointerY: 0 }));
}

function streamedWidth(): number {
  return stream.mock.lastCall![1];
}

beforeEach(() => {
  stream.mockReset();
  vi.spyOn(Element.prototype, 'clientWidth', 'get').mockReturnValue(1312);
  vi.spyOn(Element.prototype, 'clientHeight', 'get').mockReturnValue(830);
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(private changed: () => void) {}
      observe() {
        this.changed();
      }
      disconnect() {}
    }
  );
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      constructor(
        private changed: (
          entries: { target: Element; isIntersecting: boolean }[]
        ) => void
      ) {}
      observe(target: Element) {
        this.changed([{ target, isIntersecting: true }]);
      }
      unobserve() {}
      disconnect() {}
    }
  );
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// A change of the width starts the stream again, whose first frames would
// change it again.
it('streams screens of different shapes at one width', () => {
  render(
    <WorkerScreens
      workers={[worker('landscape'), worker('portrait')]}
      onSelect={() => {}}
    />
  );
  sendFrame('landscape', 1920, 1080);
  sendFrame('portrait', 900, 1440);
  const width = streamedWidth();
  expect(width).toBeGreaterThan(0);

  sendFrame('landscape', 1920, 1080);

  expect(streamedWidth()).toBe(width);
});
