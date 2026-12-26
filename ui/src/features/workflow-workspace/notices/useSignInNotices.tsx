// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import {
  parseDagDocLenient,
  resolveStepNames,
} from '@/features/visual-editor/doc';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { SignInDialog } from '@/pages/sandboxes/SignInDialog';
import type { SignInTarget } from '@/pages/sandboxes/useSignIns';
import { useWorkspaceEditor } from '../canvas/WorkspaceEditorContext';
import type { ApiDAGDetails, WorkspaceNotice } from '../contracts';
import { useWorkspaceData } from '../data/context';
import { useWorkspacePermissions } from '../data/useWorkspacePermissions';
import { RUN_NOTICE_PRIORITY } from './useWorkspaceNotices';

// The line is a hint: a failed read shows none and is not retried.
const HINT_READ = { shouldRetryOnError: false };

// The action of a step whose form takes a model connection at
// CONNECTION_FIELD.
const HARNESS_ACTION = 'harness.run';
const CONNECTION_FIELD = 'with.connection';

/**
 * The lines of the agent CLIs that a run of the workflow runs without a
 * model connection, a credential of its own, or a sign-in on the host of
 * the server, one for each CLI, for a person who can run it, with the
 * dialog that signs a CLI in (Spec 117, "UI and REST API"). A line offers
 * the model connection of its step where that connection serves the CLI,
 * the saved YAML gives the step a form that takes one, and the editor can
 * open it. Like the line, this reads the saved workflow. The sign-ins are
 * read when the page opens, again when the saved workflow changes or the
 * dialog closes, and never for a workflow whose details tell that no step
 * can lack one.
 */
export function useSignInNotices(): {
  notices: WorkspaceNotice[];
  dialog: ReactNode;
} {
  const { ts } = useI18n();
  const { fileName, dagData, remoteNode } =
    useWorkspaceData('useSignInNotices');
  const namespace = useRequestNamespace();
  const { canRunDags } = useWorkspacePermissions();
  const enabled = !!dagData.sandboxSignIns && canRunDags;
  const { data, mutate } = useQuery(
    '/dags/{fileName}/sign-ins',
    enabled ? { params: { path: { fileName }, query: { remoteNode } } } : null,
    HINT_READ
  );
  const [target, setTarget] = useState<SignInTarget | null>(null);

  // A saved change can add or remove a step, a key, or a connection. A
  // change that enables the read reads by itself.
  const spec = dagData.spec;
  const last = useRef({ spec, enabled });
  useEffect(() => {
    const before = last.current;
    last.current = { spec, enabled };
    if (before.spec !== spec && before.enabled && enabled) void mutate();
  }, [spec, enabled, mutate]);

  // The form of a step takes an edit only while the editor shows the
  // visual editor of this workflow, whose YAML parses.
  const { handle, state } = useWorkspaceEditor();
  const editor =
    state?.editable && state.hasVisualEditor && !state.frozen ? handle : null;
  const offersConnection =
    !!editor && !!data?.missing.some((missing) => missing.connection);
  const saved = dagData.dag;
  const forms = useMemo(
    () => (offersConnection && spec ? connectionForms(spec, saved) : null),
    [offersConnection, spec, saved]
  );

  const notices = useMemo<WorkspaceNotice[]>(() => {
    if (!enabled || !data) return [];
    return data.missing.map(({ cli, step, connection }) => ({
      id: `sign-in:${cli}`,
      tone: 'info',
      message: ts(
        '{cli} has no model connection, API key, or sign-in on {host}.',
        { cli, host: data.host }
      ),
      action: {
        label: ts('Sign in'),
        run: () => setTarget({ remoteNode, host: '', namespace, cli }),
      },
      secondaryAction:
        connection && editor && forms?.has(step)
          ? {
              label: ts('Use a connection'),
              run: () => editor.openForm(step, CONNECTION_FIELD),
            }
          : undefined,
      priority: RUN_NOTICE_PRIORITY['sign-in'],
    }));
  }, [enabled, data, ts, remoteNode, namespace, editor, forms]);

  // A closed dialog reads the sign-ins again, also when it gave the command
  // of the sign-in, which a person runs where the dialog cannot see it.
  const dialog = target && (
    <SignInDialog
      target={target}
      onClose={() => {
        setTarget(null);
        void mutate();
      }}
    />
  );
  return { notices, dialog };
}

/**
 * The names of the steps and handlers that text writes, as the server
 * names them in details, whose form takes a model connection: those with
 * the action harness.run. A step in the body of a foreach step, and a
 * handler of a base config, have no form of their own.
 */
function connectionForms(
  text: string,
  details: ApiDAGDetails | undefined
): Set<string> {
  const model = parseDagDocLenient(text);
  const { byName } = resolveStepNames(model, details);
  const harness = new Set(
    [...model.steps, ...model.handlers]
      .filter((step) => step.action?.trim() === HARNESS_ACTION)
      .map((step) => step.key)
  );
  return new Set(
    Object.entries(byName)
      .filter(([, key]) => harness.has(key))
      .map(([name]) => name)
  );
}
