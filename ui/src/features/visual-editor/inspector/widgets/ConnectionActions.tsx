// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  useEffect,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from 'react';
import { ConnectionProviderName, ConnectionStatus } from '@/api/v1/schema';
import {
  connectionFits,
  type ConnectionUse,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useI18n } from '@/i18n/I18nProvider';
import { ConnectDialog } from '@/pages/connections/ConnectDialog';
import { MCPCredential } from '@/pages/connections/mcp';
import {
  hasWizard,
  NewConnectionDialog,
} from '@/pages/connections/NewConnectionDialog';
import {
  type Connection,
  connectRoute,
  useFetchToken,
} from '@/pages/connections/shared';
import type { SearchPickerHandle } from '../SearchPicker';

const SIGN_IN_ONLY = [MCPCredential.signIn] as const;

/** The connections of an editor that read its list. */
export type ReadyConnections = Extract<EditorConnections, { state: 'ready' }>;

/** The dialog that runs over the editor: the wizard, or a sign-in. */
type Flow = { step: 'add' } | { step: 'sign-in'; connection: Connection };

/**
 * A connection that the wizard added for the field, and the value that the
 * field had then.
 */
interface Added {
  name: string;
  value: string;
}

export interface ConnectionActions {
  /** Whether the wizard adds a connection that the field can use. */
  canAdd: boolean;
  /** Opens the wizard. */
  add(): void;
  /**
   * Connects or reconnects a connection that is not connected: its sign-in,
   * or a new token for client credentials.
   */
  connect(connection: Connection): void;
  /** Reads the list again, as for an added connection that it lacks. */
  readAgain(): void;
  /** Whether a read of the list that an action started is running. */
  reading: boolean;
  /** The connection whose token is being fetched. */
  fetching: string | null;
  /** Why the last token fetch of a connection failed. */
  problem: { name: string; message: string } | null;
  /**
   * A connection that the wizard added for the field and that the field
   * does not have yet, while the field keeps the value that it had then.
   */
  added: string | null;
  /**
   * What a screen reader hears once a connection connects without a dialog
   * that says so.
   */
  announcement: string;
  /** The dialogs, to render beside the picker. */
  dialogs: ReactNode;
}

/**
 * Adds, connects, and reconnects the connections of a connection field in
 * place, over the editor, so that its unsaved text stays as it is: no step
 * of a flow leaves the page. A flow that changes a connection reads the
 * list again. A connection that the wizard adds is set on the field once
 * the list shows it connected, unless the field's value changed since, as
 * when another connection was picked; until then the field tells where it
 * stands. With accepts, the field takes it only once accepts says the
 * field can use it, and never when accepts says it cannot. The trigger of
 * picker gets the focus back when a flow ends.
 */
export function useConnectionActions({
  use,
  connections,
  value,
  picker,
  select,
  accepts,
}: {
  use: ConnectionUse;
  connections: ReadyConnections;
  /** The field's value. */
  value: string;
  picker: RefObject<SearchPickerHandle | null>;
  select(name: string): void;
  /**
   * Whether the field can use a connection: null while that is not known,
   * as while a model step's choices do not list it yet.
   */
  accepts?(name: string): boolean | null;
}): ConnectionActions {
  const { ts } = useI18n();
  const fetchToken = useFetchToken();
  const { workspace, list, refresh } = connections;
  const [flow, setFlow] = useState<Flow | null>(null);
  const [added, setAdded] = useState<Added | null>(null);
  const [reads, setReads] = useState(0);
  const [fetching, setFetching] = useState<string | null>(null);
  const [problem, setProblem] = useState<ConnectionActions['problem']>(null);
  const [announcement, setAnnouncement] = useState('');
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

  const moved = added !== null && value !== added.value;
  const accepted = added === null || !accepts ? true : accepts(added.name);
  const ready =
    added !== null &&
    accepted === true &&
    list.some(
      (connection) =>
        connection.name === added.name &&
        connection.status === ConnectionStatus.connected
    );
  useEffect(() => {
    if (moved || accepted === false) {
      setAdded(null);
    } else if (added && ready) {
      setAdded(null);
      // An open connect dialog says so itself.
      if (!running) {
        setAnnouncement(ts('{name} is connected.', { name: added.name }));
      }
      select(added.name);
    }
  }, [accepted, added, moved, ready, running, select, ts]);

  const read = () => {
    setReads((count) => count + 1);
    void refresh().finally(() => setReads((count) => count - 1));
  };

  const start = (next: Flow) => {
    picker.current?.close();
    setProblem(null);
    setAnnouncement('');
    setFlow(next);
  };

  const connectWithToken = async (connection: Connection) => {
    picker.current?.close();
    setProblem(null);
    setAnnouncement('');
    setFetching(connection.name);
    const failed = await fetchToken(connection);
    setFetching(null);
    if (failed) {
      setProblem({ name: connection.name, message: failed });
      return;
    }
    setAnnouncement(ts('{name} is connected.', { name: connection.name }));
    read();
  };

  const connect = (connection: Connection) => {
    const route = connectRoute(connection);
    if (route === 'sign-in') {
      start({ step: 'sign-in', connection });
    } else if (route === 'token') {
      void connectWithToken(connection);
    }
  };

  const created = (connection: Connection) => {
    setAdded({ name: connection.name, value });
    read();
    // A client credentials connection fetched its token as it was added. If
    // that failed, it is pending with the reason, which the field shows.
    if (connectRoute(connection) === 'sign-in') {
      setFlow({ step: 'sign-in', connection });
    }
  };

  let signIn: ReactNode = null;
  if (flow?.step === 'sign-in') {
    // The list's copy is the latest, as after the connection is added
    // again with another client.
    const connection =
      list.find((listed) => listed.name === flow.connection.name) ??
      flow.connection;
    signIn = (
      <ConnectDialog
        connection={connection}
        open
        starters={false}
        onConnected={read}
        onReplaced={read}
        onRemoved={() => {
          setFlow(null);
          setAdded((current) =>
            current?.name === connection.name ? null : current
          );
          read();
        }}
        onClose={() => setFlow(null)}
      />
    );
  }

  return {
    canAdd,
    add: () => start({ step: 'add' }),
    connect,
    readAgain: () => {
      picker.current?.close();
      read();
    },
    reading: reads > 0,
    fetching,
    problem,
    added: added && !moved ? added.name : null,
    announcement,
    dialogs: (
      <>
        {flow?.step === 'add' && (
          <NewConnectionDialog
            workspace={workspace}
            existing={list.map((connection) => connection.name)}
            offers={(provider) => connectionFits(use, provider)}
            // Only mcp_servers takes a static mcp connection, and no
            // connection field is one.
            mcpCredentials={SIGN_IN_ONLY}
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
