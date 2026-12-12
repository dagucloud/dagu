// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionGrant, type components } from '@/api/v1/schema';
import type { EditorConnectionHint } from '../connectionSchema';

type Connection = components['schemas']['Connection'];

/**
 * A hint as the editor offers a listed connection: its record agrees with
 * the hint, in workspace ops and with the authorization code grant unless
 * record says otherwise.
 */
export function connectionHint(
  hint: Omit<EditorConnectionHint, 'record'>,
  record: Partial<Connection> = {}
): EditorConnectionHint {
  return {
    ...hint,
    record: {
      name: hint.name,
      workspace: 'ops',
      provider: hint.provider,
      app: 'app-1',
      grant: ConnectionGrant.authorization_code,
      services: [],
      scopes: [],
      boundHosts: [],
      allowTokenExport: false,
      status: hint.status,
      account: hint.account,
      grantedScopes: [],
      refreshTokenConfigured: false,
      createdAt: '2026-11-01T00:00:00Z',
      updatedAt: '2026-11-01T00:00:00Z',
      ...record,
    },
  };
}
