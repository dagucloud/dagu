// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { namespaceOf } from '@/lib/namespace';

/** The namespace a request that names none addresses; its name is fixed. */
const DEFAULT_NAMESPACE = 'default';

/**
 * The namespace of a run when it is not pageNamespace, the one the page
 * addresses ('' for the default namespace), or undefined. While namespaces are
 * on, a queue defined in config.yaml lists the runs of every namespace the
 * caller can see.
 */
export function otherNamespace(
  dagRun: Pick<components['schemas']['DAGRunSummary'], 'namespace'>,
  pageNamespace: string
): string | undefined {
  const namespace = namespaceOf(dagRun);
  const page = (pageNamespace || DEFAULT_NAMESPACE).toLowerCase();
  return namespace && namespace.toLowerCase() !== page ? namespace : undefined;
}
