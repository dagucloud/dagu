// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useState } from 'react';
import type { components } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import type { DAGParamsForm } from './DAGParamsForm';

type Preview = components['schemas']['NodeTargetPreview'];
type Props = { fileName: string; form: DAGParamsForm; selected?: string[] };

function scalarParams({ view }: DAGParamsForm) {
  if (view.kind === 'typed')
    return Object.fromEntries(
      view.typedFields.flatMap((field) =>
        field.name && field.hasValue ? [[field.name, field.value]] : []
      )
    );
  if (view.kind === 'raw')
    return Object.fromEntries(
      view.rawParams.flatMap((p) => (p.Name ? [[p.Name, p.Value]] : []))
    );
  return Object.fromEntries(
    Object.entries(view.schemaFormData ?? {}).flatMap(([name, value]) =>
      ['string', 'number', 'boolean'].includes(typeof value)
        ? [[name, String(value)]]
        : []
    )
  );
}

export function NodeTargetPreview({ fileName, form, selected }: Props) {
  const { ts } = useI18n();
  const client = useClient();
  const [refresh, setRefresh] = useState(0);
  const [rows, setRows] = useState<Preview[]>();
  const [failed, setFailed] = useState(false);
  const params = JSON.stringify(scalarParams(form));
  useEffect(() => {
    const controller = new AbortController();
    setRows(undefined);
    setFailed(false);
    const timer = setTimeout(async () => {
      try {
        const { data, error } = await client.POST(
          '/dags/{fileName}/node-preview',
          {
            params: { path: { fileName }, query: { remoteNode: 'local' } },
            body: { params: JSON.parse(params) },
            signal: controller.signal,
          }
        );
        if (controller.signal.aborted) return;
        if (error || !data) setFailed(true);
        else setRows(data);
      } catch {
        if (!controller.signal.aborted) setFailed(true);
      }
    }, 350);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [client, fileName, params, refresh]);

  const limit = selected && new Set(selected.map((name) => name.toLowerCase()));
  return (
    <section className="space-y-1.5 text-xs" aria-label={ts('Target preview')}>
      <header className="flex items-center justify-between gap-2">
        <span className="font-medium text-sm">{ts('Target preview')}</span>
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
      {failed ? (
        <p role="alert" className="text-destructive">
          {ts('Could not load the target preview.')}
        </p>
      ) : !rows ? (
        <p role="status">{ts('Loading...')}</p>
      ) : (
        rows.map((row, index) => {
          const matches = row.nodes.filter(
            (n) => !limit || limit.has(n.name.toLowerCase())
          );
          const enabled = matches.filter((n) => !n.disabled);
          return (
            <div key={index} className="space-y-1 rounded border px-2 py-1.5">
              <div className="flex flex-wrap items-center gap-2">
                <strong className="break-all">{row.step}</strong>
                {row.deferred ? (
                  <span className="text-muted-foreground">
                    {ts(
                      'Targets depend on runtime values or a child workflow.'
                    )}
                  </span>
                ) : (
                  <span className="text-muted-foreground">
                    {ts('{selected} of {total} matched nodes in scope', {
                      selected: matches.length,
                      total: row.nodes.length,
                    })}
                  </span>
                )}
              </div>
              {!row.deferred && (
                <>
                  {!row.nodes.length ||
                  matches.length > 1000 ||
                  (matches.length > 0 && !enabled.length) ? (
                    <p className="text-destructive">
                      {ts(
                        'This step cannot run. Check the targets and the 1,000 node limit.'
                      )}
                    </p>
                  ) : (
                    !matches.length && (
                      <p className="text-warning">
                        {ts(
                          'No selected nodes match this step. It will be skipped.'
                        )}
                      </p>
                    )
                  )}
                  <div className="flex flex-wrap gap-1 max-h-32 overflow-auto">
                    {row.nodes.map((n) => {
                      const excluded =
                        limit && !limit.has(n.name.toLowerCase());
                      return (
                        <span
                          key={n.name}
                          className={`break-all rounded border px-1.5 py-0.5 ${excluded ? 'text-muted-foreground' : n.disabled || n.offline ? 'text-destructive' : 'bg-muted'}`}
                        >
                          <span className={excluded ? 'line-through' : ''}>
                            {n.name}
                          </span>
                          {n.disabled && ' · ' + ts('Disabled')}
                          {n.offline && ' · ' + ts('Offline')}
                          {excluded && ' · ' + ts('Excluded')}
                        </span>
                      );
                    })}
                  </div>
                </>
              )}
            </div>
          );
        })
      )}
    </section>
  );
}
