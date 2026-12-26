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

/** Whether the sandbox runs, stops, or is stopped. */
export function StateBadge({
  sandbox,
}: {
  sandbox: Sandbox;
}): React.ReactElement {
  const { ts } = useI18n();
  switch (sandbox.state) {
    case SandboxState.running:
      return <Badge variant="success">{ts('Running')}</Badge>;
    case SandboxState.stopping:
      return (
        <Badge
          variant="info"
          title={ts('It saves its files and stops, which can take minutes.')}
        >
          {ts('Stopping')}
        </Badge>
      );
    case SandboxState.stopped:
      return <Badge>{ts('Stopped')}</Badge>;
  }
}

/**
 * Marks a stopped sandbox whose kept files may lack changes that steps
 * made, as after a save that failed, with why.
 */
export function UnsavedBadge({
  sandbox,
}: {
  sandbox: Sandbox;
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (!sandbox.unsaved) return null;
  return (
    <Badge
      variant="warning"
      size="sm"
      title={ts('Its kept files may lack changes that steps made: {reason}', {
        reason: sandbox.unsaved,
      })}
    >
      {ts('May lack changes')}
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

/**
 * Marks the namespace of a sandbox of the host of a worker that only the
 * namespace registry of that host holds.
 */
export function HostNamespaceBadge(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <Badge
      variant="outline"
      size="sm"
      title={ts(
        'Only the host of the worker has this namespace, not this server. A run that the host started itself made the sandbox.'
      )}
    >
      {ts('Host only')}
    </Badge>
  );
}

/** The badge of the namespace of sandbox, if it is not of the server. */
export function NamespaceBadge({
  sandbox,
}: {
  sandbox: Sandbox;
}): React.ReactElement | null {
  if (sandbox.deletedNamespaceId) return <DeletedNamespaceBadge />;
  if (sandbox.hostNamespaceId) return <HostNamespaceBadge />;
  return null;
}

/** The steps that use the sandbox now, each linked to its run. */
export function SandboxUses({
  sandbox,
  namespacesOn,
  remoteNode,
}: {
  sandbox: Sandbox;
  namespacesOn: boolean;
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
              namespacesOn ? sandbox.namespace : ''
            )}
          >
            {use.dagName} / {use.stepName}
          </Link>
        </li>
      ))}
    </ul>
  );
}
