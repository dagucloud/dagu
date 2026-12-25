// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { Link } from 'react-router-dom';
import type { components } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useI18n } from '@/i18n/I18nProvider';
import { selectableNamespaces } from '@/lib/namespace';
import { useShellAccess } from './access';
import { isSandboxOf, sandboxPath, type SandboxTarget } from './paths';
import { ShellCommand, shellCommand } from './ShellCommand';

type Sandbox = components['schemas']['Sandbox'];

// The names of sandboxes (Spec 117, "The Field sandbox").
const SANDBOX_NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;

/** What the dialog starts with. */
export type NewSandboxValues = {
  name: string;
  /** Empty while namespaces are off. */
  namespace: string;
  image: string;
};

/**
 * Asks for the name, the image, and the namespace of a new sandbox, and
 * passes them to onCreate, which makes the sandbox and opens its terminal.
 * A name that a sandbox of sandboxes has is refused, with a link to its
 * page. While the web terminal cannot open the shell, the dialog gives the
 * command that makes the sandbox on its host instead.
 */
export function NewSandboxDialog({
  initial,
  remoteNode,
  sandboxes,
  onClose,
  onCreate,
}: {
  initial: NewSandboxValues;
  remoteNode: string;
  sandboxes: Sandbox[];
  onClose: () => void;
  onCreate: (target: SandboxTarget, image: string) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const { enabled: namespacesOn, namespaces } = useNamespaces();
  const [name, setName] = React.useState(initial.name);
  const [image, setImage] = React.useState(initial.image);
  const [namespace, setNamespace] = React.useState(initial.namespace);
  const [submitted, setSubmitted] = React.useState(false);
  const access = useShellAccess(remoteNode, namespace);
  const nameHintId = React.useId();
  const nameId = React.useId();
  const imageId = React.useId();

  const target: SandboxTarget = {
    name,
    namespace: namespacesOn ? namespace : '',
    deletedNamespaceId: '',
  };
  const invalid = !SANDBOX_NAME.test(name);
  const existing = sandboxes.some((sandbox) => isSandboxOf(sandbox, target));

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    setSubmitted(true);
    if (invalid || existing || access !== 'open') return;
    onCreate(target, image.trim());
  };

  return (
    <Dialog open onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={submit} className="min-w-0 space-y-4" noValidate>
          <DialogHeader>
            <DialogTitle>{ts('New sandbox')}</DialogTitle>
            <DialogDescription>
              {ts(
                'Dagu makes the sandbox and opens a terminal in it, where you can install tools or sign a CLI in. It keeps the sandbox until a person deletes it.'
              )}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-1.5">
            <Label htmlFor={nameId}>{ts('Name')}</Label>
            <Input
              id={nameId}
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="dev"
              aria-describedby={nameHintId}
              aria-invalid={(submitted && invalid) || existing || undefined}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              autoFocus
            />
            {existing ? (
              <p
                id={nameHintId}
                role="alert"
                className="text-xs text-destructive"
              >
                {ts('A sandbox of this name exists.')}{' '}
                <Link
                  to={sandboxPath(target)}
                  onClick={onClose}
                  className="font-medium text-primary hover:underline"
                >
                  {ts('Open its page')}
                </Link>
              </p>
            ) : (
              <p
                id={nameHintId}
                className={
                  submitted && invalid
                    ? 'text-xs text-destructive'
                    : 'text-xs text-muted-foreground'
                }
              >
                {ts(
                  '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.'
                )}
              </p>
            )}
          </div>
          <div className="space-y-1.5">
            <Label htmlFor={imageId}>{ts('Image')}</Label>
            <Input
              id={imageId}
              value={image}
              onChange={(e) => setImage(e.target.value)}
              placeholder="ubuntu:24.04"
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
            <p className="text-xs text-muted-foreground">
              {ts(
                'Leave it empty for the default image, with Node.js, Python, git, and a C compiler.'
              )}
            </p>
          </div>
          {namespacesOn && (
            <div className="space-y-1.5">
              <Label>{ts('Namespace')}</Label>
              <Select value={namespace} onValueChange={setNamespace}>
                <SelectTrigger aria-label={ts('Namespace')} className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {selectableNamespaces(namespaces).map((p) => (
                    <SelectItem key={p.name} value={p.name}>
                      {p.displayName}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          {(access === 'off' || access === 'remote') && (
            <ShellCommand
              block={access}
              remoteNode={remoteNode}
              command={shellCommand(
                name || 'NAME',
                target.namespace,
                image.trim()
              )}
            />
          )}
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={onClose}>
              {access === 'open' ? ts('Cancel') : ts('Close')}
            </Button>
            {access === 'open' && (
              <Button type="submit" variant="primary" disabled={existing}>
                {ts('Create')}
              </Button>
            )}
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
