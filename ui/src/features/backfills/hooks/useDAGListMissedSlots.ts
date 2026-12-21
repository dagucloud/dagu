// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useRef, useState } from 'react';
import type { components } from '@/api/v1/schema';
import { readBatches } from '@/features/dags/lib/dagListReads';
import { useClient } from '@/hooks/api';
import { usePageVisible } from '@/hooks/usePageVisible';

type DAGFile = components['schemas']['DAGFile'];
type MissedSlots = components['schemas']['MissedSlots'];
type MissedSlotsPage = components['schemas']['DAGListMissedSlotsPage'];
type Client = ReturnType<typeof useClient>;

/** The least time between two reads that showing the tab again starts. */
const SHOWN_AGAIN_MS = 60_000;

/** What the list knows of the missed slots of the DAGs of one node. */
interface NodeMissedSlots {
  node: string;
  /** The slots that each DAG read missed, for the DAGs that missed any. */
  missed: ReadonlyMap<string, MissedSlots>;
  /** The round and suspension that each DAG was last read for. */
  readFor: ReadonlyMap<string, string>;
  /** The read in flight, if any. */
  reading: AbortController | null;
}

function initialState(node: string): NodeMissedSlots {
  return { node, missed: new Map(), readFor: new Map(), reading: null };
}

/**
 * The slots that the DAGs of a list missed, by file name. They change only
 * when a suspension, a pause, or an outage ends, or someone dismisses them, so
 * each DAG is read as it is listed and again when its suspension changes.
 * `reread` reads them all again, and so does showing the tab again. Nothing is
 * polled. The reads go one request at a time, which leaves the rest of the
 * page its connections, and none starts while `enabled` is false or the tab
 * is hidden: the DAGs not read yet wait for the next. The markers are
 * advisory: a failed read, as from an older remote node, is not retried and
 * leaves them as they were.
 */
export function useDAGListMissedSlots(
  dags: readonly DAGFile[],
  remoteNode: string,
  enabled: boolean
): { missedSlots: ReadonlyMap<string, MissedSlots>; reread: () => void } {
  const client = useClient();
  const visible = usePageVisible();
  const [round, setRound] = useState(0);
  const roundAtRef = useRef(Date.now());
  const reread = useCallback(() => {
    roundAtRef.current = Date.now();
    setRound((current) => current + 1);
  }, []);
  useEffect(() => {
    if (visible && Date.now() - roundAtRef.current >= SHOWN_AGAIN_MS) {
      reread();
    }
  }, [reread, visible]);

  const [state, setState] = useState(() => initialState(remoteNode));
  // One file name can name another workflow on another node.
  if (state.node !== remoteNode) {
    setState(initialState(remoteNode));
  }

  // The read in flight is aborted once the node changes or the list goes,
  // which frees its connection.
  useEffect(() => {
    const reading = state.reading;
    return () => reading?.abort();
  }, [state.reading]);

  useEffect(() => {
    if (!enabled || !visible || state.reading) {
      return;
    }
    const pending = new Map<string, string>();
    for (const dag of dags) {
      const key = `${round}:${dag.suspended}`;
      if (state.readFor.get(dag.fileName) !== key) {
        pending.set(dag.fileName, key);
      }
    }
    const [batch] = readBatches([...pending.keys()]);
    if (!batch) {
      return;
    }
    const started = new Set(batch);
    const reading = new AbortController();
    setState((s) => {
      const readFor = new Map(s.readFor);
      for (const [name, key] of pending) {
        if (started.has(name)) {
          readFor.set(name, key);
        }
      }
      return { ...s, readFor, reading };
    });
    void readMissedSlots(client, remoteNode, batch, reading.signal).then(
      (page) => setState((s) => settle(s, reading, page))
    );
  }, [client, dags, enabled, remoteNode, round, state, visible]);

  return { missedSlots: state.missed, reread };
}

/**
 * The state once the read `reading` settles with page, null when it failed. A
 * read that the state no longer holds, as one of a node left, changes nothing.
 */
function settle(
  state: NodeMissedSlots,
  reading: AbortController,
  page: MissedSlotsPage | null
): NodeMissedSlots {
  if (state.reading !== reading) {
    return state;
  }
  if (!page) {
    return { ...state, reading: null };
  }
  const missed = new Map(state.missed);
  for (const { fileName, missedSlots } of page.dags) {
    if (missedSlots) {
      missed.set(fileName, missedSlots);
    } else {
      missed.delete(fileName);
    }
  }
  return { ...state, missed, reading: null };
}

/** The missed slots of the DAGs of names, or null when the read failed. */
async function readMissedSlots(
  client: Client,
  remoteNode: string,
  names: string[],
  signal: AbortSignal
): Promise<MissedSlotsPage | null> {
  try {
    const { data } = await client.GET('/dag-list-missed-slots', {
      params: { query: { fileName: names, remoteNode } },
      signal,
    });
    return data ?? null;
  } catch {
    return null;
  }
}
