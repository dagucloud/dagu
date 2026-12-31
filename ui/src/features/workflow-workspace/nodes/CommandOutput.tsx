// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState, type ReactNode } from 'react';
import { ToggleButton, ToggleGroup } from '@/components/ui/toggle-group';
import { isRunActive } from '@/features/visual-editor/run/stepRunInfo';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { hasNodeRuns, stepsWithLog } from '../data/runFacts';
import type { ApiDAGRunDetails, ApiNode } from '../data/types';
import type { StepRunTarget } from '../step/StepRunView';
import { NodeOutput } from './NodeOutput';
import { holdOnUse, useShownStep } from './shownStep';
import { StepPicker } from './StepPicker';
import { StepTail } from './StepTail';

type View = 'output' | 'log';

/**
 * The log of a run, or the output of one of its steps. A run with nodes opens
 * on the output, since its log has none of what ran on the hosts, and any
 * other run on the log.
 */
export function RunCommandOutput({
  details,
  children,
}: {
  details: ApiDAGRunDetails;
  /** The scheduler log. */
  children: ReactNode;
}) {
  const { ts } = useI18n();
  const [chosen, setChosen] = useState<View>();
  const view = chosen ?? (hasNodeRuns(details) ? 'output' : 'log');
  const steps = stepsWithLog(details);
  const { step, pick, hold } = useShownStep(steps);
  return (
    <OutputOrLog
      view={view}
      onViewChange={setChosen}
      logLabel={ts('Scheduler log')}
      log={children}
      picker={step && <StepPicker steps={steps} step={step} onPick={pick} />}
      outputKey={step?.step.name}
      // The first step with nodes can start while the reader is in the log.
      onUse={() => {
        setChosen(view);
        if (view === 'output') hold();
      }}
      output={
        !step ? (
          <p className="text-xs text-muted-foreground">
            {ts(
              isRunActive(details)
                ? 'Waiting for execution...'
                : 'No output recorded.'
            )}
          </p>
        ) : step.nodeRuns ? (
          <NodeOutput details={details} step={step} />
        ) : (
          <StepTail details={details} step={step} />
        )
      }
    />
  );
}

/**
 * The output of the hosts of a step with nodes, or the step's own log, which
 * sums them up. A link that names a stream opens the log.
 */
export function StepCommandOutput({
  details,
  step,
  stream,
  children,
}: {
  details: ApiDAGRunDetails;
  step: ApiNode;
  /** The stream that the link to the step names. */
  stream: StepRunTarget['stream'];
  /** The log of the step. */
  children: ReactNode;
}) {
  const { ts } = useI18n();
  const [view, setView] = useState<View>(stream ? 'log' : 'output');
  const [linked, setLinked] = useState(stream);
  if (linked !== stream) {
    setLinked(stream);
    setView(stream ? 'log' : 'output');
  }
  return (
    <OutputOrLog
      view={view}
      onViewChange={setView}
      logLabel={ts('Step summary')}
      log={children}
      output={<NodeOutput details={details} step={step} />}
      className="px-3 pt-1.5"
    />
  );
}

/** Shows the output or the log, with the switch between them. */
function OutputOrLog({
  view,
  onViewChange,
  output,
  outputKey,
  picker,
  log,
  logLabel,
  onUse,
  className,
}: {
  view: View;
  onViewChange(view: View): void;
  output: ReactNode;
  /** A new key starts the output at its top. */
  outputKey?: string;
  /** Chooses what the output shows. */
  picker?: ReactNode;
  log: ReactNode;
  logLabel: string;
  /** Called when the reader scrolls or uses what shows. */
  onUse?(): void;
  /** The inset of the switch and of the output. The log has its own. */
  className?: string;
}) {
  const { ts } = useI18n();
  const use = onUse && holdOnUse(onUse);
  return (
    <section className="flex h-full min-h-0 flex-col">
      <div
        className={cn(
          'flex shrink-0 flex-wrap items-center gap-2 pb-1',
          className
        )}
      >
        <ToggleGroup aria-label={ts('Log')} className="p-0.5">
          <ToggleButton
            value="output"
            groupValue={view}
            onClick={() => onViewChange('output')}
            className="h-6 whitespace-nowrap px-2"
          >
            {ts('Command output')}
          </ToggleButton>
          <ToggleButton
            value="log"
            groupValue={view}
            onClick={() => onViewChange('log')}
            className="h-6 whitespace-nowrap px-2"
          >
            {logLabel}
          </ToggleButton>
        </ToggleGroup>
        {view === 'output' && picker}
      </div>
      {view === 'output' ? (
        <div
          key={outputKey}
          className={cn('min-h-0 flex-1 overflow-auto pb-2', className)}
          {...use}
        >
          {output}
        </div>
      ) : (
        <div className="min-h-0 flex-1" {...use}>
          {log}
        </div>
      )}
    </section>
  );
}
