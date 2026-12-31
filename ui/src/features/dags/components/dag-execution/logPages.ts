// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

type LoadedLog = {
  content: string;
  totalLines?: number;
  hasMore?: boolean;
};

export function calculateTotalPages(
  totalLines: number,
  pageSize: number
): number {
  return Math.ceil(totalLines / pageSize);
}

/**
 * The page to show once log has loaded for page: the last page of the log when
 * page starts past its end. A read that finds no more lines has counted them,
 * so its total is exact.
 */
export function pageWithinLog(
  log: LoadedLog | null | undefined,
  page: number,
  pageSize: number
): number {
  if (!log?.totalLines || log.content || log.hasMore) return page;
  return Math.min(page, calculateTotalPages(log.totalLines, pageSize));
}
