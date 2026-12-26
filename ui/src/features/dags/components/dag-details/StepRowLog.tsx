// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';
import { Code } from 'lucide-react';
import { components, Stream } from '@/api/v1/schema';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nText } from '@/i18n/I18nText';
import { isActiveNodeStatus } from '@/lib/status-utils';
import { cn } from '@/lib/utils';
import { useDefaultStream } from '../../hooks/useDefaultStream';
import { INLINE_TAIL_LINES, InlineLogViewer } from '../common/InlineLogViewer';

type Props = {
  dagName: string;
  dagRunId: string;
  dagRun: components['schemas']['DAGRunDetails'];
  node: components['schemas']['Node'];
  /** The stream to open with; without it, the one that has content. */
  initialStream?: Stream;
  /** Given the stream that the reader chose, if any. */
  onOpenFullView: (stream?: Stream) => void;
};

/** The log below a row of the steps table. */
export function StepRowLog({
  dagName,
  dagRunId,
  dagRun,
  node,
  initialStream,
  onOpenFullView,
}: Props) {
  const [chosen, setChosen] = useState(initialStream);
  const [following, setFollowing] = useState(true);
  const source = { dagName, dagRunId, stepName: node.step.name, dagRun };
  const live = isActiveNodeStatus(node.status);
  const defaultStream = useDefaultStream(source, {
    enabled: chosen === undefined,
    live,
    held: !following,
    tail: INLINE_TAIL_LINES,
  });
  const stream = chosen ?? defaultStream;
  const streams = [Stream.stdout, Stream.stderr].filter((s) => node[s]);

  return (
    <div className="w-full">
      {/* Header with tabs and expand button */}
      <div className="flex items-center justify-between mb-2">
        {streams.length > 1 ? (
          <div className="flex items-center">
            {streams.map((option) => (
              <button
                key={option}
                onClick={(e) => {
                  e.stopPropagation();
                  setChosen(option);
                }}
                className={cn(
                  'px-3 py-1.5 text-xs font-medium transition-colors border-b-2',
                  stream === option
                    ? 'text-foreground border-primary'
                    : 'text-muted-foreground border-transparent hover:text-foreground'
                )}
              >
                <I18nText text={option} />
              </button>
            ))}
          </div>
        ) : (
          <div className="text-xs font-medium text-muted-foreground">
            <I18nText text={stream} />
          </div>
        )}

        {/* Expand to modal button */}
        <I18nProps>
          <button
            onClick={(e) => {
              e.stopPropagation();
              onOpenFullView(chosen);
            }}
            className="inline-flex items-center gap-1 px-2 py-1 text-xs font-medium text-primary hover:text-primary transition-colors"
            title="Open in full modal"
          >
            <Code className="h-3 w-3" />
            <span>
              <I18nText text={'Full view'} />
            </span>
          </button>
        </I18nProps>
      </div>

      {/* Simple inline log viewer - no controls */}
      <InlineLogViewer
        {...source}
        stream={stream}
        live={live}
        onFollowChange={setFollowing}
      />
    </div>
  );
}
