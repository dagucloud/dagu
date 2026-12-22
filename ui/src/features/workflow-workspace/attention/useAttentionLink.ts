// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef, useState } from 'react';
import { Status } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useClient } from '@/hooks/api';
import { useWorkspaceEditor } from '../canvas/WorkspaceEditorContext';
import { useWorkspaceRun } from '../data';
import type { ApiDAGRunDetails, RunRef } from '../data/types';
import { useWorkspaceUrl } from '../state/workspaceUrl';
import { attentionView, type AttentionView } from './attentionView';

type Client = ReturnType<typeof useClient>;

/** Reads the run as it is now, and returns its attention view. */
async function readView(
  client: Client,
  ref: RunRef,
  remoteNode: string,
  shown: ApiDAGRunDetails
): Promise<AttentionView> {
  const params = {
    path: { name: ref.name, dagRunId: ref.runId },
    query: { remoteNode },
  };
  // The shown details can be older than the notice that made the link.
  const details = await client
    .GET('/dag-runs/{name}/{dagRunId}', { params })
    .then(({ data }) => data?.dagRunDetails ?? shown)
    .catch(() => shown);
  const view = attentionView(details);
  if (details.status !== Status.Success) return view;
  const hasOutputs = await client
    .GET('/dag-runs/{name}/{dagRunId}/outputs', { params })
    .then(({ data }) => Object.keys(data?.outputs ?? {}).length > 0)
    .catch(() => false);
  return hasOutputs ? { ...view, dock: 'outputs' } : view;
}

/**
 * Resolves ?focus=attention, the link of a notification, once: the URL then
 * names the step and the tab of the attention view, and the canvas shows the
 * step. A later change of the run moves nothing. A step or a tab that the
 * user picks before that stays.
 */
export function useAttentionLink(): void {
  const run = useWorkspaceRun();
  const [url, setUrl, readUrl] = useWorkspaceUrl();
  const { handle } = useWorkspaceEditor();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [reveal, setReveal] = useState<string | null>(null);

  const linkedRun = url.focus === 'attention' ? url.run : null;
  const loaded =
    linkedRun !== null && run.details?.dagRunId === linkedRun
      ? run.details
      : null;
  const name = loaded?.name ?? null;

  // The read runs once for a link, whatever renders meanwhile.
  const live = useRef({ loaded, setUrl, readUrl });
  live.current = { loaded, setUrl, readUrl };

  // The page shows another run in place of one that is gone.
  const gone = url.focus !== null && run.notFound;
  useEffect(() => {
    if (gone) live.current.setUrl({ focus: null }, { replace: true });
  }, [gone]);

  useEffect(() => {
    const shown = live.current.loaded;
    if (gone || linkedRun === null || name === null || !shown) return;
    let cancelled = false;
    void readView(client, { name, runId: linkedRun }, remoteNode, shown).then(
      (view) => {
        if (cancelled) return;
        const now = live.current.readUrl();
        if (now.focus === null || now.run !== linkedRun) return;
        const picked = now.step !== null || now.dock !== null;
        live.current.setUrl(
          { focus: null, ...(picked ? {} : view) },
          { replace: true }
        );
        if (!picked) setReveal(view.step);
      }
    );
    return () => {
      cancelled = true;
    };
  }, [client, gone, linkedRun, name, remoteNode]);

  // The editor may load after the run, and the URL names the step a render
  // later. Another step that the user picks meanwhile takes its place.
  useEffect(() => {
    if (!handle || reveal === null || url.step === null) return;
    setReveal(null);
    if (url.step === reveal) handle.revealStep(reveal);
  }, [handle, reveal, url.step]);
}
