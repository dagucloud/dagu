// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Trash2 } from 'lucide-react';
import React from 'react';
import { SandboxCacheKind, type components } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import RelativeTime from '@/components/ui/relative-time';
import { useClient, useQuery } from '@/hooks/api';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { useI18n } from '@/i18n/I18nProvider';
import { formatBytes } from '@/lib/formatBytes';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { cn } from '@/lib/utils';
import { HostLoadError } from './HostLoadError';
import { isAnswerLost, isNotTaken, WORKER_HOST_READ } from './hosts';
import { sandboxesQuery } from './paths';

type CacheItem = components['schemas']['SandboxCacheItem'];
type Translate = ReturnType<typeof useI18n>['ts'];

// The hexadecimal digits of the digest that name an image without a tag.
const SHORT_DIGEST = 12;
// The status of the answer to the deletion of an item that the host no
// longer has.
const GONE = 404;

/**
 * A deletion that a person asked for and has not confirmed: of one item,
 * or of each item that no sandbox needs. trigger is the button that asked,
 * which gets the focus back.
 */
type Question = { trigger: HTMLElement } & (
  | { item: CacheItem }
  | { unused: CacheItem[] }
);

/** What became of the last deletion, as the dialog says it. */
type Outcome = { text: string; failed: boolean };

/**
 * Lists the images and agent CLIs that a host keeps for its sandboxes, the
 * largest first, with the space and the last use of each and the sandboxes
 * that need it, and deletes one, or each that no sandbox needs, once a
 * person confirms. used is the space of the host that the page shows, which
 * the dialog splits into the items and the sandboxes. It reads the list
 * when it opens and after each deletion, and calls onStale after each
 * deletion, which can change used. When the answer of the worker was lost,
 * it says that the outcome is unknown, but never sends the deletion again.
 */
export function CacheDialog({
  remoteNode,
  host,
  hostName,
  used,
  onClose,
  onStale,
}: {
  remoteNode: string;
  /** The ID of the host of a worker; empty for the server's. */
  host: string;
  /** The name of the host where the page shows more than one. */
  hostName?: string;
  used: number;
  onClose: () => void;
  onStale: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const query = sandboxesQuery(remoteNode, host);
  const cache = useQuery(
    '/sandboxes/cache',
    { params: { query } },
    WORKER_HOST_READ
  );
  const [question, setQuestion] = React.useState<Question | null>(null);
  const [deleting, setDeleting] = React.useState(false);
  const [outcome, setOutcome] = React.useState<Outcome | null>(null);
  const questionId = React.useId();
  // The button that gets the focus once the question is gone and the
  // buttons take clicks again.
  const focusNext = React.useRef<HTMLElement | null>(null);
  React.useEffect(() => {
    if (question || deleting) return;
    focusNext.current?.focus();
    focusNext.current = null;
  }, [question, deleting]);

  const items = [...(cache.data?.items ?? [])].sort((a, b) => b.size - a.size);
  const unused = items.filter((item) => item.neededBy.length === 0);
  const kept = total(items);
  const notice = outcome && !outcome.failed ? outcome.text : '';
  const failure = outcome?.failed ? outcome.text : '';

  const ask = (asked: Question) => {
    setOutcome(null);
    setQuestion(asked);
  };

  const close = (asked: Question) => {
    focusNext.current = asked.trigger;
    setQuestion(null);
  };

  const remove = async (asked: Question) => {
    setDeleting(true);
    setOutcome(null);
    let next: Outcome;
    try {
      const { data, error, response } = await client.DELETE(
        '/sandboxes/cache',
        {
          params: {
            query:
              'item' in asked
                ? { ...query, id: asked.item.id }
                : { ...query, unused: true },
          },
        }
      );
      if (data) {
        next = { text: deletedText(ts, data.deleted), failed: false };
      } else if (isAnswerLost(error)) {
        next = {
          text: ts(
            'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.'
          ),
          failed: true,
        };
      } else if ('item' in asked && response.status === GONE) {
        next = {
          text: ts('The host no longer has {name}.', {
            name: nameOf(asked.item),
          }),
          failed: false,
        };
      } else {
        const reason = getQueryErrorMessage(error, ts('The request failed.'));
        next = {
          text:
            host && isNotTaken(error, response.status)
              ? ts('Nothing changed on the host: {reason}', { reason })
              : reason,
          failed: true,
        };
      }
    } catch (err) {
      next = {
        text: getQueryErrorMessage(err, ts('The request failed.')),
        failed: true,
      };
    } finally {
      setDeleting(false);
      // Also a refusal tells that the list is old: a sandbox made since
      // needs the item, and takes space.
      void cache.mutate();
      onStale();
    }
    setOutcome(next);
    close(asked);
  };

  let list: React.ReactNode = null;
  if (cache.data && items.length === 0) {
    list = (
      <p className="mt-3 text-sm text-muted-foreground">
        {ts('This host keeps no images or agent CLIs.')}
      </p>
    );
  } else if (cache.data) {
    list = (
      <ul className="mt-3 min-h-0 divide-y overflow-y-auto border-y">
        {items.map((item) => (
          <CacheRow
            key={item.id}
            item={item}
            asked={
              !!question && 'item' in question && question.item.id === item.id
            }
            disabled={deleting}
            onDelete={(event) => ask({ item, trigger: event.currentTarget })}
          />
        ))}
      </ul>
    );
  } else if (!cache.error) {
    list = (
      <p role="status" className="mt-3 text-sm text-muted-foreground">
        {ts('Loading…')}
      </p>
    );
  }

  return (
    <Dialog open onOpenChange={(next) => !next && !deleting && onClose()}>
      <DialogContent
        // Held at the top, so that a question or a message below the list
        // moves nothing above it.
        className="top-[5vh] flex max-h-[90vh] translate-y-0 flex-col gap-0 sm:max-w-2xl"
        hideCloseButton={deleting}
        onEscapeKeyDown={(event) => {
          // Escape takes back the question before it closes the dialog.
          if (!question || deleting) return;
          event.preventDefault();
          close(question);
        }}
      >
        <DialogHeader>
          <DialogTitle>{ts('Disk space')}</DialogTitle>
          <DialogDescription>
            {hostName
              ? ts(
                  'Images and agent CLIs that Dagu keeps for the sandboxes of the host {host}.',
                  { host: hostName }
                )
              : ts(
                  'Images and agent CLIs that Dagu keeps for the sandboxes of this host.'
                )}
          </DialogDescription>
        </DialogHeader>
        {cache.data && (
          <dl className="mt-4 grid grid-cols-3 gap-2 text-xs">
            <Figure label={ts('Images and agent CLIs')} bytes={kept} />
            {/* The list and used come from two reads, so for a moment
                one can count an item that the other does not. */}
            <Figure label={ts('Sandboxes')} bytes={Math.max(used - kept, 0)} />
            <Figure label={ts('Unused')} bytes={total(unused)}>
              <Button
                size="xs"
                variant="outline"
                className="text-destructive"
                disabled={unused.length === 0 || deleting}
                onClick={(event) =>
                  ask({ unused, trigger: event.currentTarget })
                }
              >
                {ts('Delete unused')}
              </Button>
            </Figure>
          </dl>
        )}
        {!!cache.error && (
          <div className="mt-3">
            <HostLoadError
              error={cache.error}
              host={hostName ?? ''}
              onRetry={() => void cache.mutate()}
            />
          </div>
        )}
        {list}
        {/* Present from the start, so that its text is announced. */}
        <p role="status" className={cn('text-xs', notice && 'mt-3')}>
          {notice}
        </p>
        {failure && (
          <p role="alert" className="mt-3 text-xs text-destructive">
            {failure}
          </p>
        )}
        {question && (
          <div
            // A new question has the focus go to its Cancel again.
            key={'item' in question ? question.item.id : ''}
            role="group"
            aria-labelledby={questionId}
            className="mt-3 flex flex-col gap-3 rounded-md border border-destructive/40 bg-destructive/5 p-3 sm:flex-row sm:items-center"
          >
            <p id={questionId} className="flex-1 text-sm">
              {questionText(ts, question)}
            </p>
            <div className="flex shrink-0 justify-end gap-2">
              <Button
                size="sm"
                variant="ghost"
                autoFocus
                disabled={deleting}
                onClick={() => close(question)}
              >
                {ts('Cancel')}
              </Button>
              <Button
                size="sm"
                variant="destructive"
                disabled={deleting}
                onClick={() => void remove(question)}
              >
                {ts('Delete')}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}

/** One figure of the space of the host, with an action beside it. */
function Figure({
  label,
  bytes,
  children,
}: {
  label: string;
  bytes: number;
  children?: React.ReactNode;
}): React.ReactElement {
  return (
    <div className="flex min-w-0 flex-col gap-1 rounded-md bg-muted/50 px-3 py-2">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-sm font-medium tabular-nums">
          {formatBytes(bytes)}
        </span>
        {children}
      </dd>
    </div>
  );
}

/**
 * An item of the list: its names, its kind and last use, the sandboxes
 * that need it, and its space, with a Delete for an item that no sandbox
 * needs. asked marks the item whose deletion waits for a confirmation.
 */
function CacheRow({
  item,
  asked,
  disabled,
  onDelete,
}: {
  item: CacheItem;
  asked: boolean;
  disabled: boolean;
  onDelete: (event: React.MouseEvent<HTMLElement>) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const needs = needsText(ts, item);
  return (
    <li
      className={cn(
        'grid grid-cols-[minmax(0,1fr)_auto_1.75rem] items-start gap-x-3 px-1 py-2 text-xs',
        asked && 'bg-muted'
      )}
    >
      <div className="min-w-0 space-y-0.5">
        <p className="break-words font-mono text-sm">
          {item.names.length > 0 ? (
            item.names.join(', ')
          ) : (
            <span title={item.id}>{shortDigest(item.id)}</span>
          )}
        </p>
        <p className="text-muted-foreground">
          {item.kind === SandboxCacheKind.image ? ts('Image') : ts('Agent CLI')}
          <span aria-hidden="true"> · </span>
          <I18nTemplate
            text="Used {time}"
            values={{ time: <RelativeTime timestamp={item.lastUsed} /> }}
          />
        </p>
        {needs && <p className="break-words">{needs}</p>}
      </div>
      <span className="whitespace-nowrap pt-0.5 text-right text-sm tabular-nums">
        {formatBytes(item.size)}
      </span>
      {item.neededBy.length === 0 && (
        <Button
          size="icon-sm"
          variant="ghost"
          aria-label={ts('Delete {name}', { name: nameOf(item) })}
          disabled={disabled}
          onClick={onDelete}
        >
          <Trash2 aria-hidden="true" />
        </Button>
      )}
    </li>
  );
}

/** The bytes of items together. */
function total(items: CacheItem[]): number {
  return items.reduce((sum, item) => sum + item.size, 0);
}

/** The digest id, cut to the digits that tell images apart. */
function shortDigest(id: string): string {
  const [algorithm, hex = ''] = id.split(':');
  return `${algorithm}:${hex.slice(0, SHORT_DIGEST)}`;
}

/** The name by which the dialog speaks of item: its first, or its digest. */
function nameOf(item: CacheItem): string {
  return item.names[0] ?? shortDigest(item.id);
}

/**
 * The sandboxes that need item, by namespace and name. Those of runs and
 * sign-ins have no name, and count together.
 */
function needsText(ts: Translate, item: CacheItem): string {
  const named = item.neededBy.flatMap((need) =>
    need.name ? [`${need.namespace}/${need.name}`] : []
  );
  const unnamed = item.neededBy.length - named.length;
  if (unnamed === 1) named.push(ts('a run or a sign-in'));
  if (unnamed > 1) {
    named.push(ts('{count} runs or sign-ins', { count: unnamed }));
  }
  return named.length > 0
    ? ts('Needed by {sandboxes}', { sandboxes: named.join(', ') })
    : '';
}

/** What the dialog asks before the deletion of asked. */
function questionText(ts: Translate, asked: Question): string {
  const items = 'item' in asked ? [asked.item] : asked.unused;
  const tagged = items.some(
    (item) => item.kind === SandboxCacheKind.image && item.names.length > 0
  );
  const [only] = items;
  if (items.length === 1 && only) {
    const name = nameOf(only);
    return tagged
      ? ts(
          'Delete {name}? Dagu downloads it again when a sandbox needs it, and its tag may then give a newer image.',
          { name }
        )
      : ts('Delete {name}? Dagu downloads it again when a sandbox needs it.', {
          name,
        });
  }
  const values = { count: items.length, size: formatBytes(total(items)) };
  return tagged
    ? ts(
        'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it, and a tag may then give a newer image.',
        values
      )
    : ts(
        'Delete {count} unused items, {size} in all? Dagu downloads one again when a sandbox needs it.',
        values
      );
}

/** What the dialog says of the items that a deletion deleted. */
function deletedText(ts: Translate, deleted: CacheItem[]): string {
  const [first] = deleted;
  if (!first) return ts('Nothing was deleted: each item is in use.');
  const size = formatBytes(total(deleted));
  return deleted.length === 1
    ? ts('Deleted {name} and freed {size}.', { name: nameOf(first), size })
    : ts('Deleted {count} items and freed {size}.', {
        count: deleted.length,
        size,
      });
}
