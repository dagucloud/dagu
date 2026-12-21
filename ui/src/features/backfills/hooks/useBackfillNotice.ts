// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useMemo } from 'react';
import { useHref, useNavigate } from 'react-router-dom';
import { useSWRConfig } from 'swr';
import { useErrorModal } from '@/components/ui/error-modal';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useClient } from '@/hooks/api';
import { BackfillSlotState, BackfillStatus } from '@/api/v1/schema';
import type { WorkspaceNotice } from '@/features/dags/components/dag-editor/hostTypes';
import { useI18n } from '@/i18n/I18nProvider';
import {
  type Backfill,
  isOpenBackfill,
  slotsDone,
  slotsIn,
} from '../lib/backfillState';
import { backfillPath } from '../lib/backfillLinks';
import { useLiveBackfill } from './useBackfill';

type DAGCache = {
  latestBackfill?: { id: string };
  dags?: { backfill?: { id: string } }[];
};

/** Dismiss a failure for everyone and refresh both views of the DAG. */
export function useDismissBackfill(remoteNode: string) {
  const client = useClient();
  const namespace = useRequestNamespace();
  const { mutate } = useSWRConfig();
  const { showError } = useErrorModal();
  const { ts } = useI18n();

  return useCallback(
    async (backfillId: string): Promise<boolean> => {
      try {
        const { error, response } = await client.POST(
          '/backfills/{backfillId}/dismissal',
          { params: { path: { backfillId }, query: { remoteNode } } }
        );
        if (error || response.status !== 204) {
          throw new Error(
            error?.message || ts('The backfill notice was not dismissed.')
          );
        }
      } catch (error) {
        showError(
          error instanceof Error ? error.message : String(error),
          ts('Please try again or check the server connection.')
        );
        return false;
      }

      void mutate<DAGCache | undefined>(
        (key: unknown) => {
          if (!Array.isArray(key)) return false;
          const [, path, init] = key;
          const query = init?.params?.query;
          return (
            (path === '/dags/{fileName}' || path === '/dags') &&
            query?.remoteNode === remoteNode &&
            (query?.namespace ?? '') === namespace
          );
        },
        (data) => {
          if (data?.latestBackfill?.id === backfillId) {
            return { ...data, latestBackfill: undefined };
          }
          if (!data?.dags) return data;
          return {
            ...data,
            dags: data.dags.map((dag) =>
              dag.backfill?.id === backfillId
                ? { ...dag, backfill: undefined }
                : dag
            ),
          };
        },
        { revalidate: true }
      );
      return true;
    },
    [client, mutate, namespace, remoteNode, showError, ts]
  );
}

/**
 * The notice of a DAG's latest backfill: one that runs, with its progress,
 * or one that ended failed while a slot it failed has not succeeded since.
 * An open backfill follows its live feed while the tab is visible. A
 * dismissal lasts until the backfill reopens.
 */
export function useBackfillNotice(
  latest: Backfill | undefined,
  remoteNode: string,
  canBackfill: boolean
): WorkspaceNotice | null {
  const { ts } = useI18n();
  const navigate = useNavigate();
  const backfill = useLiveBackfill(latest, remoteNode);
  const path = backfill ? backfillPath(backfill.id, remoteNode) : '/';
  // A new tab opens the page under the app's base path.
  const href = useHref(path);
  const dismissBackfill = useDismissBackfill(remoteNode);

  return useMemo(() => {
    if (!backfill) return null;
    const action = {
      label: ts('Open backfill'),
      run: (click?: { metaKey: boolean; ctrlKey: boolean }) =>
        click?.metaKey || click?.ctrlKey
          ? window.open(href, '_blank', 'noopener')
          : navigate(path),
    };
    if (isOpenBackfill(backfill)) {
      const failed = slotsIn(backfill, BackfillSlotState.failed);
      const values = {
        done: slotsDone(backfill),
        total: backfill.slotCount,
        failed,
      };
      return {
        id: 'backfill',
        tone: 'info',
        message:
          failed > 0
            ? ts(
                'Backfill running: {done} of {total} slots done, {failed} failed',
                values
              )
            : ts('Backfill running: {done} of {total} slots done', values),
        action,
        priority: BACKFILL_NOTICE_PRIORITY,
      };
    }
    if (backfill.status !== BackfillStatus.failed) return null;
    return {
      id: `backfill:${backfill.id}`,
      tone: 'warning',
      message: ts('Backfill failed: {failed} slots did not succeed', {
        failed:
          slotsIn(backfill, BackfillSlotState.failed) +
          slotsIn(backfill, BackfillSlotState.not_run),
      }),
      action,
      dismissible: canBackfill,
      dismiss: canBackfill ? () => dismissBackfill(backfill.id) : undefined,
      priority: BACKFILL_NOTICE_PRIORITY,
    };
  }, [backfill, canBackfill, dismissBackfill, navigate, path, href, ts]);
}

/** Below the notices of the selected run, above the monitoring offer. */
const BACKFILL_NOTICE_PRIORITY = 20;
