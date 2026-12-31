// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef, useState } from 'react';
import { Status } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { getManualActionState } from '@/features/dag-runs/lib/manualActionState';
import { useClient } from '@/hooks/api';
import { useChatPanel } from '../canvas/ChatPanelContext';
import { useWorkspaceEditor } from '../canvas/WorkspaceEditorContext';
import { useWorkspaceRun } from '../data';
import type { ApiDAGRunDetails, RunRef } from '../data/types';
import {
  FOCUSED_STEP_STATE,
  useWorkspaceUrl,
  type RunFocus,
} from '../state/workspaceUrl';
import {
  attentionView,
  waitingView,
  type AttentionView,
} from './attentionView';

type Client = ReturnType<typeof useClient>;

/** The attention view, and whether its step waits for a chat message. */
type LinkView = AttentionView & { chat: boolean };

/** Reads the run as it is now, and returns its view; null when it has none. */
async function readView(
  client: Client,
  focus: RunFocus,
  ref: RunRef,
  remoteNode: string,
  shown: ApiDAGRunDetails
): Promise<LinkView | null> {
  const params = {
    path: { name: ref.name, dagRunId: ref.runId },
    query: { remoteNode },
  };
  // The shown details can be older than the notice or the row that made the
  // link.
  const details = await client
    .GET('/dag-runs/{name}/{dagRunId}', { params })
    .then(({ data }) => data?.dagRunDetails ?? shown)
    .catch(() => shown);
  const attention =
    focus === 'waiting' ? waitingView(details) : attentionView(details);
  if (attention === null) return null;
  const view = {
    ...attention,
    chat: getManualActionState(details).waitingChatNodes.some(
      (node) => node.step.name === attention.step
    ),
  };
  if (details.status !== Status.Success) return view;
  const hasOutputs = await client
    .GET('/dag-runs/{name}/{dagRunId}/outputs', { params })
    .then(({ data }) => Object.keys(data?.outputs ?? {}).length > 0)
    .catch(() => false);
  return hasOutputs ? { ...view, dock: 'outputs' } : view;
}

/**
 * Resolves ?focus, the link of a notification or of a row of a run list,
 * once: the URL then names the step and the tab of its view, and the canvas
 * shows the step and, when it waits for a message, its chat. A run without
 * such a view shows as without ?focus. A later change of the run moves
 * nothing. A step or a tab that the user picks before that stays.
 */
export function useAttentionLink(): void {
  const run = useWorkspaceRun();
  const [url, setUrl, readUrl] = useWorkspaceUrl();
  const { handle } = useWorkspaceEditor();
  const { open: openChat } = useChatPanel();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [reveal, setReveal] = useState<string | null>(null);

  const focus = url.focus;
  const linkedRun = focus !== null ? url.run : null;
  const loaded =
    linkedRun !== null && run.details?.dagRunId === linkedRun
      ? run.details
      : null;
  const name = loaded?.name ?? null;

  // The read runs once for a link, whatever renders meanwhile.
  const live = useRef({ loaded, setUrl, readUrl });
  live.current = { loaded, setUrl, readUrl };

  useEffect(() => {
    const shown = live.current.loaded;
    if (focus === null || linkedRun === null || name === null || !shown) return;
    let cancelled = false;
    const ref = { name, runId: linkedRun };
    void readView(client, focus, ref, remoteNode, shown).then((found) => {
      if (cancelled) return;
      const now = live.current.readUrl();
      if (now.focus === null || now.run !== linkedRun) return;
      const picked = now.step !== null || now.dock !== null;
      if (picked || found === null) {
        live.current.setUrl({ focus: null }, { replace: true });
        return;
      }
      const { chat, ...view } = found;
      live.current.setUrl(
        { focus: null, ...view },
        { replace: true, state: FOCUSED_STEP_STATE }
      );
      setReveal(view.step);
      if (chat && view.step !== null) openChat(view.step);
    });
    return () => {
      cancelled = true;
    };
  }, [client, focus, linkedRun, name, openChat, remoteNode]);

  // The editor may load after the run, and the URL names the step a render
  // later. Another step that the user picks meanwhile takes its place.
  useEffect(() => {
    if (!handle || reveal === null || url.step === null) return;
    setReveal(null);
    if (url.step === reveal) handle.revealStep(reveal);
  }, [handle, reveal, url.step]);
}
