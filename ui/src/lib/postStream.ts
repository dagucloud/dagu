// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The one way the UI sends a request with a body whose response it reads
 * as a stream. In Dagu Desktop, fetch hands over a response only once it
 * ends, so the request goes through the bridge of the desktop session.
 *
 * @module lib/postStream
 */
import { getAuthHeaders } from './authHeaders';
import { desktopBridge } from './desktopSession';

/**
 * Sends a POST of body, as JSON, to url, which answers with a stream, and
 * resolves with the response once its head arrives. Its body streams as the
 * server sends it, in a browser and in Dagu Desktop, which sends only the
 * routes that its app lists.
 */
export function postStream(
  url: string,
  body: unknown,
  signal?: AbortSignal
): Promise<Response> {
  const headers = getAuthHeaders({ Accept: 'text/event-stream' });
  const json = JSON.stringify(body);
  const bridge = desktopBridge();
  if (bridge) {
    return bridge.postStream(url, headers, json, signal);
  }
  return fetch(url, { method: 'POST', headers, body: json, signal });
}
