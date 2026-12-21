// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { components } from '@/api/v1/schema';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { otherNamespace } from '../lib/otherNamespace';

/** Names the namespace of a run of a namespace other than the page's. */
function RunNamespaceLabel({
  dagRun,
}: {
  dagRun: Pick<components['schemas']['DAGRunSummary'], 'namespace'>;
}) {
  const namespace = otherNamespace(dagRun, useRequestNamespace());
  if (!namespace) {
    return null;
  }
  return (
    <span className="ml-1.5 rounded border px-1 py-px text-[10px] font-normal text-muted-foreground">
      {namespace}
    </span>
  );
}

export default RunNamespaceLabel;
