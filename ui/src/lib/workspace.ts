// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

export const WORKSPACE_LABEL_KEY = 'workspace';
export const WORKSPACE_LABEL_PREFIX = `${WORKSPACE_LABEL_KEY}=`;

const WORKSPACE_NAME_PATTERN = /^[A-Za-z0-9_-]+$/;
// Names that the server keeps for its own scopes.
const RESERVED_WORKSPACE_NAMES = new Set(['all', 'default', 'global']);

export function sanitizeWorkspaceName(name: string): string {
  const trimmed = name.trim();
  return isValidWorkspaceName(trimmed) ? trimmed : '';
}

export function isValidWorkspaceName(name: string): boolean {
  return (
    WORKSPACE_NAME_PATTERN.test(name) &&
    !RESERVED_WORKSPACE_NAMES.has(name.toLowerCase())
  );
}

export function workspaceLabel(name: string): string | undefined {
  const sanitized = sanitizeWorkspaceName(name);
  if (!sanitized || !isValidWorkspaceName(sanitized)) {
    return undefined;
  }
  return `${WORKSPACE_LABEL_PREFIX}${sanitized}`;
}

export function isWorkspaceLabel(label: string): boolean {
  return label.toLowerCase().startsWith(WORKSPACE_LABEL_PREFIX);
}

export function withoutWorkspaceLabels(labels: string[] = []): string[] {
  return labels.filter((label) => !isWorkspaceLabel(label));
}

export function withWorkspaceLabel(
  labels: string[] = [],
  workspaceName: string
): string[] {
  const label = workspaceLabel(workspaceName);
  const filtered = withoutWorkspaceLabels(labels);
  return label ? [...filtered, label] : filtered;
}

export function workspaceNameFromLabels(labels: string[] = []): string {
  let workspaceName = '';
  for (const label of labels) {
    if (!isWorkspaceLabel(label)) {
      continue;
    }
    const value = sanitizeWorkspaceName(
      label.slice(WORKSPACE_LABEL_PREFIX.length)
    );
    if (!value) {
      return '';
    }
    if (workspaceName && workspaceName !== value) {
      return '';
    }
    workspaceName = value;
  }
  return workspaceName;
}
