// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { AlertTriangle } from 'lucide-react';
import { useState } from 'react';
import { Link } from 'react-router-dom';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { useI18n } from '@/i18n/I18nProvider';
import {
  canStart,
  type DAGBackfillState,
  type MissedDAG,
  useBackfillDAGs,
} from '../hooks/useBackfillDAGs';
import { backfillPath } from '../lib/backfillLinks';
import { missedSlotsMessage } from '../lib/missedSlots';

type Props = {
  /** The DAGs to offer, which must keep their identity while it is open. */
  dags: readonly MissedDAG[];
  remoteNode: string;
  onClose: () => void;
  /** Called once a start tried every DAG it chose. */
  onStarted: () => void;
};

/**
 * Plans a backfill of the missed slots of many DAGs, and starts one for each
 * DAG kept selected. It stays open after a start, to tell what became of
 * each DAG, and cannot be closed during one.
 */
export function BackfillDAGsDialog({
  dags,
  remoteNode,
  onClose,
  onStarted,
}: Props) {
  const { ts } = useI18n();
  const { stateOf, starting, start } = useBackfillDAGs(dags, remoteNode);
  const [excluded, setExcluded] = useState<ReadonlySet<string>>(new Set());

  const kept = dags.filter((dag) => !excluded.has(dag.fileName));
  // A DAG without a plan or a failure is still being planned.
  const planning = kept.some(({ fileName }) => {
    const { plan, failure } = stateOf(fileName);
    return !plan && !failure;
  });
  const chosen = kept.filter(({ fileName }) => canStart(stateOf(fileName)));
  const runs = chosen.reduce(
    (sum, { fileName }) => sum + (stateOf(fileName).plan?.runs ?? 0),
    0
  );
  // A warning that every plan gives, as of a scheduler that is not running, is
  // told once.
  const plans = dags.flatMap(({ fileName }) => stateOf(fileName).plan ?? []);
  const shared =
    plans.length > 1
      ? plans[0]!.warnings.filter((warning) =>
          plans.every((plan) => plan.warnings.includes(warning))
        )
      : [];
  const started = dags.some(({ fileName }) => stateOf(fileName).backfill);
  // A DAG whose backfill started stays selected.
  const selectable = dags.filter(({ fileName }) => !stateOf(fileName).backfill);
  const selected = selectable.filter(
    ({ fileName }) => !excluded.has(fileName)
  ).length;

  const keep = (fileNames: string[], checked: boolean) =>
    setExcluded((current) => {
      const next = new Set(current);
      for (const fileName of fileNames) {
        if (checked) {
          next.delete(fileName);
        } else {
          next.add(fileName);
        }
      }
      return next;
    });

  const startChosen = async () => {
    if (await start(new Set(chosen.map((dag) => dag.fileName)))) {
      onStarted();
    }
  };

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !starting) onClose();
      }}
    >
      <DialogContent className="max-h-[90dvh] grid-rows-[auto_minmax(0,1fr)_auto] sm:max-w-[600px]">
        <DialogHeader>
          <DialogTitle>{ts('Backfill missed slots')}</DialogTitle>
          <DialogDescription>
            {ts(
              'Starts one backfill for each selected workflow. It runs the slots without a run between the first and last missed slot, oldest first and one at a time, and stops after a failed slot.'
            )}
          </DialogDescription>
        </DialogHeader>

        <div className="-mx-1 flex min-h-0 flex-col gap-2 overflow-y-auto px-1 text-sm">
          {dags.length > 1 && (
            <label className="flex cursor-pointer items-center gap-2 self-start font-medium">
              <Checkbox
                checked={
                  selected === selectable.length
                    ? true
                    : selected > 0 && 'indeterminate'
                }
                disabled={starting || selectable.length === 0}
                onCheckedChange={(checked) =>
                  keep(
                    selectable.map((dag) => dag.fileName),
                    checked === true
                  )
                }
              />
              {ts('All workflows')}
            </label>
          )}
          <ul className="flex flex-col divide-y rounded-md border">
            {dags.map((dag) => {
              const state = stateOf(dag.fileName);
              return (
                <li key={dag.fileName} className="flex gap-2 px-3 py-2">
                  <Checkbox
                    className="mt-0.5"
                    aria-label={dag.name}
                    checked={!excluded.has(dag.fileName)}
                    disabled={starting || !!state.backfill}
                    onCheckedChange={(checked) =>
                      keep([dag.fileName], checked === true)
                    }
                  />
                  <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                    <div className="flex items-baseline justify-between gap-3">
                      <span className="min-w-0 break-words font-medium">
                        {dag.name}
                      </span>
                      <span className="shrink-0 text-xs tabular-nums">
                        <DAGOutcome state={state} remoteNode={remoteNode} />
                      </span>
                    </div>
                    <span className="text-xs text-muted-foreground">
                      {missedSlotsMessage(dag.missed, ts)}
                    </span>
                    <DAGMessages state={state} shared={shared} />
                  </div>
                </li>
              );
            })}
          </ul>
          <Warnings warnings={shared} />
        </div>

        <DialogFooter>
          <Button
            variant="ghost"
            size="sm"
            disabled={starting}
            onClick={onClose}
          >
            {started ? ts('Close') : ts('Cancel')}
          </Button>
          <Button
            variant="primary"
            size="sm"
            disabled={planning || starting || runs === 0}
            onClick={() => void startChosen()}
          >
            {planning || runs === 0
              ? ts('Start')
              : runs === 1
                ? ts('Start 1 run')
                : ts('Start {count} runs', { count: runs })}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** What a start would run for the DAG, or the backfill it started. */
function DAGOutcome({
  state: { plan, failure, starting, backfill, existing },
  remoteNode,
}: {
  state: DAGBackfillState;
  remoteNode: string;
}) {
  const { ts } = useI18n();
  if (backfill) {
    return (
      <Link
        to={backfillPath(backfill.id, remoteNode)}
        className="text-primary hover:underline"
      >
        {existing ? ts('Backfill already running') : ts('Backfill started')}
      </Link>
    );
  }
  if (starting) return ts('Starting…');
  if (!plan) return failure ? null : ts('Planning…');
  if (plan.runs === 0) return ts('Nothing to run');
  return plan.runs === 1
    ? ts('Runs 1 slot')
    : ts('Runs {count} slots', { count: plan.runs });
}

/** Why the DAG did not start, or what its plan warns of. */
function DAGMessages({
  state: { plan, stale, failure, backfill },
  shared,
}: {
  state: DAGBackfillState;
  /** The warnings told once for every DAG. */
  shared: readonly string[];
}) {
  const { ts } = useI18n();
  if (backfill) return null;
  return (
    <>
      <Warnings
        warnings={(plan?.warnings ?? []).filter((w) => !shared.includes(w))}
      />
      {stale && (
        <span
          role="status"
          className="text-xs"
          style={{ color: 'var(--status-warning)' }}
        >
          {ts('The plan changed. Review it and start again.')}
        </span>
      )}
      {failure && (
        <span role="alert" className="text-xs text-destructive">
          {failure.reason ??
            (failure.request === 'plan'
              ? ts('Failed to plan the backfill')
              : ts('Failed to start the backfill'))}
        </span>
      )}
    </>
  );
}

function Warnings({ warnings }: { warnings: readonly string[] }) {
  return warnings.map((warning) => (
    <span
      key={warning}
      className="flex items-start gap-1.5 text-xs text-muted-foreground"
    >
      <AlertTriangle
        className="mt-0.5 h-3.5 w-3.5 shrink-0"
        style={{ color: 'var(--status-warning)' }}
        aria-hidden="true"
      />
      {warning}
    </span>
  ));
}
