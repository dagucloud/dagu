import { getAuthToken } from './authSession';
import { desktopSessionHeaders } from './desktopSession';

export { getAuthToken };

/**
 * Returns the headers that tie an API request to the page's session: the
 * token of a browser session, or the generation of a desktop session.
 */
export function getSessionHeaders(): Record<string, string> {
  const token = getAuthToken();
  return {
    ...(token ? { Authorization: `Bearer ${token}` } : {}),
    ...desktopSessionHeaders(),
  };
}

export function getAuthHeaders(
  additionalHeaders?: Record<string, string>
): Record<string, string> {
  return {
    'Content-Type': 'application/json',
    ...getSessionHeaders(),
    ...additionalHeaders,
  };
}
