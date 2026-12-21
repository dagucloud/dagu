// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components } from '@/api/v1/schema';
import fetchJson from '@/lib/fetchJson';
import { NAMESPACE_PARAM } from '@/lib/project';

export type DAGRunDetails = components['schemas']['DAGRunDetails'];

export type DAGRunDetailsRequestTarget = {
  remoteNode: string;
  /** The project of the run while projects are on. */
  project?: string;
  name: string;
  dagRunId: string;
  parentName?: string;
  parentDAGRunId?: string;
  subDAGRunId?: string;
};

type DAGRunDetailsResponse = {
  dagRunDetails: DAGRunDetails;
};

export function matchesRequestedDAGRunDetails(
  details: DAGRunDetails | null | undefined,
  requestedDagRunId: string,
  requestedName?: string
): boolean {
  if (!details) {
    return false;
  }
  if (requestedName && details.name !== requestedName) {
    return false;
  }
  return (
    requestedDagRunId === 'latest' || details.dagRunId === requestedDagRunId
  );
}

function buildQueryString(remoteNode: string, project?: string): string {
  const query = new URLSearchParams({ remoteNode });
  if (project) query.set(NAMESPACE_PARAM, project);
  return query.toString();
}

export function buildDAGRunDetailsPath(
  target: DAGRunDetailsRequestTarget
): string {
  const query = buildQueryString(target.remoteNode, target.project);

  if (target.subDAGRunId && target.parentDAGRunId && target.parentName) {
    return `/dag-runs/${encodeURIComponent(target.parentName)}/${encodeURIComponent(target.parentDAGRunId)}/sub-dag-runs/${encodeURIComponent(target.subDAGRunId)}?${query}`;
  }

  return `/dag-runs/${encodeURIComponent(target.name)}/${encodeURIComponent(target.dagRunId)}?${query}`;
}

export async function fetchDAGRunDetails(
  target: DAGRunDetailsRequestTarget,
  init?: RequestInit
): Promise<DAGRunDetails> {
  const response = await fetchJson<DAGRunDetailsResponse>(
    buildDAGRunDetailsPath(target),
    init
  );
  return response.dagRunDetails;
}
