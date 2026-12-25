// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { CalendarX2 } from 'lucide-react';
import { useState } from 'react';
import { Button } from '@/components/ui/button';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useI18n } from '@/i18n/I18nProvider';
import type { MissedDAG } from '../hooks/useBackfillDAGs';
import { BackfillDAGsDialog } from './BackfillDAGsDialog';

type Props = {
  /** The listed DAGs that missed slots and that the user may run. */
  dags: readonly MissedDAG[];
  /** Called after backfills were started. */
  onStarted: () => void;
};

/** Offers to backfill the DAGs of a list that missed slots, if any. */
export function BackfillDAGsButton({ dags, onStarted }: Props) {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  // The DAGs as they were when the panel opened: a started backfill
  // dismisses its DAG's missed slots, which takes the DAG out of dags.
  const [offered, setOffered] = useState<readonly MissedDAG[] | null>(null);
  return (
    <>
      {dags.length > 0 && (
        <Button type="button" onClick={() => setOffered(dags)}>
          <CalendarX2 className="h-4 w-4" aria-hidden="true" />
          {ts('Backfill missed slots ({count})', { count: dags.length })}
        </Button>
      )}
      {offered && (
        <BackfillDAGsDialog
          dags={offered}
          remoteNode={remoteNode}
          onClose={() => setOffered(null)}
          onStarted={onStarted}
        />
      )}
    </>
  );
}
