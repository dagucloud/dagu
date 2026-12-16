// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The API keys that connect MCP clients: the name each one has, and what the
 * key list says about a client's connection.
 *
 * @module features/mcp-clients/keys
 */
import type { components } from '@/api/v1/schema';

export type APIKey = components['schemas']['APIKey'];

/** What the key list says about one client. */
export type ClientStatus =
  /** The client's key has made a call. */
  | { state: 'connected'; key: APIKey; lastUsedAt: string }
  /** The client has a key that has made no call yet. */
  | { state: 'unused'; key: APIKey }
  /** The client's key has expired, so its calls fail. */
  | { state: 'expired'; key: APIKey }
  | { state: 'none' };

/**
 * The name of the key that the dialog creates for client and user. It names
 * the user, since key names are unique on the server and each user connects
 * their own agents.
 */
export function webKeyName(client: string, username: string): string {
  return `${client} MCP (${username})`;
}

/**
 * A new name for the key of a client that the dialog does not list. Key
 * names are unique, so it ends in a random suffix and each such client
 * keeps a key of its own.
 */
export function otherKeyName(username: string): string {
  const when = new Date().toISOString().slice(0, 16).replace('T', ' ');
  const suffix = Math.random().toString(36).slice(2, 6);
  return `MCP client ${when} ${suffix} (${username})`;
}

/** The status of the client whose key is named name, as keys lists it. */
export function statusOf(
  keys: APIKey[] | undefined,
  name: string
): ClientStatus {
  const key = keys?.find((candidate) => candidate.name === name);
  if (!key) return { state: 'none' };
  if (key.expired) return { state: 'expired', key };
  return key.lastUsedAt
    ? { state: 'connected', key, lastUsedAt: key.lastUsedAt }
    : { state: 'unused', key };
}
