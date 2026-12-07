// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';

/**
 * The project that the page addresses: it names none, which means the default
 * project, whose name is fixed.
 */
const DEFAULT_PROJECT = 'default';

/**
 * The project of a run when it is not the one the page addresses, or
 * undefined. While projects are on, a queue defined in config.yaml lists the
 * runs of every project the caller can see.
 */
export function otherProject(
  dagRun: Pick<components['schemas']['DAGRunSummary'], 'project'>
): string | undefined {
  const { project } = dagRun;
  return project && project.toLowerCase() !== DEFAULT_PROJECT
    ? project
    : undefined;
}
