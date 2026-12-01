// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionProviderName,
  OAuthAppKind,
  OAuthAppStatus,
  type components,
} from '@/api/v1/schema';
import { EndpointProblem, endpointProblem } from './oauth2';

type OAuthApp = components['schemas']['OAuthApp'];

/**
 * The client a new mcp connection asks for: the server's automatic choice,
 * one kind that discovery obtains, or an mcp app an admin added, which
 * skips discovery.
 */
export enum MCPClientChoice {
  auto = 'auto',
  cimd = 'cimd',
  dcr = 'dcr',
  app = 'app',
}

// The consent errors with which an authorization server refuses a Client
// ID Metadata Document as a client ID, as internal/connection/connect/
// mcpauth names them.
const CIMD_REFUSALS = [
  'invalid_client',
  'unauthorized_client',
  'invalid_request',
];

/**
 * The problem with raw as an MCP server URL, or null when it is HTTPS and
 * holds no credential or fragment. The rules are those of CanonicalResource
 * in internal/connection/endpoint.go; the server stays the judge.
 */
export function resourceProblem(raw: string): EndpointProblem | null {
  const problem = endpointProblem(raw);
  if (problem) return problem;
  // endpointProblem lets plain HTTP to a loopback address through, but a
  // connection's token goes only over HTTPS.
  return new URL(raw.trim()).protocol === 'https:'
    ? null
    : EndpointProblem.scheme;
}

/** Whether a new mcp connection can name app in place of discovery. */
export function fitsMCP(app: OAuthApp): boolean {
  return (
    app.provider === ConnectionProviderName.mcp &&
    app.kind === OAuthAppKind.byo &&
    app.status === OAuthAppStatus.ok
  );
}

/**
 * Whether reason, a failed session's, says that the authorization server
 * refused app, a cimd client. The reason starts with the consent error.
 */
export function cimdRefused(
  app: OAuthApp | undefined,
  reason: string | undefined
): boolean {
  if (app?.kind !== OAuthAppKind.cimd || !reason) return false;
  const code = reason.split(':', 1)[0]?.trim() ?? '';
  return CIMD_REFUSALS.includes(code);
}
