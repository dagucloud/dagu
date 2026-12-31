// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef, useState } from 'react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import { useI18n } from '@/i18n/I18nProvider';
import type { ApiDAGRunDetails, ApiNode } from '../data/types';
import { HostList } from './HostList';
import { HostOutput } from './HostOutput';
import { LoadFailure } from './LoadFailure';
import { hostRuns, useNodeRuns } from './nodeRuns';
import { useOpenHosts } from './openHosts';
import { holdOnUse } from './shownStep';

const SEARCH_DELAY_MS = 250;

/**
 * The output of a step with nodes: the list of its hosts, failed ones first,
 * next to the output of the open ones. The list changes with the run and the
 * search. An open host stays, so that nothing moves what the reader reads.
 */
export function NodeOutput({
  details,
  step,
}: {
  /** The run that holds the step. */
  details: ApiDAGRunDetails;
  step: ApiNode;
}) {
  const { ts } = useI18n();
  const [failedOnly, setFailedOnly] = useState(false);
  const [page, setPage] = useState(1);
  const [search, setSearch] = useState('');
  const node = useDebouncedValue(search.trim(), SEARCH_DELAY_MS);
  const { data, error, mutate } = useNodeRuns(details, {
    failedOnly,
    page,
    step: step.step.name,
    node: node || undefined,
  });
  const hosts = hostRuns(data, step.step.name);
  const { open, hold, show, compare, close } = useOpenHosts(hosts);
  const list = useRef<HTMLDivElement>(null);
  const turnTo = (next: number) => {
    setPage(next);
    if (list.current) list.current.scrollTop = 0;
  };
  // Fewer hosts, such as failed ones that a retry fixed, can leave the page
  // past the last one: it reads the last page instead.
  const lastPage = data ? Math.max(1, data.pagination.totalPages) : undefined;
  useEffect(() => {
    if (lastPage !== undefined && page > lastPage) setPage(lastPage);
  }, [lastPage, page]);

  return (
    <div className="@container h-full text-xs" {...holdOnUse(hold)}>
      <div className="flex flex-col gap-2 @2xl:h-full @2xl:flex-row">
        <div className="flex shrink-0 flex-col gap-1.5 @2xl:w-64">
          <div className="flex shrink-0 items-center gap-2">
            <Input
              type="search"
              aria-label={ts('Search nodes')}
              placeholder={ts('Search nodes')}
              className="h-7 flex-1 px-2"
              value={search}
              onChange={(e) => {
                setSearch(e.target.value);
                setPage(1);
              }}
            />
            <label className="flex items-center gap-1 whitespace-nowrap">
              <input
                type="checkbox"
                checked={failedOnly}
                onChange={(e) => {
                  setFailedOnly(e.target.checked);
                  setPage(1);
                }}
              />
              {ts('Failed only')}
            </label>
          </div>
          {error && (
            <LoadFailure onRetry={() => void mutate()}>
              {ts('Could not load the node runs.')}
            </LoadFailure>
          )}
          {!data && !error && <p>{ts('Loading node runs...')}</p>}
          {data && hosts.length === 0 && <p>{ts('No nodes found')}</p>}
          {/* The dock is short: the pager scrolls with the list. */}
          <div
            ref={list}
            className="max-h-40 min-h-0 overflow-y-auto @2xl:max-h-none @2xl:flex-1"
          >
            <HostList
              hosts={hosts}
              open={open}
              onShow={show}
              onCompare={compare}
            />
            {lastPage !== undefined && lastPage > 1 && (
              <div className="flex items-center justify-between gap-2 py-1 tabular-nums">
                <Button
                  type="button"
                  size="xs"
                  variant="outline"
                  disabled={page <= 1}
                  onClick={() => turnTo(page - 1)}
                >
                  {ts('Previous')}
                </Button>
                {page} / {lastPage}
                <Button
                  type="button"
                  size="xs"
                  variant="outline"
                  disabled={page >= lastPage}
                  onClick={() => turnTo(page + 1)}
                >
                  {ts('Next')}
                </Button>
              </div>
            )}
          </div>
        </div>
        <div className="grid min-w-0 flex-1 content-start gap-2 @2xl:grid-cols-[repeat(auto-fit,minmax(20rem,1fr))] @2xl:overflow-y-auto">
          {open.map((host) => (
            <HostOutput
              key={host}
              details={details}
              step={step}
              host={host}
              listed={hosts.find((h) => h.host === host)?.run}
              onClose={open.length > 1 ? () => close(host) : undefined}
            />
          ))}
        </div>
      </div>
    </div>
  );
}
