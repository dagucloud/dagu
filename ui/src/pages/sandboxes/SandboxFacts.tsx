// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { Link } from 'react-router-dom';
import { SandboxState, type components } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { buildDAGRunPageURL } from '@/features/dag-runs/lib/dagRunUrls';
import { useI18n } from '@/i18n/I18nProvider';
import { namespaceLink } from '@/lib/namespace';

type Sandbox = components['schemas']['Sandbox'];

/** Whether the sandbox runs or is stopped. */
export function StateBadge({
  sandbox,
}: {
  sandbox: Sandbox;
}): React.ReactElement {
  const { ts } = useI18n();
  const running = sandbox.state === SandboxState.running;
  return (
    <Badge variant={running ? 'success' : 'default'}>
      {running ? ts('Running') : ts('Stopped')}
    </Badge>
  );
}

/** Marks a sandbox that Dagu never deletes by itself. */
export function KeptBadge(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <Badge
      variant="outline"
      size="sm"
      title={ts(
        'A person opened a shell in it, which can hold a sign-in, so Dagu never deletes it by itself.'
      )}
    >
      {ts('Kept')}
    </Badge>
  );
}

/** Marks the namespace of a sandbox that no longer exists. */
export function DeletedNamespaceBadge(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <Badge
      variant="outline"
      size="sm"
      title={ts(
        'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.'
      )}
    >
      {ts('Deleted')}
    </Badge>
  );
}

/** The steps that use the sandbox now, each linked to its run. */
export function SandboxUses({
  sandbox,
  namespacesListed,
  remoteNode,
}: {
  sandbox: Sandbox;
  namespacesListed: boolean;
  remoteNode: string;
}): React.ReactElement {
  if (sandbox.uses.length === 0) {
    return <span className="text-muted-foreground">—</span>;
  }
  return (
    <ul className="space-y-0.5">
      {sandbox.uses.map((use) => (
        <li key={`${use.dagRunId}/${use.stepName}`}>
          <Link
            className="break-words text-primary hover:underline"
            to={namespaceLink(
              buildDAGRunPageURL({
                rootDAGRunName: use.dagRunName,
                rootDAGRunId: use.dagRunId,
                remoteNode,
                step: use.stepName,
              }),
              namespacesListed ? sandbox.namespace : ''
            )}
          >
            {use.dagName} / {use.stepName}
          </Link>
        </li>
      ))}
    </ul>
  );
}
