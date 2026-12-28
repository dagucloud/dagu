// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import {
  ConnectionIdentityScope,
  type ConnectionProviderName,
} from '@/api/v1/schema';
import { scopeOf, type IdentityTarget } from '@/features/identities/settings';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import { LOCAL_NODE } from '@/pages/connections/shared';
import { useWorkspaceData } from '../data/context';

/** Whether the sub of the tokens names the DAG's file. */
function namesFile({
  provider,
  identity,
}: {
  provider?: ConnectionProviderName;
  identity?: IdentityTarget;
}): boolean {
  return (
    provider !== undefined &&
    identity !== undefined &&
    scopeOf(provider, identity) === ConnectionIdentityScope.dag
  );
}

/**
 * Says in the rename dialog that the rename ends a provider's trust in the
 * file name of the DAG. Nothing shows when no identity in the file has the
 * scope dag. A DAG has only the name of an identity connection, so the notice
 * reads the connection's scope when the dialog opens. While that scope cannot
 * be read, or once the connection is gone, the notice shows: its text holds for
 * every scope.
 */
export function RenameTrustNotice(): React.ReactElement | null {
  const { ts } = useI18n();
  const { dagData, remoteNode } = useWorkspaceData('RenameTrustNotice');

  // The sub of a DAG defined in the file names the file too.
  const identities = [dagData, ...dagData.localDags].flatMap(
    ({ dag }) => dag?.identities ?? []
  );
  const known = identities.some(namesFile);
  const names = identities.flatMap(({ connection }) => connection ?? []);
  // The API forwards no request for connections to a remote node.
  const local = remoteNode === LOCAL_NODE;
  const { data, error } = useQuery(
    '/connections',
    whenEnabled(!known && names.length > 0 && local, {
      params: { query: { remoteNode } },
    })
  );
  const trusted =
    data &&
    names.some((name) => {
      const connection = data.connections.find((conn) => conn.name === name);
      // A provider can still trust what a removed connection named.
      return !connection || namesFile(connection);
    });
  // After a failed read, an earlier answer may be out of date.
  const unread = names.length > 0 && (!local || !!error);

  if (!known && !unread && !trusted) return null;
  return (
    <p className="rounded-md bg-warning/10 p-2 text-xs">
      {ts(
        'A provider that trusts this DAG by its file name will refuse it after the rename. Set up trust again under Identities in the Workflow panel, and remove the old trust from the provider.'
      )}
    </p>
  );
}
