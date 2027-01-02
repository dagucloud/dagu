// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { LucideIcon } from 'lucide-react';
import type { components } from '@/api/v1/schema';
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip';
import { PeekLink } from '@/features/peek/PeekLink';
import type { PeekTarget } from '@/features/peek/peekParams';

type Props = {
  dagRun: components['schemas']['DAGRunSummary'];
  /** The tab of the run that the link opens. */
  dock: PeekTarget['dock'];
  icon: LucideIcon;
  tooltip: string;
  /** The accessible name, which tells the runs of a list apart. */
  label: string;
};

/** An icon link in the row of a run that opens one tab of the run. */
export function DAGRunDockLink({
  dagRun,
  dock,
  icon: Icon,
  tooltip,
  label,
}: Props): React.ReactElement {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <PeekLink
          peek={{ dag: dagRun.name, run: dagRun.dagRunId, dock }}
          aria-label={label}
          className="inline-flex size-7 shrink-0 items-center justify-center rounded-md border border-border bg-background/80 text-muted-foreground shadow-sm transition-colors hover:border-primary/40 hover:bg-primary/10 hover:text-primary focus:outline-none focus:ring-2 focus:ring-primary/40 desktop:size-6 desktop:border-transparent desktop:bg-transparent desktop:shadow-none"
          onClick={(event) => event.stopPropagation()}
        >
          <Icon className="h-4 w-4" />
        </PeekLink>
      </TooltipTrigger>
      <TooltipContent>{tooltip}</TooltipContent>
    </Tooltip>
  );
}
