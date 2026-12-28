// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** The message of an API error, which a stale plan's answer lacks. */
export function messageOf(error: unknown, fallback: string): string {
  return error !== null &&
    typeof error === 'object' &&
    'message' in error &&
    typeof error.message === 'string'
    ? error.message
    : fallback;
}
