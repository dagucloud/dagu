// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useState } from 'react';
import type { components } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useClient } from '@/hooks/api';
import { isSubDAGRun } from '../../hooks/useStepLogQuery';

export type SettableOutput = components['schemas']['StepSettableOutput'];

type SettableOutputs = {
  state: 'loading' | 'loaded' | 'failed';
  outputs: SettableOutput[];
};

const LOADING: SettableOutputs = { state: 'loading', outputs: [] };

/**
 * Loads the outputs that can be set by hand for a step of a run, once per
 * mount, so that a refresh of the run never changes a form that is open. No
 * request is sent for a step whose outputs no other step can read.
 */
export function useSettableOutputs(
  dagRun: components['schemas']['DAGRunDetails'],
  step: components['schemas']['Step']
): SettableOutputs & { reload: () => void } {
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [target] = useState({
    name: dagRun.name,
    dagRunId: dagRun.dagRunId,
    root: isSubDAGRun(dagRun)
      ? { name: dagRun.rootDAGRunName, dagRunId: dagRun.rootDAGRunId }
      : undefined,
    stepName: step.name,
  });
  const [attempt, setAttempt] = useState(0);
  const readable = !!(step.id || step.output);
  const [result, setResult] = useState<SettableOutputs>(
    readable ? LOADING : { state: 'loaded', outputs: [] }
  );

  useEffect(() => {
    if (!readable) return;
    let current = true;
    const { root, name, dagRunId, stepName } = target;
    const query = { remoteNode };
    const load = async () => {
      try {
        const { data } = root
          ? await client.GET(
              '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/settable-outputs',
              {
                params: {
                  path: { ...root, subDAGRunId: dagRunId, stepName },
                  query,
                },
              }
            )
          : await client.GET(
              '/dag-runs/{name}/{dagRunId}/steps/{stepName}/settable-outputs',
              { params: { path: { name, dagRunId, stepName }, query } }
            );
        return data?.outputs;
      } catch {
        return undefined;
      }
    };
    void load().then((outputs) => {
      if (!current) return;
      setResult(
        outputs
          ? { state: 'loaded', outputs }
          : { state: 'failed', outputs: [] }
      );
    });
    return () => {
      current = false;
    };
  }, [attempt, client, readable, remoteNode, target]);

  const reload = useCallback(() => {
    setResult(LOADING);
    setAttempt((n) => n + 1);
  }, []);
  return { ...result, reload };
}
