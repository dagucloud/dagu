// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { components } from '@/api/v1/schema';
import { useRequestProject } from '@/contexts/ProjectContext';
import { otherProject } from '../lib/otherProject';

/** Names the project of a run of a project other than the page's. */
function RunProjectLabel({
  dagRun,
}: {
  dagRun: Pick<components['schemas']['DAGRunSummary'], 'project'>;
}) {
  const project = otherProject(dagRun, useRequestProject());
  if (!project) {
    return null;
  }
  return (
    <span className="ml-1.5 rounded border px-1 py-px text-[10px] font-normal text-muted-foreground">
      {project}
    </span>
  );
}

export default RunProjectLabel;
