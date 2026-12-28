// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useState, useMemo } from 'react';
import { ArrowUpDown, Package, Search } from 'lucide-react';
import { Status, StatusLabel } from '../../../../api/v1/schema';
import { useQuery } from '../../../../hooks/api';
import { useRemoteNode } from '../../../../contexts/RemoteNodeContext';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { InlineLoadError } from '@/components/PageStates';
import { CopyButton } from '@/components/ui/copy-button';
import { Input } from '@/components/ui/input';
import StatusChip from '@/components/ui/status-chip';
import dayjs from '@/lib/dayjs';
import { JsonValue } from '@/features/visual-editor/references/JsonValue';
import { readFailure } from '@/lib/queryErrors';
import { cn } from '@/lib/utils';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nProps } from '@/i18n/I18nProps';

// Convert StatusLabel string to Status enum
function statusLabelToStatus(label: StatusLabel): Status {
  switch (label) {
    case StatusLabel.not_started:
      return Status.NotStarted;
    case StatusLabel.running:
      return Status.Running;
    case StatusLabel.failed:
      return Status.Failed;
    case StatusLabel.aborted:
      return Status.Aborted;
    case StatusLabel.succeeded:
      return Status.Success;
    case StatusLabel.queued:
      return Status.Queued;
    case StatusLabel.partially_succeeded:
      return Status.PartialSuccess;
    default:
      return Status.NotStarted;
  }
}

type Props = {
  dagName: string;
  dagRunId: string;
  /** The container pads the tab: the messages add no padding of their own. */
  padded?: boolean;
  /**
   * Show each value with JsonValue (prettified JSON, its own Copy value)
   * in place of the plain text and the copy button of the row.
   */
  prettyValues?: boolean;
  /**
   * Read again every 2 s while the answer has no output: a run that just
   * ended may save its outputs after its status. The host turns it off.
   */
  pollWhileEmpty?: boolean;
  /**
   * The host shows the run status and times itself: no header card with the
   * count, the status, the completion time and the attempt.
   */
  bare?: boolean;
};

const EMPTY_POLL_MS = 2000;

type SortConfig = {
  key: 'name' | 'value';
  direction: 'asc' | 'desc';
};

function DAGRunOutputs({
  dagName,
  dagRunId,
  padded = true,
  prettyValues = false,
  pollWhileEmpty = false,
  bare = false,
}: Props) {
  const messageClass = cn('text-sm text-muted-foreground', padded && 'p-4');
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const [filter, setFilter] = useState('');
  const [sortConfig, setSortConfig] = useState<SortConfig>({
    key: 'name',
    direction: 'asc',
  });

  const { data, isLoading, error, mutate } = useQuery(
    '/dag-runs/{name}/{dagRunId}/outputs',
    {
      params: {
        query: { remoteNode },
        path: { name: dagName, dagRunId },
      },
    },
    pollWhileEmpty
      ? {
          revalidateOnFocus: false,
          refreshInterval: (latest) =>
            Object.keys(latest?.outputs ?? {}).length > 0 ? 0 : EMPTY_POLL_MS,
        }
      : { revalidateOnFocus: false }
  );

  // Filter and sort outputs
  const filteredOutputs = useMemo(() => {
    if (!data?.outputs) return [];

    let entries = Object.entries(data.outputs);

    // Filter
    if (filter) {
      const lowerFilter = filter.toLowerCase();
      entries = entries.filter(([key, value]) => {
        const valStr = typeof value === 'string' ? value : String(value);
        return (
          key.toLowerCase().includes(lowerFilter) ||
          valStr.toLowerCase().includes(lowerFilter)
        );
      });
    }

    // Sort
    entries.sort((a, b) => {
      const aVal = sortConfig.key === 'name' ? a[0] : String(a[1]);
      const bVal = sortConfig.key === 'name' ? b[0] : String(b[1]);
      const cmp = aVal.localeCompare(bVal);
      return sortConfig.direction === 'asc' ? cmp : -cmp;
    });

    return entries;
  }, [data?.outputs, filter, sortConfig]);

  const handleSort = (key: 'name' | 'value') => {
    setSortConfig((prev) => ({
      key,
      direction: prev.key === key && prev.direction === 'asc' ? 'desc' : 'asc',
    }));
  };

  const outputCount = Object.keys(data?.outputs ?? {}).length;
  const failure = readFailure(error);
  const loadError = failure ? (
    <InlineLoadError error={failure} onRetry={() => void mutate()} />
  ) : null;
  if (loadError && outputCount === 0) {
    return <div className={messageClass}>{loadError}</div>;
  }

  // Only show loading on initial load when no data exists
  if (isLoading && !data) {
    return (
      <div className={messageClass}>
        <I18nText text={'Loading outputs...'} />
      </div>
    );
  }

  // Outputs that no longer exist are empty, whatever an earlier read found.
  if (!data || (error && !failure)) {
    return (
      <div className={messageClass}>
        <I18nText text={'No outputs available'} />
      </div>
    );
  }

  const { metadata } = data;

  // Show simple message when no outputs
  if (outputCount === 0) {
    return (
      <div className={messageClass}>
        <I18nText text={'No outputs collected'} />
      </div>
    );
  }

  return (
    <div className="space-y-4">
      {loadError}

      {/* Metadata Header */}
      {!bare && (
        <div className="bg-surface border border-border rounded-lg p-4">
          <div className="flex items-center gap-2 mb-3">
            <Package className="h-4 w-4 text-muted-foreground" />
            <span className="text-sm font-semibold">
              <I18nText text={'Outputs'} />
            </span>
            <span className="text-xs text-muted-foreground">
              (
              {ts(outputCount === 1 ? '{count} item' : '{count} items', {
                count: outputCount,
              })}
              )
            </span>
          </div>

          <div className="flex flex-wrap gap-4 text-xs">
            <div className="flex items-center gap-1">
              <span className="text-muted-foreground">
                <I18nText text={'Status:'} />
              </span>
              <StatusChip
                status={statusLabelToStatus(metadata.status)}
                size="xs"
              >
                {metadata.status}
              </StatusChip>
            </div>
            <div>
              <span className="text-muted-foreground">
                <I18nText text={'Completed:'} />{' '}
              </span>
              <span className="font-mono">
                {dayjs(metadata.completedAt).format('YYYY-MM-DD HH:mm:ss')}
              </span>
            </div>
            {metadata.attemptId && (
              <div>
                <span className="text-muted-foreground">
                  <I18nText text={'Attempt:'} />{' '}
                </span>
                <span className="font-mono">{metadata.attemptId}</span>
              </div>
            )}
          </div>
        </div>
      )}

      {/* Filter Input */}
      <div className="relative">
        <Search className="absolute left-3 top-1/2 -translate-y-1/2 h-4 w-4 text-muted-foreground" />
        <I18nProps>
          <Input
            placeholder="Filter outputs by key or value..."
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            className="pl-9 h-8 text-sm"
          />
        </I18nProps>
      </div>

      {/* Outputs Table */}
      <div className="border border-border rounded-lg overflow-hidden">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-[200px]">
                <I18nProps>
                  <button
                    type="button"
                    onClick={() => handleSort('name')}
                    className="flex items-center gap-1 cursor-pointer select-none focus:outline-none rounded"
                    aria-label="Sort by key"
                  >
                    <I18nText text={'Key'} />
                    <ArrowUpDown className="h-3 w-3 text-muted-foreground" />
                  </button>
                </I18nProps>
              </TableHead>
              <TableHead>
                <I18nProps>
                  <button
                    type="button"
                    onClick={() => handleSort('value')}
                    className="flex items-center gap-1 cursor-pointer select-none focus:outline-none rounded"
                    aria-label="Sort by value"
                  >
                    <I18nText text={'Value'} />
                    <ArrowUpDown className="h-3 w-3 text-muted-foreground" />
                  </button>
                </I18nProps>
              </TableHead>
              <TableHead className="w-[50px]">
                <span className="sr-only">
                  <I18nText text={'Actions'} />
                </span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {filteredOutputs.length === 0 ? (
              <TableRow>
                <TableCell
                  colSpan={3}
                  className="text-center text-muted-foreground py-8"
                >
                  <I18nText text={'No outputs match your filter'} />
                </TableCell>
              </TableRow>
            ) : (
              filteredOutputs.map(([key, value]) => (
                <TableRow key={key} className="hover:bg-muted/50">
                  <TableCell className="font-mono font-medium">{key}</TableCell>
                  <TableCell className="font-mono text-muted-foreground whitespace-normal break-words">
                    {prettyValues ? <JsonValue value={String(value)} /> : value}
                  </TableCell>
                  <TableCell>
                    {!prettyValues && value && (
                      <CopyButton
                        text={value}
                        label={ts('Copy value for {name}', { name: key })}
                        size="sm"
                        className="text-muted-foreground"
                      />
                    )}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </div>
    </div>
  );
}

export default DAGRunOutputs;
