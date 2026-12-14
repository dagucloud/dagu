// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo } from 'react';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS } from '@/hooks/queryUtils';
import { skillChoices, type SkillChoice } from './skills';

/**
 * The skills that the editor offers. `truncated` tells that the project
 * has more skills than the list holds. A list that cannot be read is
 * `failed`, and the editor then takes a name as text.
 */
export type SkillChoicesState =
  | { state: 'loading' }
  | { state: 'failed' }
  | { state: 'ready'; skills: SkillChoice[]; truncated: boolean };

/**
 * Reads the skills of the project of the page on the node of the page,
 * once for every caller, and not again on focus.
 */
export function useSkillChoices(): SkillChoicesState {
  const remoteNode = useRemoteNode();
  const { data, error } = useQuery(
    '/skills',
    { params: { query: { remoteNode } } },
    { ...PREFETCH_OPTIONS, shouldRetryOnError: false }
  );
  return useMemo(() => {
    if (data) {
      return {
        state: 'ready',
        skills: skillChoices(data.skills),
        truncated: data.truncated,
      };
    }
    return error ? { state: 'failed' } : { state: 'loading' };
  }, [data, error]);
}
