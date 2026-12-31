// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useLayoutEffect } from 'react';

export function calculateTotalPages(
  totalLines: number,
  pageSize: number
): number {
  return Math.ceil(totalLines / pageSize);
}

type Options = {
  /** The log as loaded for page. */
  log:
    | { content: string; totalLines?: number; hasMore?: boolean }
    | null
    | undefined;
  page: number;
  pageSize: number;
  /** Replaces the cached answer for page. */
  mutate: (data: undefined, options: { revalidate: false }) => Promise<unknown>;
  onPageChange: (page: number) => void;
};

/**
 * Opens the last page of a log when the loaded page starts past its end. A read
 * that finds no more lines has counted them, so its total is exact.
 */
export function useLastPageFallback({
  log,
  page,
  pageSize,
  mutate,
  onPageChange,
}: Options): void {
  const lastPage =
    log?.totalLines && !log.content && !log.hasMore
      ? calculateTotalPages(log.totalLines, pageSize)
      : page;

  useLayoutEffect(() => {
    if (page <= lastPage) return;
    // A live log can grow to this page, so its empty answer is not kept.
    void mutate(undefined, { revalidate: false });
    onPageChange(lastPage);
  }, [page, lastPage, mutate, onPageChange]);
}
