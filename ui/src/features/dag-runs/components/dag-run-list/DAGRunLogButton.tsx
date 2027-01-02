// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Terminal } from 'lucide-react';
import type { components } from '@/api/v1/schema';
import { useI18n } from '@/i18n/I18nProvider';
import { DAGRunDockLink } from './DAGRunDockLink';

type Props = {
  dagRun: components['schemas']['DAGRunSummary'];
};

/** Opens the Log tab of a run: its scheduler log or its command output. */
export function DAGRunLogButton({ dagRun }: Props): React.ReactElement {
  const { ts } = useI18n();
  return (
    <DAGRunDockLink
      dagRun={dagRun}
      dock="log"
      icon={Terminal}
      tooltip={ts('View logs')}
      label={ts('View logs for {name} {runId}', {
        name: dagRun.name,
        runId: dagRun.dagRunId,
      })}
    />
  );
}
