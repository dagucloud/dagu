// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MissedSlotsReason, type components } from '@/api/v1/schema';
import { renderHook } from '@/test/renderHook';
import { useDAGListMissedSlots } from '../useDAGListMissedSlots';

const { get, client } = vi.hoisted(() => {
  const get = vi.fn();
  return { get, client: { GET: get } };
});
vi.mock('@/hooks/api', () => ({ useClient: () => client }));

type DAGFile = components['schemas']['DAGFile'];
type Props = { dags: DAGFile[]; node: string; enabled: boolean };

const missed: components['schemas']['MissedSlots'] = {
  slots: 3,
  first: '2026-11-01T09:00:00Z',
  last: '2026-11-01T11:00:00Z',
  reasons: [MissedSlotsReason.down],
  until: '2026-11-01T11:30:00Z',
};

const row = (fileName: string, suspended = false) =>
  ({ fileName, suspended }) as DAGFile;

/** The DAGs that the server says missed slots. */
let gaps: string[];
let visibility: DocumentVisibilityState;

/** The server's answer to a read: each DAG named, with slots if in gaps. */
const answer = (init: { params: { query: { fileName: string[] } } }) => ({
  data: {
    dags: init.params.query.fileName.map((fileName) =>
      gaps.includes(fileName) ? { fileName, missedSlots: missed } : { fileName }
    ),
    errors: [],
  },
});

const reads = () =>
  get.mock.calls.map(([path, init]) => {
    expect(path).toBe('/dag-list-missed-slots');
    return init.params.query as { fileName: string[]; remoteNode: string };
  });

async function renderList(initial: Partial<Props> = {}) {
  let props: Props = {
    dags: [row('a'), row('b')],
    node: 'local',
    enabled: true,
    ...initial,
  };
  const view = renderHook(
    (p: Props) => useDAGListMissedSlots(p.dags, p.node, p.enabled),
    { initialProps: props }
  );
  await act(async () => {});
  return {
    names: () => [...view.result.current.missedSlots.keys()],
    reread: () => act(async () => view.result.current.reread()),
    update: async (change: Partial<Props>) => {
      props = { ...props, ...change };
      view.rerender(props);
      await act(async () => {});
    },
  };
}

async function show(state: DocumentVisibilityState) {
  visibility = state;
  await act(async () => {
    document.dispatchEvent(new Event('visibilitychange'));
  });
}

describe('useDAGListMissedSlots', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    gaps = ['a'];
    visibility = 'visible';
    vi.spyOn(document, 'visibilityState', 'get').mockImplementation(
      () => visibility
    );
    get.mockReset();
    get.mockImplementation(async (_path, init) => answer(init));
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it('reads the listed DAGs once, and only new ones after', async () => {
    const list = await renderList();
    expect(list.names()).toEqual(['a']);

    // The live list gives new rows for the same DAGs.
    await list.update({ dags: [row('a'), row('b')] });
    await list.update({ dags: [row('a'), row('b'), row('c')] });

    expect(reads()).toEqual([
      { fileName: ['a', 'b'], remoteNode: 'local' },
      { fileName: ['c'], remoteNode: 'local' },
    ]);
  });

  it('reads a DAG again when it resumes', async () => {
    gaps = [];
    const list = await renderList({ dags: [row('a', true), row('b')] });
    expect(list.names()).toEqual([]);

    gaps = ['a'];
    await list.update({ dags: [row('a'), row('b')] });

    expect(reads()[1]?.fileName).toEqual(['a']);
    expect(list.names()).toEqual(['a']);
  });

  it('drops the marker of dismissed slots when all are read again', async () => {
    const list = await renderList();

    gaps = [];
    await list.reread();

    expect(reads()[1]?.fileName).toEqual(['a', 'b']);
    expect(list.names()).toEqual([]);
  });

  it('reads again when the tab shows, at most once a minute', async () => {
    await renderList();

    await show('hidden');
    await show('visible');
    expect(get).toHaveBeenCalledTimes(1);

    await show('hidden');
    vi.advanceTimersByTime(60_000);
    expect(get).toHaveBeenCalledTimes(1);
    await show('visible');
    expect(get).toHaveBeenCalledTimes(2);
  });

  it('shows nothing of another node', async () => {
    const list = await renderList();

    gaps = ['b'];
    await list.update({ node: 'edge' });

    expect(reads()[1]).toEqual({ fileName: ['a', 'b'], remoteNode: 'edge' });
    expect(list.names()).toEqual(['b']);
  });

  it('reads one request at a time, and none while the tab is hidden', async () => {
    let settle = () => {};
    get.mockImplementationOnce(
      (_path, init) =>
        new Promise((resolve) => {
          settle = () => resolve(answer(init));
        })
    );
    await renderList({
      dags: Array.from({ length: 101 }, (_, i) => row(`dag-${i}`)),
    });
    expect(get).toHaveBeenCalledTimes(1);

    await show('hidden');
    await act(async () => settle());
    expect(get).toHaveBeenCalledTimes(1);

    await show('visible');
    expect(reads()[1]?.fileName).toEqual(['dag-100']);
  });

  it('keeps the marker of a DAG whose read failed', async () => {
    const list = await renderList();

    get.mockImplementation(async () => ({
      data: {
        dags: [{ fileName: 'b' }],
        errors: ['read the missed slots of a'],
      },
    }));
    await list.reread();

    expect(list.names()).toEqual(['a']);
  });

  it.each([
    ['an older node', async () => ({ error: { message: 'not found' } })],
    ['a lost connection', () => Promise.reject(new Error('offline'))],
  ])('shows none and retries nothing after %s', async (_name, answer) => {
    get.mockImplementation(answer);
    const list = await renderList();
    await list.update({ dags: [row('a'), row('b')] });

    expect(list.names()).toEqual([]);
    expect(get).toHaveBeenCalledTimes(1);
  });

  it('reads nothing while disabled', async () => {
    await renderList({ enabled: false });

    expect(get).not.toHaveBeenCalled();
  });
});
