// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** Quotes a word for POSIX shells and zsh, leaving plain words as they are. */
export function shellQuote(word: string): string {
  return /^[A-Za-z0-9_@%+=:,./-]+$/.test(word)
    ? word
    : `'${word.replace(/'/g, `'\\''`)}'`;
}
