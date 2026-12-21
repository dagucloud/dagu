// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  CreateConnectionRequestGrant,
  ModelAuth,
  ModelProtocolName,
  type components,
} from '@/api/v1/schema';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import React from 'react';
import { Field } from './OAuth2Steps';
import {
  CUSTOM_PRESET,
  SHARED_KEY,
  type ModelDraft,
  type ModelProtocolDraft,
  draftForPreset,
  isPlainHttp,
  servedProtocols,
} from './model';
import { NameField, TokenReadWarning } from './shared';

type ModelPreset = components['schemas']['ModelPreset'];

const AUTH_LABELS: Record<ModelAuth, string> = {
  [ModelAuth.x_api_key]: 'x-api-key',
  [ModelAuth.x_goog_api_key]: 'x-goog-api-key',
  [ModelAuth.bearer]: 'Authorization: Bearer',
};

/**
 * Names a new model connection and picks its preset, which fills the
 * protocols, base URLs, and auth forms, then its key. The key field is
 * uncontrolled, so its value lives only in the field; keyRef reads it to
 * send it, and onKeyEntered tells whether it holds one. With share, the
 * key may also be a shared key, and share shows where Share attaches it.
 */
export function ModelConnectionStep({
  workspace,
  name,
  nameValid,
  taken,
  onName,
  presets,
  draft,
  onDraft,
  keyRef,
  onKeyEntered,
  share,
}: {
  workspace: string;
  name: string;
  nameValid: boolean;
  taken: boolean;
  onName: (name: string) => void;
  presets: ModelPreset[];
  draft: ModelDraft;
  onDraft: (draft: ModelDraft) => void;
  keyRef: React.RefObject<HTMLInputElement | null>;
  onKeyEntered: (entered: boolean) => void;
  share?: React.ReactNode;
}): React.ReactElement {
  const { ts } = useI18n();
  const preset = presets.find((item) => item.name === draft.preset);
  const custom = draft.preset === CUSTOM_PRESET;
  const served = servedProtocols(draft);
  const holdsKey = draft.grant !== CreateConnectionRequestGrant.none;
  const plainHttp =
    holdsKey &&
    (served.some(([, protocol]) => isPlainHttp(protocol.baseUrl)) ||
      (custom && isPlainHttp(draft.modelsUrl)));

  function setProtocol(
    protocol: ModelProtocolName,
    change: Partial<ModelProtocolDraft>
  ) {
    const current = draft.protocols[protocol];
    if (!current) return;
    // A models URL reads through a served protocol only, so dropping the
    // chosen one asks for another.
    const dropsModels =
      change.served === false && draft.modelsProtocol === protocol;
    onDraft({
      ...draft,
      protocols: { ...draft.protocols, [protocol]: { ...current, ...change } },
      modelsProtocol: dropsModels ? '' : draft.modelsProtocol,
    });
  }

  const needsModelsProtocol =
    draft.modelsUrl.trim() !== '' && draft.modelsProtocol === '';

  return (
    <div className="space-y-3">
      <NameField
        workspace={workspace}
        name={name}
        nameValid={nameValid}
        taken={taken}
        onName={onName}
        placeholder="anthropic-main"
      />
      <div className="space-y-1.5">
        <Label htmlFor="model-preset">{ts('Preset')}</Label>
        <Select
          value={draft.preset}
          onValueChange={(value) => {
            const picked = presets.find((item) => item.name === value);
            if (!picked) return;
            // A key entered for one provider is never sent to another.
            if (keyRef.current) keyRef.current.value = '';
            onKeyEntered(false);
            onDraft(draftForPreset(picked));
          }}
        >
          <SelectTrigger id="model-preset" className="h-8">
            <SelectValue placeholder={ts('Pick a provider')} />
          </SelectTrigger>
          <SelectContent>
            {presets.map((item) => (
              <SelectItem key={item.name} value={item.name}>
                {item.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <p className="text-xs text-muted-foreground">
          {ts(
            'The preset fills the protocols, base URLs, and auth forms. custom serves any provider.'
          )}
        </p>
      </div>

      {preset && (
        <fieldset className="space-y-2">
          <legend className="mb-1 font-medium">{ts('Protocols')}</legend>
          {preset.protocols.map((row) => {
            const protocol = draft.protocols[row.protocol];
            if (!protocol) return null;
            const id = `model-${row.protocol}`;
            return (
              <div
                key={row.protocol}
                className="space-y-1.5 rounded-md border border-border p-2"
              >
                <div className="flex items-center gap-2">
                  <Checkbox
                    id={id}
                    checked={protocol.served}
                    onCheckedChange={(checked) =>
                      setProtocol(row.protocol, { served: checked === true })
                    }
                  />
                  <Label htmlFor={id} className="font-mono">
                    {row.protocol}
                  </Label>
                </div>
                {protocol.served && (
                  <div className="grid gap-2 sm:grid-cols-[1fr_200px]">
                    <Input
                      id={`${id}-url`}
                      aria-label={ts('Base URL of {protocol}', {
                        protocol: row.protocol,
                      })}
                      value={protocol.baseUrl}
                      onChange={(event) =>
                        setProtocol(row.protocol, {
                          baseUrl: event.target.value,
                        })
                      }
                      placeholder="https://"
                      autoComplete="off"
                      className="h-8"
                    />
                    <Select
                      value={protocol.auth}
                      onValueChange={(value) =>
                        setProtocol(row.protocol, { auth: value as ModelAuth })
                      }
                    >
                      <SelectTrigger
                        className="h-8"
                        aria-label={ts('Auth of {protocol}', {
                          protocol: row.protocol,
                        })}
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {Object.values(ModelAuth).map((auth) => (
                          <SelectItem key={auth} value={auth}>
                            {AUTH_LABELS[auth]}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                )}
              </div>
            );
          })}
        </fieldset>
      )}

      {custom && (
        <Field
          id="model-models-url"
          label={ts('Models URL')}
          error={
            needsModelsProtocol
              ? ts('Pick the protocol that reads the models URL.')
              : undefined
          }
          hint={ts(
            'Optional. Dagu reads the model list here with the key and auth of the protocol you pick. Without one, the connection has no model list.'
          )}
        >
          <div className="grid gap-2 sm:grid-cols-[1fr_200px]">
            <Input
              id="model-models-url"
              value={draft.modelsUrl}
              onChange={(event) =>
                onDraft({ ...draft, modelsUrl: event.target.value })
              }
              placeholder="https://"
              autoComplete="off"
              className="h-8"
            />
            <Select
              value={draft.modelsProtocol}
              onValueChange={(value) =>
                onDraft({
                  ...draft,
                  modelsProtocol: value as ModelProtocolName,
                })
              }
            >
              <SelectTrigger
                className="h-8"
                aria-label={ts('Protocol of the models URL')}
                aria-invalid={needsModelsProtocol}
                aria-describedby={
                  needsModelsProtocol ? 'model-models-url-error' : undefined
                }
              >
                <SelectValue placeholder={ts('Protocol')} />
              </SelectTrigger>
              <SelectContent>
                {served.map(([protocol]) => (
                  <SelectItem key={protocol} value={protocol}>
                    {protocol}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
        </Field>
      )}

      {preset && (
        <fieldset className="space-y-1.5">
          <legend className="mb-1 font-medium">{ts('Key')}</legend>
          {[
            {
              grant: CreateConnectionRequestGrant.api_key,
              label: ts('Own key'),
              description: ts(
                'Dagu keeps the key encrypted and never shows it again.'
              ),
            },
            ...(share
              ? [
                  {
                    grant: SHARED_KEY,
                    label: ts('Shared key'),
                    description: ts(
                      'One key that several namespaces or workspaces use: each one you share it with gets a connection of this name.'
                    ),
                  },
                ]
              : []),
            // Only a local model runs without a key.
            ...(preset.local
              ? [
                  {
                    grant: CreateConnectionRequestGrant.none,
                    label: ts('No key'),
                    description: ts('For a local model that takes no key.'),
                  },
                ]
              : []),
          ].map((choice) => (
            <label
              key={choice.grant}
              className={cn(
                'flex cursor-pointer items-start gap-2 rounded-md border border-border p-2',
                draft.grant === choice.grant && 'border-border-strong bg-muted'
              )}
            >
              <input
                type="radio"
                name="model-grant"
                className="mt-1"
                checked={draft.grant === choice.grant}
                onChange={() => {
                  if (choice.grant === CreateConnectionRequestGrant.none) {
                    onKeyEntered(false);
                  }
                  onDraft({
                    ...draft,
                    grant: choice.grant as ModelDraft['grant'],
                  });
                }}
              />
              <span>
                <span className="block font-medium">{choice.label}</span>
                <span className="block text-xs text-muted-foreground">
                  {choice.description}
                </span>
              </span>
            </label>
          ))}
          {holdsKey && (
            <KeyField
              id="model-key"
              keyRef={keyRef}
              onKeyEntered={onKeyEntered}
            />
          )}
        </fieldset>
      )}
      {preset && draft.grant === SHARED_KEY && share}
      {plainHttp && <PlainHttpWarning />}
      <TokenReadWarning />
    </div>
  );
}

/**
 * The password field of a key, a model key by default. It is uncontrolled,
 * so the key lives in no state; whoever sends it clears the field after
 * each request.
 */
export function KeyField({
  id,
  label,
  keyRef,
  onKeyEntered,
}: {
  id: string;
  label?: string;
  keyRef: React.RefObject<HTMLInputElement | null>;
  onKeyEntered: (entered: boolean) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-1">
      <Label htmlFor={id}>{label ?? ts('API key')}</Label>
      <Input
        id={id}
        ref={keyRef}
        type="password"
        defaultValue=""
        // The server ignores a blank key, so only a nonblank one counts.
        onChange={(event) => onKeyEntered(event.target.value.trim() !== '')}
        autoComplete="off"
        spellCheck={false}
        className="h-8"
      />
    </div>
  );
}

/** Says that a key sent over http crosses the network unencrypted. */
export function PlainHttpWarning(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <p role="status" className="rounded-md bg-warning/10 p-2 text-xs">
      {ts(
        'A URL uses http, so the key crosses the network unencrypted. Use http only on a network you trust.'
      )}
    </p>
  );
}
