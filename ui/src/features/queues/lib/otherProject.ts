// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';

/** The project a request that names none addresses; its name is fixed. */
const DEFAULT_PROJECT = 'default';

/**
 * The project of a run when it is not pageProject, the one the page
 * addresses ('' for the default project), or undefined. While projects are
 * on, a queue defined in config.yaml lists the runs of every project the
 * caller can see.
 */
export function otherProject(
  dagRun: Pick<components['schemas']['DAGRunSummary'], 'namespace'>,
  pageProject: string
): string | undefined {
  const { namespace: project } = dagRun;
  const page = (pageProject || DEFAULT_PROJECT).toLowerCase();
  return project && project.toLowerCase() !== page ? project : undefined;
}
