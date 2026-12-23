// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ExternalLink, Loader2 } from 'lucide-react';
import React, { useEffect, useId, useState } from 'react';
import {
  ConnectionIdentityScope,
  ConnectionProviderName,
  type components,
} from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { CommandBlock } from '@/components/SetupSteps';
import { AutocompleteInput } from '@/components/ui/autocomplete-input';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { TabStrip, tabStripTabId } from '@/components/ui/tab-strip';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import { useI18n } from '@/i18n/I18nProvider';
import { workspaceTargetQueryForWorkspace } from '@/lib/workspace';
import {
  CopyableValue,
  GLOBAL_WORKSPACE,
  PROVIDER_LABELS,
} from '@/pages/connections/shared';
import {
  ISSUER_SOURCE_TEXTS,
  SETUP_ERROR_TEXTS,
  SETUP_NOTE_TEXTS,
  TRUST_BOUNDARY_TEXT,
  scopeHint,
} from './settings';
import {
  type IdentitySetupRequest,
  type IdentitySetupResponse,
  useIdentitySetup,
} from './useIdentitySetup';

type CloudFormation = components['schemas']['IdentityCloudFormation'];

/** What a person types settles for this long before a setup is asked for. */
const TYPING_MS = 400;

const DAG_SUGGESTIONS = 20;

type Form = 'terraform' | 'cli' | 'cloudformation';

const FORM_LABELS: Record<Form, string> = {
  terraform: 'Terraform',
  cli: 'CLI',
  cloudformation: 'CloudFormation',
};

/** What a provider holds before the setup, which only the admin knows. */
type Existing = Partial<
  Pick<
    IdentitySetupRequest,
    'providerExists' | 'poolExists' | 'managedIdentity'
  >
>;

/** The questions about what exists, as keys of the static messages. */
const EXISTING_QUESTIONS: Partial<
  Record<
    ConnectionProviderName,
    { field: 'providerExists' | 'poolExists'; label: string }[]
  >
> = {
  [ConnectionProviderName.aws]: [
    {
      field: 'providerExists',
      label:
        'The AWS account already has an IAM OIDC provider for this issuer, as from an earlier setup',
    },
  ],
  [ConnectionProviderName.gcp]: [
    { field: 'poolExists', label: 'The workload identity pool exists' },
    {
      field: 'providerExists',
      label: 'The pool’s provider exists, as from an earlier setup',
    },
  ],
  [ConnectionProviderName.vault]: [
    {
      field: 'providerExists',
      label:
        'The JWT auth method exists at this mount, as from an earlier setup',
    },
  ],
};

/** The providers whose setup holds the server's public keys. */
const HOLDS_KEYS: ReadonlySet<ConnectionProviderName> = new Set([
  ConnectionProviderName.gcp,
  ConnectionProviderName.vault,
]);

/**
 * What the provider of an identity must trust, the claims of its tokens, and
 * the documents that make it do so, each to copy. It asks for what the server
 * cannot know: what the provider already holds, and, for an identity that
 * trusts one DAG, which one, unless dag names it.
 */
export function IdentitySetup({
  identity,
  provider,
  scope,
  dag,
  workspace,
  remoteNode,
}: {
  /** The identity: a connection, or a provider with its settings. */
  identity: Pick<IdentitySetupRequest, 'connection' | 'provider' | 'identity'>;
  /** The identity's provider, or undefined while the page does not know it. */
  provider?: ConnectionProviderName;
  scope?: ConnectionIdentityScope;
  /** The file name of the DAG whose tokens the setup is for. */
  dag?: string;
  /** The workspace whose connections the identity is of. */
  workspace: string;
  remoteNode: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const { enabled: namespacesEnabled } = useNamespaces();
  const [pickedDAG, setPickedDAG] = useState('');
  const [existing, setExisting] = useState<Existing>({});
  // Kept here, so the next answer shows in the form that was picked.
  const [form, setForm] = useState<Form>('terraform');
  const picksDAG = !dag && scope === ConnectionIdentityScope.dag;
  const file = dag ?? (picksDAG ? pickedDAG : '');

  const managed = existing.managedIdentity && {
    resourceGroup: existing.managedIdentity.resourceGroup.trim(),
    name: existing.managedIdentity.name.trim(),
  };
  // Half a managed identity names none, so it waits for the other half.
  const ready =
    (!picksDAG || file !== '') &&
    (!managed || (managed.name !== '' && managed.resourceGroup !== ''));
  const body = JSON.stringify({
    ...identity,
    ...existing,
    ...(managed ? { managedIdentity: managed } : {}),
    ...(file ? { dag: file } : {}),
  });
  const settled = useDebouncedValue(body, TYPING_MS);
  const { setup, error, retry } = useIdentitySetup(
    ready && settled === body
      ? (JSON.parse(body) as IdentitySetupRequest)
      : null,
    {
      remoteNode,
      // While namespaces are on, the page's namespace owns its connections.
      ...(namespacesEnabled ? {} : { workspace }),
    }
  );
  // A connection that a DAG names tells its provider only in the answer. The
  // questions stay while another answer is on its way.
  const [answered, setAnswered] = useState<ConnectionProviderName>();
  if (setup && setup.provider !== answered) setAnswered(setup.provider);
  const asked = provider ?? answered;

  return (
    <div className="space-y-3 text-sm">
      {picksDAG && (
        <DAGPicker
          hint={scopeHint(provider, ConnectionIdentityScope.dag)}
          onPick={setPickedDAG}
          workspace={workspace}
          remoteNode={remoteNode}
        />
      )}
      {!provider && answered && (
        <p>
          <span className="text-muted-foreground">{ts('Provider')}</span>{' '}
          <span>{PROVIDER_LABELS[answered]}</span>
        </p>
      )}
      {dag && setup?.identity.scope && (
        <p className="text-xs text-muted-foreground">
          {ts(scopeHint(setup.provider, setup.identity.scope))}
        </p>
      )}
      {asked && (
        <ExistingQuestions
          provider={asked}
          existing={existing}
          onExisting={setExisting}
        />
      )}
      <Notice>{ts(TRUST_BOUNDARY_TEXT)}</Notice>
      {error ? (
        <InlineLoadError error={error} onRetry={retry} />
      ) : setup ? (
        <SetupResult
          setup={setup}
          providerExists={existing.providerExists === true}
          form={form}
          onForm={setForm}
        />
      ) : (
        ready && (
          <p
            role="status"
            className="flex items-center gap-2 text-muted-foreground"
          >
            <Loader2 className="h-4 w-4 animate-spin" />
            {ts('Loading...')}
          </p>
        )
      )}
    </div>
  );
}

/**
 * Asks which DAG a provider must trust, by the name of its file. It picks a
 * name that the lists hold, or that Enter confirms, and an empty one while
 * neither is so, so half a name is never picked.
 */
function DAGPicker({
  hint,
  onPick,
  workspace,
  remoteNode,
}: {
  /** What the pick decides, as a key of the static messages. */
  hint: string;
  onPick: (dag: string) => void;
  workspace: string;
  remoteNode: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const { enabled: namespacesEnabled } = useNamespaces();
  const id = useId();
  const [text, setText] = useState('');
  const typed = text.trim();
  const name = useDebouncedValue(typed, TYPING_MS);
  const query = {
    remoteNode,
    perPage: DAG_SUGGESTIONS,
    ...(name ? { name } : {}),
  };
  const { data: own } = useQuery('/dags', {
    params: {
      query: {
        ...query,
        ...(namespacesEnabled
          ? {}
          : workspaceTargetQueryForWorkspace(
              workspace === GLOBAL_WORKSPACE ? '' : workspace
            )),
      },
    },
  });
  // The DAGs of a namespace also run those of the library, which a server
  // without one answers with an error.
  const { data: library } = useQuery(
    '/dags',
    whenEnabled(namespacesEnabled, {
      params: { query: { ...query, library: 'true' } },
    }),
    { shouldRetryOnError: false, onError: () => undefined }
  );
  const names = [...(own?.dags ?? []), ...(library?.dags ?? [])].map(
    (item) => item.fileName
  );
  const listed = names.includes(typed);

  useEffect(() => {
    if (listed) onPick(typed);
  }, [listed, typed, onPick]);

  return (
    <div className="space-y-1">
      <Label htmlFor={id}>{ts('DAG to trust')}</Label>
      <AutocompleteInput
        id={id}
        value={text}
        onValueChange={(value) => {
          setText(value);
          if (value.trim() !== typed) onPick('');
        }}
        onEnterPress={() => onPick(typed)}
        suggestions={names}
        className="h-8"
      />
      <p className="text-xs text-muted-foreground">
        {ts('Pick a DAG from the list, or type its file name and press Enter.')}{' '}
        {ts(hint)}
      </p>
    </div>
  );
}

function ExistingQuestions({
  provider,
  existing,
  onExisting,
}: {
  provider: ConnectionProviderName;
  existing: Existing;
  onExisting: (existing: Existing) => void;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const id = useId();
  const managed = existing.managedIdentity;
  if (provider === ConnectionProviderName.azure) {
    return (
      <div className="space-y-2">
        <Question
          id={`${id}-managed`}
          label={ts(
            'The client ID belongs to a managed identity, not to an app registration'
          )}
          checked={!!managed}
          onChecked={(checked) =>
            onExisting(
              checked
                ? { managedIdentity: { resourceGroup: '', name: '' } }
                : {}
            )
          }
        />
        {managed && (
          <div className="grid gap-2 sm:grid-cols-2">
            {(
              [
                ['resourceGroup', ts('Resource group')],
                ['name', ts('Name of the managed identity')],
              ] as const
            ).map(([field, label]) => (
              <div key={field} className="space-y-1">
                <Label htmlFor={`${id}-${field}`}>{label}</Label>
                <Input
                  id={`${id}-${field}`}
                  value={managed[field]}
                  onChange={(event) =>
                    onExisting({
                      managedIdentity: {
                        ...managed,
                        [field]: event.target.value,
                      },
                    })
                  }
                  autoComplete="off"
                  className="h-8"
                />
              </div>
            ))}
          </div>
        )}
      </div>
    );
  }
  const questions = EXISTING_QUESTIONS[provider];
  if (!questions) return null;
  return (
    <div className="space-y-2">
      {questions.map(({ field, label }) => (
        <Question
          key={field}
          id={`${id}-${field}`}
          label={ts(label)}
          checked={existing[field] === true}
          onChecked={(checked) => onExisting({ ...existing, [field]: checked })}
        />
      ))}
    </div>
  );
}

function Question({
  id,
  label,
  checked,
  onChecked,
}: {
  id: string;
  label: string;
  checked: boolean;
  onChecked: (checked: boolean) => void;
}): React.ReactElement {
  return (
    <div className="flex items-start gap-2">
      <Checkbox
        id={id}
        className="mt-0.5"
        checked={checked}
        onCheckedChange={(state) => onChecked(state === true)}
      />
      <Label htmlFor={id} className="font-normal">
        {label}
      </Label>
    </div>
  );
}

/** What an admin must know before trusting an identity. */
function Notice({ children }: { children: string }): React.ReactElement {
  return <p className="rounded-md bg-warning/10 p-2 text-xs">{children}</p>;
}

function SetupResult({
  setup,
  providerExists,
  form,
  onForm,
}: {
  setup: IdentitySetupResponse;
  /** Whether the setup is for a provider that already trusts the server. */
  providerExists: boolean;
  form: Form;
  onForm: (form: Form) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const hasDocuments = !!setup.terraform && !!setup.cli;
  return (
    <div className="space-y-3">
      {setup.error && (
        <p
          role="alert"
          className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
        >
          {setup.errorCode && SETUP_ERROR_TEXTS[setup.errorCode]
            ? ts(SETUP_ERROR_TEXTS[setup.errorCode])
            : setup.error}
        </p>
      )}
      <div className="space-y-2">
        {setup.issuer && (
          <CopyableValue label={ts('Issuer (iss)')} value={setup.issuer} />
        )}
        {setup.subject && (
          <CopyableValue label={ts('Subject (sub)')} value={setup.subject} />
        )}
        {setup.identity.audience && (
          <CopyableValue
            label={ts('Audience (aud)')}
            value={setup.identity.audience}
          />
        )}
      </div>
      {setup.issuerSource && (
        <p className="text-xs text-muted-foreground">
          {ts(ISSUER_SOURCE_TEXTS[setup.issuerSource] ?? setup.issuerSource)}
        </p>
      )}
      {setup.issuer && !setup.issuerPinned && (
        <Notice>
          {ts(
            'The issuer is not pinned yet. Until the first token, a license or public_url can still change it, and a setup made now would then trust the wrong issuer.'
          )}
        </Notice>
      )}
      {setup.notes.map((note) => (
        <Notice key={note.code}>
          {SETUP_NOTE_TEXTS[note.code]
            ? ts(SETUP_NOTE_TEXTS[note.code])
            : note.message}
        </Notice>
      ))}
      {hasDocuments ? (
        <SetupDocuments
          setup={setup}
          providerExists={providerExists}
          form={form}
          onForm={onForm}
        />
      ) : (
        !setup.error && (
          <p>
            {ts(
              'Configure the service that takes the tokens to accept only this issuer, subject, and audience.'
            )}
          </p>
        )
      )}
    </div>
  );
}

/** The documents of a setup, of which an admin applies one. */
function SetupDocuments({
  setup,
  providerExists,
  form,
  onForm,
}: {
  setup: IdentitySetupResponse;
  providerExists: boolean;
  form: Form;
  onForm: (form: Form) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const id = useId();
  const { cloudFormation } = setup;
  const forms: Form[] = [
    'terraform',
    'cli',
    ...(cloudFormation ? (['cloudformation'] as const) : []),
  ];
  return (
    <div className="space-y-2">
      <p className="text-xs text-muted-foreground">
        {ts(
          'Apply one of these with your own credentials. Dagu applies none of them.'
        )}{' '}
        {ts(grantText(setup))}
      </p>
      <TabStrip
        label={ts('Forms of the setup')}
        tabs={forms.map((name) => ({
          id: name,
          label: FORM_LABELS[name],
          controls: `${id}-panel`,
        }))}
        value={form}
        onChange={(name) => onForm(name as Form)}
        idPrefix={id}
      />
      <div
        role="tabpanel"
        id={`${id}-panel`}
        aria-labelledby={tabStripTabId(id, form)}
        className="space-y-2"
      >
        {form === 'cloudformation' && cloudFormation ? (
          <CloudFormationSetup
            stack={cloudFormation}
            audience={setup.identity.audience ?? ''}
          />
        ) : (
          <CommandBlock
            text={(form === 'cli' ? setup.cli : setup.terraform) ?? ''}
            label="Copy the setup"
          />
        )}
        {HOLDS_KEYS.has(setup.provider) && (
          <p className="text-xs text-muted-foreground">
            {ts(rotationText(form, providerExists))}
          </p>
        )}
      </div>
    </div>
  );
}

/**
 * How new keys reach a provider that holds them, as a key of the static
 * messages. A script for a provider that does not exist stops where one does.
 */
function rotationText(form: Form, providerExists: boolean): string {
  if (form === 'cli') {
    return 'This form holds this server’s public keys. After they change, check above that the provider or the auth mount exists, then run the new script. Until then, the old keys stay trusted, also a leaked one.';
  }
  return providerExists
    ? 'This form holds no keys, since the provider or the auth mount exists. After this server’s keys change, update them there with a new CLI form, or with a new one of the document that made it. Until then, the old keys stay trusted, also a leaked one.'
    : 'This form holds this server’s public keys. After they change, apply a new one from this page. Until then, the old keys stay trusted, also a leaked one.';
}

/** What the documents of setup grant, as a key of the static messages. */
function grantText({ provider, identity }: IdentitySetupResponse): string {
  if (provider !== ConnectionProviderName.gcp || identity.serviceAccount) {
    return 'They grant no permission beyond the trust.';
  }
  return identity.project
    ? 'They also give the trusted DAGs a role on the project. You name the role: in DAGU_ROLE for the CLI, or in the variable that ends in _role for Terraform.'
    : 'They also give the trusted DAGs a role on a project. You name both: in DAGU_PROJECT and DAGU_ROLE for the CLI, or in the variables that end in _project and _role for Terraform.';
}

function CloudFormationSetup({
  stack,
  audience,
}: {
  stack: CloudFormation;
  audience: string;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <>
      {stack.quickCreateLink && (
        <div className="space-y-1 rounded-md border border-border p-2">
          <a
            href={stack.quickCreateLink}
            target="_blank"
            rel="noreferrer"
            className="inline-flex items-center gap-1 font-medium text-primary hover:underline"
          >
            {ts('Create the stack in the AWS console')}
            <ExternalLink className="h-3.5 w-3.5" />
          </a>
          <p className="text-xs">
            {ts(
              'Sign in to AWS account {account}, the account of the role, first. The link cannot check which account the browser is signed in to.',
              { account: stack.account }
            )}
          </p>
          <p className="text-xs">
            {ts(
              'An IAM OIDC provider that exists must already list the audience {audience}.',
              { audience }
            )}
          </p>
        </div>
      )}
      <p className="text-xs text-muted-foreground">
        {ts(
          'The script saves the template as {file} in the working directory and creates the stack from it. Run it signed in to AWS account {account}.',
          { file: stack.templateFile, account: stack.account }
        )}
      </p>
      <h3 className="text-xs font-medium">{ts('Template')}</h3>
      <CommandBlock text={stack.template} label="Copy the template" />
      <h3 className="text-xs font-medium">{ts('Script')}</h3>
      <CommandBlock text={stack.cli} label="Copy the script" />
    </>
  );
}
