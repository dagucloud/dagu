// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

export const LIBRARY_PATH = '/library';

/** The page of the library DAG of a file name. */
export function libraryDAGPath(fileName: string): string {
  return `${LIBRARY_PATH}/${encodeURIComponent(fileName)}`;
}
