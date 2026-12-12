// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  useEffect,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from 'react';
import { ConnectionProviderName } from '@/api/v1/schema';
import {
  connectionFits,
  type ConnectionUse,
  type EditorConnectionHint,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { ConnectDialog } from '@/pages/connections/ConnectDialog';
import {
  hasWizard,
  NewConnectionDialog,
} from '@/pages/connections/NewConnectionDialog';
import {
  type Connection,
  connectRoute,
  LOCAL_NODE,
} from '@/pages/connections/shared';
import type { SearchPickerHandle } from '../SearchPicker';

/** The connections of an editor that read its list. */
export type ReadyConnections = Extract<EditorConnections, { state: 'ready' }>;

/**
 * The dialog that runs over the editor: the wizard, or the sign-in of a
 * connection. `added` marks a connection that the wizard added for the
 * field, which the field takes once it signs in; `done` that it signed in.
 */
type Flow =
  | { step: 'add' }
  | { step: 'sign-in'; record: Connection; added: boolean; done: boolean };

export interface ConnectionActions {
  /** Whether the wizard adds a connection that the field can use. */
  canAdd: boolean;
  /** Opens the wizard. */
  add(): void;
  /** Connects or reconnects a connection that is not connected. */
  connect(connection: EditorConnectionHint): void;
  /**
   * Opens the sign-in of a connection that the wizard added and that did
   * not sign in, which the field takes once it signs in.
   */
  finish(connection: EditorConnectionHint): void;
  /** The connection whose token is being fetched. */
  fetching: string | null;
  /** Why the last token fetch of a connection failed. */
  problem: { name: string; message: string } | null;
  /**
   * A connection that the wizard added and that did not sign in, with the
   * value that the field had then.
   */
  unconnected: { name: string; value: string } | null;
  /** The dialogs, to render beside the picker. */
  dialogs: ReactNode;
}

/**
 * Adds, connects, and reconnects the connections of a connection field in
 * place, over the editor, so that its unsaved text stays as it is: no step
 * of a flow leaves the page. A flow that changes a connection reads the
 * list again once. A connection that the wizard adds is set on the field
 * once it is ready to use, and only after the list that names it is read,
 * so the field never shows it as unknown. One that does not sign in stays
 * unset, as `unconnected`. The trigger of picker gets the focus back when
 * a flow ends.
 */
export function useConnectionActions({
  use,
  connections,
  value,
  picker,
  select,
}: {
  use: ConnectionUse;
  connections: ReadyConnections;
  /** The field's value. */
  value: string;
  picker: RefObject<SearchPickerHandle | null>;
  select(name: string): void;
}): ConnectionActions {
  const { ts } = useI18n();
  const client = useClient();
  const { workspace, list, refresh } = connections;
  const [flow, setFlow] = useState<Flow | null>(null);
  const [unconnected, setUnconnected] =
    useState<ConnectionActions['unconnected']>(null);
  const [fetching, setFetching] = useState<string | null>(null);
  const [problem, setProblem] = useState<ConnectionActions['problem']>(null);
  const canAdd = Object.values(ConnectionProviderName).some(
    (provider) => hasWizard(provider) && connectionFits(use, provider)
  );

  // A dialog gives the focus back to the element that had it when it
  // opened, but the sign-in that follows the wizard opens as the wizard
  // closes, so the trigger takes the focus once no dialog of a flow is open.
  const running = flow !== null;
  const ran = useRef(false);
  useEffect(() => {
    if (ran.current && !running) {
      picker.current?.close();
    }
    ran.current = running;
  }, [running, picker]);

  const start = (next: Flow) => {
    picker.current?.close();
    setProblem(null);
    setFlow(next);
  };

  const take = async (name: string) => {
    setUnconnected(null);
    await refresh();
    select(name);
  };

  const fetchToken = async (record: Connection) => {
    picker.current?.close();
    setProblem(null);
    setFetching(record.name);
    const failed = ts('Could not fetch a token.');
    try {
      const { error } = await client.POST('/connections/{name}/token', {
        params: {
          path: { name: record.name },
          query: { workspace: record.workspace, remoteNode: LOCAL_NODE },
        },
      });
      if (error) throw new Error(error.message || failed);
      await refresh();
    } catch (err) {
      setProblem({
        name: record.name,
        message: err instanceof Error && err.message ? err.message : failed,
      });
    } finally {
      setFetching(null);
    }
  };

  const connect = ({ record }: EditorConnectionHint, added: boolean) => {
    const route = connectRoute(record);
    if (route === 'sign-in') {
      start({ step: 'sign-in', record, added, done: false });
    } else if (route === 'token') {
      void fetchToken(record);
    }
  };

  const created = (connection: Connection) => {
    if (connectRoute(connection) === 'sign-in') {
      setFlow({
        step: 'sign-in',
        record: connection,
        added: true,
        done: false,
      });
    } else {
      // No account signs in: a client credentials connection fetched its
      // token as it was added.
      void take(connection.name);
    }
  };

  let signIn: ReactNode = null;
  if (flow?.step === 'sign-in') {
    const { record, added, done } = flow;
    // The list's copy is the latest, as after the connection is added
    // again with another client.
    const latest =
      list.find((connection) => connection.name === record.name)?.record ??
      record;
    signIn = (
      <ConnectDialog
        connection={latest}
        open
        starters={false}
        onConnected={() => {
          setFlow({ ...flow, done: true });
          void (added ? take(record.name) : refresh());
        }}
        onReplaced={() => void refresh()}
        onRemoved={() => {
          setFlow(null);
          void refresh();
        }}
        onClose={() => {
          setFlow(null);
          if (added && !done) {
            // The connection is kept, waiting for its sign-in, and is
            // listed once the list is read again.
            setUnconnected({ name: record.name, value });
            if (!list.some((connection) => connection.name === record.name)) {
              void refresh();
            }
          }
        }}
      />
    );
  }

  return {
    canAdd,
    add: () => start({ step: 'add' }),
    connect: (connection) => connect(connection, false),
    finish: (connection) => connect(connection, true),
    fetching,
    problem,
    unconnected,
    dialogs: (
      <>
        {flow?.step === 'add' && (
          <NewConnectionDialog
            workspace={workspace}
            existing={list.map((connection) => connection.name)}
            offers={(provider) => connectionFits(use, provider)}
            open
            onClose={() => setFlow(null)}
            onCreated={created}
          />
        )}
        {signIn}
      </>
    ),
  };
}
