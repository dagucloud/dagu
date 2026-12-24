// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useNavigate } from 'react-router-dom';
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
import {
  TerminalUnavailableHint,
  useTerminalBlock,
} from './TerminalUnavailable';
import { sandboxTerminalLink } from './terminal';

// The names of sandboxes (Spec 117, "The Field sandbox").
const SANDBOX_NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;

/**
 * Asks for the sandbox to open a terminal in, which the terminal makes if
 * there is none, and opens the terminal page there. While the terminal of
 * a sandbox of remoteNode cannot open, it says why instead.
 */
export function NewTerminalDialog({
  open,
  remoteNode,
  onClose,
}: {
  open: boolean;
  remoteNode: string;
  onClose: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const navigate = useNavigate();
  const block = useTerminalBlock(remoteNode);
  const {
    enabled: namespacesOn,
    namespaces,
    namespace: selected,
  } = useNamespaces();
  const [name, setName] = React.useState('');
  const [image, setImage] = React.useState('');
  const [namespace, setNamespace] = React.useState(selected);
  const [submitted, setSubmitted] = React.useState(false);
  const nameHintId = React.useId();
  const nameId = React.useId();
  const imageId = React.useId();

  React.useEffect(() => {
    if (!open) return;
    setName('');
    setImage('');
    setNamespace(selected);
    setSubmitted(false);
  }, [open, selected]);

  const invalid = !SANDBOX_NAME.test(name);

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    setSubmitted(true);
    if (invalid) return;
    const link = sandboxTerminalLink({
      name,
      namespace: namespacesOn ? namespace : '',
      image: image.trim(),
    });
    navigate(link.to, { state: link.state });
  };

  return (
    <Dialog open={open} onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{ts('Open a terminal in a sandbox')}</DialogTitle>
          <DialogDescription>
            {ts(
              'A shell in the sandbox, to look around or to sign a CLI in. If there is no sandbox of the name, the terminal makes one with the defaults of the field sandbox.'
            )}
          </DialogDescription>
        </DialogHeader>
        {block ? (
          <>
            <p className="text-sm">
              <TerminalUnavailableHint block={block} remoteNode={remoteNode} />
            </p>
            <DialogFooter>
              <Button type="button" variant="ghost" onClick={onClose}>
                {ts('Close')}
              </Button>
            </DialogFooter>
          </>
        ) : (
          <form onSubmit={submit} className="space-y-4" noValidate>
            <div className="space-y-1.5">
              <Label htmlFor={nameId}>{ts('Name')}</Label>
              <Input
                id={nameId}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="dev"
                aria-describedby={nameHintId}
                aria-invalid={submitted && invalid ? true : undefined}
                autoComplete="off"
                spellCheck={false}
                className="font-mono"
                autoFocus
              />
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
            </div>
            <div className="space-y-1.5">
              <Label htmlFor={imageId}>{ts('Image (optional)')}</Label>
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
                  'The image of a new sandbox. The terminal fails for a sandbox made from another image.'
                )}
              </p>
            </div>
            {namespacesOn && (
              <div className="space-y-1.5">
                <Label>{ts('Namespace')}</Label>
                <Select value={namespace} onValueChange={setNamespace}>
                  <SelectTrigger aria-label={ts('Namespace')}>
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
            <DialogFooter>
              <Button type="button" variant="ghost" onClick={onClose}>
                {ts('Cancel')}
              </Button>
              <Button type="submit" variant="primary">
                {ts('Open terminal')}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  );
}
