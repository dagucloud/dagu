// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

export function normalizeWikiPagePathFromURL(path: string): string {
  return path.replace(/\.md$/i, '');
}
