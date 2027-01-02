// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useSearchParams } from 'react-router-dom';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';

const PARAM = 'connect';
const VALUE = 'agent';

/** The Integrations page with the dialog that connects an AI agent open. */
export const CONNECT_AGENT_PATH = `/integrations?${PARAM}=${VALUE}` as const;

/**
 * Whether the user may connect an AI agent. The dialog creates API keys for
 * every namespace of this server, which only an admin under built-in
 * authentication may do.
 */
export function useCanConnectAgent(): boolean {
  const isAdmin = useIsAdmin();
  const { authMode } = useConfig();
  const remoteNode = useRemoteNode();
  return isAdmin && authMode === 'builtin' && remoteNode === 'local';
}

/** Whether the address asks for the dialog, and how to close it. */
export function useConnectAgentParam(): {
  requested: boolean;
  close: () => void;
} {
  const [params, setParams] = useSearchParams();
  return {
    requested: params.get(PARAM) === VALUE,
    close: () =>
      setParams(
        (current) => {
          current.delete(PARAM);
          return current;
        },
        { replace: true }
      ),
  };
}
