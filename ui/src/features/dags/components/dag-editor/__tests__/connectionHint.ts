// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionGrant, type components } from '@/api/v1/schema';
import type { EditorConnectionHint } from '../connectionSchema';

type Connection = components['schemas']['Connection'];

/**
 * A connection as the editor offers it: the record that the server lists,
 * in workspace ops and with the authorization code grant unless hint says
 * otherwise, and its tools.
 */
export function connectionHint(
  hint: Pick<EditorConnectionHint, 'name' | 'provider' | 'status' | 'tools'> &
    Partial<Connection>
): EditorConnectionHint {
  return {
    workspace: 'ops',
    app: 'app-1',
    grant: ConnectionGrant.authorization_code,
    services: [],
    scopes: [],
    boundHosts: [],
    allowTokenExport: false,
    grantedScopes: [],
    refreshTokenConfigured: false,
    createdAt: '2026-11-01T00:00:00Z',
    updatedAt: '2026-11-01T00:00:00Z',
    ...hint,
  };
}
