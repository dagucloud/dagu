// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionProviderName,
  OAuthAppKind,
  OAuthAppStatus,
  type components,
} from '@/api/v1/schema';
import { EndpointProblem, canSignIn, endpointProblem } from './oauth2';

type OAuthApp = components['schemas']['OAuthApp'];
type ConnectionRedirect = components['schemas']['ConnectionRedirect'];
type ConnectionTool = components['schemas']['ConnectionTool'];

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

/**
 * Whether a new mcp connection can name app in place of discovery and
 * sign in through it on this server.
 */
export function fitsMCP(
  app: OAuthApp,
  redirects: ConnectionRedirect[]
): boolean {
  return (
    app.provider === ConnectionProviderName.mcp &&
    app.kind === OAuthAppKind.byo &&
    app.status === OAuthAppStatus.ok &&
    canSignIn(app, redirects)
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

/** Whether the tool's MCP server annotates it as read-only. */
export function isReadOnlyTool(tool: ConnectionTool): boolean {
  return tool.annotations?.readOnlyHint === true;
}

/**
 * Whether the tool's MCP server annotates it as destructive. MCP gives the
 * hint a meaning only for a tool that is not read-only, and a tool without
 * the hint is not marked.
 */
export function isDestructiveTool(tool: ConnectionTool): boolean {
  return !isReadOnlyTool(tool) && tool.annotations?.destructiveHint === true;
}
