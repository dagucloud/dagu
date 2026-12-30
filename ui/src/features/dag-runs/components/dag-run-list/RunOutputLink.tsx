// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Terminal } from 'lucide-react';
import type { components } from '@/api/v1/schema';
import { PeekLink } from '@/features/peek/PeekLink';
import { useI18n } from '@/i18n/I18nProvider';

export function RunOutputLink({
  dagRun,
}: {
  dagRun: components['schemas']['DAGRunSummary'];
}) {
  const { ts } = useI18n();
  return (
    <PeekLink
      peek={{ dag: dagRun.name, run: dagRun.dagRunId, dock: 'log' }}
      title={ts('Command output')}
      aria-label={ts('Command output for {name} {runId}', {
        name: dagRun.name,
        runId: dagRun.dagRunId,
      })}
      className="inline-flex size-7 shrink-0 items-center justify-center rounded-md border text-muted-foreground hover:bg-muted hover:text-foreground"
      onClick={(event) => event.stopPropagation()}
    >
      <Terminal className="size-4" aria-hidden />
    </PeekLink>
  );
}
