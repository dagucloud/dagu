// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionProviderName,
  OAuthAppKind,
  OAuthAppStatus,
  OAuthClientType,
  type components,
} from '@/api/v1/schema';
import { signInRedirect } from './shared';

type OAuthApp = components['schemas']['OAuthApp'];
type ConnectionRedirect = components['schemas']['ConnectionRedirect'];

/**
 * Why the server would refuse an endpoint URL of an oauth2 app. The rules
 * are those of validateEndpointURL in internal/connection/endpoint.go; the
 * server stays the judge of what this check lets through.
 */
export enum EndpointProblem {
  notURL = 'notURL',
  noHost = 'noHost',
  credentials = 'credentials',
  fragment = 'fragment',
  secretQuery = 'secretQuery',
  scheme = 'scheme',
}

// Query parameters that hold a credential, compared in paramKey's form.
const SECRET_SUFFIXES = ['secret', 'token', 'password', 'key'];
const SECRET_PARAMS = ['sig'];

/** Splits a list typed with commas or spaces, without empty items. */
export function splitList(raw: string): string[] {
  return raw.split(/[\s,]+/).filter((item) => item !== '');
}

/**
 * Splits scopes typed with spaces. A scope token of RFC 6749 may hold a
 * comma, so only whitespace separates them.
 */
export function splitScopes(raw: string): string[] {
  return raw.split(/\s+/).filter((item) => item !== '');
}

/**
 * The problem with raw as an oauth2 endpoint URL, or null when the URL is
 * HTTPS, or plain HTTP to a loopback address, and holds no credential.
 */
export function endpointProblem(raw: string): EndpointProblem | null {
  let url: URL;
  try {
    url = new URL(raw.trim());
  } catch {
    return EndpointProblem.notURL;
  }
  if (url.hostname === '') return EndpointProblem.noHost;
  if (url.username !== '' || url.password !== '') {
    return EndpointProblem.credentials;
  }
  if (url.hash !== '') return EndpointProblem.fragment;
  const holdsSecret = [...url.searchParams.keys()].some((name) => {
    const key = name.replace(/[-_.]/g, '').toLowerCase();
    return (
      SECRET_PARAMS.includes(key) ||
      SECRET_SUFFIXES.some((suffix) => key.endsWith(suffix))
    );
  });
  if (holdsSecret) return EndpointProblem.secretQuery;
  if (url.protocol === 'https:') return null;
  if (url.protocol === 'http:' && isLoopback(url.hostname)) return null;
  return EndpointProblem.scheme;
}

/**
 * Whether hostname, as URL parses it, is localhost or a loopback IP. URL
 * writes an IPv4-mapped address such as [::ffff:127.0.0.1] in hex, as
 * [::ffff:7f00:1], and the server counts it as loopback too.
 */
function isLoopback(hostname: string): boolean {
  const host = hostname.toLowerCase();
  return (
    host === 'localhost' ||
    host === '[::1]' ||
    /^\[::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}\]$/.test(host) ||
    /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(host)
  );
}

/**
 * The items of scopes that hold a comma. Such a scope is valid, but more
 * often a list typed as the CLI's --scopes takes it.
 */
export function scopesWithComma(scopes: string[]): string[] {
  return scopes.filter((scope) => scope.includes(','));
}

/**
 * The items of scopes that are not scope tokens of RFC 6749, section 3.3:
 * printable ASCII without spaces, quotes, or backslashes.
 */
export function invalidScopes(scopes: string[]): string[] {
  return scopes.filter((scope) => !/^[\x21\x23-\x5b\x5d-\x7e]+$/.test(scope));
}

/**
 * The authorization parameters typed one key=value per line, split at the
 * first '=' and not decoded, as the CLI's --auth-param takes them, so a
 * value may hold '=' and '&'. It is null when a line has no key or no
 * '=', or a key comes twice. The server checks the names and values.
 */
export function parseAuthorizationParams(
  raw: string
): Record<string, string> | null {
  const params = new Map<string, string>();
  for (const line of raw.split(/\r?\n/)) {
    if (line.trim() === '') continue;
    const at = line.indexOf('=');
    const key = line.slice(0, at).trim();
    if (at < 0 || key === '' || params.has(key)) return null;
    params.set(key, line.slice(at + 1));
  }
  return Object.fromEntries(params);
}

/**
 * The items of hosts that are not a hostname or host:port, with no scheme,
 * user, path, or wildcard.
 */
export function invalidBoundHosts(hosts: string[]): string[] {
  return hosts.filter((host) => {
    if (/[\s/\\*@?#]/.test(host) || host.endsWith(':')) return true;
    try {
      return new URL(`https://${host}`).hostname === '';
    } catch {
      return true;
    }
  });
}

/** Whether a browser can sign in an account through app on this server. */
export function canSignIn(
  app: OAuthApp,
  redirects: ConnectionRedirect[]
): boolean {
  return (
    !!app.endpoints?.authorizeUrl &&
    (app.clientType === OAuthClientType.web ||
      app.clientType === OAuthClientType.desktop) &&
    !!signInRedirect(app.clientType, redirects)
  );
}

/**
 * Whether app signs in an account with a code entered on another device:
 * a public client with a device authorization URL.
 */
export function canUseDeviceCode(app: OAuthApp): boolean {
  return (
    app.clientType === OAuthClientType.public && !!app.endpoints?.deviceUrl
  );
}

/**
 * Whether a new oauth2 connection can use app: to sign in an account, or,
 * for an admin, with the client credentials grant, which needs a secret.
 * With deviceCode, an app that signs in only with the device code grant
 * fits too; the notification connection refuses that grant.
 */
export function fitsOAuth2(
  app: OAuthApp,
  isAdmin: boolean,
  redirects: ConnectionRedirect[],
  { deviceCode = false }: { deviceCode?: boolean } = {}
): boolean {
  return (
    app.provider === ConnectionProviderName.oauth2 &&
    app.kind === OAuthAppKind.byo &&
    app.status === OAuthAppStatus.ok &&
    (canSignIn(app, redirects) ||
      (deviceCode && canUseDeviceCode(app)) ||
      (isAdmin && app.clientSecretConfigured))
  );
}
