// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** The most DAGs that one read of a DAG list names, as the server allows. */
const NAMES_PER_READ = 100;
/**
 * The most bytes of names in one read of a DAG list, so that long names keep
 * the request line under the 8 KiB that common proxies accept.
 */
const NAME_BYTES_PER_READ = 6_000;

/**
 * The names of each request that reads the DAGs of a list by name, such as
 * their activity or missed slots: at most NAMES_PER_READ names and
 * NAME_BYTES_PER_READ bytes of them. A longer name goes alone.
 */
export function readBatches(names: readonly string[]): string[][] {
  const batches: string[][] = [];
  let batch: string[] = [];
  let bytes = 0;
  for (const name of names) {
    const size = '&fileName='.length + encodeURIComponent(name).length;
    if (
      batch.length > 0 &&
      (batch.length === NAMES_PER_READ || bytes + size > NAME_BYTES_PER_READ)
    ) {
      batches.push(batch);
      batch = [];
      bytes = 0;
    }
    batch.push(name);
    bytes += size;
  }
  if (batch.length > 0) {
    batches.push(batch);
  }
  return batches;
}
