// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components } from '../api/v1/schema';
import { buildSSEEndpoint, SSEState, useSSE } from './useSSE';

type ServiceDAGsResponse = components['schemas']['ServiceDAGsResponse'];

export function useServiceDAGsSSE(
  enabled: boolean = true
): SSEState<ServiceDAGsResponse> {
  const endpoint = buildSSEEndpoint('/events/service-dags', {});
  return useSSE<ServiceDAGsResponse>(endpoint, enabled);
}
