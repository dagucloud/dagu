// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo } from 'react';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { skillChoices, type SkillChoice } from './skills';

/**
 * The skills that the editor offers: `idle` while nothing asks for them.
 * `truncated` tells that the project has more skills than the list holds.
 * A read that fails is `failed`, also when an older list is cached, and
 * the editor then takes a name as text.
 */
export type SkillChoicesState =
  | { state: 'idle' }
  | { state: 'loading' }
  | { state: 'failed' }
  | { state: 'ready'; skills: SkillChoice[]; truncated: boolean };

/** How long a list of skills is reused before a form reads it again. */
const REUSE_MS = 60_000;

const READ_OPTIONS = {
  dedupingInterval: REUSE_MS,
  revalidateOnFocus: false,
  revalidateOnReconnect: false,
  shouldRetryOnError: false,
} as const;

/**
 * Reads the skills of the project of the page on the node of the page
 * while enabled. A list read in the last minute for the same project and
 * node is reused; a form that opens later reads it again.
 */
export function useSkillChoices(enabled: boolean): SkillChoicesState {
  const remoteNode = useRemoteNode();
  const { data, error } = useQuery(
    '/skills',
    whenEnabled(enabled, { params: { query: { remoteNode } } }),
    READ_OPTIONS
  );
  return useMemo(() => {
    if (!enabled) return { state: 'idle' };
    if (error) return { state: 'failed' };
    if (data) {
      return {
        state: 'ready',
        skills: skillChoices(data.skills),
        truncated: data.truncated,
      };
    }
    return { state: 'loading' };
  }, [enabled, data, error]);
}
