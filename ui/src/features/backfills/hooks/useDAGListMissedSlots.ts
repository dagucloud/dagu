// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useRef, useState } from 'react';
import type { components } from '@/api/v1/schema';
import { readBatches } from '@/features/dags/hooks/useDAGListActivity';
import { useClient } from '@/hooks/api';
import { usePageVisible } from '@/hooks/usePageVisible';

type DAGFile = components['schemas']['DAGFile'];
type MissedSlots = components['schemas']['MissedSlots'];

/** The least time between two reads that showing the tab again starts. */
const SHOWN_AGAIN_MS = 60_000;

const NONE: ReadonlyMap<string, MissedSlots> = new Map();

/**
 * The slots that the DAGs of a list missed, by file name. They change only
 * when a suspension, a pause, or an outage ends, or someone dismisses them, so
 * each DAG is read as it is listed and again when its suspension changes.
 * `reread` reads them all again, and so does showing the tab again. Nothing is
 * polled, and nothing is read while `enabled` is false or the tab is hidden.
 * The markers are advisory: a failed read, as from an older remote node, is
 * not retried and leaves them as they were.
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

  // One file name can name another workflow on another node.
  const [read, setRead] = useState({ node: remoteNode, missed: NONE });
  // The round and the suspension that each DAG was last read for.
  const readForRef = useRef(new Map<string, string>());
  // Declared before the reads, so that the reads of a node find its signal.
  const abortRef = useRef<AbortController | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    abortRef.current = controller;
    return () => {
      controller.abort();
      readForRef.current = new Map();
    };
  }, [remoteNode]);

  useEffect(() => {
    const signal = abortRef.current?.signal;
    if (!enabled || !visible || !signal) {
      return;
    }
    const before = readForRef.current;
    const wanted = new Map(
      dags.map((dag) => [dag.fileName, `${round}:${dag.suspended}`])
    );
    readForRef.current = wanted;
    const names = [...wanted.keys()].filter(
      (name) => before.get(name) !== wanted.get(name)
    );
    void (async () => {
      // One request at a time leaves the rest of the page its connections.
      for (const batch of readBatches(names)) {
        const found = await readMissedSlots(client, remoteNode, batch, signal);
        if (signal.aborted) {
          return;
        }
        if (!found) {
          continue;
        }
        // A DAG read again meanwhile waits for the later read.
        const current = batch.filter(
          (name) => readForRef.current.get(name) === wanted.get(name)
        );
        setRead((previous) => {
          const missed = new Map(
            previous.node === remoteNode ? previous.missed : NONE
          );
          for (const name of current) {
            const slots = found.get(name);
            if (slots) {
              missed.set(name, slots);
            } else {
              missed.delete(name);
            }
          }
          return { node: remoteNode, missed };
        });
      }
    })();
  }, [client, dags, enabled, remoteNode, round, visible]);

  return {
    missedSlots: read.node === remoteNode ? read.missed : NONE,
    reread,
  };
}

/** The DAGs of names that missed slots, or null when the read failed. */
async function readMissedSlots(
  client: ReturnType<typeof useClient>,
  remoteNode: string,
  names: string[],
  signal: AbortSignal
): Promise<Map<string, MissedSlots> | null> {
  try {
    const { data } = await client.GET('/dag-list-missed-slots', {
      params: { query: { fileName: names, remoteNode } },
      signal,
    });
    return data
      ? new Map(data.dags.map((entry) => [entry.fileName, entry.missedSlots]))
      : null;
  } catch {
    return null;
  }
}
