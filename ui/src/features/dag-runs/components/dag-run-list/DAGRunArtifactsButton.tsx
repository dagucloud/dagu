// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Archive } from 'lucide-react';
import { components } from '@/api/v1/schema';
import { useI18n } from '@/i18n/I18nProvider';
import { DAGRunDockLink } from './DAGRunDockLink';

type DAGRunSummary = components['schemas']['DAGRunSummary'];

type Props = {
  dagRun: DAGRunSummary;
};

export function DAGRunArtifactsButton({
  dagRun,
}: Props): React.ReactElement | null {
  const { ts } = useI18n();

  if (!dagRun.artifactsAvailable) {
    return null;
  }

  return (
    <DAGRunDockLink
      dagRun={dagRun}
      dock="artifacts"
      icon={Archive}
      tooltip={ts('View artifacts')}
      label={ts('View artifacts for {name} {runId}', {
        name: dagRun.name,
        runId: dagRun.dagRunId,
      })}
    />
  );
}
