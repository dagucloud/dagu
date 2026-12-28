// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useMemo } from 'react';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { skillChoices, type SkillChoice } from './skills';

/**
 * The skills that the editor offers: `idle` while nothing asks for them.
 * `truncated` tells that the namespace has more skills than the list holds.
 * A read that fails is `failed`, also when an older list is cached, and
 * the editor then takes a name as text.
 */
export type SkillChoicesState =
  | { state: 'idle' }
  | { state: 'loading' }
  | { state: 'failed' }
  | { state: 'ready'; skills: SkillChoice[]; truncated: boolean };

/** How long the editor reuses a read of the skills before it reads again. */
const REUSE_MS = 60_000;

/**
 * When the editor last finished a read of the skills, by namespace and
 * node. One entry for each pair that the page has edited in.
 */
const lastReads = new Map<string, number>();

/**
 * Reads the skills of the namespace of the page on the node of the page
 * while enabled. The editor reads them at most once a minute for each
 * namespace and node, also after a failed read; until then it shows the
 * outcome of its last read.
 */
export function useSkillChoices(enabled: boolean): SkillChoicesState {
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const pair = `${namespace}\n${remoteNode}`;
  const last = lastReads.get(pair);
  const recent = last !== undefined && Date.now() - last < REUSE_MS;
  const done = () => lastReads.set(pair, Date.now());
  const { data, error, isValidating, mutate } = useQuery(
    '/skills',
    whenEnabled(enabled, { params: { query: { remoteNode } } }),
    {
      revalidateOnMount: !recent,
      revalidateIfStale: false,
      revalidateOnFocus: false,
      revalidateOnReconnect: false,
      shouldRetryOnError: false,
      onSuccess: done,
      onError: done,
    }
  );
  // A recent read whose outcome the cache no longer holds, as after a
  // switch of node, is read again: a mount does not read it.
  const lost = enabled && recent && data === undefined && error === undefined;
  useEffect(() => {
    if (lost && !isValidating) void mutate();
  }, [lost, isValidating, mutate]);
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
