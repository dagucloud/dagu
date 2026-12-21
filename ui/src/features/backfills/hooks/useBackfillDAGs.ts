// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useRef, useState } from 'react';
import type { components } from '@/api/v1/schema';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import type { Backfill } from '../lib/backfillState';
import { messageOf } from '../lib/errors';
import { useDismissMissedSlotsOnStart } from './useMissedSlotsNotice';

type BackfillPlan = components['schemas']['BackfillPlan'];
type SubmitResponse = components['schemas']['BackfillSubmitResponse'];
type Client = ReturnType<typeof useClient>;

/** A DAG of a list that missed slots. */
export interface MissedDAG {
  fileName: string;
  name: string;
  missed: components['schemas']['MissedSlots'];
}

/** What the panel keeps of a plan, which itself carries every slot. */
interface PlanSummary {
  runs: number;
  revision: string;
  warnings: readonly string[];
}

/** What came of planning and starting the backfill of one DAG. */
export interface DAGBackfillState {
  /** The plan last shown, or null until there is one. */
  plan: PlanSummary | null;
  /** The plan changed since it was shown, so the start was refused. */
  stale?: boolean;
  error?: string;
  starting?: boolean;
  /** The backfill that started, or the open one with the same options. */
  backfill?: Backfill;
}

const UNPLANNED: DAGBackfillState = { plan: null };

const summaryOf = (plan: BackfillPlan): PlanSummary => ({
  runs: plan.runCounts.none,
  revision: plan.revision,
  warnings: plan.warnings ?? [],
});

/** Whether a start would queue runs for the DAG. */
export const canStart = ({ plan, backfill }: DAGBackfillState): boolean =>
  !backfill && (plan?.runs ?? 0) > 0;

/**
 * Plans a backfill of the missed slots of each DAG of dags, and starts those
 * of the DAGs that `start` names. A backfill belongs to one DAG, so each DAG
 * gets its own, with the default options: the slots without a run, one at a
 * time. The requests go one after another, since a plan reads the DAG's run
 * history. A DAG that fails, or whose plan changed since it was shown, starts
 * nothing and leaves the others as they are. A backfill that starts dismisses
 * its DAG's missed slots, as one started from their notice does.
 *
 * dags must keep its identity: a new array plans again.
 */
export function useBackfillDAGs(
  dags: readonly MissedDAG[],
  remoteNode: string
): {
  stateOf: (fileName: string) => DAGBackfillState;
  starting: boolean;
  /** Resolves once every DAG was tried. */
  start: (fileNames: ReadonlySet<string>) => Promise<void>;
} {
  const { ts } = useI18n();
  const client = useClient();
  const dismissMissedSlots = useDismissMissedSlotsOnStart(remoteNode);
  const [states, setStates] = useState<ReadonlyMap<string, DAGBackfillState>>(
    new Map()
  );
  const [starting, setStarting] = useState(false);
  const stateOf = useCallback(
    (fileName: string) => states.get(fileName) ?? UNPLANNED,
    [states]
  );
  const update = useCallback(
    (fileName: string, state: DAGBackfillState) =>
      setStates((current) => new Map(current).set(fileName, state)),
    []
  );

  useEffect(() => {
    const planning = new AbortController();
    void (async () => {
      for (const dag of dags) {
        const state = await planBackfill(
          client,
          dag,
          remoteNode,
          planning.signal
        );
        if (planning.signal.aborted) return;
        update(
          dag.fileName,
          state ?? { plan: null, error: ts('Failed to plan the backfill') }
        );
      }
    })();
    return () => planning.abort();
  }, [client, dags, remoteNode, ts, update]);

  // Leaving the page starts no further backfill.
  const left = useRef(false);
  useEffect(() => {
    left.current = false;
    return () => {
      left.current = true;
    };
  }, []);

  const start = async (fileNames: ReadonlySet<string>) => {
    setStarting(true);
    for (const dag of dags) {
      if (left.current) return;
      const { fileName } = dag;
      const { plan } = stateOf(fileName);
      if (!plan || !fileNames.has(fileName) || !canStart(stateOf(fileName))) {
        continue;
      }
      update(fileName, { plan, starting: true });
      const state = await startBackfill(client, dag, remoteNode, plan);
      if (state?.backfill) {
        await dismissMissedSlots(fileName);
      }
      update(
        fileName,
        state ?? { plan, error: ts('Failed to start the backfill') }
      );
    }
    setStarting(false);
  };

  return { stateOf, starting, start };
}

const rangeOf = ({ missed }: MissedDAG) => ({
  from: missed.first,
  to: missed.last,
});

/** The state of a DAG once planned, or null for a failure without a reason. */
async function planBackfill(
  client: Client,
  dag: MissedDAG,
  remoteNode: string,
  signal: AbortSignal
): Promise<DAGBackfillState | null> {
  try {
    const { data, error } = await client.POST('/dags/{fileName}/backfills', {
      params: { path: { fileName: dag.fileName }, query: { remoteNode } },
      body: { ...rangeOf(dag), dryRun: true },
      signal,
    });
    if (data) {
      return { plan: summaryOf(data.plan) };
    }
    return failed(null, error);
  } catch (error) {
    return failed(null, error);
  }
}

/** The state of a DAG once started, or null for a failure without a reason. */
async function startBackfill(
  client: Client,
  dag: MissedDAG,
  remoteNode: string,
  plan: PlanSummary
): Promise<DAGBackfillState | null> {
  try {
    const { data, error, response } = await client.POST(
      '/dags/{fileName}/backfills',
      {
        params: { path: { fileName: dag.fileName }, query: { remoteNode } },
        body: { ...rangeOf(dag), dryRun: false, revision: plan.revision },
      }
    );
    if (data?.backfill) {
      return { plan, backfill: data.backfill };
    }
    if (response.status === 409 && error && 'plan' in error) {
      return { plan: summaryOf((error as SubmitResponse).plan), stale: true };
    }
    return failed(plan, error);
  } catch (error) {
    return failed(plan, error);
  }
}

function failed(
  plan: PlanSummary | null,
  error: unknown
): DAGBackfillState | null {
  const message = messageOf(error, '');
  return message ? { plan, error: message } : null;
}
