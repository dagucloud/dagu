// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';

import { components, Stream } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Markdown } from '@/components/ui/markdown';
import {
  formatWorkerSelector,
  workerWait,
} from '@/features/dag-runs/components/common/runtimeConditions';
import { useClock } from '@/hooks/useClock';
import { useI18n } from '@/i18n/I18nProvider';
import { readFailure } from '@/lib/queryErrors';
import { useDefaultStream } from '../../hooks/useDefaultStream';
import { useStepLogTail } from '../../hooks/useStepLogTail';
import { INLINE_TAIL_LINES, InlineLogViewer } from '../common/InlineLogViewer';

type DAGRunDetails = components['schemas']['DAGRunDetails'];
type NodeData = components['schemas']['Node'];

/** The executor of chat.completion, whose stdout is the text of the reply. */
const COMPLETION_EXECUTOR = 'chat';

interface ChatTurnProgressProps {
  dagRun: DAGRunDetails;
  node: NodeData;
  /** The turn started: the step has a log. */
  running: boolean;
}

/** The turn that answers the last message, until its reply is kept. */
export function ChatTurnProgress({
  dagRun,
  node,
  running,
}: ChatTurnProgressProps) {
  const { ts } = useI18n();
  const started = running ? Date.parse(node.startedAt) : NaN;
  const seconds = useClock(1000, (now) =>
    Number.isNaN(started) ? 0 : Math.max(0, Math.floor((now - started) / 1000))
  );
  const wait = running ? undefined : workerWait(dagRun);
  const selector = formatWorkerSelector(wait?.workerSelector);
  let state = ts('Working on the reply');
  if (wait)
    state = selector
      ? ts('Message saved. Waits for a worker with {selector}', { selector })
      : ts('Message saved. Waits for a worker');
  return (
    <div className="space-y-2">
      <div className="flex items-center gap-2.5 text-sm">
        <span
          aria-hidden="true"
          className="h-2 w-2 shrink-0 animate-pulse rounded-full bg-primary motion-reduce:animate-none"
        />
        <span role="status" className="font-semibold">
          {state}
        </span>
        {seconds > 0 && (
          <span className="text-xs tabular-nums text-muted-foreground">
            {seconds} s
          </span>
        )}
      </div>
      {running &&
        (node.step.executorConfig?.type === COMPLETION_EXECUTOR ? (
          <StreamedReply dagRun={dagRun} stepName={node.step.name} />
        ) : (
          <TurnLog dagRun={dagRun} stepName={node.step.name} />
        ))}
    </div>
  );
}

interface TurnOutputProps {
  dagRun: DAGRunDetails;
  stepName: string;
}

/** The reply of a chat.completion turn as the model writes it. */
function StreamedReply({ dagRun, stepName }: TurnOutputProps) {
  const {
    data,
    error: readError,
    retry,
  } = useStepLogTail(
    {
      dagName: dagRun.name,
      dagRunId: dagRun.dagRunId,
      stepName,
      dagRun,
    },
    { stream: Stream.stdout, tail: INLINE_TAIL_LINES, live: true }
  );
  const error = readFailure(readError);
  return (
    <>
      {data?.content && (
        <Markdown content={data.content} className="text-base" imagesAsLinks />
      )}
      {!!error && <InlineLoadError error={error} onRetry={retry} />}
    </>
  );
}

/** What an agent does in its turn. The log is read only while it is open. */
function TurnLog({ dagRun, stepName }: TurnOutputProps) {
  const { ts } = useI18n();
  const [open, setOpen] = useState(true);
  const [following, setFollowing] = useState(true);
  const source = {
    dagName: dagRun.name,
    dagRunId: dagRun.dagRunId,
    stepName,
    dagRun,
  };
  const stream = useDefaultStream(source, {
    enabled: open,
    live: true,
    held: !following,
    tail: INLINE_TAIL_LINES,
  });
  return (
    <details
      open={open}
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary className="cursor-pointer text-xs text-muted-foreground">
        {ts('Log')}
      </summary>
      {open && (
        <div className="mt-2">
          <InlineLogViewer
            {...source}
            stream={stream}
            live
            compact
            onFollowChange={setFollowing}
          />
        </div>
      )}
    </details>
  );
}
