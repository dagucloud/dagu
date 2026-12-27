// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { Stream } from '@/api/v1/schema';
import { useDefaultStream } from '../useDefaultStream';

const log = vi.hoisted(() => ({
  content: {} as Record<string, string | undefined>,
  read: [] as string[],
}));

vi.mock('../useStepLogTail', () => ({
  useStepLogTail: (
    _source: unknown,
    { stream, enabled }: { stream: string; enabled: boolean }
  ) => {
    if (enabled) log.read.push(stream);
    const content = enabled ? log.content[stream] : undefined;
    return {
      data: content === undefined ? undefined : { content },
      isLoading: enabled && content === undefined,
    };
  },
}));

const source = { dagName: 'deploy', dagRunId: 'run-1', stepName: 'agent' };

function renderDefault(initialProps = { held: false }) {
  return renderHook(
    ({ held }) => useDefaultStream(source, { enabled: true, live: true, held }),
    { initialProps }
  );
}

beforeEach(() => {
  log.content = {};
  log.read = [];
});

describe('useDefaultStream', () => {
  it('is stdout while nothing is known', () => {
    expect(renderDefault().result.current).toBe(Stream.stdout);
  });

  it('is stderr until the step writes to stdout', () => {
    log.content = { stdout: '', stderr: '[Bash] make test' };
    const view = renderDefault();
    expect(view.result.current).toBe(Stream.stderr);

    log.content.stdout = 'All tests pass.';
    view.rerender({ held: false });
    expect(view.result.current).toBe(Stream.stdout);
  });

  it('stays while the reader reads older lines', () => {
    log.content = { stdout: '', stderr: '[Bash] make test' };
    const view = renderDefault();

    log.content.stdout = 'All tests pass.';
    view.rerender({ held: true });
    expect(view.result.current).toBe(Stream.stderr);

    view.rerender({ held: false });
    expect(view.result.current).toBe(Stream.stdout);
  });

  it('reads stderr only while stdout is empty', () => {
    log.content = { stdout: 'line', stderr: 'warning' };
    renderDefault();
    expect(new Set(log.read)).toEqual(new Set(['stdout']));
  });
});
