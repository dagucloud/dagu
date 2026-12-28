// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionIdentityScope, type components } from '@/api/v1/schema';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import {
  scopeHint,
  scopeLabel,
  settingText,
} from '@/features/identities/settings';
import { useI18n } from '@/i18n/I18nProvider';
import React from 'react';
import { type IdentityDraft, draftScope } from './identity';
import { Field } from './OAuth2Steps';
import { NameField } from './shared';

type IdentityField = components['schemas']['ConnectionIdentityField'];

/**
 * Names a new identity connection and asks for the settings that the server
 * lists for its provider, none of which is a secret. The connection's page
 * then shows how to make the provider trust this server.
 */
export function IdentityConnectionStep({
  name,
  nameValid,
  taken,
  onName,
  fields,
  draft,
  onDraft,
}: {
  name: string;
  nameValid: boolean;
  taken: boolean;
  onName: (name: string) => void;
  fields: IdentityField[];
  draft: IdentityDraft;
  onDraft: (draft: IdentityDraft) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-3">
      <p>{ts('No secret is stored. Set up trust on the next page.')}</p>
      <NameField
        name={name}
        nameValid={nameValid}
        taken={taken}
        onName={onName}
        placeholder={`${draft.provider}-main`}
      />
      <IdentityFields fields={fields} draft={draft} onDraft={onDraft} />
    </div>
  );
}

/** Asks for the settings of an identity: fields, as the server lists them. */
export function IdentityFields({
  fields,
  draft,
  onDraft,
}: {
  fields: IdentityField[];
  draft: IdentityDraft;
  onDraft: (draft: IdentityDraft) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const scope = draftScope(draft, fields);
  // Both parts keep the server's order.
  const ordered = [
    ...fields.filter((field) => field.required),
    ...fields.filter((field) => !field.required),
  ];

  function set(setting: string, value: string) {
    onDraft({ ...draft, settings: { ...draft.settings, [setting]: value } });
  }

  return (
    <div className="space-y-3">
      {ordered.map((field) => {
        const id = `identity-${field.name}`;
        const text = settingText(field.name);
        if (field.name === 'scope') {
          return (
            <div key={field.name} className="space-y-1">
              <Label htmlFor={id}>{ts(text.label)}</Label>
              <Select
                value={scope}
                onValueChange={(value) => set(field.name, value)}
              >
                <SelectTrigger id={id} className="h-8">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {Object.values(ConnectionIdentityScope).map((value) => (
                    <SelectItem key={value} value={value}>
                      {ts(scopeLabel(value))}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-xs text-muted-foreground">
                {ts(scopeHint(scope))}
              </p>
            </div>
          );
        }
        return (
          <Field
            key={field.name}
            id={id}
            label={
              field.required
                ? ts(text.label)
                : ts('{setting} (optional)', { setting: ts(text.label) })
            }
            hint={text.hint && ts(text.hint)}
          >
            <Input
              id={id}
              value={draft.settings[field.name] ?? ''}
              onChange={(event) => set(field.name, event.target.value)}
              placeholder={field.default ?? text.example}
              autoComplete="off"
              className="h-8"
            />
          </Field>
        );
      })}
    </div>
  );
}
