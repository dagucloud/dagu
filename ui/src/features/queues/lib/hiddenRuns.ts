// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';

type Queue = components['schemas']['Queue'];

/**
 * The slots of a queue in use, by runs listed and by runs of namespaces the
 * user cannot see, which share the limit of a queue defined in config.yaml.
 */
export function usedSlots(queue: Queue): number {
  return (queue.runningCount || 0) + (queue.hiddenRunningCount || 0);
}

/** The runs of a queue in namespaces the user cannot see, counted only. */
export function hiddenRuns(queue: Queue): number {
  return (queue.hiddenRunningCount || 0) + (queue.hiddenQueuedCount || 0);
}
