// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { type ReactNode, useEffect, useState } from 'react';
import type { components } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';

type Preview = components['schemas']['NodeTargetPreview'];
type Props = {
  fileName: string;
  /** The params as the run would take them. */
  params: string;
  /** The names the run is limited to, or undefined for a run with no limit. */
  selected?: string[];
};

/** How long the params rest before they are previewed. */
const PREVIEW_DELAY_MS = 350;
/** The most nodes one step runs on. */
const MAX_STEP_NODES = 1000;

function Entry({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="space-y-1 rounded border px-2 py-1.5">
      <strong className="break-words">{title}</strong>
      {children}
    </div>
  );
}

function StepTargets({ row, limit }: { row: Preview; limit?: Set<string> }) {
  const { ts } = useI18n();
  const inScope = (name: string) => !limit || limit.has(name.toLowerCase());
  const matches = row.nodes.filter((node) => inScope(node.name));
  const cannotRun =
    matches.length > MAX_STEP_NODES ||
    (matches.length > 0 && matches.every((node) => node.disabled));

  if (row.error) {
    return <p className="break-words text-destructive">{row.error}</p>;
  }
  return (
    <>
      <p className="text-muted-foreground">
        {ts('{selected} of {total} matched nodes in scope', {
          selected: matches.length,
          total: row.nodes.length,
        })}
      </p>
      {cannotRun && (
        <p className="text-destructive">
          {ts(
            'This step cannot run. Check the targets and the 1,000 node limit.'
          )}
        </p>
      )}
      {matches.length === 0 && (
        <p className="text-warning">
          {ts('No selected nodes match this step. It will be skipped.')}
        </p>
      )}
      <div className="flex max-h-32 flex-wrap gap-1 overflow-auto">
        {row.nodes.map((node) => {
          const excluded = !inScope(node.name);
          return (
            <span
              key={node.name}
              className={`break-all rounded border px-1.5 py-0.5 ${excluded ? 'text-muted-foreground' : node.disabled || node.offline ? 'text-destructive' : 'bg-muted'}`}
            >
              <span className={excluded ? 'line-through' : ''}>
                {node.name}
              </span>
              {node.disabled && ' · ' + ts('Disabled')}
              {node.offline && ' · ' + ts('Offline')}
              {excluded && ' · ' + ts('Excluded')}
            </span>
          );
        })}
      </div>
    </>
  );
}

/**
 * Shows the nodes that each step of a run would target. The last answer stays
 * in place, dimmed, until the next one is in, so the fields of the dialog do
 * not move on each edit.
 */
export function NodeTargetPreview({ fileName, params, selected }: Props) {
  const { ts } = useI18n();
  const client = useClient();
  const [refresh, setRefresh] = useState(0);
  const [rows, setRows] = useState<Preview[]>();
  const [loading, setLoading] = useState(true);
  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    const timer = setTimeout(async () => {
      let answer: Preview[] | undefined;
      try {
        const { data } = await client.POST('/dags/{fileName}/node-preview', {
          params: { path: { fileName }, query: { remoteNode: 'local' } },
          body: { params },
          signal: controller.signal,
        });
        answer = data;
      } catch {
        // A request that failed has no answer, as one the server refused.
      }
      if (controller.signal.aborted) return;
      setRows(answer);
      setLoading(false);
    }, PREVIEW_DELAY_MS);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [client, fileName, params, refresh]);

  // The dialog starts no run with an empty limit, so it narrows nothing yet.
  const limit = selected?.length
    ? new Set(selected.map((name) => name.toLowerCase()))
    : undefined;
  // Every dag.run step without nodes is deferred, so the deferred steps share
  // one entry. One each would fill the dialog.
  const deferred = rows?.filter((row) => row.deferred) ?? [];
  const known = rows?.filter((row) => !row.deferred) ?? [];
  return (
    <section
      className="space-y-1.5 text-xs"
      aria-label={ts('Target preview')}
      aria-busy={loading}
    >
      <header className="flex items-center justify-between gap-2">
        <span className="text-sm font-medium">{ts('Target preview')}</span>
        <Button
          type="button"
          size="xs"
          variant="outline"
          onClick={() => setRefresh((n) => n + 1)}
        >
          {ts('Refresh')}
        </Button>
      </header>
      <p className="text-muted-foreground">
        {ts(
          'Snapshot only. Targets are checked again at execution. SSH connections are not tested.'
        )}
      </p>
      {rows ? (
        <div
          className={`max-h-72 space-y-1.5 overflow-y-auto ${loading ? 'opacity-60' : ''}`}
        >
          {known.map((row, index) => (
            <Entry key={index} title={row.step}>
              <StepTargets row={row} limit={limit} />
            </Entry>
          ))}
          {deferred.length > 0 && (
            <Entry title={deferred.map((row) => row.step).join(', ')}>
              <p className="text-muted-foreground">
                {ts('Targets depend on runtime values or a child workflow.')}
              </p>
            </Entry>
          )}
        </div>
      ) : loading ? (
        <p role="status">{ts('Loading...')}</p>
      ) : (
        <p role="alert" className="text-destructive">
          {ts('Could not load the target preview.')}
        </p>
      )}
    </section>
  );
}
