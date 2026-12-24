// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SquareTerminal } from 'lucide-react';
import { useState } from 'react';
import { Link } from 'react-router-dom';
import { NodeStatus, SandboxLimit, type components } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useI18n } from '@/i18n/I18nProvider';
import { isHarnessStep } from '@/lib/harness-step';
import {
  TerminalUnavailableHint,
  useTerminalBlock,
} from '@/pages/sandboxes/TerminalUnavailable';
import { sandboxTerminalLink } from '@/pages/sandboxes/terminal';
import type { ApiNode } from '../contracts';

type NodeSandbox = components['schemas']['NodeSandbox'];

// The refused destinations shown before the user asks for all of them.
const REFUSED_SHOWN = 5;
// The characters of a digest shown after its algorithm.
const DIGEST_SHOWN = 12;

/**
 * The sandbox of the latest attempt of a step: its name, its image and the
 * digest of that, each limit that it reached, and the destinations that it
 * refused. A `harness.run` step that failed in a named sandbox offers an
 * admin the terminal of that sandbox, where its CLI can be signed in.
 */
export function StepSandbox({
  node,
  sandbox,
}: {
  node: ApiNode;
  sandbox: NodeSandbox;
}) {
  const { ts } = useI18n();
  const limits = sandbox.limits ?? [];
  const refused = sandbox.refused ?? [];
  return (
    <section
      className="space-y-1 text-xs text-muted-foreground"
      aria-label={ts('Sandbox')}
      data-testid="ww-step-sandbox"
    >
      <div className="font-medium">{ts('Sandbox')}</div>
      <div className="break-words">
        <span className="font-mono text-foreground/80">
          {sandbox.name ?? ts('A sandbox of the run')}
        </span>
        {sandbox.image && (
          <>
            {' · '}
            <span className="font-mono" title={sandbox.digest}>
              {sandbox.image}
              {sandbox.digest && `@${shortDigest(sandbox.digest)}`}
            </span>
          </>
        )}
      </div>
      {limits.length > 0 && (
        <div className="flex flex-wrap items-center gap-1">
          {limits.map((limit) => (
            <Badge key={limit} variant="warning" size="sm">
              {limit === SandboxLimit.memory
                ? ts('Reached its memory limit')
                : ts('Reached its disk limit')}
            </Badge>
          ))}
        </div>
      )}
      {refused.length > 0 && <RefusedList refused={refused} />}
      {sandbox.name &&
        isHarnessStep(node.step) &&
        node.status === NodeStatus.Failed && (
          <SandboxTerminal name={sandbox.name} />
        )}
    </section>
  );
}

function shortDigest(digest: string): string {
  const [algorithm, hex] = digest.split(':', 2);
  return hex && hex.length > DIGEST_SHOWN
    ? `${algorithm}:${hex.slice(0, DIGEST_SHOWN)}…`
    : digest;
}

function RefusedList({ refused }: { refused: string[] }) {
  const { ts } = useI18n();
  const [all, setAll] = useState(false);
  const shown = all ? refused : refused.slice(0, REFUSED_SHOWN);
  return (
    <div>
      <div>
        {ts('Refused destinations ({count})', { count: refused.length })}
      </div>
      <ul className="font-mono text-foreground/80">
        {shown.map((destination) => (
          <li key={destination} className="break-words">
            {destination}
          </li>
        ))}
      </ul>
      {refused.length > REFUSED_SHOWN && (
        <Button
          type="button"
          variant="link"
          size="xs"
          className="h-auto px-0"
          aria-expanded={all}
          onClick={() => setAll(!all)}
        >
          {all
            ? ts('Show less')
            : ts('Show all {count}', { count: refused.length })}
        </Button>
      )}
    </div>
  );
}

/**
 * Opens the terminal of the sandbox, or says why it cannot open: the web
 * terminal is off, or the run is on a remote node, while the terminal opens
 * on this server.
 */
function SandboxTerminal({ name }: { name: string }) {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const remoteNode = useRemoteNode();
  const block = useTerminalBlock(remoteNode);
  const namespace = useRequestNamespace();
  if (!isAdmin) return null;
  if (block) {
    return (
      <p className="pt-1">
        <TerminalUnavailableHint block={block} remoteNode={remoteNode} />
      </p>
    );
  }
  return (
    <div className="pt-1">
      <Button asChild variant="outline" size="xs">
        <Link {...sandboxTerminalLink({ name, namespace })}>
          <SquareTerminal aria-hidden="true" />
          {ts('Open the sandbox terminal to sign in')}
        </Link>
      </Button>
    </div>
  );
}
